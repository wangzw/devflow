package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

type replaySessionsRequest struct {
	URL    string `json:"url"`
	Method string `json:"method"`
	Cache  string `json:"cache"`
}

type replaySessionsElement struct {
	Kind          string `json:"kind"`
	Level         string `json:"level"`
	WaitID        string `json:"waitId"`
	Start         string `json:"start"`
	End           string `json:"end"`
	Day           string `json:"day"`
	Requests      string `json:"requests"`
	Tokens        string `json:"tokens"`
	ToolCalls     string `json:"toolCalls"`
	ActiveSeconds string `json:"activeSeconds"`
	Text          string `json:"text"`
}

type replaySessionsRow struct {
	Session  string                  `json:"session"`
	Elements []replaySessionsElement `json:"elements"`
}

type replaySessionsDrop struct {
	Day    string `json:"day"`
	Reason string `json:"reason"`
	Text   string `json:"text"`
}

type replaySessionsDetail struct {
	Name       string            `json:"name"`
	ID         string            `json:"id"`
	At         string            `json:"at"`
	Text       string            `json:"text"`
	ResultAttr string            `json:"resultAttr"`
	ErrorText  string            `json:"errorText"`
	Fields     map[string]string `json:"fields"`
}

type replaySessionsSnapshot struct {
	Rows         []replaySessionsRow     `json:"rows"`
	Drops        []replaySessionsDrop    `json:"drops"`
	Details      []replaySessionsDetail  `json:"details"`
	DetailText   string                  `json:"detailText"`
	DetailError  string                  `json:"detailError"`
	RequestCount int                     `json:"requestCount"`
	Requests     []replaySessionsRequest `json:"requests"`
}

type replaySessionsLoadResult struct {
	OK     bool   `json:"ok"`
	State  string `json:"state"`
	Detail string `json:"detail"`
}

const replaySessionsHarnessScript = `(() => {
  const state = { steps: [], nextStep: 0, requests: [] };
  const fetchFn = async (url, init) => {
    const index = state.nextStep++;
    state.requests.push({
      url: String(url),
      method: init && init.method ? String(init.method) : "",
      cache: init && init.cache ? String(init.cache) : "",
    });
    const step = state.steps[index];
    if (!step) {
      throw new Error("unexpected request " + String(url));
    }
    if (step.networkError) {
      throw new TypeError("Failed to fetch");
    }
    const bodyText = step.rawBody !== undefined ? step.rawBody : JSON.stringify(step.body);
    return new Response(bodyText, {
      status: step.status === undefined ? 200 : step.status,
      headers: { "Content-Type": "application/json" },
    });
  };
  window.fetch = fetchFn;
  window.__replaySessionsHarness = {
    setSteps(steps) {
      state.steps = steps || [];
      state.nextStep = 0;
      state.requests = [];
    },
    fetchFn: fetchFn,
  };
  window.__inspectReplaySessions = () => {
    const detailsRoot = document.getElementById("replay-details");
    return {
      rows: Array.from(document.querySelectorAll("#replay-sessions article.replay-session")).map((row) => ({
        session: row.dataset.session || "",
        elements: Array.from(row.querySelectorAll("[data-kind]")).map((el) => ({
          kind: el.dataset.kind || "",
          level: el.dataset.level || "",
          waitId: el.dataset.waitId || "",
          start: el.dataset.start || "",
          end: el.dataset.end || "",
          day: el.dataset.day || "",
          requests: el.dataset.requests || "",
          tokens: el.dataset.tokens || "",
          toolCalls: el.dataset.toolCalls || "",
          activeSeconds: el.dataset.activeSeconds || "",
          text: el.textContent || "",
        })),
      })),
      drops: Array.from(document.querySelectorAll("#replay-drops [data-drops-day]")).map((el) => ({
        day: el.dataset.dropsDay || "",
        reason: el.dataset.dropsReason || "",
        text: el.textContent || "",
      })),
      details: Array.from(document.querySelectorAll("#replay-details [data-record-name]")).map((el) => {
        const fields = {};
        for (const field of el.querySelectorAll("[data-field]")) {
          fields[field.dataset.field] = field.textContent || "";
        }
        const result = el.querySelector('[data-field="result"]');
        const error = el.querySelector('[data-field="error"]');
        return {
          name: el.dataset.recordName || "",
          id: el.dataset.recordId || "",
          at: el.dataset.at || "",
          text: el.textContent || "",
          resultAttr: result ? result.dataset.result || "" : "",
          errorText: error ? error.textContent || "" : "",
          fields: fields,
        };
      }),
      detailText: detailsRoot ? detailsRoot.textContent || "" : "",
      detailError: detailsRoot && detailsRoot.querySelector(".replay-detail-error")
        ? detailsRoot.querySelector(".replay-detail-error").textContent || ""
        : "",
      requestCount: state.requests.length,
      requests: state.requests,
    };
  };
  return true;
})()`

