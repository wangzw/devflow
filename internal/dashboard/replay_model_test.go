package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

// replayModelPrelude installs fixture builders and a scripted fetch in a
// page that has imported /replay/model.js as window.__model.
const replayModelPrelude = `(() => {
  const unit = (id, title) => ({ id, kind: "unit", title: title || "Unit " + id, issue: "example/app#" + id, status: "" });
  const at = (hhmm, rest) => "2026-12-17T" + hhmm + ":" + (rest || "00") + "Z";
  let nextEvent = 1000;
  const event = (time, by, item, name, extra) => Object.assign({
    id: ++nextEvent, at: time, occurred_at: null, display_at: time, by, item, event: name,
    commit: "", note: "", reason: "", causes: [], corrected_at: null, backfilled: false,
  }, extra || {});
  const doc = (extra) => Object.assign({
    now: at("18:00"), from: at("10:00"), to: at("18:00"), projects: ["example/app"], bucket_seconds: 60,
    raw_since: "2026-09-01T00:00:00Z", items: [], initial: [], events: [], next: null, waits: [], pendings: [],
    decisions: [], anomalies: [], gaps: [], sessions: [], sessions_next: null, drops: [],
  }, extra || {});
  const bucket = (start, active, requests, tools) => ({
    start, active_seconds: active, requests, errors: 0, tool_calls: tools, tool_failures: 0, compactions: 0, subagents: 0,
    tokens: { input: 1, output: 1, cache_read: 0, cache_creation: 0, sum: 2 },
  });
  const fakeFetch = (steps) => {
    const calls = [];
    const fetch = (url, init) => {
      const step = steps[calls.length];
      calls.push({ url: String(url), method: init && init.method || "", cache: init && init.cache || "", signal: Boolean(init && init.signal) });
      if (!step) {
        return Promise.reject(new Error("unexpected request " + url));
      }
      if (step.networkError) {
        return Promise.reject(new TypeError("Failed to fetch"));
      }
      if (step.hang) {
        return new Promise((resolve, reject) => {
          init.signal.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")));
        });
      }
      const body = step.rawBody !== undefined ? step.rawBody : JSON.stringify(step.body);
      return Promise.resolve(new Response(body, { status: step.status || 200, headers: { "Content-Type": "application/json" } }));
    };
    return { fetch, calls };
  };
  window.__fx = { unit, at, event, doc, bucket, fakeFetch };
  return true;
})()`

// openReplayModel opens a blank page of the embedded files in the given
// browser time zone and imports /replay/model.js.
func openReplayModel(t *testing.T, zone string) context.Context {
	t.Helper()
	base := replayServe(t, nil)
	ctx := browser.New(t, browser.WithManualTimers())
	tz := chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(ctx, target, emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: zone})
		return err
	})
	if err := chromedp.Do(ctx, tz); err != nil {
		t.Fatalf("set time zone: %v", err)
	}
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("open blank page: %v", err)
	}
	replayEval[bool](t, ctx, `(async () => { window.__model = await import("/replay/model.js"); window.__i18n = await import("/shared/i18n.js"); return true; })()`)
	if !replayEval[bool](t, ctx, replayModelPrelude) {
		t.Fatal("install model prelude")
	}
	return ctx
}

// modelRun evaluates body as an async function with m (the model module), fx
// (the prelude's builders) and input (value encoded as JSON) in scope.
func modelRun[T any](t *testing.T, ctx context.Context, input any, body string) T {
	t.Helper()
	encoded, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("encode input: %v", err)
	}
	return replayEval[T](t, ctx, fmt.Sprintf(`(async () => {
		const m = window.__model;
		const fx = window.__fx;
		const input = %s;
		%s
	})()`, encoded, body))
}

// replayModelPages holds one page that has imported model.js per browser time
// zone, shared by the checks of TestReplayModel.
type replayModelPages map[string]context.Context

// TestReplayModel runs the checks of model.js, the replay page's data model,
// one after another on one page per browser time zone.
func TestReplayModel(t *testing.T) {
	t.Parallel()
	pages := replayModelPages{}
	for _, zone := range []string{"UTC", "Asia/Shanghai", "Pacific/Kiritimati", "America/Los_Angeles"} {
		pages[zone] = openReplayModel(t, zone)
	}
	for _, check := range []struct {
		name string
		run  func(*testing.T, replayModelPages)
	}{
		{"LoadFollowsContinuation", replayModelLoadFollowsContinuation},
		{"LoadFailures", replayModelLoadFailures},
		{"LoadTimeout", replayModelLoadTimeout},
		{"TelemetryPage", replayModelTelemetryPage},
		{"DescribeRecord", replayModelDescribeRecord},
		{"TelemetryPairing", replayModelTelemetryPairing},
		{"EntriesOrder", replayModelEntriesOrder},
		{"EntriesAttribution", replayModelEntriesAttribution},
		{"EntriesHTML", replayModelEntriesHTML},
		{"AnomalyFoldRecipientSet", replayModelAnomalyFoldRecipientSet},
		{"UnitTraces", replayModelUnitTraces},
		{"BusyLevels", replayModelBusyLevels},
		{"SessionActivity", replayModelSessionActivity},
		{"SessionStates", replayModelSessionStates},
		{"Retention", replayModelRetention},
		{"MarksDropsAndGaps", replayModelMarksDropsAndGaps},
		{"RedispatchAndRework", replayModelRedispatchAndRework},
		{"CompletedMarker", replayModelCompletedMarker},
	} {
		t.Run(check.name, func(t *testing.T) { check.run(t, pages) })
	}
}

type modelCall struct {
	URL    string `json:"url"`
	Method string `json:"method"`
	Cache  string `json:"cache"`
	Signal bool   `json:"signal"`
}

type modelLoad struct {
	OK       bool        `json:"ok"`
	State    string      `json:"state"`
	Detail   string      `json:"detail"`
	Projects []string    `json:"projects"`
	Keys     []string    `json:"keys"`
	Events   []int       `json:"events"`
	Sessions []string    `json:"sessions"`
	Next     any         `json:"next"`
	SNext    any         `json:"sessionsNext"`
	Calls    []modelCall `json:"calls"`
}

const modelLoadScript = `
	const fake = fx.fakeFetch(input.steps);
	const result = await m.loadReplay(input.query, { fetch: fake.fetch });
	const out = { ok: result.ok, keys: Object.keys(result).sort(), calls: fake.calls };
	if (result.ok) {
		out.events = result.raw.events.map((event) => event.id);
		out.sessions = result.raw.sessions.map((session) => session.session);
		out.next = result.raw.next;
		out.sessionsNext = result.raw.sessions_next;
		out.projects = result.raw.projects;
	} else {
		out.state = result.state;
		out.detail = result.detail;
		out.projects = result.projects;
	}
	return out;`

func modelOK(body any) map[string]any { return map[string]any{"status": 200, "body": body} }

func modelProblem(status int, kind, detail string, projects []string) map[string]any {
	body := map[string]any{"type": kind, "detail": detail}
	if projects != nil {
		body["projects"] = projects
	}
	return map[string]any{"status": status, "body": body}
}

// replayModelLoadFollowsContinuation checks that loadReplay follows the
// event cursor, then the session cursor, with the first page's range, and
// merges every page into one replay.
func replayModelLoadFollowsContinuation(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	steps := []any{
		modelOK(replayTestdata(t, "state-first")),
		modelOK(replayTestdata(t, "state-events-2")),
		modelOK(replayTestdata(t, "state-events-3")),
		modelOK(replayTestdata(t, "state-sessions-2")),
		modelOK(replayTestdata(t, "state-sessions-3")),
	}
	got := modelRun[modelLoad](t, ctx, map[string]any{"query": map[string]any{"project": "example/app"}, "steps": steps}, modelLoadScript)
	if !got.OK || !slices.Equal(got.Keys, []string{"ok", "raw"}) {
		t.Fatalf("result = %+v, want ok with raw", got)
	}
	if !slices.Equal(got.Events, []int{101, 102, 103, 104, 105}) {
		t.Errorf("events = %v", got.Events)
	}
	if !slices.Equal(got.Sessions, []string{"architect-a", "engineer-1", "engineer-2", "engineer-3", "engineer-4"}) {
		t.Errorf("sessions = %v", got.Sessions)
	}
	if got.Next != nil || got.SNext != nil {
		t.Errorf("cursors after merging = %v, %v, want null", got.Next, got.SNext)
	}
	wantURLs := []string{
		"/api/v1/replay?project=example%2Fapp",
		"/api/v1/replay?project=example%2Fapp&from=2026-12-17T10%3A00%3A00%2B08%3A00&to=2026-12-17T18%3A00%3A00%2B08%3A00&after=%7B%22display_at%22%3A%222026-12-17T10%3A30%3A00%2B08%3A00%22%2C%22id%22%3A102%7D",
		"/api/v1/replay?project=example%2Fapp&from=2026-12-17T10%3A00%3A00%2B08%3A00&to=2026-12-17T18%3A00%3A00%2B08%3A00&after=%7B%22display_at%22%3A%222026-12-17T14%3A30%3A00%2B08%3A00%22%2C%22id%22%3A104%7D",
		"/api/v1/replay?project=example%2Fapp&from=2026-12-17T10%3A00%3A00%2B08%3A00&to=2026-12-17T18%3A00%3A00%2B08%3A00&sessions_after=engineer-2",
		"/api/v1/replay?project=example%2Fapp&from=2026-12-17T10%3A00%3A00%2B08%3A00&to=2026-12-17T18%3A00%3A00%2B08%3A00&sessions_after=engineer-4",
	}
	if len(got.Calls) != len(wantURLs) {
		t.Fatalf("calls = %+v", got.Calls)
	}
	for i, call := range got.Calls {
		if call.URL != wantURLs[i] || call.Method != "GET" || call.Cache != "no-store" || !call.Signal {
			t.Errorf("call %d = %+v, want GET no-store %s", i, call, wantURLs[i])
		}
	}
}

// replayModelLoadFailures checks how loadReplay classifies refused,
// failed, malformed and stuck reads of the first and continuation pages.
func replayModelLoadFailures(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	first := replayTestdata(t, "state-first")
	onePage := replayTestdata(t, "state-first")
	onePage["sessions_next"] = nil
	mismatch := replayTestdata(t, "state-events-2")
	mismatch["from"] = "2026-12-17T09:00:00+08:00"
	emptyWithCursor := replayTestdata(t, "state-events-2")
	emptyWithCursor["events"] = []any{}
	loop := replayTestdata(t, "state-events-2")
	loop["next"] = first["next"]
	noArrays := replayTestdata(t, "state-first")
	delete(noArrays, "gaps")
	badTime := replayTestdata(t, "state-first")
	badTime["raw_since"] = "yesterday"
	apps := []string{"example/app", "example/lib"}
	cases := []struct {
		name     string
		project  string
		steps    []any
		state    string
		detail   string
		projects []string
	}{
		{"network error", "example/app", []any{map[string]any{"networkError": true}}, "error", "", []string{}},
		{"no project", "", []any{modelOK(map[string]any{"projects": apps})}, "no-project", "", apps},
		{"no projects", "", []any{modelOK(map[string]any{"projects": []string{}})}, "no-projects", "", []string{}},
		{"projects only with a project", "example/app", []any{modelOK(map[string]any{"projects": apps})}, "error", "", apps},
		{"invalid range", "example/app", []any{modelProblem(400, "urn:devflow:invalid-argument", "from and to must be at most 31 days apart", apps)}, "invalid", "from and to must be at most 31 days apart", apps},
		{"unknown project", "example/x", []any{modelProblem(404, "urn:devflow:unknown-project", "not registered", apps)}, "unknown-project", "not registered", apps},
		{"unknown and none registered", "example/x", []any{modelProblem(404, "urn:devflow:unknown-project", "not registered", []string{})}, "no-projects", "not registered", []string{}},
		{"internal error", "example/app", []any{modelProblem(500, "urn:devflow:internal", "Internal service error", nil)}, "error", "Internal service error", []string{}},
		{"not JSON", "example/app", []any{map[string]any{"status": 200, "rawBody": "<html>"}}, "error", "", []string{}},
		{"missing array", "example/app", []any{modelOK(noArrays)}, "error", "", apps},
		{"bad time", "example/app", []any{modelOK(badTime)}, "error", "", apps},
		{"event page unreachable", "example/app", []any{modelOK(first), map[string]any{"networkError": true}}, "error", "", apps},
		{"event page with another range", "example/app", []any{modelOK(first), modelOK(mismatch)}, "error", "", apps},
		{"empty event page with a cursor", "example/app", []any{modelOK(first), modelOK(emptyWithCursor)}, "error", "", apps},
		{"event cursor loop", "example/app", []any{modelOK(first), modelOK(loop)}, "error", "", apps},
		{"session page refused", "example/app", []any{
			modelOK(onePage), modelOK(replayTestdata(t, "state-events-2")), modelOK(replayTestdata(t, "state-events-3")),
			modelProblem(500, "urn:devflow:internal", "boom", nil),
		}, "", "", nil},
	}
	for _, tc := range cases {
		steps := tc.steps
		if tc.name == "session page refused" {
			onePage["sessions_next"] = "engineer-2"
			steps = []any{
				modelOK(onePage), modelOK(replayTestdata(t, "state-events-2")), modelOK(replayTestdata(t, "state-events-3")),
				modelProblem(500, "urn:devflow:internal", "boom", nil),
			}
			tc.state, tc.detail, tc.projects = "error", "boom", apps
		}
		got := modelRun[modelLoad](t, ctx, map[string]any{"query": map[string]any{"project": tc.project}, "steps": steps}, modelLoadScript)
		if got.OK || got.State != tc.state || got.Detail != tc.detail || !slices.Equal(got.Projects, tc.projects) {
			t.Errorf("%s: result = ok %v state %q detail %q projects %v, want %q %q %v",
				tc.name, got.OK, got.State, got.Detail, got.Projects, tc.state, tc.detail, tc.projects)
		}
		if !slices.Equal(got.Keys, []string{"detail", "ok", "projects", "state"}) {
			t.Errorf("%s: result keys = %v", tc.name, got.Keys)
		}
		if len(got.Calls) != len(steps) {
			t.Errorf("%s: %d requests, want %d", tc.name, len(got.Calls), len(steps))
		}
	}
}