func openReplaySessionsPage(t *testing.T) context.Context {
	t.Helper()
	base := servePage(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusInternalServerError)
	}))
	ctx := browser.New(t)
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/replay/")); err != nil {
		t.Fatalf("failed to open replay page: %v", err)
	}
	exports := evalValue[[]string](t, ctx, `(async () => {
    window.__replayState = await import("/replay/state.js");
    window.__replaySessions = await import("/replay/sessions.js");
    return Object.keys(window.__replaySessions).sort();
  })()`)
	if want := []string{"renderSessions"}; !slices.Equal(exports, want) {
		t.Fatalf("sessions.js exports = %v, want %v", exports, want)
	}
	if !evalValue[bool](t, ctx, replaySessionsHarnessScript) {
		t.Fatal("failed to install replay sessions test harness")
	}
	return ctx
}

func replaySessionsSample(t *testing.T, name string) map[string]any {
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

func replaySessionsLoad(t *testing.T, ctx context.Context, name string) {
	t.Helper()
	steps := []map[string]any{{"status": http.StatusOK, "body": replaySessionsSample(t, name)}}
	input, err := json.Marshal(map[string]any{
		"query": map[string]any{"project": "example/app"},
		"steps": steps,
	})
	if err != nil {
		t.Fatalf("encode load input: %v", err)
	}
	expr := fmt.Sprintf(`(async () => {
    const input = %s;
    const harness = window.__replaySessionsHarness;
    harness.setSteps(input.steps);
    const result = await window.__replayState.loadReplay(input.query, harness.fetchFn);
    if (!result.ok) {
      return { ok: false, state: result.state, detail: result.detail };
    }
    window.__replaySessionModel = result.model;
    return { ok: true };
  })()`, string(input))
	result := evalValue[replaySessionsLoadResult](t, ctx, expr)
	if !result.OK {
		t.Fatalf("loadReplay(%s) failed: state=%s detail=%q", name, result.State, result.Detail)
	}
}

func replaySessionsSetSteps(t *testing.T, ctx context.Context, names ...string) {
	t.Helper()
	steps := make([]map[string]any, 0, len(names))
	for _, name := range names {
		steps = append(steps, map[string]any{
			"status": http.StatusOK,
			"body":   replaySessionsSample(t, name),
		})
	}
	encoded, err := json.Marshal(steps)
	if err != nil {
		t.Fatalf("encode steps: %v", err)
	}
	expr := fmt.Sprintf(`(() => {
    window.__replaySessionsHarness.setSteps(%s);
    return true;
  })()`, string(encoded))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatal("failed to set replay sessions steps")
	}
}

func replaySessionsRender(t *testing.T, ctx context.Context, filter string) replaySessionsSnapshot {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
    const model = window.__replaySessionModel;
    window.__replaySessions.renderSessions(document.getElementById("replay-sessions"), model, model.to.getTime(), %s);
    return window.__inspectReplaySessions();
  })()`, jsLiteral(filter))
	return evalValue[replaySessionsSnapshot](t, ctx, expr)
}

func replaySessionsRowOf(t *testing.T, snapshot replaySessionsSnapshot, session string) replaySessionsRow {
	t.Helper()
	for _, row := range snapshot.Rows {
		if row.Session == session {
			return row
		}
	}
	t.Fatalf("session row %q not found in %+v", session, snapshot.Rows)
	return replaySessionsRow{}
}

func replaySessionsKind(row replaySessionsRow, kind string) []replaySessionsElement {
	out := make([]replaySessionsElement, 0)
	for _, element := range row.Elements {
		if element.Kind == kind {
			out = append(out, element)
		}
	}
	return out
}

func replaySessionsLevels(row replaySessionsRow) []string {
	levels := make([]string, 0)
	for _, element := range replaySessionsKind(row, "busy") {
		levels = append(levels, element.Level)
	}
	return levels
}

func replaySessionsParseTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatalf("parse time %q: %v", value, err)
	}
	return parsed
}

func replaySessionsClick(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
    const el = document.querySelector(%s);
    if (!el) {
      return false;
    }
    el.click();
    return true;
  })()`, jsLiteral(selector))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("click target %s not found", selector)
	}
}