// replayModelLoadTimeout checks that a request without an answer counts
// as unreachable after twenty seconds, and that an aborted read resolves the
// same way at once.
func replayModelLoadTimeout(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	modelRun[bool](t, ctx, nil, `
		const fake = fx.fakeFetch([{ hang: true }]);
		window.__pending = null;
		m.loadReplay({ project: "example/app" }, { fetch: fake.fetch }).then((result) => { window.__pending = result; });
		return true;`)
	if err := browser.Advance(ctx, 19900*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if replayEval[bool](t, ctx, `window.__pending !== null`) {
		t.Fatal("the read gave up before twenty seconds")
	}
	if err := browser.Advance(ctx, 200*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if got := replayEval[string](t, ctx, `window.__pending ? window.__pending.state : ""`); got != "error" {
		t.Errorf("state after the timeout = %q, want error", got)
	}
	got := modelRun[string](t, ctx, nil, `
		const fake = fx.fakeFetch([{ hang: true }]);
		const controller = new AbortController();
		const pending = m.loadReplay({ project: "example/app" }, { fetch: fake.fetch, signal: controller.signal });
		controller.abort();
		return (await pending).state;`)
	if got != "error" {
		t.Errorf("state after abort = %q, want error", got)
	}
}

type modelTelemetry struct {
	OK      bool        `json:"ok"`
	Detail  string      `json:"detail"`
	IDs     []int       `json:"ids"`
	Types   []string    `json:"types"`
	Next    any         `json:"next"`
	Calls   []modelCall `json:"calls"`
	HasNext bool        `json:"hasNext"`
}

// replayModelTelemetryPage checks that fetchTelemetry reads one page for
// a session and range, sends an object cursor as JSON, describes the records
// and reports failures with the service's text.
func replayModelTelemetryPage(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	script := `
		const fake = fx.fakeFetch(input.steps);
		const result = await m.fetchTelemetry({ session: "engineer-1", from: "2026-12-17T06:10:00.000Z", to: "2026-12-17T06:11:00.000Z" }, input.after, { fetch: fake.fetch });
		return result.ok
			? { ok: true, ids: result.records.map((r) => r.id), types: result.records.map((r) => r.type), next: result.next, hasNext: "next" in result, calls: fake.calls }
			: { ok: false, detail: result.detail, calls: fake.calls };`
	got := modelRun[modelTelemetry](t, ctx, map[string]any{"steps": []any{modelOK(replayTestdata(t, "state-telemetry-1"))}}, script)
	if !got.OK || !slices.Equal(got.IDs, []int{501, 502}) || !slices.Equal(got.Types, []string{"model", "tool"}) {
		t.Errorf("first page = %+v", got)
	}
	if !jsonEqual(got.Next, map[string]any{"at": "2026-12-17T14:10:05+08:00", "id": 502}) {
		t.Errorf("next = %v", got.Next)
	}
	if len(got.Calls) != 1 || got.Calls[0].URL != "/api/v1/replay/telemetry?session=engineer-1&from=2026-12-17T06%3A10%3A00.000Z&to=2026-12-17T06%3A11%3A00.000Z" ||
		got.Calls[0].Method != "GET" || got.Calls[0].Cache != "no-store" {
		t.Errorf("first call = %+v", got.Calls)
	}
	got = modelRun[modelTelemetry](t, ctx, map[string]any{
		"steps": []any{modelOK(replayTestdata(t, "state-telemetry-3"))},
		"after": map[string]any{"at": "2026-12-17T14:10:30+08:00", "id": 504},
	}, script)
	if !got.OK || !slices.Equal(got.IDs, []int{505}) || got.Next != nil || !got.HasNext {
		t.Errorf("last page = %+v", got)
	}
	if len(got.Calls) != 1 || got.Calls[0].URL != "/api/v1/replay/telemetry?session=engineer-1&from=2026-12-17T06%3A10%3A00.000Z&to=2026-12-17T06%3A11%3A00.000Z&after=%7B%22at%22%3A%222026-12-17T14%3A10%3A30%2B08%3A00%22%2C%22id%22%3A504%7D" {
		t.Errorf("continuation call = %+v", got.Calls)
	}
	for _, tc := range []struct {
		name   string
		step   any
		detail string
	}{
		{"network error", map[string]any{"networkError": true}, ""},
		{"refused", modelProblem(400, "urn:devflow:invalid-argument", "to must be later than from", nil), "to must be later than from"},
		{"unknown session", modelProblem(404, "urn:devflow:unknown-session", "session is not registered", nil), "session is not registered"},
		{"malformed", modelOK(map[string]any{"records": "none"}), ""},
		{"empty page with a cursor", modelOK(map[string]any{"records": []any{}, "next": map[string]any{"at": "2026-12-17T14:10:30+08:00", "id": 1}}), ""},
	} {
		got := modelRun[modelTelemetry](t, ctx, map[string]any{"steps": []any{tc.step}}, script)
		if got.OK || got.Detail != tc.detail {
			t.Errorf("%s: result = %+v, want failure with %q", tc.name, got, tc.detail)
		}
	}
}

// replayModelDescribeRecord checks the telemetry record fields the
// details show: tool success written as a boolean or a string, token classes,
// status, error text and attempt of model requests, and the totals.
func replayModelDescribeRecord(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	type record struct {
		Type          string          `json:"type"`
		Tool          string          `json:"tool"`
		Model         string          `json:"model"`
		Success       *bool           `json:"success"`
		Failed        bool            `json:"failed"`
		ErrorType     string          `json:"errorType"`
		Error         string          `json:"error"`
		StatusCode    *float64        `json:"statusCode"`
		RequestStatus string          `json:"requestStatus"`
		Attempt       *float64        `json:"attempt"`
		DurationMs    *float64        `json:"durationMs"`
		Tokens        map[string]any  `json:"tokens"`
		At            float64         `json:"at"`
		Ns            int             `json:"ns"`
		Attrs         json.RawMessage `json:"attrs"`
	}
	got := modelRun[[]record](t, ctx, nil, `
		const at = "2026-12-17T06:10:01.123456789Z";
		return [
			{ name: "tool_result", at, attrs: { tool_name: "Bash", success: true, duration_ms: 12 } },
			{ name: "tool_result", at, attrs: { tool_name: "Bash", success: "true", duration_ms: "180000" } },
			{ name: "tool_result", at, attrs: { tool_name: "Bash", success: false } },
			{ name: "tool_result", at, attrs: { tool_name: "Bash", success: "false", error_type: "ShellError" } },
			{ name: "tool_result", at, attrs: { tool: "Read", ok: "false" } },
			{ name: "tool_result", at, attrs: { tool: "Read", error_type: "Timeout" } },
			{ name: "tool_result", at, attrs: { tool: "Read" } },
			{ name: "api_request", at, attrs: { model: "claude-opus", input_tokens: 10, output_tokens: 2, cache_read_tokens: "30", cache_creation_tokens: 4, duration_ms: 900, attempt: 2 } },
			{ name: "api_request", at, attrs: { model: "claude-opus", tokens: 77 } },
			{ name: "api_error", at, attrs: { model: "claude-opus", status_code: 529, error: "overloaded", attempt: 3 } },
			{ name: "api_request", at, attrs: { model: "claude-opus", request_status: "timeout" } },
			{ name: "api_request", at, attrs: { model: "claude-opus", success: "false" } },
		].map(m.describeRecord);`)
	if len(got) != 12 {
		t.Fatalf("records = %d", len(got))
	}
	bools := func(r record) string {
		if r.Success == nil {
			return "null"
		}
		return fmt.Sprint(*r.Success)
	}
	tools := []struct {
		tool, success string
		failed        bool
		errorType     string
	}{
		{"Bash", "true", false, ""},
		{"Bash", "true", false, ""},
		{"Bash", "false", true, ""},
		{"Bash", "false", true, "ShellError"},
		{"Read", "false", true, ""},
		{"Read", "null", true, "Timeout"},
		{"Read", "null", false, ""},
	}
	for i, want := range tools {
		r := got[i]
		if r.Type != "tool" || r.Tool != want.tool || bools(r) != want.success || r.Failed != want.failed || r.ErrorType != want.errorType {
			t.Errorf("tool record %d = %+v, want %+v", i, r, want)
		}
	}
	if got[1].DurationMs == nil || *got[1].DurationMs != 180000 || got[2].DurationMs != nil {
		t.Errorf("durations = %v %v", got[1].DurationMs, got[2].DurationMs)
	}
	if got[0].At != 1797487801123 || got[0].Ns != 456789 {
		t.Errorf("time = %v + %d ns, want 1797487801123 + 456789", got[0].At, got[0].Ns)
	}
	request := got[7]
	if request.Type != "model" || request.Model != "claude-opus" || request.Failed || request.Attempt == nil || *request.Attempt != 2 ||
		!jsonEqual(request.Tokens, map[string]any{"present": true, "input": 10, "output": 2, "cacheRead": 30, "cacheCreation": 4, "total": 46}) {
		t.Errorf("model request = %+v", request)
	}
	if !jsonEqual(got[8].Tokens, map[string]any{"present": false, "input": 0, "output": 0, "cacheRead": 0, "cacheCreation": 0, "total": 77}) || got[8].Failed {
		t.Errorf("request with a token total = %+v", got[8])
	}
	failedRequest := got[9]
	if !failedRequest.Failed || failedRequest.StatusCode == nil || *failedRequest.StatusCode != 529 || failedRequest.Error != "overloaded" ||
		failedRequest.Attempt == nil || *failedRequest.Attempt != 3 {
		t.Errorf("api_error = %+v", failedRequest)
	}
	if !got[10].Failed || got[10].RequestStatus != "timeout" || !got[11].Failed {
		t.Errorf("failing status = %+v, false success = %+v", got[10], got[11])
	}

	type summary struct {
		Models, ModelFailures, Tools, ToolFailures int
		Tokens                                     float64
		ByTool                                     []struct {
			Tool       string  `json:"tool"`
			Count      int     `json:"count"`
			Failed     int     `json:"failed"`
			DurationMs float64 `json:"durationMs"`
		} `json:"byTool"`
	}
	totals := modelRun[summary](t, ctx, nil, `
		const records = [
			{ name: "tool_result", attrs: { tool_name: "Read", success: "true", duration_ms: 5 } },
			{ name: "tool_result", attrs: { tool_name: "Bash", success: "false", duration_ms: 7 } },
			{ name: "tool_result", attrs: { tool_name: "Bash", success: true, duration_ms: 3 } },
			{ name: "tool_result", attrs: { tool_name: "Edit", success: true } },
			{ name: "api_request", attrs: { input_tokens: 10, output_tokens: 5 } },
			{ name: "api_error", attrs: { error: "rate limited" } },
		].map(m.describeRecord);
		const s = m.summarizeTelemetry(records);
		return { Models: s.models, ModelFailures: s.modelFailures, Tools: s.tools, ToolFailures: s.toolFailures, Tokens: s.tokens, byTool: s.byTool };`)
	// No api_request carries the api_error's request_id, so it is a failed
	// model request of its own.
	if totals.Models != 2 || totals.ModelFailures != 1 || totals.Tools != 4 || totals.ToolFailures != 1 || totals.Tokens != 15 {
		t.Errorf("totals = %+v", totals)
	}
	var order []string
	for _, tool := range totals.ByTool {
		order = append(order, fmt.Sprintf("%s:%d:%d:%v", tool.Tool, tool.Count, tool.Failed, tool.DurationMs))
	}
	if !slices.Equal(order, []string{"Bash:2:1:10", "Edit:1:0:0", "Read:1:0:5"}) {
		t.Errorf("by tool = %q", order)
	}
}

// replayPairingCases builds, in the variable cases, the records of each case
// of replayModelTelemetryPairing as describeRecord results.
const replayPairingCases = `
	const at = (second) => "2026-12-17T10:00:" + String(second).padStart(2, "0") + "Z";
	const request = (id, second, status, requestId) => ({ id, name: "api_request", at: at(second), attrs: { model: "claude-x", input_tokens: 100, request_id: requestId, request_status: status } });
	const error = (id, second, requestId, code) => ({ id, name: "api_error", at: at(second), attrs: { model: "claude-x", status_code: code, attempt: 1, error: "overloaded", request_id: requestId, input_tokens: 100 } });
	const firstPage = [request(1, 1, "success", "req-1"), error(2, 2, "req-2", 529)];
	const secondPage = [request(3, 3, "", "req-2"), { id: 4, name: "tool_result", at: at(4), attrs: { tool_name: "Read", success: true } }];
	const cases = Object.fromEntries(Object.entries({
		pair: [request(1, 1, "", "req-1"), error(2, 1, "req-1", 500)],
		cancelled: [request(1, 1, "cancelled", "req-1")],
		lone: [error(1, 1, "", 503)],
		strayID: [request(1, 1, "success", "req-1"), error(2, 2, "req-9", 500)],
		firstPage,
		bothPages: firstPage.concat(secondPage),
		requestFirst: [request(1, 1, "", "req-5")],
		requestThenError: [request(1, 1, "", "req-5"), error(2, 2, "req-5", 500)],
	}).map(([name, records]) => [name, records.map(m.describeRecord)]));`

// replayModelTelemetryPairing checks how a failed model request is
// counted and listed in the telemetry details: an api_error with the
// request_id of an api_request is that request's error, no row of its own,
// and the request fails even without a failing status; a cancelled request
// without an api_error fails once; an api_error whose request is not among
// the records read is a failed request of its own; and the pairing is made
// over all records read so far, so a pair split over two pages counts once.
// The failed model-request rows are as many as the summary's failures.
func replayModelTelemetryPairing(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	type summary struct {
		Models        int     `json:"models"`
		ModelFailures int     `json:"modelFailures"`
		Tokens        float64 `json:"tokens"`
	}
	totals := modelRun[map[string]summary](t, ctx, nil, replayPairingCases+`
		return Object.fromEntries(Object.entries(cases).map(([name, records]) => {
			const s = m.summarizeTelemetry(records);
			return [name, { models: s.models, modelFailures: s.modelFailures, tokens: s.tokens }];
		}));`)
	wantTotals := map[string]summary{
		"pair":             {Models: 1, ModelFailures: 1, Tokens: 100},
		"cancelled":        {Models: 1, ModelFailures: 1, Tokens: 100},
		"lone":             {Models: 1, ModelFailures: 1, Tokens: 100},
		"strayID":          {Models: 2, ModelFailures: 1, Tokens: 200},
		"firstPage":        {Models: 2, ModelFailures: 1, Tokens: 200},
		"bothPages":        {Models: 2, ModelFailures: 1, Tokens: 200},
		"requestFirst":     {Models: 1, ModelFailures: 0, Tokens: 100},
		"requestThenError": {Models: 1, ModelFailures: 1, Tokens: 100},
	}
	for name, want := range wantTotals {
		if got := totals[name]; got != want {
			t.Errorf("%s: totals = %+v, want %+v", name, got, want)
		}
	}

	// A row is id:name:failed:the ids of the api_error records paired with it.
	type listing struct {
		Rows       []string `json:"rows"`
		FailedRows int      `json:"failedRows"`
	}
	rows := modelRun[map[string]listing](t, ctx, nil, replayPairingCases+`
		return Object.fromEntries(Object.entries(cases).map(([name, records]) => {
			const rows = m.pairTelemetry(records);
			return [name, {
				rows: rows.map((row) => row.id + ":" + row.name + ":" + row.failed + ":" + row.errors.map((paired) => paired.id).join(",")),
				failedRows: rows.filter((row) => row.type === "model" && row.failed).length,
			}];
		}));`)
	wantRows := map[string][]string{
		"pair":             {"1:api_request:true:2"},
		"cancelled":        {"1:api_request:true:"},
		"lone":             {"1:api_error:true:"},
		"strayID":          {"1:api_request:false:", "2:api_error:true:"},
		"firstPage":        {"1:api_request:false:", "2:api_error:true:"},
		"bothPages":        {"1:api_request:false:", "3:api_request:true:2", "4:tool_result:false:"},
		"requestFirst":     {"1:api_request:false:"},
		"requestThenError": {"1:api_request:true:2"},
	}
	for name, want := range wantRows {
		got := rows[name]
		if !slices.Equal(got.Rows, want) {
			t.Errorf("%s: rows = %q, want %q", name, got.Rows, want)
		}
		if got.FailedRows != wantTotals[name].ModelFailures {
			t.Errorf("%s: %d failed model-request rows, want the summary's %d failures", name, got.FailedRows, wantTotals[name].ModelFailures)
		}
	}
}

type modelEntry struct {
	Key        string   `json:"key"`
	Kind       string   `json:"kind"`
	Part       string   `json:"part"`
	ID         any      `json:"id"`
	At         string   `json:"at"`
	Ns         int      `json:"ns"`
	Who        string   `json:"who"`
	Sessions   []string `json:"sessions"`
	Event      string   `json:"event"`
	Reason     string   `json:"reason"`
	Backfilled bool     `json:"backfilled"`
	Causes     []any    `json:"causes"`
	Members    []any    `json:"members"`
	Decision   any      `json:"decision"`
	Text       string   `json:"text"`
}

// modelEntriesMap returns the log of a model held in the variable model.
const modelEntriesMap = `
	return model.entries.map((entry) => ({
		key: entry.key, kind: entry.kind, part: entry.part, id: entry.id, at: new Date(entry.at).toISOString(), ns: entry.ns,
		who: entry.who, sessions: entry.sessions, event: entry.event || "", reason: entry.reason || "", backfilled: Boolean(entry.backfilled),
		causes: entry.causes || [], members: (entry.anomalies || []).map((a) => a.id), decision: entry.decision ? entry.decision.id : null,
		text: entry.text || "",
	}));`

func modelEntryKeys(entries []modelEntry) []string {
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Key)
	}
	return out
}

// replayModelEntriesOrder checks the order of the log: display time with
// the nanoseconds below the millisecond, then the kind, the record id and the
// part, and the [from, to) bounds at nanosecond precision.
func replayModelEntriesOrder(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	got := modelRun[[]modelEntry](t, ctx, nil, `
		const u = fx.unit(1);
		const doc = fx.doc({
			from: "2026-12-17T10:00:00.000000500Z",
			to: "2026-12-17T18:00:00.000000100Z",
			events: [
				fx.event("2026-12-17T12:00:00.000000900Z", "engineer-1", u, "submitted", { id: 7 }),
				fx.event("2026-12-17T12:00:00.000000100Z", "engineer-1", u, "started", { id: 9 }),
				fx.event("2026-12-17T12:00:00.000000100Z", "engineer-1", u, "replanned", { id: 8 }),
				fx.event("2026-12-17T10:00:00.000000400Z", "engineer-1", u, "created", { id: 1 }),
				fx.event("2026-12-17T10:00:00.000000500Z", "engineer-1", u, "dispatched", { id: 2 }),
				fx.event("2026-12-17T18:00:00.000000000Z", "engineer-1", u, "approved", { id: 3 }),
				fx.event("2026-12-17T18:00:00.000000100Z", "engineer-1", u, "landed", { id: 4 }),
			],
			waits: [{ id: 5, item: u, kind: "load", reason: "cores", started_at: "2026-12-17T12:00:00.000000100Z", started_by: "engineer-1",
				start_occurred_at: null, ended_at: "2026-12-17T12:00:00.000000100Z", ended_by: "engineer-1", end_occurred_at: null }],
			pendings: [{ id: 6, item: u, question: "q?", by: "architect-a", at: "2026-12-17T12:00:00.000000100Z",
				resolution: "a", resolved_by: "architect-a", resolved_at: "2026-12-17T12:00:00.000000100Z" }],
			decisions: [{ id: 2, source: "session", question: "q", options: [], choice: "c", reason: "r", undo: "", by: "architect-a",
				at: "2026-12-17T12:00:00.000000100Z", corrections: [] }],
			anomalies: [{ id: 3, kind: "overdue", item: u, text: "t", recipients: ["engineer-1"], raised_at: "2026-12-17T12:00:00.000000100Z",
				dismissed_at: null, dismiss_reason: null, dismiss_decision: null, cleared_at: null }],
		});
		const model = m.buildReplay(doc);`+modelEntriesMap)
	want := []string{
		"event::2", "event::8", "event::9", "wait:start:5", "wait:end:5", "pending:raise:6", "pending:resolve:6",
		"decision::2", "anomaly:raised:3", "event::7", "event::3",
	}
	if keys := modelEntryKeys(got); !slices.Equal(keys, want) {
		t.Errorf("log order = %q, want %q", keys, want)
	}
	if len(got) > 2 && (got[1].Ns != 100 || got[9].Ns != 900) {
		t.Errorf("nanoseconds = %d, %d", got[1].Ns, got[9].Ns)
	}
}

// replayModelEntriesHTML checks that the rendered HTML of recorded text
// follows its source into the log entries, including the fall back from a
// missing reason to the note, and stays null where the interface gave none.
func replayModelEntriesHTML(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	type htmlEntry struct {
		Key  string  `json:"key"`
		HTML *string `json:"html"`
		Note *string `json:"note"`
	}
	got := modelRun[[]htmlEntry](t, ctx, nil, `
		const u = fx.unit(1);
		const doc = fx.doc({
			events: [
				fx.event(fx.at("10:10"), "engineer-1", u, "submitted", { id: 1, reason: "done", reason_html: "<p>done</p>", note_html: "<p>other</p>" }),
				fx.event(fx.at("10:20"), "service", u, "returned", { id: 2, note: "- a\n- b", note_html: "<ul><li>a</li><li>b</li></ul>" }),
				fx.event(fx.at("10:30"), "service", u, "withdrawn", { id: 3, note: "plain" }),
				fx.event(fx.at("10:40"), "service", u, "submitted", { id: 4, reason: "r" }),
			],
			waits: [{ id: 11, item: u, kind: "answer", reason: "which?", reason_html: "<code>which</code>?", started_at: fx.at("11:00"), started_by: "engineer-1",
				start_occurred_at: null, ended_at: null, ended_by: null, end_occurred_at: null }],
			pendings: [{ id: 21, item: u, question: "Deploy?", question_html: "<b>Deploy</b>?", by: "architect-a", at: fx.at("12:00"),
				resolution: "Later", resolution_html: "<p>Later</p>", resolved_by: "engineer-1", resolved_at: fx.at("12:10") }],
			decisions: [{ id: 31, source: "user", question: "Q", question_html: "<code>Q</code>", options: [], choice: "C", choice_html: "<p>C</p>", reason: "R",
				reason_html: "<p>R</p>", undo: "", by: "architect-a", at: fx.at("12:30"), corrections: [] }],
			anomalies: [{ id: 41, kind: "overdue", item: u, text: "a", recipients: ["engineer-1"], raised_at: fx.at("13:00"), dismissed_at: fx.at("13:05"),
				dismiss_reason: "own", dismiss_reason_html: "<code>own</code>", dismiss_decision: null, cleared_at: null }],
		});
		const model = m.buildReplay(doc);
		return model.entries.map((entry) => ({
			key: entry.key,
			html: typeof entry.reasonHtml === "string" ? entry.reasonHtml : typeof entry.textHtml === "string" ? entry.textHtml : entry.decision && typeof entry.decision.choiceHtml === "string" ? entry.decision.choiceHtml : null,
			note: typeof entry.noteHtml === "string" ? entry.noteHtml : null,
		}));`)
	want := map[string]string{
		"event::1":             "<p>done</p>",
		"event::2":             "<ul><li>a</li><li>b</li></ul>",
		"wait:start:11":        "<code>which</code>?",
		"pending:raise:21":     "<b>Deploy</b>?",
		"pending:resolve:21":   "<p>Later</p>",
		"decision::31":         "<p>C</p>",
		"anomaly:dismissed:41": "<code>own</code>",
	}
	seen := map[string]htmlEntry{}
	for _, e := range got {
		seen[e.Key] = e
	}
	for key, html := range want {
		if e, ok := seen[key]; !ok || e.HTML == nil || *e.HTML != html {
			t.Errorf("entry %s html = %+v, want %q", key, e, html)
		}
	}
	for _, key := range []string{"event::3", "event::4"} {
		if e := seen[key]; e.HTML != nil {
			t.Errorf("entry %s html = %q, want none", key, *e.HTML)
		}
	}
}

// replayModelEntriesAttribution checks what each log entry carries and
// whom it belongs to: events with reasons, notes, causes and backfill marks,
// both ends of waits and pendings, decisions without the ones that dismissed
// anomalies, anomalies raised or cleared in one second for the same
// recipients folded into one entry, and anomalies dismissed by one decision
// in one entry at the decision's time.
func replayModelEntriesAttribution(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	got := modelRun[[]modelEntry](t, ctx, nil, `
		const u = fx.unit(1);
		const doc = fx.doc({
			events: [
				fx.event(fx.at("10:10"), "engineer-1", u, "submitted", { id: 1, reason: "done", causes: [{ kind: "event", id: 9, text: "Unit 1 Boarded", deleted: false, item: { id: 1, kind: "unit", title: "T", issue: "example/app#1", status: "Boarded" }, event: "boarded" }] }),
				fx.event(fx.at("10:20"), "service", u, "returned", { id: 2, note: "Required check failed" }),
				fx.event(fx.at("10:30"), "", u, "unboarded", { id: 3, note: "kept", reason: "explicit" }),
				fx.event(fx.at("10:40"), "engineer-2", u, "started", { id: 4, at: fx.at("11:00"), occurred_at: fx.at("10:40") }),
				fx.event(fx.at("10:50"), "engineer-2", u, "submitted", { id: 5, backfilled: true }),
				fx.event(fx.at("10:55"), "engineer-2", u, "submitted", { id: 6, note: "not a reason" }),
			],
			waits: [
				{ id: 11, item: u, kind: "answer", waited_session: "architect-a", reason: "which?", started_at: fx.at("11:00"), started_by: "engineer-1",
					start_occurred_at: null, ended_at: fx.at("11:10"), ended_by: "service", end_occurred_at: null },
				{ id: 12, item: null, kind: "load", reason: "cores", started_at: fx.at("11:05"), started_by: "engineer-2",
					start_occurred_at: fx.at("11:01"), ended_at: fx.at("11:20"), ended_by: "architect-a", end_occurred_at: null },
				{ id: 13, item: null, kind: "external", reason: "", started_at: fx.at("11:30"), started_by: "engineer-2",
					start_occurred_at: null, ended_at: null, ended_by: null, end_occurred_at: null },
			],
			pendings: [{ id: 21, item: u, question: "Deploy?", by: "architect-a", at: fx.at("12:00"), resolution: "Later",
				resolved_by: "engineer-1", resolved_at: fx.at("12:10") }],
			decisions: [
				{ id: 31, source: "user", question: "Q", options: ["A", "B"], choice: "C", reason: "R", undo: "", by: "architect-a", at: fx.at("12:30"),
					corrections: [{ at: fx.at("12:45"), by: "architect-a", why: "typo", before: { choice: "B" } }, { at: fx.at("12:40"), by: "x", why: "first", before: {} }] },
				{ id: 32, source: "session", question: "Dismiss?", options: [], choice: "Dismiss", reason: "stays open on purpose", undo: "", by: "engineer-1", at: fx.at("13:05"), corrections: [] },
			],
			anomalies: [
				{ id: 42, kind: "overdue", item: u, text: "b", recipients: ["engineer-1"], raised_at: fx.at("13:00", "00.900"), dismissed_at: fx.at("13:05"),
					dismiss_reason: "", dismiss_decision: 32, cleared_at: fx.at("13:20", "00.500") },
				{ id: 41, kind: "overdue", item: u, text: "a", recipients: ["engineer-1"], raised_at: fx.at("13:00", "00.100"), dismissed_at: fx.at("13:04"),
					dismiss_reason: "", dismiss_decision: 32, cleared_at: fx.at("13:20") },
				{ id: 43, kind: "issue-left-open", item: u, text: "c", recipients: ["architect-a"], raised_at: fx.at("13:00"), dismissed_at: null,
					dismiss_reason: null, dismiss_decision: null, cleared_at: null },
				{ id: 44, kind: "overdue", item: u, text: "d", recipients: ["engineer-1", "service"], raised_at: fx.at("13:00", "01"), dismissed_at: fx.at("14:00"),
					dismiss_reason: "own reason", dismiss_decision: null, cleared_at: null },
				{ id: 45, kind: "overdue", item: u, text: "e", recipients: [], raised_at: fx.at("15:00"), dismissed_at: null,
					dismiss_reason: null, dismiss_decision: null, cleared_at: null },
			],
		});
		const model = m.buildReplay(doc);
		window.__corrections = model.decisions.map((d) => ({ id: d.id, user: d.user, options: d.options, corrections: d.corrections.map((c) => [new Date(c.at).toISOString(), c.by, c.why, c.before]) }));`+modelEntriesMap)
	type want struct {
		key, at, who string
		sessions     []string
		reason       string
		backfilled   bool
		members      []any
	}
	wants := []want{
		{"event::1", "10:10:00.000", "engineer-1", []string{"engineer-1"}, "done", false, nil},
		{"event::2", "10:20:00.000", "service", nil, "Required check failed", false, nil},
		{"event::3", "10:30:00.000", "service", nil, "explicit", false, nil},
		{"event::4", "10:40:00.000", "engineer-2", []string{"engineer-2"}, "", true, nil},
		{"event::5", "10:50:00.000", "engineer-2", []string{"engineer-2"}, "", true, nil},
		{"event::6", "10:55:00.000", "engineer-2", []string{"engineer-2"}, "", false, nil},
		{"wait:start:11", "11:00:00.000", "engineer-1", []string{"engineer-1"}, "which?", false, nil},
		{"wait:start:12", "11:01:00.000", "engineer-2", []string{"engineer-2"}, "cores", false, nil},
		{"wait:end:11", "11:10:00.000", "engineer-1", []string{"engineer-1"}, "which?", false, nil},
		{"wait:end:12", "11:20:00.000", "architect-a", []string{"architect-a"}, "cores", false, nil},
		{"wait:start:13", "11:30:00.000", "engineer-2", []string{"engineer-2"}, "", false, nil},
		{"pending:raise:21", "12:00:00.000", "architect-a", []string{"architect-a"}, "", false, nil},
		{"pending:resolve:21", "12:10:00.000", "engineer-1", []string{"engineer-1"}, "", false, nil},
		{"decision::31", "12:30:00.000", "architect-a", []string{"architect-a"}, "", false, nil},
		{"anomaly:raised:43", "13:00:00.000", "architect-a", []string{"architect-a"}, "", false, []any{43.0}},
		{"anomaly:raised:41", "13:00:00.100", "engineer-1", []string{"engineer-1"}, "", false, []any{41.0, 42.0}},
		{"anomaly:raised:44", "13:00:01.000", "engineer-1, service", []string{"engineer-1"}, "", false, []any{44.0}},
		{"anomaly:dismissed:41", "13:05:00.000", "engineer-1", []string{"engineer-1"}, "stays open on purpose", false, []any{41.0, 42.0}},
		{"anomaly:cleared:41", "13:20:00.000", "engineer-1", []string{"engineer-1"}, "", false, []any{41.0, 42.0}},
		{"anomaly:dismissed:44", "14:00:00.000", "engineer-1, service", []string{"engineer-1"}, "own reason", false, []any{44.0}},
		{"anomaly:raised:45", "15:00:00.000", "", nil, "", false, []any{45.0}},
	}
	if keys := modelEntryKeys(got); len(keys) != len(wants) {
		t.Fatalf("log = %q", keys)
	}
	for i, w := range wants {
		e := got[i]
		if e.Key != w.key || e.At != "2026-12-17T"+w.at+"Z" || e.Who != w.who || !slices.Equal(e.Sessions, w.sessions) ||
			e.Reason != w.reason || e.Backfilled != w.backfilled || !jsonEqual(e.Members, w.members) && len(w.members) > 0 {
			t.Errorf("entry %d = %+v, want %+v", i, e, w)
		}
	}
	if !jsonEqual(got[0].Causes, []any{map[string]any{
		"kind": "event", "id": 9, "text": "Unit 1 Boarded", "deleted": false,
		"item":  map[string]any{"id": 1, "kind": "unit", "title": "T", "issue": "example/app#1", "status": "Boarded"},
		"event": "boarded", "question": "", "questionHtml": nil, "wait_kind": "", "reason": "", "reasonHtml": nil,
	}}) {
		t.Errorf("causes = %v", got[0].Causes)
	}
	if got[11].Text != "Deploy?" || got[12].Text != "Later" || got[17].Decision != 32.0 {
		t.Errorf("pending texts %q / %q, dismissal decision %v", got[11].Text, got[12].Text, got[17].Decision)
	}
	corrections := replayEval[[]map[string]any](t, ctx, `window.__corrections`)
	wantCorrections := []map[string]any{
		{"id": 31, "user": true, "options": []any{"A", "B"}, "corrections": []any{
			[]any{"2026-12-17T12:40:00.000Z", "x", "first", map[string]any{}},
			[]any{"2026-12-17T12:45:00.000Z", "architect-a", "typo", map[string]any{"choice": "B"}},
		}},
		{"id": 32, "user": false, "options": []any{}, "corrections": []any{}},
	}
	if !jsonEqual(corrections, wantCorrections) {
		t.Errorf("decisions = %v, want %v", corrections, wantCorrections)
	}
	if n := modelRun[[]int](t, ctx, nil, `
		const model = m.buildReplay(fx.doc({ events: [fx.event(fx.at("10:10"), "a", fx.unit(1), "started"), fx.event(fx.at("10:10"), "a", fx.unit(1), "submitted"), fx.event(fx.at("11:00"), "a", fx.unit(1), "approved")] }));
		const ms = (hhmm) => Date.parse(fx.at(hhmm));
		return [m.countEntriesAt(model.entries, ms("10:09")), m.countEntriesAt(model.entries, ms("10:10")), m.countEntriesAt(model.entries, ms("12:00")), model.entryTimes.length];`); !slices.Equal(n, []int{0, 2, 3, 3}) {
		t.Errorf("countEntriesAt = %v, want [0 2 3 3]", n)
	}
}