func replaySessionsWait(t *testing.T, ctx context.Context, ms int) {
	t.Helper()
	expr := fmt.Sprintf(`(async () => {
    await new Promise((resolve) => setTimeout(resolve, %d));
    return true;
  })()`, ms)
	if !evalValue[bool](t, ctx, expr) {
		t.Fatal("failed to wait")
	}
}

func replaySessionsWaitDetails(t *testing.T, ctx context.Context, count int) {
	t.Helper()
	expr := fmt.Sprintf(`(async () => {
    for (let i = 0; i < 200; i++) {
      if (document.querySelectorAll("#replay-details [data-record-name]").length >= %d) {
        return true;
      }
      await new Promise((resolve) => setTimeout(resolve, 10));
    }
    return false;
  })()`, count)
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("details did not reach %d records", count)
	}
}

// TestReplayBusyLevels checks the five busy levels, the fixed three-tier
// sample and that zero buckets with a record are level one.
func TestReplayBusyLevels(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-busy")
	snapshot := replaySessionsRender(t, ctx, "")
	if len(snapshot.Rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(snapshot.Rows))
	}
	first := replaySessionsRowOf(t, snapshot, "engineer-1")
	if got, want := replaySessionsLevels(first), []string{"3", "3", "3", "3", "3", "5", "5", "5", "3", "3"}; !slices.Equal(got, want) {
		t.Errorf("engineer-1 levels = %v, want %v", got, want)
	}
	if busy := replaySessionsKind(first, "busy"); len(busy) != 10 {
		t.Errorf("engineer-1 busy segments = %d, want 10", len(busy))
	}
	second := replaySessionsRowOf(t, snapshot, "engineer-2")
	if got, want := replaySessionsLevels(second), []string{"1"}; !slices.Equal(got, want) {
		t.Errorf("engineer-2 levels = %v, want %v", got, want)
	}
}

// TestReplayBusyBoundaries checks the inclusive upper bounds of the five busy
// levels.
func TestReplayBusyBoundaries(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-boundaries")
	snapshot := replaySessionsRender(t, ctx, "")
	row := replaySessionsRowOf(t, snapshot, "engineer-1")
	if got, want := replaySessionsLevels(row), []string{"1", "2", "3", "4", "5"}; !slices.Equal(got, want) {
		t.Errorf("levels = %v, want %v", got, want)
	}
}

// TestReplayBusyGlobalMaximum checks that busy maxima come from all sessions'
// buckets and still do after session filtering.
func TestReplayBusyGlobalMaximum(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-global-max")
	snapshot := replaySessionsRender(t, ctx, "")
	alpha := replaySessionsRowOf(t, snapshot, "alpha")
	if got, want := replaySessionsLevels(alpha), []string{"3", "1"}; !slices.Equal(got, want) {
		t.Errorf("alpha levels = %v, want %v", got, want)
	}
	beta := replaySessionsRowOf(t, snapshot, "beta")
	if got, want := replaySessionsLevels(beta), []string{"5"}; !slices.Equal(got, want) {
		t.Errorf("beta levels = %v, want %v", got, want)
	}

	filtered := replaySessionsRender(t, ctx, "alpha")
	if len(filtered.Rows) != 1 || filtered.Rows[0].Session != "alpha" {
		t.Fatalf("filtered rows = %+v, want only alpha", filtered.Rows)
	}
	if got, want := replaySessionsLevels(filtered.Rows[0]), []string{"3", "1"}; !slices.Equal(got, want) {
		t.Errorf("filtered alpha levels = %v, want %v", got, want)
	}
}