// replayModelAnomalyFoldRecipientSet checks that anomalies raised or
// cleared in one second fold by the set of their recipients, whatever order
// each lists them in, that the entry names them in the order the first
// member lists them, and that only members raised in the range form the
// group.
func replayModelAnomalyFoldRecipientSet(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	got := modelRun[[]modelEntry](t, ctx, nil, `
		const u = fx.unit(1);
		const anomaly = (id, recipients, extra) => ({ id, kind: "overdue", item: u, text: "t" + id, recipients, raised_at: fx.at("13:00", "00.200"),
			dismissed_at: null, dismiss_reason: null, dismiss_decision: null, cleared_at: fx.at("13:30"), ...extra });
		const model = m.buildReplay(fx.doc({ anomalies: [
			anomaly(51, ["engineer-1", "architect-a"]),
			anomaly(52, ["architect-a", "engineer-1"], { raised_at: fx.at("13:00", "00.700") }),
			anomaly(53, ["architect-a", "engineer-1", "architect-a"], { cleared_at: fx.at("13:30", "00.900") }),
			anomaly(54, ["architect-a"]),
		] }));`+modelEntriesMap)
	type want struct {
		key, at, who string
		members      []any
	}
	wants := []want{
		{"anomaly:raised:51", "13:00:00.200", "engineer-1, architect-a", []any{51.0, 52.0, 53.0}},
		{"anomaly:raised:54", "13:00:00.200", "architect-a", []any{54.0}},
		{"anomaly:cleared:51", "13:30:00.000", "engineer-1, architect-a", []any{51.0, 52.0, 53.0}},
		{"anomaly:cleared:54", "13:30:00.000", "architect-a", []any{54.0}},
	}
	if keys := modelEntryKeys(got); len(keys) != len(wants) {
		t.Fatalf("log = %q, want %d entries", keys, len(wants))
	}
	for i, w := range wants {
		e := got[i]
		if e.Key != w.key || e.At != "2026-12-17T"+w.at+"Z" || e.Who != w.who || !jsonEqual(e.Members, w.members) {
			t.Errorf("entry %d = %+v, want %+v", i, e, w)
		}
	}
	edge := modelRun[[]modelEntry](t, ctx, nil, `
		const u = fx.unit(1);
		const anomaly = (id, raised) => ({ id, kind: "overdue", item: u, text: "t" + id, recipients: ["architect-a"], raised_at: fx.at("13:00", raised),
			dismissed_at: null, dismiss_reason: null, dismiss_decision: null, cleared_at: null });
		const model = m.buildReplay(fx.doc({ from: fx.at("13:00", "00.500"), anomalies: [anomaly(61, "00.200"), anomaly(62, "00.800")] }));`+modelEntriesMap)
	if len(edge) != 1 || edge[0].Key != "anomaly:raised:62" || edge[0].At != "2026-12-17T13:00:00.800Z" || !jsonEqual(edge[0].Members, []any{62.0}) {
		t.Errorf("log with a member raised before from in the same second = %+v, want only anomaly 62 raised at 13:00:00.800", edge)
	}
}

type modelTrace struct {
	Key      string     `json:"key"`
	Phases   []string   `json:"phases"`
	Markers  []string   `json:"markers"`
	Ticks    []string   `json:"ticks"`
	Work     []string   `json:"work"`
	FirstAt  string     `json:"firstAt"`
	Initial  *string    `json:"initialPhase"`
	Counts   [][]int    `json:"counts"`
	Extra    [][]string `json:"extra"`
	Quiet    []string   `json:"quiet"`
	Omitted  bool       `json:"omitted"`
	Category *string    `json:"initialCategory"`
}