// TestReplaySessionsWaitOverlay checks wait segment wording and overlays on
// busy segments.
func TestReplaySessionsWaitOverlay(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-waits")
	snapshot := replaySessionsRender(t, ctx, "")

	first := replaySessionsRowOf(t, snapshot, "engineer-1")
	if busy := replaySessionsKind(first, "busy"); len(busy) != 3 {
		t.Fatalf("engineer-1 busy segments = %d, want 3", len(busy))
	}
	if got, want := replaySessionsLevels(first), []string{"5", "5", "5"}; !slices.Equal(got, want) {
		t.Errorf("engineer-1 levels = %v, want %v", got, want)
	}
	waits := replaySessionsKind(first, "wait")
	if len(waits) != 1 {
		t.Fatalf("engineer-1 waits = %d, want 1: %+v", len(waits), waits)
	}
	wait := waits[0]
	if wait.WaitID != "11" {
		t.Errorf("wait id = %q, want 11", wait.WaitID)
	}
	if got, want := replaySessionsParseTime(t, wait.Start), time.Date(2026, 12, 17, 11, 0, 0, 0, replayTestLoc); !got.Equal(want) {
		t.Errorf("wait start = %v, want %v", got, want)
	}
	if got, want := replaySessionsParseTime(t, wait.End), time.Date(2026, 12, 17, 11, 30, 0, 0, replayTestLoc); !got.Equal(want) {
		t.Errorf("wait end = %v, want %v", got, want)
	}
	wantWaitText := "Deploy release: Waiting for an answer from architect-a: Which deployment window?"
	if wait.Text != wantWaitText {
		t.Errorf("wait text = %q, want %q", wait.Text, wantWaitText)
	}
	if waiting := replaySessionsKind(first, "waiting"); len(waiting) != 27 {
		t.Errorf("engineer-1 waiting segments = %d, want 27", len(waiting))
	}

	second := replaySessionsRowOf(t, snapshot, "engineer-2")
	secondWaits := replaySessionsKind(second, "wait")
	if len(secondWaits) != 2 {
		t.Fatalf("engineer-2 waits = %d, want 2", len(secondWaits))
	}
	byID := map[string]replaySessionsElement{}
	for _, element := range secondWaits {
		byID[element.WaitID] = element
	}
	if got, want := byID["12"].Text, "Merge train: Waiting because of a conflict with Unit 12 Embed web files example/app#12: Conflicting deployment"; got != want {
		t.Errorf("conflict wait text = %q, want %q", got, want)
	}
	if got, want := byID["13"].Text, "Waiting for machine load: two end-to-end tests use all cores"; got != want {
		t.Errorf("load wait text = %q, want %q", got, want)
	}

	third := replaySessionsRowOf(t, snapshot, "engineer-3")
	thirdWaits := replaySessionsKind(third, "wait")
	if len(thirdWaits) != 1 {
		t.Fatalf("engineer-3 waits = %d, want 1", len(thirdWaits))
	}
	if got, want := thirdWaits[0].Text, "Release notes: Waiting for an external condition: Waiting for the CI window"; got != want {
		t.Errorf("external wait text = %q, want %q", got, want)
	}
}