// replayModelUnitTraces checks the phases, end markers, ticks and work
// item dots each unit lane is drawn from, rework without a return, which
// units get a lane, which go to the quiet group, their order, and the three
// counts at moments of the range.
func replayModelUnitTraces(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	type result struct {
		Units  []modelTrace `json:"units"`
		Quiet  []string     `json:"quiet"`
		Counts [][]int      `json:"counts"`
		Probes []string     `json:"probes"`
	}
	got := modelRun[result](t, ctx, nil, `
		const u = (id) => fx.unit(id);
		const work = { id: 41, kind: "work-item", title: "Rank the classes", issue: null, status: "Completed", parent: { id: 15, kind: "unit", title: "Unit 15" } };
		const doc = fx.doc({
			items: [12, 13, 14, 15, 16, 17, 18, 19].map(u).concat([work]),
			initial: [
				{ item: u(13), status: "started", since: fx.at("09:00"), rework: false },
				{ item: u(15), status: "submitted", since: fx.at("09:30"), rework: false },
				{ item: u(16), status: "dispatched", since: fx.at("09:30"), rework: false },
				{ item: u(17), status: "approved", since: fx.at("09:40"), rework: false },
				{ item: u(19), status: "dispatched", since: fx.at("09:50"), rework: false },
			],
			events: [
				["10:10", 12, "dispatched"], ["10:20", 12, "started"], ["10:40", 12, "submitted"], ["11:00", 12, "returned"], ["11:10", 12, "started"],
				["11:30", 12, "submitted"], ["11:50", 12, "approved"], ["12:00", 12, "boarded"], ["12:30", 12, "landed"],
				["10:30", 14, "started"], ["11:00", 14, "submitted"], ["11:20", 14, "started"], ["12:00", 14, "withdrawn"],
				["13:00", 15, "approved"], ["14:00", 16, "replanned"], ["15:00", 18, "created"], ["09:00", 18, "started"],
			].map(([time, id, name]) => fx.event(fx.at(time), "engineer-1", u(id), name)).concat([
				fx.event(fx.at("12:30"), "engineer-1", { id: 41, kind: "work-item", title: "Rank the classes" }, "completed"),
			]),
		});
		const model = m.buildReplay(doc);
		const iso = (ms) => new Date(ms).toISOString().slice(11, 16);
		const ms = (hhmm) => Date.parse(fx.at(hhmm));
		const counts = ["10:00", "10:20", "10:30", "11:00", "12:00", "13:00"].map((time) => {
			const c = m.countsAt(model, ms(time));
			return [c["in-progress"], c.review, c.approved];
		});
		const u12 = model.unitsByKey.get("12");
		return {
			units: model.units.map((unit) => ({
				key: unit.key,
				phases: unit.phases.map((p) => p.phase + " " + iso(p.start) + "-" + iso(p.end)),
				markers: unit.markers.map((p) => p.marker + " " + iso(p.at)),
				ticks: unit.ticks.map((p) => p.event + " " + iso(p.at)),
				work: unit.work.map((p) => p.title + " " + iso(p.at)),
				firstAt: iso(unit.firstAt),
				initialPhase: unit.initialPhase,
				initialCategory: unit.initialCategory,
			})),
			quiet: model.quietUnits.map((unit) => unit.key),
			counts,
			probes: [
				String(m.phaseAt(u12, ms("11:15"))), String(m.phaseAt(u12, ms("12:30"))),
				String(m.markerBefore(u12, ms("12:29") ) && m.markerBefore(u12, ms("12:29")).marker),
				String(m.markerBefore(u12, ms("12:30")).marker),
			],
		};`)
	keys := make([]string, 0, len(got.Units))
	for _, unit := range got.Units {
		keys = append(keys, unit.Key)
	}
	if !slices.Equal(keys, []string{"13", "15", "17", "12", "14"}) {
		t.Errorf("unit lanes = %q, want 13 15 17 12 14", keys)
	}
	if !slices.Equal(got.Quiet, []string{"16", "18"}) {
		t.Errorf("quiet units = %q, want 16 18", got.Quiet)
	}
	byKey := map[string]modelTrace{}
	for _, unit := range got.Units {
		byKey[unit.Key] = unit
	}
	checks := map[string]struct {
		phases, markers, ticks, work []string
		firstAt                      string
	}{
		"12": {
			phases:  []string{"in-progress 10:20-10:40", "review 10:40-11:00", "rework 11:00-11:30", "review 11:30-11:50", "approved 11:50-12:30"},
			markers: []string{"landed 12:30"}, ticks: []string{"dispatched 10:10", "boarded 12:00"}, firstAt: "10:10",
		},
		"13": {phases: []string{"in-progress 10:00-18:00"}, firstAt: "10:00"},
		"14": {phases: []string{"in-progress 10:30-11:00", "review 11:00-11:20", "rework 11:20-12:00"}, markers: []string{"withdrawn 12:00"}, firstAt: "10:30"},
		"15": {phases: []string{"review 10:00-13:00", "approved 13:00-18:00"}, work: []string{"Rank the classes 12:30"}, firstAt: "10:00"},
		"17": {phases: []string{"approved 10:00-18:00"}, firstAt: "10:00"},
	}
	for key, want := range checks {
		got := byKey[key]
		if !slices.Equal(got.Phases, want.phases) || !slices.Equal(got.Markers, want.markers) ||
			!slices.Equal(got.Ticks, want.ticks) || !slices.Equal(got.Work, want.work) || got.FirstAt != want.firstAt {
			t.Errorf("unit %s = %+v, want %+v", key, got, want)
		}
	}
	wantCounts := [][]int{{1, 1, 1}, {2, 1, 1}, {3, 1, 1}, {1, 2, 1}, {1, 1, 2}, {1, 0, 2}}
	if !jsonEqual(got.Counts, wantCounts) {
		t.Errorf("counts = %v, want %v", got.Counts, wantCounts)
	}
	if !slices.Equal(got.Probes, []string{"rework", "null", "null", "landed"}) {
		t.Errorf("phaseAt and markerBefore = %q", got.Probes)
	}
}

// replayModelBusyLevels checks the five activity levels: each measure is
// divided by the 95th percentile of its non-zero values over all sessions
// and capped at 1, and the average of the three falls into fifths; also the
// merged runs, the last segment cut at the end of the range and the
// activity sessions are ranked by.
func replayModelBusyLevels(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	type lane struct {
		Name     string   `json:"name"`
		Levels   []int    `json:"levels"`
		Runs     []string `json:"runs"`
		Ends     []string `json:"ends"`
		Activity float64  `json:"activity"`
		Spans    []string `json:"spans"`
	}
	got := modelRun[[]lane](t, ctx, nil, `
		const minute = (n) => new Date(Date.parse(fx.at("10:00")) + n * 60000).toISOString();
		const steady = [];
		for (let r = 1; r <= 20; r += 1) {
			steady.push(fx.bucket(minute(r - 1), 60, r, r));
		}
		const doc = fx.doc({
			sessions: [
				{ session: "steady", buckets: steady, days: [] },
				{ session: "burst", buckets: [fx.bucket(fx.at("11:00"), 60, 1000, 1000)], days: [] },
				{ session: "idle", buckets: [fx.bucket(fx.at("12:00"), 0, 0, 0), fx.bucket(fx.at("17:59", "30"), 0, 0, 0)], days: [] },
				{ session: "edge", buckets: [fx.bucket(fx.at("09:59", "30"), 0, 0, 0), fx.bucket(fx.at("10:00", "30"), 0, 0, 0)], days: [] },
			],
		});
		const model = m.buildReplay(doc);
		const hm = (ms) => new Date(ms).toISOString().slice(11, 19);
		return model.sessions.map((s) => ({
			spans: s.buckets.map((b) => hm(b.start) + "-" + hm(b.end)),
			name: s.name,
			levels: s.buckets.map((b) => b.level),
			runs: s.runs.map((r) => r.level + " " + hm(r.start) + "-" + hm(r.end)),
			ends: s.buckets.map((b) => hm(b.end)).slice(-1),
			activity: s.activity,
		}));`)
	if len(got) != 4 {
		t.Fatalf("lanes = %+v", got)
	}
	wantLevels := []int{2, 2, 3, 3, 3, 3, 3, 3, 4, 4, 4, 4, 4, 4, 5, 5, 5, 5, 5, 5}
	if !slices.Equal(got[0].Levels, wantLevels) {
		t.Errorf("steady levels = %v, want %v", got[0].Levels, wantLevels)
	}
	if !slices.Equal(got[0].Runs, []string{"2 10:00:00-10:02:00", "3 10:02:00-10:08:00", "4 10:08:00-10:14:00", "5 10:14:00-10:20:00"}) {
		t.Errorf("steady runs = %q", got[0].Runs)
	}
	if !slices.Equal(got[1].Levels, []int{5}) || !slices.Equal(got[2].Levels, []int{1, 1}) {
		t.Errorf("burst %v, idle %v, want [5] and [1 1]", got[1].Levels, got[2].Levels)
	}
	if !slices.Equal(got[2].Ends, []string{"18:00:00"}) {
		t.Errorf("last segment end = %q, want the end of the range", got[2].Ends)
	}
	if got[0].Activity != 420 || got[1].Activity != 2000 || got[2].Activity != 0 {
		t.Errorf("activity = %v, %v, %v, want 420, 2000, 0", got[0].Activity, got[1].Activity, got[2].Activity)
	}
	edge := slices.IndexFunc(got, func(l lane) bool { return l.Name == "edge" })
	if edge < 0 {
		t.Fatalf("no edge lane in %+v", got)
	}
	if want := []string{"10:00:00-10:00:30", "10:00:30-10:01:30"}; !slices.Equal(got[edge].Spans, want) {
		t.Errorf("first segment before the range = %q, want %q", got[edge].Spans, want)
	}
	cut := modelRun[[]lane](t, ctx, nil, `
		const doc = fx.doc({
			raw_since: fx.at("10:05", "30"),
			sessions: [{ session: "edge", buckets: [fx.bucket(fx.at("10:05"), 0, 0, 0), fx.bucket(fx.at("10:06"), 0, 0, 0)], days: [] }],
		});
		const hm = (ms) => new Date(ms).toISOString().slice(11, 19);
		return m.buildReplay(doc).sessions.map((s) => ({ name: s.name, spans: s.buckets.map((b) => hm(b.start) + "-" + hm(b.end)) }));`)
	if len(cut) != 1 || !slices.Equal(cut[0].Spans, []string{"10:05:30-10:06:00", "10:06:00-10:07:00"}) {
		t.Errorf("first segment before raw_since = %+v", cut)
	}
}

// replayModelSessionActivity checks the total sessions are ranked by:
// model requests and tool calls, from the segments where raw telemetry is
// kept and from the daily summaries of the days past retention, each stretch
// of time once, so neither raw_since's own day summary nor a segment on a day
// past retention adds to it, and active time takes no part.
func replayModelSessionActivity(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	got := modelRun[map[string]float64](t, ctx, nil, `
		const day = (key, requests, tools) => ({ day: key, active_seconds: 86400, requests, errors: 0, tool_calls: tools, tool_failures: 0, compactions: 0, subagents: 0, tokens: { input: 1, output: 0, cache_read: 0, cache_creation: 0, sum: 1 } });
		const mixed = m.buildReplay(fx.doc({
			now: "2026-12-18T00:00:00Z", from: "2026-12-15T00:00:00Z", to: "2026-12-18T00:00:00Z", bucket_seconds: 3600, raw_since: "2026-12-17T12:00:00Z",
			sessions: [
				{ session: "alpha", buckets: [fx.bucket("2026-12-17T13:00:00Z", 3600, 3, 2)], days: [day("2026-12-15", 10, 5), day("2026-12-16", 20, 0), day("2026-12-17", 1000, 1000)] },
				{ session: "beta", buckets: [fx.bucket("2026-12-15T05:00:00Z", 3600, 50, 50)], days: [day("2026-12-15", 7, 3)] },
				{ session: "gamma", buckets: [fx.bucket("2026-12-17T14:00:00Z", 3600, 0, 0), fx.bucket("2026-12-17T15:00:00Z", 3600, 0, 0)], days: [] },
			],
		}));
		const past = m.buildReplay(fx.doc({
			now: "2026-12-18T00:00:00Z", from: "2026-09-01T00:00:00Z", to: "2026-09-04T00:00:00Z", bucket_seconds: 3600, raw_since: "2026-12-01T00:00:00Z",
			sessions: [{ session: "delta", buckets: [], days: [day("2026-09-01", 4, 4), day("2026-09-02", 0, 1), day("2026-09-03", 2, 0)] }],
		}));
		const out = {};
		for (const lane of mixed.sessions.concat(past.sessions)) out[lane.name] = lane.activity;
		return out;`)
	want := map[string]float64{"alpha": 40, "beta": 10, "gamma": 0, "delta": 11}
	if len(got) != len(want) {
		t.Fatalf("activity = %v, want %v", got, want)
	}
	for name, value := range want {
		if got[name] != value {
			t.Errorf("activity of %s = %v, want %v (all: %v)", name, got[name], value, got)
		}
	}
}