// TestReplaySessionsPriority checks the no-activity explanation order and
// that open intervals end at now.
func TestReplaySessionsPriority(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-priority")
	snapshot := replaySessionsRender(t, ctx, "")
	row := replaySessionsRowOf(t, snapshot, "alice")

	expected := map[int]string{
		0: "no-telemetry", 1: "waiting", 2: "unknown", 3: "waiting",
		4: "waiting-decision", 5: "unknown", 6: "waiting-decision",
		7: "waiting", 8: "waiting", 9: "waiting",
		10: "no-telemetry", 11: "no-telemetry",
	}
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, replayTestLoc)
	got := map[int]replaySessionsElement{}
	for _, element := range row.Elements {
		if element.Kind == "wait" {
			continue
		}
		start := replaySessionsParseTime(t, element.Start)
		index := int(start.Sub(base) / time.Minute)
		if _, exists := got[index]; exists {
			t.Errorf("duplicate grid cell at minute %d", index)
		}
		got[index] = element
	}
	if len(got) != len(expected) {
		t.Fatalf("grid cells = %d, want %d", len(got), len(expected))
	}
	for index, want := range expected {
		element, ok := got[index]
		if !ok {
			t.Errorf("minute %d missing", index)
			continue
		}
		if element.Kind != want {
			t.Errorf("minute %d kind = %q, want %q", index, element.Kind, want)
		}
	}
	wantText := map[string]string{
		"unknown":          "Unknown",
		"waiting":          "Waiting",
		"waiting-decision": "Waiting for user decision",
		"no-telemetry":     "No telemetry received",
	}
	for _, element := range row.Elements {
		if want, ok := wantText[element.Kind]; ok && element.Text != want {
			t.Errorf("%s text = %q, want %q", element.Kind, element.Text, want)
		}
	}

	waits := map[string]replaySessionsElement{}
	for _, element := range replaySessionsKind(row, "wait") {
		waits[element.WaitID] = element
	}
	if len(waits) != 2 {
		t.Fatalf("waits = %d, want 2", len(waits))
	}
	if got, want := replaySessionsParseTime(t, waits["21"].End), time.Date(2026, 12, 17, 10, 3, 30, 0, replayTestLoc); !got.Equal(want) {
		t.Errorf("wait 21 end = %v, want %v", got, want)
	}
	if got, want := replaySessionsParseTime(t, waits["22"].End), time.Date(2026, 12, 17, 10, 9, 30, 0, replayTestLoc); !got.Equal(want) {
		t.Errorf("wait 22 end = %v, want %v", got, want)
	}
}