// replayModelSessionStates checks what a session lane says at a moment:
// busy with telemetry, and otherwise unknown while the service was down,
// waiting while one of its waits was open (an open wait to now), waiting for
// the user while a question it raised was open, or no telemetry; at the end
// of the range, where playback stops, it says what it did at the last moment.
func replayModelSessionStates(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	got := modelRun[[]string](t, ctx, nil, `
		const doc = fx.doc({
			now: fx.at("17:45"),
			gaps: [{ from: fx.at("15:49"), to: fx.at("16:52") }],
			waits: [
				{ id: 1, item: null, kind: "load", reason: "cores", started_at: fx.at("11:00"), started_by: "engineer-1", start_occurred_at: null, ended_at: fx.at("11:25"), ended_by: "service", end_occurred_at: null },
				{ id: 2, item: null, kind: "load", reason: "", started_at: fx.at("15:30"), started_by: "engineer-1", start_occurred_at: null, ended_at: fx.at("16:10"), ended_by: "engineer-1", end_occurred_at: null },
				{ id: 3, item: null, kind: "external", reason: "", started_at: fx.at("17:00"), started_by: "engineer-1", start_occurred_at: null, ended_at: null, ended_by: null, end_occurred_at: null },
			],
			pendings: [{ id: 21, item: null, question: "Deploy?", by: "engineer-1", at: fx.at("11:30"), resolution: "Yes", resolved_by: "architect-a", resolved_at: fx.at("11:50") }],
			sessions: [
				{ session: "engineer-1", buckets: [fx.bucket(fx.at("11:10"), 60, 2, 1), fx.bucket(fx.at("14:10"), 60, 2, 1)], days: [] },
				{ session: "architect-a", buckets: [fx.bucket(fx.at("17:59"), 60, 1, 1)], days: [] },
			],
		});
		const model = m.buildReplay(doc);
		const lane = model.sessions[0];
		const say = (state) => state.kind + (state.wait ? " wait " + state.wait.id : "") + (state.pending ? " pending " + state.pending.id : "") + (state.bucket ? " at " + new Date(state.bucket.start).toISOString().slice(11, 16) : "");
		const at = (hhmm, rest) => say(m.sessionStateAt(model, lane, Date.parse(fx.at(hhmm, rest))));
		return [
			at("11:10", "30"), at("11:05"), at("11:40"), at("12:10"), at("14:10", "30"), at("15:40"), at("16:00"), at("17:30"), at("17:50"),
			say(m.sessionStateAt(model, model.sessions[1], Date.parse(fx.at("16:00")))),
			say(m.sessionStateAt(model, model.sessions[1], Date.parse(fx.at("11:40")))),
			say(m.sessionStateAt(model, model.sessions[1], model.to)),
			String(lane.waits.length) + " " + String(lane.pendings.length) + " " + String(model.sessions[1].waits.length),
		];`)
	want := []string{
		"busy wait 1 at 11:10", "waiting wait 1", "decision pending 21", "none", "busy at 14:10", "waiting wait 2", "unknown",
		"waiting wait 3", "none", "unknown", "none", "busy at 17:59", "3 1 0",
	}
	if !slices.Equal(got, want) {
		t.Errorf("states = %q, want %q", got, want)
	}
}

type modelRetention struct {
	Days    []string `json:"days"`
	Deleted []string `json:"deleted"`
	Lane    []string `json:"lane"`
	States  []string `json:"states"`
	Buckets []string `json:"buckets"`
}

const modelRetentionScript = `
	const model = m.buildReplay(input.doc);
	const iso = (ms) => new Date(ms).toISOString();
	const lane = model.sessions[0];
	return {
		days: model.retention.days.map((d) => d.day + " " + iso(d.start) + " " + iso(d.end)),
		deleted: model.retention.deleted.map((d) => iso(d.start) + " " + iso(d.end)),
		lane: lane.days.map((d) => d.day + " " + d.summary.requests + " " + d.summary.tokens.sum + " " + d.summary.toolCalls + " " + d.summary.errors),
		states: (input.probes || []).map((p) => {
			const state = m.sessionStateAt(model, lane, Date.parse(p));
			return state.kind + (state.day ? " " + state.day.day : "");
		}),
		buckets: lane.buckets.map((b) => iso(b.start) + " " + iso(b.end)),
	};`

// replayModelRetention checks the days past raw telemetry retention and
// the deleted part of raw_since's day, laid on the service's days (taken
// from the offsets the service writes, across a daylight saving change and
// in browser zones other than the service's), the day summaries each lane
// shows, and a range without raw telemetry at all.
func replayModelRetention(t *testing.T, pages replayModelPages) {
	for _, zone := range []string{"UTC", "Pacific/Kiritimati", "America/Los_Angeles"} {
		t.Run(zone, func(t *testing.T) {
			ctx := pages[zone]
			got := modelRun[modelRetention](t, ctx, map[string]any{
				"doc":    replayTestdata(t, "sessions-raw-days"),
				"probes": []string{"2026-09-18T03:00:00Z", "2026-09-19T02:00:00Z", "2026-09-19T08:30:00Z", "2026-09-19T09:00:00Z"},
			}, modelRetentionScript)
			want := modelRetention{
				Days:    []string{"2026-09-18 2026-09-17T16:00:00.000Z 2026-09-18T16:00:00.000Z"},
				Deleted: []string{"2026-09-18T16:00:00.000Z 2026-09-19T07:00:00.000Z"},
				Lane:    []string{"2026-09-18 6 160 4 1"},
				States:  []string{"day 2026-09-18", "deleted", "busy", "none"},
				Buckets: []string{"2026-09-19T08:30:00.000Z 2026-09-19T08:35:00.000Z"},
			}
			if !jsonEqual(got, want) {
				t.Errorf("raw_since inside the second day = %+v, want %+v", got, want)
			}
			for _, name := range []string{"sessions-raw-dst", "sessions-raw-dst-sparse"} {
				got := modelRun[modelRetention](t, ctx, map[string]any{"doc": replayTestdata(t, name)}, modelRetentionScript)
				want := modelRetention{
					Days: []string{
						"2026-10-31 2026-10-31T07:00:00.000Z 2026-11-01T07:00:00.000Z",
						"2026-11-01 2026-11-01T07:00:00.000Z 2026-11-02T08:00:00.000Z",
					},
					Deleted: []string{"2026-11-02T08:00:00.000Z 2026-11-02T09:00:00.000Z"},
					Lane:    []string{"2026-10-31 11 110 2 1", "2026-11-01 22 220 3 2"},
					States:  []string{},
					Buckets: []string{"2026-11-02T09:30:00.000Z 2026-11-02T09:35:00.000Z"},
				}
				if !jsonEqual(got, want) {
					t.Errorf("%s = %+v, want %+v", name, got, want)
				}
			}
		})
	}
	// A session without an entry in days[] for a day past retention knows
	// nothing of that day: it gets no summary of zeros and reads as a session
	// without received telemetry.
	t.Run("session without a day summary", func(t *testing.T) {
		ctx := pages["UTC"]
		doc := replayTestdata(t, "sessions-raw-days")
		doc["sessions"] = append(doc["sessions"].([]any), map[string]any{"session": "engineer-2", "buckets": []any{}, "days": []any{}})
		got := modelRun[[]string](t, ctx, map[string]any{"doc": doc}, `
			const model = m.buildReplay(input.doc);
			const lane = model.sessions.find((entry) => entry.name === "engineer-2");
			const own = model.sessions.find((entry) => entry.name === "engineer-1");
			return [
				String(lane.days.length),
				m.sessionStateAt(model, lane, Date.parse("2026-09-18T03:00:00Z")).kind,
				String(own.days.length),
				m.sessionStateAt(model, own, Date.parse("2026-09-18T03:00:00Z")).kind,
			];`)
		if want := []string{"0", "none", "1", "day"}; !slices.Equal(got, want) {
			t.Errorf("days and state of a session without a summary, then of one with it = %q, want %q", got, want)
		}
	})
	// A range whose edges fall inside service days past retention shows the
	// summaries of those days clipped to the range and ranks by them; only
	// the part of raw_since's own day before it is deleted.
	t.Run("range edges inside days", func(t *testing.T) {
		ctx := pages["UTC"]
		day := func(key string, requests, tools int) map[string]any {
			return map[string]any{"day": key, "requests": requests, "tool_calls": tools, "tokens": map[string]any{"sum": 10}}
		}
		past := map[string]any{
			"now": "2026-12-24T12:00:00+08:00", "from": "2026-09-01T10:00:00+08:00", "to": "2026-09-03T18:00:00+08:00",
			"raw_since": "2026-09-25T00:00:00+08:00", "bucket_seconds": 60,
			"sessions": []any{
				map[string]any{"session": "engineer-1", "buckets": []any{}, "days": []any{day("2026-09-01", 500, 500), day("2026-09-02", 1, 1), day("2026-09-03", 500, 500)}},
				map[string]any{"session": "engineer-2", "buckets": []any{}, "days": []any{day("2026-09-02", 50, 50)}},
			},
		}
		got := modelRun[modelRetention](t, ctx, map[string]any{"doc": past, "probes": []string{"2026-09-01T04:00:00Z", "2026-09-03T08:00:00Z"}}, modelRetentionScript)
		want := modelRetention{
			Days: []string{
				"2026-09-01 2026-09-01T02:00:00.000Z 2026-09-01T16:00:00.000Z",
				"2026-09-02 2026-09-01T16:00:00.000Z 2026-09-02T16:00:00.000Z",
				"2026-09-03 2026-09-02T16:00:00.000Z 2026-09-03T10:00:00.000Z",
			},
			Deleted: []string{},
			Lane:    []string{"2026-09-01 500 10 500 0", "2026-09-02 1 10 1 0", "2026-09-03 500 10 500 0"},
			States:  []string{"day 2026-09-01", "day 2026-09-03"},
			Buckets: []string{},
		}
		if !jsonEqual(got, want) {
			t.Errorf("range edges inside days past retention = %+v, want %+v", got, want)
		}
		activity := modelRun[[]float64](t, ctx, map[string]any{"doc": past}, `return m.buildReplay(input.doc).sessions.map((lane) => lane.activity);`)
		if want := []float64{2002, 100}; !slices.Equal(activity, want) {
			t.Errorf("activity = %v, want %v", activity, want)
		}
		straddle := map[string]any{
			"now": "2026-12-24T12:00:00+08:00", "from": "2026-09-18T10:00:00+08:00", "to": "2026-09-19T18:00:00+08:00",
			"raw_since": "2026-09-19T15:00:00+08:00", "bucket_seconds": 60,
			"sessions": []any{map[string]any{"session": "engineer-1", "buckets": []any{}, "days": []any{day("2026-09-18", 6, 4)}}},
		}
		got = modelRun[modelRetention](t, ctx, map[string]any{"doc": straddle, "probes": []string{"2026-09-18T04:00:00Z", "2026-09-19T02:00:00Z"}}, modelRetentionScript)
		want = modelRetention{
			Days:    []string{"2026-09-18 2026-09-18T02:00:00.000Z 2026-09-18T16:00:00.000Z"},
			Deleted: []string{"2026-09-18T16:00:00.000Z 2026-09-19T07:00:00.000Z"},
			Lane:    []string{"2026-09-18 6 10 4 0"},
			States:  []string{"day 2026-09-18", "deleted"},
			Buckets: []string{},
		}
		if !jsonEqual(got, want) {
			t.Errorf("range from inside a day past retention to raw_since's day = %+v, want %+v", got, want)
		}
	})
	t.Run("raw_since zero", func(t *testing.T) {
		ctx := pages["UTC"]
		doc := replayTestdata(t, "sessions-raw-days")
		doc["raw_since"] = "0001-01-01T00:00:00Z"
		doc["sessions"] = []any{
			map[string]any{"session": "engineer-1", "buckets": []any{}, "days": []any{
				map[string]any{"day": "2026-09-18", "requests": 6, "tool_calls": 4, "tokens": map[string]any{"sum": 160}},
			}},
			map[string]any{"session": "engineer-2", "buckets": []any{}, "days": []any{}},
		}
		got := modelRun[modelRetention](t, ctx, map[string]any{"doc": doc, "probes": []string{"2026-09-18T03:00:00Z", "2026-09-19T02:00:00Z"}}, modelRetentionScript)
		want := modelRetention{
			Days:    []string{"2026-09-18 2026-09-17T16:00:00.000Z 2026-09-18T16:00:00.000Z"},
			Deleted: []string{},
			Lane:    []string{"2026-09-18 6 160 4 0"},
			States:  []string{"day 2026-09-18", "none"},
			Buckets: []string{},
		}
		if !jsonEqual(got, want) {
			t.Errorf("without raw telemetry = %+v, want %+v", got, want)
		}
		other := modelRun[int](t, ctx, map[string]any{"doc": doc}, `return m.buildReplay(input.doc).sessions[1].days.length;`)
		if other != 0 {
			t.Errorf("a lane without summaries got %d days, want none", other)
		}
		if rawSince := modelRun[bool](t, ctx, map[string]any{"doc": doc}, `return Number.isNaN(m.buildReplay(input.doc).rawSince);`); !rawSince {
			t.Error("rawSince for the zero time is not NaN")
		}
	})
}