// TestReplayRawSincePeriods checks the three raw_since ranges, day summaries
// and raw-deleted spans.
func TestReplayRawSincePeriods(t *testing.T) {
	ctx := openReplaySessionsPage(t)

	t.Run("all raw after raw_since", func(t *testing.T) {
		replaySessionsLoad(t, ctx, "sessions-raw")
		snapshot := replaySessionsRender(t, ctx, "")
		row := replaySessionsRowOf(t, snapshot, "engineer-1")
		if days := replaySessionsKind(row, "day-summary"); len(days) != 0 {
			t.Errorf("day summaries = %d, want 0", len(days))
		}
		if deleted := replaySessionsKind(row, "raw-deleted"); len(deleted) != 0 {
			t.Errorf("raw-deleted segments = %d, want 0", len(deleted))
		}
		busy := replaySessionsKind(row, "busy")
		if len(busy) != 1 {
			t.Fatalf("busy segments = %d, want 1", len(busy))
		}
		if got, want := replaySessionsParseTime(t, busy[0].Start), time.Date(2026, 9, 19, 16, 30, 0, 0, replayTestLoc); !got.Equal(want) {
			t.Errorf("busy start = %v, want %v", got, want)
		}
		if got, want := replaySessionsParseTime(t, busy[0].End), time.Date(2026, 9, 19, 16, 31, 0, 0, replayTestLoc); !got.Equal(want) {
			t.Errorf("busy end = %v, want %v", got, want)
		}
		if noTelemetry := replaySessionsKind(row, "no-telemetry"); len(noTelemetry) != 119 {
			t.Errorf("no-telemetry segments = %d, want 119", len(noTelemetry))
		}
		if len(row.Elements) != 120 {
			t.Errorf("engineer-1 elements = %d, want 120", len(row.Elements))
		}
	})

	t.Run("raw_since inside the day", func(t *testing.T) {
		replaySessionsLoad(t, ctx, "sessions-raw-boundary")
		snapshot := replaySessionsRender(t, ctx, "")
		row := replaySessionsRowOf(t, snapshot, "engineer-1")
		if days := replaySessionsKind(row, "day-summary"); len(days) != 0 {
			t.Errorf("day summaries = %d, want 0", len(days))
		}
		deleted := replaySessionsKind(row, "raw-deleted")
		if len(deleted) != 1 {
			t.Fatalf("raw-deleted segments = %d, want 1", len(deleted))
		}
		if got, want := replaySessionsParseTime(t, deleted[0].Start), time.Date(2026, 9, 19, 9, 0, 0, 0, replayTestLoc); !got.Equal(want) {
			t.Errorf("raw-deleted start = %v, want %v", got, want)
		}
		if got, want := replaySessionsParseTime(t, deleted[0].End), time.Date(2026, 9, 19, 15, 0, 0, 0, replayTestLoc); !got.Equal(want) {
			t.Errorf("raw-deleted end = %v, want %v", got, want)
		}
		if deleted[0].Text != "Raw telemetry deleted" {
			t.Errorf("raw-deleted text = %q, want Raw telemetry deleted", deleted[0].Text)
		}
		if busy := replaySessionsKind(row, "busy"); len(busy) != 1 {
			t.Errorf("busy segments = %d, want 1", len(busy))
		}
		if noTelemetry := replaySessionsKind(row, "no-telemetry"); len(noTelemetry) != 179 {
			t.Errorf("no-telemetry segments = %d, want 179", len(noTelemetry))
		}
		if len(row.Elements) != 181 {
			t.Errorf("engineer-1 elements = %d, want 181", len(row.Elements))
		}
	})

	t.Run("whole day before raw_since and raw_since day deleted", func(t *testing.T) {
		replaySessionsLoad(t, ctx, "sessions-raw-days")
		snapshot := replaySessionsRender(t, ctx, "")
		row := replaySessionsRowOf(t, snapshot, "engineer-1")
		days := replaySessionsKind(row, "day-summary")
		if len(days) != 1 || days[0].Day != "2026-09-18" {
			t.Fatalf("day summaries = %+v, want only 2026-09-18", days)
		}
		if days[0].Requests != "6" || days[0].Tokens != "160" || days[0].ToolCalls != "4" {
			t.Errorf("day summary values = %+v, want requests 6 tokens 160 tool calls 4", days[0])
		}
		wantDayText := "2026-09-18: requests 6, tokens 160, tool calls 4"
		if days[0].Text != wantDayText {
			t.Errorf("day summary text = %q, want %q", days[0].Text, wantDayText)
		}
		deleted := replaySessionsKind(row, "raw-deleted")
		if len(deleted) != 1 {
			t.Fatalf("raw-deleted segments = %d, want 1", len(deleted))
		}
		if got, want := replaySessionsParseTime(t, deleted[0].Start), time.Date(2026, 9, 19, 0, 0, 0, 0, replayTestLoc); !got.Equal(want) {
			t.Errorf("raw-deleted start = %v, want %v", got, want)
		}
		if got, want := replaySessionsParseTime(t, deleted[0].End), time.Date(2026, 9, 19, 15, 0, 0, 0, replayTestLoc); !got.Equal(want) {
			t.Errorf("raw-deleted end = %v, want %v", got, want)
		}
		busy := replaySessionsKind(row, "busy")
		if len(busy) != 1 {
			t.Fatalf("busy segments = %d, want 1", len(busy))
		}
		if got, want := replaySessionsParseTime(t, busy[0].Start), time.Date(2026, 9, 19, 16, 30, 0, 0, replayTestLoc); !got.Equal(want) {
			t.Errorf("busy start = %v, want %v", got, want)
		}
		if got, want := replaySessionsParseTime(t, busy[0].End), time.Date(2026, 9, 19, 16, 35, 0, 0, replayTestLoc); !got.Equal(want) {
			t.Errorf("busy end = %v, want %v", got, want)
		}
		if noTelemetry := replaySessionsKind(row, "no-telemetry"); len(noTelemetry) != 35 {
			t.Errorf("no-telemetry segments = %d, want 35", len(noTelemetry))
		}
		if len(row.Elements) != 38 {
			t.Errorf("engineer-1 elements = %d, want 38", len(row.Elements))
		}
	})
}

// TestReplayRawDrops checks that dropped telemetry is listed per day above the
// session rows and is not restricted by the session filter.
func TestReplayRawDrops(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-drops")
	snapshot := replaySessionsRender(t, ctx, "")
	want := []replaySessionsDrop{
		{Day: "2026-12-16", Reason: "malformed", Text: "Dropped telemetry on 2026-12-16: 2 (malformed)"},
		{Day: "2026-12-17", Reason: "oversized", Text: "Dropped telemetry on 2026-12-17: 5 (oversized)"},
		{Day: "2026-12-17", Reason: "malformed", Text: "Dropped telemetry on 2026-12-17: 1 (malformed)"},
	}
	if !slices.Equal(snapshot.Drops, want) {
		t.Errorf("drops = %+v, want %+v", snapshot.Drops, want)
	}
	filtered := replaySessionsRender(t, ctx, "missing-session")
	if len(filtered.Rows) != 0 {
		t.Errorf("filtered rows = %d, want 0", len(filtered.Rows))
	}
	if !slices.Equal(filtered.Drops, want) {
		t.Errorf("filtered drops = %+v, want %+v", filtered.Drops, want)
	}
}

// TestReplayDetailsPagination checks that clicking a busy segment loads all
// telemetry detail pages and displays only model and tool fields.
func TestReplayDetailsPagination(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-details")
	replaySessionsSetSteps(t, ctx, "sessions-details-1", "sessions-details-2", "sessions-details-3")
	before := replaySessionsRender(t, ctx, "")
	if len(before.Details) != 0 || before.RequestCount != 0 {
		t.Fatalf("before click details = %d requests = %d", len(before.Details), before.RequestCount)
	}

	replaySessionsClick(t, ctx, "#replay-sessions article.replay-session[data-session=\"engineer-1\"] [data-kind=\"busy\"]")
	replaySessionsWaitDetails(t, ctx, 5)
	after := evalValue[replaySessionsSnapshot](t, ctx, `window.__inspectReplaySessions()`)
	if after.RequestCount != 3 {
		t.Fatalf("detail requests = %d, want 3: %+v", after.RequestCount, after.Requests)
	}
	if len(after.Details) != 5 {
		t.Fatalf("detail records = %d, want 5", len(after.Details))
	}
	wantNames := []string{"api_request", "tool_result", "api_error", "tool_result", "api_request"}
	gotNames := make([]string, 0, len(after.Details))
	for _, detail := range after.Details {
		gotNames = append(gotNames, detail.Name)
	}
	if !slices.Equal(gotNames, wantNames) {
		t.Errorf("detail names = %v, want %v", gotNames, wantNames)
	}

	first := after.Details[0]
	if first.ID != "601" || first.Fields["model"] != "claude-sonnet-4-5" ||
		first.Fields["tokens"] != "190" || first.Fields["duration"] != "1200" ||
		first.Fields["result"] != "success (ok)" || first.ResultAttr != "success" {
		t.Errorf("first detail = %+v", first)
	}
	for _, part := range []string{"input 100", "output 20", "cache read 30", "cache creation 40"} {
		if !strings.Contains(first.Text, part) {
			t.Errorf("first detail text %q lacks %q", first.Text, part)
		}
	}

	second := after.Details[1]
	if second.Fields["tool"] != "Bash" || second.Fields["duration"] != "350" ||
		second.Fields["result"] != "success" || second.ResultAttr != "success" {
		t.Errorf("second detail = %+v", second)
	}

	third := after.Details[2]
	if third.ID != "603" || third.Fields["model"] != "claude-sonnet-4-5" ||
		third.Fields["tokens"] != "0" || third.Fields["duration"] != "800" ||
		third.Fields["result"] != "failure" || third.ResultAttr != "failure" {
		t.Errorf("third detail = %+v", third)
	}
	if third.ErrorText != "status 429, rate limited, attempt 2" {
		t.Errorf("api_error detail error = %q", third.ErrorText)
	}

	fourth := after.Details[3]
	if fourth.Fields["tool"] != "Read" || fourth.Fields["duration"] != "40" ||
		fourth.Fields["result"] != "failure" || fourth.ResultAttr != "failure" {
		t.Errorf("fourth detail = %+v", fourth)
	}

	fifth := after.Details[4]
	if fifth.ID != "605" || fifth.Fields["model"] != "claude-opus-4-1" ||
		fifth.Fields["tokens"] != "60" || fifth.Fields["duration"] != "900" ||
		fifth.Fields["result"] != "failure (error)" || fifth.ResultAttr != "failure" {
		t.Errorf("fifth detail = %+v", fifth)
	}

	for _, forbidden := range []string{
		"DO NOT SHOW PROMPT", "rm -rf /hidden", "SECRET_PROMPT", "SECRET_COMMAND", "PROMPT2",
	} {
		if strings.Contains(after.DetailText, forbidden) {
			t.Errorf("details show forbidden content %q: %q", forbidden, after.DetailText)
		}
	}

	wantFrom := time.Date(2026, 9, 19, 16, 30, 0, 0, replayTestLoc)
	wantTo := time.Date(2026, 9, 19, 16, 35, 0, 0, replayTestLoc)
	wantCursors := []struct {
		at time.Time
		id string
	}{
		{time.Date(2026, 9, 19, 16, 30, 20, 0, replayTestLoc), "602"},
		{time.Date(2026, 9, 19, 16, 30, 40, 0, replayTestLoc), "604"},
	}
	for index, call := range after.Requests {
		parsed, err := url.Parse(call.URL)
		if err != nil {
			t.Fatalf("parse request %d URL %q: %v", index, call.URL, err)
		}
		if parsed.Path != "/api/v1/replay/telemetry" {
			t.Errorf("request %d path = %q, want /api/v1/replay/telemetry", index, parsed.Path)
		}
		if call.Method != http.MethodGet || call.Cache != "no-store" {
			t.Errorf("request %d = %+v, want GET no-store", index, call)
		}
		query := parsed.Query()
		if query.Get("session") != "engineer-1" {
			t.Errorf("request %d session = %q, want engineer-1", index, query.Get("session"))
		}
		from, err := time.Parse(time.RFC3339Nano, query.Get("from"))
		if err != nil || !from.Equal(wantFrom) {
			t.Errorf("request %d from = %q (%v), want %v", index, query.Get("from"), err, wantFrom)
		}
		to, err := time.Parse(time.RFC3339Nano, query.Get("to"))
		if err != nil || !to.Equal(wantTo) {
			t.Errorf("request %d to = %q (%v), want %v", index, query.Get("to"), err, wantTo)
		}
		afterValue := query.Get("after")
		if index == 0 {
			if afterValue != "" {
				t.Errorf("request 0 after = %q, want empty", afterValue)
			}
			continue
		}
		var cursor struct {
			At time.Time `json:"at"`
			ID int       `json:"id"`
		}
		if err := json.Unmarshal([]byte(afterValue), &cursor); err != nil {
			t.Fatalf("request %d after %q: %v", index, afterValue, err)
		}
		want := wantCursors[index-1]
		if !cursor.At.Equal(want.at) || fmt.Sprint(cursor.ID) != want.id {
			t.Errorf("request %d cursor = %+v, want at %v id %s", index, cursor, want.at, want.id)
		}
	}
}