// replayModelMarksDropsAndGaps checks the decision, question and anomaly
// marks, the dropped telemetry totals and the service gaps clipped to the
// range, an open gap running to now.
func replayModelMarksDropsAndGaps(t *testing.T, pages replayModelPages) {
	ctx := pages["Asia/Shanghai"]
	type result struct {
		Decisions []string `json:"decisions"`
		Pendings  []string `json:"pendings"`
		Anomalies []string `json:"anomalies"`
		Drops     any      `json:"drops"`
		Gaps      []string `json:"gaps"`
		Range     []any    `json:"range"`
	}
	got := modelRun[result](t, ctx, nil, `
		const doc = fx.doc({
			now: fx.at("17:00"),
			decisions: [
				{ id: 1, source: "user", question: "Q1", options: [], choice: "", reason: "", undo: "", by: "a", at: fx.at("09:00"), corrections: [] },
				{ id: 2, source: "user", question: "Q2", options: [], choice: "", reason: "", undo: "", by: "a", at: fx.at("11:00"), corrections: [] },
				{ id: 3, source: "session", question: "Q3", options: [], choice: "", reason: "", undo: "", by: "a", at: fx.at("12:00"), corrections: [] },
				{ id: 4, source: "session", question: "Dismiss", options: [], choice: "", reason: "", undo: "", by: "a", at: fx.at("13:00"), corrections: [] },
			],
			pendings: [
				{ id: 21, item: null, question: "early", by: "a", at: fx.at("08:00"), resolution: "x", resolved_by: "a", resolved_at: fx.at("10:30") },
				{ id: 22, item: null, question: "open", by: "a", at: fx.at("15:00"), resolution: null, resolved_by: null, resolved_at: null },
			],
			anomalies: [
				{ id: 31, kind: "overdue", item: null, text: "", recipients: [], raised_at: fx.at("09:59"), dismissed_at: null, dismiss_reason: null, dismiss_decision: null, cleared_at: null },
				{ id: 32, kind: "overdue", item: null, text: "", recipients: [], raised_at: fx.at("12:30"), dismissed_at: fx.at("13:00"), dismiss_reason: "", dismiss_decision: 4, cleared_at: null },
			],
			drops: [{ day: "2026-12-16", reason: "not-kept", count: 1240 }, { day: "2026-12-17", reason: "malformed", count: "3" }, { day: "2026-12-17", reason: "not-kept", count: 7 }],
			gaps: [{ from: fx.at("08:00"), to: fx.at("10:15") }, { from: fx.at("16:30"), to: null }],
		});
		const model = m.buildReplay(doc);
		const hm = (ms) => new Date(ms).toISOString().slice(11, 16);
		return {
			decisions: model.marks.decisions.map((d) => d.decision.id + " " + d.user + " " + hm(d.at)),
			pendings: model.marks.pendings.map((p) => p.pending.id + " " + hm(p.start) + "-" + hm(p.end)),
			anomalies: model.marks.anomalies.map((a) => a.anomaly.id + " " + hm(a.at)),
			drops: model.drops,
			gaps: model.gaps.map((g) => hm(g.start) + "-" + hm(g.end)),
			range: [model.span, model.bucketMs, model.multiDay, model.projects],
		};`)
	if !slices.Equal(got.Decisions, []string{"2 true 11:00", "3 false 12:00"}) {
		t.Errorf("decision marks = %q", got.Decisions)
	}
	if !slices.Equal(got.Pendings, []string{"21 10:00-10:30", "22 15:00-17:00"}) {
		t.Errorf("question marks = %q", got.Pendings)
	}
	if !slices.Equal(got.Anomalies, []string{"32 12:30"}) {
		t.Errorf("anomaly marks = %q", got.Anomalies)
	}
	wantDrops := map[string]any{"total": 1250, "days": 2, "list": []any{
		map[string]any{"day": "2026-12-16", "reason": "not-kept", "count": 1240},
		map[string]any{"day": "2026-12-17", "reason": "malformed", "count": 3},
		map[string]any{"day": "2026-12-17", "reason": "not-kept", "count": 7},
	}}
	if !jsonEqual(got.Drops, wantDrops) {
		t.Errorf("drops = %v", got.Drops)
	}
	if !slices.Equal(got.Gaps, []string{"10:00-10:15", "16:30-17:00"}) {
		t.Errorf("gaps = %q", got.Gaps)
	}
	if !jsonEqual(got.Range, []any{28800000, 60000, true, []any{"example/app"}}) {
		t.Errorf("span, bucket, multiDay and projects = %v", got.Range)
	}
}

// replayModelRedispatchAndRework checks that a second dispatch neither
// closes a phase nor leaves the counts, that a start after an approval or an
// unboarding is rework, and that a start after a boarding without a
// submission is not.
func replayModelRedispatchAndRework(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	type result struct {
		Phases map[string][]string `json:"phases"`
		Counts [][]int             `json:"counts"`
	}
	got := modelRun[result](t, ctx, nil, `
		const u = (id) => fx.unit(id);
		const doc = fx.doc({
			initial: [{ item: u(2), status: "dispatched", since: fx.at("09:00"), rework: false }],
			events: [
				["10:10", 1, "created"], ["10:20", 1, "dispatched"], ["10:30", 1, "started"], ["10:40", 1, "dispatched"],
				["10:50", 2, "dispatched"], ["11:00", 2, "started"],
				["11:10", 3, "started"], ["11:20", 3, "approved"], ["11:30", 3, "started"], ["11:40", 3, "submitted"], ["11:50", 3, "approved"],
				["12:00", 3, "boarded"], ["12:10", 3, "unboarded"], ["12:20", 3, "started"],
				["13:00", 4, "started"], ["13:10", 4, "boarded"], ["13:20", 4, "started"],
				["14:00", 5, "started"], ["14:10", 5, "submitted"], ["14:20", 5, "reopened"], ["14:30", 5, "started"],
			].map(([time, id, name]) => fx.event(fx.at(time), "engineer-1", u(id), name)),
		});
		const model = m.buildReplay(doc);
		const hm = (ms) => new Date(ms).toISOString().slice(11, 16);
		const phases = {};
		for (const unit of model.traces) {
			phases[unit.key] = unit.phases.map((p) => p.phase + " " + hm(p.start) + "-" + hm(p.end));
		}
		const counts = ["10:45", "11:05", "12:25"].map((time) => {
			const c = m.countsAt(model, Date.parse(fx.at(time)));
			return [c["in-progress"], c.review, c.approved];
		});
		return { phases, counts };`)
	want := map[string][]string{
		"1": {"in-progress 10:30-18:00"},
		"2": {"in-progress 11:00-18:00"},
		"3": {"in-progress 11:10-11:20", "approved 11:20-11:30", "rework 11:30-11:40", "review 11:40-11:50", "approved 11:50-12:20", "rework 12:20-18:00"},
		"4": {"in-progress 13:00-13:10", "approved 13:10-13:20", "in-progress 13:20-18:00"},
		"5": {"in-progress 14:00-14:10", "review 14:10-14:20", "in-progress 14:30-18:00"},
	}
	for key, phases := range want {
		if !slices.Equal(got.Phases[key], phases) {
			t.Errorf("unit %s phases = %q, want %q", key, got.Phases[key], phases)
		}
	}
	if !jsonEqual(got.Counts, [][]int{{1, 0, 0}, {2, 0, 0}, {3, 0, 0}}) {
		t.Errorf("counts = %v, want [[1 0 0] [2 0 0] [3 0 0]]", got.Counts)
	}
}

// replayModelCompletedMarker checks that an approved unit marked
// completed ends its phase there, carries the completed marker and leaves
// the counts.
func replayModelCompletedMarker(t *testing.T, pages replayModelPages) {
	ctx := pages["UTC"]
	got := modelRun[[]string](t, ctx, nil, `
		const u = fx.unit(1);
		const model = m.buildReplay(fx.doc({
			events: [["10:10", "started"], ["10:30", "submitted"], ["11:00", "approved"], ["11:30", "completed"]]
				.map(([time, name]) => fx.event(fx.at(time), "engineer-1", u, name)),
		}));
		const unit = model.units[0];
		const hm = (ms) => new Date(ms).toISOString().slice(11, 16);
		const counts = (time) => Object.values(m.countsAt(model, Date.parse(fx.at(time)))).join(",");
		return [
			unit.phases.map((p) => p.phase + " " + hm(p.start) + "-" + hm(p.end)).join("; "),
			unit.markers.map((p) => p.marker + " " + hm(p.at)).join("; "),
			String(m.phaseAt(unit, Date.parse(fx.at("11:45")))),
			m.markerBefore(unit, Date.parse(fx.at("11:45"))).marker,
			counts("11:15"), counts("11:30"),
		];`)
	want := []string{
		"in-progress 10:10-10:30; review 10:30-11:00; approved 11:00-11:30", "completed 11:30", "null", "completed", "0,0,1", "0,0,0",
	}
	if !slices.Equal(got, want) {
		t.Errorf("completed unit = %q, want %q", got, want)
	}
}