// TestReplayDetailsNonBusyClicks checks that clicking day summaries,
// raw-deleted spans, no-record spans, gaps and waits sends no detail request.
func TestReplayDetailsNonBusyClicks(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-details")
	replaySessionsSetSteps(t, ctx, "sessions-details-1", "sessions-details-2", "sessions-details-3")
	replaySessionsRender(t, ctx, "")

	selectors := []string{
		`#replay-sessions [data-kind="day-summary"]`,
		`#replay-sessions [data-kind="raw-deleted"]`,
		`#replay-sessions [data-kind="no-telemetry"]`,
		`#replay-sessions [data-kind="unknown"]`,
		`#replay-sessions [data-kind="wait"]`,
	}
	for _, selector := range selectors {
		replaySessionsClick(t, ctx, selector)
		replaySessionsWait(t, ctx, 20)
		snapshot := evalValue[replaySessionsSnapshot](t, ctx, `window.__inspectReplaySessions()`)
		if snapshot.RequestCount != 0 {
			t.Fatalf("clicking %s sent %d requests: %+v", selector, snapshot.RequestCount, snapshot.Requests)
		}
		if len(snapshot.Details) != 0 {
			t.Errorf("clicking %s rendered %d details", selector, len(snapshot.Details))
		}
	}
}
