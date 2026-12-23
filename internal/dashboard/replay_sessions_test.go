package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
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

type replaySessionsRect struct {
	Left   float64 `json:"left"`
	Top    float64 `json:"top"`
	Right  float64 `json:"right"`
	Bottom float64 `json:"bottom"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type replaySessionsGeometryElement struct {
	Kind            string             `json:"kind"`
	WaitID          string             `json:"waitId"`
	Start           string             `json:"start"`
	End             string             `json:"end"`
	Rect            replaySessionsRect `json:"rect"`
	ZIndex          string             `json:"zIndex"`
	PointerEvents   string             `json:"pointerEvents"`
	Visibility      string             `json:"visibility"`
	Display         string             `json:"display"`
	Opacity         string             `json:"opacity"`
	Position        string             `json:"position"`
	BackgroundColor string             `json:"backgroundColor"`
	BorderTopWidth  string             `json:"borderTopWidth"`
	HitKind         string             `json:"hitKind"`
	HitWaitID       string             `json:"hitWaitId"`
}

type replaySessionsGeometry struct {
	Track    replaySessionsRect              `json:"track"`
	Elements []replaySessionsGeometryElement `json:"elements"`
}

const replaySessionsHarnessScript = `(() => {
  const state = { steps: [], nextStep: 0, requests: [], gates: new Map() };
  const waitGate = (name) => new Promise((resolve) => {
    const list = state.gates.get(name) || [];
    list.push(resolve);
    state.gates.set(name, list);
  });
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
    if (step.gate) {
      await waitGate(step.gate);
    }
    if (step.networkError) {
      throw new TypeError("Failed to fetch");
    }
    const body = step.body !== undefined
      ? step.body
      : step.detail !== undefined
        ? { detail: step.detail }
        : undefined;
    const bodyText = step.rawBody !== undefined
      ? step.rawBody
      : body === undefined
        ? ""
        : JSON.stringify(body);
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
    releaseGate(name) {
      const list = state.gates.get(name);
      if (!list || list.length === 0) {
        return false;
      }
      state.gates.delete(name);
      for (const resolve of list) {
        resolve();
      }
      return true;
    },
    requestCount() {
      return state.requests.length;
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
  const rectOf = (el) => {
    const rect = el.getBoundingClientRect();
    return {
      left: rect.left,
      top: rect.top,
      right: rect.right,
      bottom: rect.bottom,
      width: rect.width,
      height: rect.height,
    };
  };
  window.__inspectReplayTrackGeometry = (session) => {
    const row = Array.from(
      document.querySelectorAll("#replay-sessions article.replay-session"),
    ).find((element) => element.dataset.session === session);
    if (!row) {
      return null;
    }
    row.scrollIntoView({ block: "center", inline: "nearest" });
    const track = row.querySelector(".session-track");
    if (!track) {
      return null;
    }
    const trackRect = rectOf(track);
    const elements = Array.from(track.querySelectorAll("[data-kind]")).map((el) => {
      const rect = rectOf(el);
      const style = getComputedStyle(el);
      const hit = document.elementFromPoint(
        rect.left + rect.width / 2,
        rect.top + rect.height / 2,
      );
      const hitSegment = hit && hit.closest ? hit.closest("[data-kind]") : null;
      return {
        kind: el.dataset.kind || "",
        waitId: el.dataset.waitId || "",
        start: el.dataset.start || "",
        end: el.dataset.end || "",
        rect,
        zIndex: style.zIndex,
        pointerEvents: style.pointerEvents,
        visibility: style.visibility,
        display: style.display,
        opacity: style.opacity,
        position: style.position,
        backgroundColor: style.backgroundColor,
        borderTopWidth: style.borderTopWidth,
        hitKind: hitSegment ? hitSegment.dataset.kind || "" : "",
        hitWaitId: hitSegment ? hitSegment.dataset.waitId || "" : "",
      };
    });
    return { track: trackRect, elements };
  };
  return true;
})()`

func openReplaySessionsPage(t *testing.T) context.Context {
	return openReplaySessionsPageInTimezone(t, "UTC")
}

func openReplaySessionsPageInTimezone(t *testing.T, timezone string) context.Context {
	t.Helper()
	base := servePage(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusInternalServerError)
	}))
	ctx := browser.New(t)
	setReplayBrowserTimezone(t, ctx, timezone)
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

func setReplayBrowserTimezone(t *testing.T, ctx context.Context, timezone string) {
	t.Helper()
	action := chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(
			ctx,
			target,
			emulation.SetTimezoneOverride,
			emulation.SetTimezoneOverrideParams{TimezoneID: timezone},
		)
		return err
	})
	if _, err := chromedp.Run(ctx, action); err != nil {
		t.Fatalf("set browser timezone %s: %v", timezone, err)
	}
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

func replaySessionsGeometryOf(t *testing.T, ctx context.Context, session string) replaySessionsGeometry {
	t.Helper()
	expr := fmt.Sprintf(`(() => window.__inspectReplayTrackGeometry(%s))()`, jsLiteral(session))
	geometry := evalValue[replaySessionsGeometry](t, ctx, expr)
	if geometry.Track.Width <= 0 || len(geometry.Elements) == 0 {
		t.Fatalf("track geometry for session %q is empty: %+v", session, geometry)
	}
	return geometry
}

func replaySessionsElementName(element replaySessionsGeometryElement) string {
	if element.WaitID != "" {
		return element.Kind + "#" + element.WaitID
	}
	return element.Kind
}

func replaySessionsAssertProportional(
	t *testing.T,
	session string,
	geometry replaySessionsGeometry,
	from, to time.Time,
) {
	t.Helper()
	span := to.Sub(from)
	if span <= 0 {
		t.Fatalf("proportional window %v..%v is empty", from, to)
	}
	tolerance := math.Max(1.5, geometry.Track.Width*0.005)
	for _, element := range geometry.Elements {
		start := replaySessionsParseTime(t, element.Start)
		end := replaySessionsParseTime(t, element.End)
		wantLeft := geometry.Track.Left + geometry.Track.Width*float64(start.Sub(from))/float64(span)
		wantRight := geometry.Track.Left + geometry.Track.Width*float64(end.Sub(from))/float64(span)
		if math.Abs(element.Rect.Left-wantLeft) > tolerance ||
			math.Abs(element.Rect.Right-wantRight) > tolerance {
			t.Errorf(
				"%s %s [%s,%s) rect = [%.1f, %.1f], want proportional [%.1f, %.1f] in track [%.1f, %.1f]",
				session,
				replaySessionsElementName(element),
				element.Start,
				element.End,
				element.Rect.Left,
				element.Rect.Right,
				wantLeft,
				wantRight,
				geometry.Track.Left,
				geometry.Track.Right,
			)
		}
		if element.Rect.Top < geometry.Track.Top-1 || element.Rect.Bottom > geometry.Track.Bottom+1 {
			t.Errorf(
				"%s %s [%s,%s) vertical rect = [%.1f, %.1f], want within track [%.1f, %.1f]",
				session,
				replaySessionsElementName(element),
				element.Start,
				element.End,
				element.Rect.Top,
				element.Rect.Bottom,
				geometry.Track.Top,
				geometry.Track.Bottom,
			)
		}
	}
}

func replaySessionsParseInt(t *testing.T, value, label string) int {
	t.Helper()
	parsed, err := strconv.Atoi(value)
	if err != nil {
		t.Errorf("%s = %q, want an integer", label, value)
		return 0
	}
	return parsed
}

func replaySessionsAssertWaitOverlayStyle(t *testing.T, element replaySessionsGeometryElement) {
	t.Helper()
	label := replaySessionsElementName(element)
	if element.Position != "absolute" {
		t.Errorf("%s position = %q, want absolute", label, element.Position)
	}
	if element.PointerEvents != "none" {
		t.Errorf("%s pointer-events = %q, want none", label, element.PointerEvents)
	}
	if element.Visibility != "visible" {
		t.Errorf("%s visibility = %q, want visible", label, element.Visibility)
	}
	if element.Display == "none" || element.Display == "" {
		t.Errorf("%s display = %q, want a visible box", label, element.Display)
	}
	if opacity, err := strconv.ParseFloat(element.Opacity, 64); err != nil || opacity <= 0 {
		t.Errorf("%s opacity = %q, want a visible overlay", label, element.Opacity)
	}
	if element.BackgroundColor == "" || element.BackgroundColor == "transparent" ||
		element.BackgroundColor == "rgba(0, 0, 0, 0)" {
		t.Errorf("%s background = %q, want a visible overlay fill", label, element.BackgroundColor)
	}
	borderWidth, err := strconv.ParseFloat(strings.TrimSuffix(element.BorderTopWidth, "px"), 64)
	if err != nil || borderWidth <= 0 {
		t.Errorf("%s border width = %q, want a visible overlay border", label, element.BorderTopWidth)
	}
	if element.Rect.Width <= 0 || element.Rect.Height <= 0 {
		t.Errorf("%s rect = %+v, want positive width and height", label, element.Rect)
	}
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

func replaySessionsSetStepSpecs(t *testing.T, ctx context.Context, steps ...map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(steps)
	if err != nil {
		t.Fatalf("encode steps: %v", err)
	}
	expr := fmt.Sprintf(`(() => {
    window.__replaySessionsHarness.setSteps(%s);
    return true;
  })()`, string(encoded))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatal("failed to set replay sessions step specs")
	}
}

func replaySessionsWaitRequests(t *testing.T, ctx context.Context, count int) {
	t.Helper()
	expr := fmt.Sprintf(`(async () => {
    for (let i = 0; i < 200; i++) {
      if (window.__replaySessionsHarness.requestCount() >= %d) {
        return true;
      }
      await new Promise((resolve) => setTimeout(resolve, 10));
    }
    return false;
  })()`, count)
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("requests did not reach %d", count)
	}
}

func replaySessionsReleaseGate(t *testing.T, ctx context.Context, name string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => window.__replaySessionsHarness.releaseGate(%s))()`, jsLiteral(name))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("gate %s has no waiters", name)
	}
}

func replaySessionsWaitDetailID(t *testing.T, ctx context.Context, id string) {
	t.Helper()
	expr := fmt.Sprintf(`(async () => {
    for (let i = 0; i < 200; i++) {
      const found = Array.from(
        document.querySelectorAll("#replay-details [data-record-id]"),
      ).some((el) => el.dataset.recordId === %s);
      if (found) {
        return true;
      }
      await new Promise((resolve) => setTimeout(resolve, 10));
    }
    return false;
  })()`, jsLiteral(id))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("details did not show record %s", id)
	}
}

func replaySessionsWaitDetailError(t *testing.T, ctx context.Context) {
	t.Helper()
	expr := `(async () => {
    for (let i = 0; i < 200; i++) {
      if (document.querySelector("#replay-details .replay-detail-error")) {
        return true;
      }
      await new Promise((resolve) => setTimeout(resolve, 10));
    }
    return false;
  })()`
	if !evalValue[bool](t, ctx, expr) {
		t.Fatal("details did not show an error")
	}
}

func replaySessionsClickBusy(t *testing.T, ctx context.Context, session string, index int) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
    const rows = document.querySelectorAll("#replay-sessions article.replay-session");
    for (const row of rows) {
      if (row.dataset.session !== %s) {
        continue;
      }
      const nodes = row.querySelectorAll('[data-kind="busy"]');
      if (nodes.length <= %d) {
        return false;
      }
      nodes[%d].click();
      return true;
    }
    return false;
  })()`, jsLiteral(session), index, index)
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("busy segment %d of session %s not found", index, session)
	}
}

type replaySessionsPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

func replaySessionsBusyPoint(t *testing.T, ctx context.Context, session string, index int) replaySessionsPoint {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
    const rows = document.querySelectorAll("#replay-sessions article.replay-session");
    for (const row of rows) {
      if (row.dataset.session !== %s) {
        continue;
      }
      row.scrollIntoView({ block: "center", inline: "nearest" });
      const nodes = row.querySelectorAll('[data-kind="busy"]');
      if (nodes.length <= %d) {
        return null;
      }
      const rect = nodes[%d].getBoundingClientRect();
      const x = rect.left + rect.width / 2;
      const y = rect.top + rect.height / 2;
      if (x <= 0 || y <= 0 || x >= window.innerWidth || y >= window.innerHeight) {
        return null;
      }
      return { x, y };
    }
    return null;
  })()`, jsLiteral(session), index, index)
	point := evalValue[*replaySessionsPoint](t, ctx, expr)
	if point == nil {
		t.Fatalf("busy segment %d of session %s is not visible", index, session)
	}
	return *point
}

func replaySessionsDetailRecord(id int, model, at string) map[string]any {
	return map[string]any{
		"id":   id,
		"name": "api_request",
		"at":   at,
		"attrs": map[string]any{
			"model":         model,
			"input_tokens":  10,
			"output_tokens": 5,
			"duration_ms":   100,
		},
	}
}

func replaySessionsDetailPage(records ...map[string]any) map[string]any {
	list := make([]any, 0, len(records))
	for _, record := range records {
		list = append(list, record)
	}
	return map[string]any{"records": list, "next": nil}
}

func replaySessionsGrid(t *testing.T, row replaySessionsRow, base time.Time) map[int]replaySessionsElement {
	t.Helper()
	got := map[int]replaySessionsElement{}
	for _, element := range row.Elements {
		if element.Kind == "wait" {
			continue
		}
		start := replaySessionsParseTime(t, element.Start)
		delta := start.Sub(base)
		if delta%time.Minute != 0 {
			t.Errorf("grid element start %v is not a whole minute from %v", start, base)
			continue
		}
		index := int(delta / time.Minute)
		if _, exists := got[index]; exists {
			t.Errorf("duplicate grid cell at minute %d", index)
		}
		got[index] = element
	}
	return got
}

func replaySessionsAssertGridEnds(t *testing.T, row replaySessionsRow, to time.Time) {
	t.Helper()
	type cell struct {
		start time.Time
		end   time.Time
	}
	cells := make([]cell, 0)
	for _, element := range row.Elements {
		if element.Kind == "wait" {
			continue
		}
		cells = append(cells, cell{
			start: replaySessionsParseTime(t, element.Start),
			end:   replaySessionsParseTime(t, element.End),
		})
	}
	slices.SortFunc(cells, func(a, b cell) int { return a.start.Compare(b.start) })
	for i := range cells {
		if !cells[i].end.After(cells[i].start) {
			t.Errorf("%s grid element %d end = %v, want after start %v", row.Session, i, cells[i].end, cells[i].start)
		}
		if i+1 < len(cells) && !cells[i].end.Equal(cells[i+1].start) {
			t.Errorf("%s grid element %d end = %v, want next start %v", row.Session, i, cells[i].end, cells[i+1].start)
		}
	}
	if len(cells) > 0 && !cells[len(cells)-1].end.Equal(to) {
		t.Errorf("%s last grid element end = %v, want to %v", row.Session, cells[len(cells)-1].end, to)
	}
}

func replaySessionsCheckTelemetryRequest(t *testing.T, call replaySessionsRequest, session string, from, to time.Time) {
	t.Helper()
	parsed, err := url.Parse(call.URL)
	if err != nil {
		t.Fatalf("parse telemetry request URL %q: %v", call.URL, err)
	}
	if parsed.Path != "/api/v1/replay/telemetry" {
		t.Errorf("telemetry path = %q, want /api/v1/replay/telemetry", parsed.Path)
	}
	if call.Method != http.MethodGet || call.Cache != "no-store" {
		t.Errorf("telemetry request = %+v, want GET no-store", call)
	}
	query := parsed.Query()
	if query.Get("session") != session {
		t.Errorf("telemetry session = %q, want %q", query.Get("session"), session)
	}
	gotFrom, err := time.Parse(time.RFC3339Nano, query.Get("from"))
	if err != nil || !gotFrom.Equal(from) {
		t.Errorf("telemetry from = %q (%v), want %v", query.Get("from"), err, from)
	}
	gotTo, err := time.Parse(time.RFC3339Nano, query.Get("to"))
	if err != nil || !gotTo.Equal(to) {
		t.Errorf("telemetry to = %q (%v), want %v", query.Get("to"), err, to)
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

	from := time.Date(2026, 12, 17, 11, 0, 0, 0, replayTestLoc)
	to := time.Date(2026, 12, 17, 11, 30, 0, 0, replayTestLoc)
	firstGeometry := replaySessionsGeometryOf(t, ctx, "engineer-1")
	replaySessionsAssertProportional(t, "engineer-1", firstGeometry, from, to)
	tolerance := math.Max(1.5, firstGeometry.Track.Width*0.005)
	wantMinuteWidth := firstGeometry.Track.Width / 30
	var geometryWait *replaySessionsGeometryElement
	var geometryBusy []replaySessionsGeometryElement
	for i := range firstGeometry.Elements {
		element := &firstGeometry.Elements[i]
		switch {
		case element.Kind == "wait" && element.WaitID == "11":
			geometryWait = element
		case element.Kind == "busy":
			geometryBusy = append(geometryBusy, *element)
		}
	}
	if geometryWait == nil {
		t.Fatalf("engineer-1 wait 11 geometry not found: %+v", firstGeometry.Elements)
	}
	if len(geometryBusy) != 3 {
		t.Fatalf("engineer-1 busy geometry = %d, want 3", len(geometryBusy))
	}
	if math.Abs(geometryWait.Rect.Width-firstGeometry.Track.Width) > tolerance {
		t.Errorf(
			"wait 11 width = %.1f, want full track width %.1f",
			geometryWait.Rect.Width,
			firstGeometry.Track.Width,
		)
	}
	replaySessionsAssertWaitOverlayStyle(t, *geometryWait)
	if geometryWait.HitKind == "wait" || geometryWait.HitWaitID != "" {
		t.Errorf(
			"elementFromPoint at wait 11 center = kind %q wait id %q, want click-through",
			geometryWait.HitKind,
			geometryWait.HitWaitID,
		)
	}
	waitZIndex := replaySessionsParseInt(t, geometryWait.ZIndex, "wait 11 z-index")
	for _, busy := range geometryBusy {
		if math.Abs(busy.Rect.Width-wantMinuteWidth) > tolerance {
			t.Errorf(
				"busy %s width = %.1f, want one minute %.1f",
				busy.Start,
				busy.Rect.Width,
				wantMinuteWidth,
			)
		}
		if geometryWait.Rect.Left >= busy.Rect.Right || geometryWait.Rect.Right <= busy.Rect.Left {
			t.Errorf(
				"wait 11 horizontal interval [%.1f, %.1f] does not intersect busy %s [%.1f, %.1f]",
				geometryWait.Rect.Left,
				geometryWait.Rect.Right,
				busy.Start,
				busy.Rect.Left,
				busy.Rect.Right,
			)
		}
		if geometryWait.Rect.Top >= busy.Rect.Bottom || geometryWait.Rect.Bottom <= busy.Rect.Top {
			t.Errorf(
				"wait 11 vertical interval [%.1f, %.1f] does not overlap busy %s [%.1f, %.1f]",
				geometryWait.Rect.Top,
				geometryWait.Rect.Bottom,
				busy.Start,
				busy.Rect.Top,
				busy.Rect.Bottom,
			)
		}
		busyZIndex := replaySessionsParseInt(t, busy.ZIndex, "busy z-index")
		if waitZIndex <= busyZIndex {
			t.Errorf("wait 11 z-index %d is not above busy %s z-index %d", waitZIndex, busy.Start, busyZIndex)
		}
		if busy.HitKind != "busy" || busy.HitWaitID != "" {
			t.Errorf(
				"elementFromPoint at busy %s center = kind %q wait id %q, want busy under wait 11",
				busy.Start,
				busy.HitKind,
				busy.HitWaitID,
			)
		}
	}

	secondGeometry := replaySessionsGeometryOf(t, ctx, "engineer-2")
	replaySessionsAssertProportional(t, "engineer-2", secondGeometry, from, to)
	geometrySecondWaits := map[string]replaySessionsGeometryElement{}
	for _, element := range secondGeometry.Elements {
		if element.Kind == "wait" {
			geometrySecondWaits[element.WaitID] = element
		}
	}
	for _, id := range []string{"12", "13"} {
		waitGeometry, ok := geometrySecondWaits[id]
		if !ok {
			t.Fatalf("engineer-2 wait %s geometry not found: %+v", id, secondGeometry.Elements)
		}
		replaySessionsAssertWaitOverlayStyle(t, waitGeometry)
		if waitGeometry.HitKind == "wait" || waitGeometry.HitWaitID != "" {
			t.Errorf(
				"elementFromPoint at wait %s center = kind %q wait id %q, want click-through",
				id,
				waitGeometry.HitKind,
				waitGeometry.HitWaitID,
			)
		}
	}
}

// TestReplayDetailsWaitCoveredBusyMouseClick checks that a real mouse click on
// a busy segment covered by a wait overlay requests telemetry and shows details.
func TestReplayDetailsWaitCoveredBusyMouseClick(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-waits")
	replaySessionsSetStepSpecs(t, ctx, map[string]any{
		"status": http.StatusOK,
		"body": replaySessionsDetailPage(
			replaySessionsDetailRecord(701, "wait-covered", "2026-12-17T11:00:10+08:00"),
		),
	})
	replaySessionsRender(t, ctx, "")

	point := replaySessionsBusyPoint(t, ctx, "engineer-1", 0)
	if _, err := chromedp.Run(ctx, chromedp.MouseClickXY(point.X, point.Y)); err != nil {
		t.Fatalf("mouse click at (%.1f, %.1f): %v", point.X, point.Y, err)
	}
	hit := evalValue[map[string]string](t, ctx, fmt.Sprintf(`(() => {
    const el = document.elementFromPoint(%f, %f);
    const segment = el && el.closest ? el.closest("[data-kind]") : null;
    return {
      kind: segment ? segment.dataset.kind || "" : "",
      waitId: segment ? segment.dataset.waitId || "" : "",
    };
  })()`, point.X, point.Y))
	if hit["kind"] == "wait" || hit["waitId"] != "" {
		t.Fatalf(
			"real mouse click at busy segment center hit wait segment %s#%s",
			hit["kind"],
			hit["waitId"],
		)
	}
	replaySessionsWaitRequests(t, ctx, 1)
	replaySessionsWaitDetailID(t, ctx, "701")
	after := evalValue[replaySessionsSnapshot](t, ctx, `window.__inspectReplaySessions()`)
	if after.RequestCount != 1 {
		t.Fatalf("detail requests = %d, want 1: %+v", after.RequestCount, after.Requests)
	}
	replaySessionsCheckTelemetryRequest(
		t,
		after.Requests[0],
		"engineer-1",
		time.Date(2026, 12, 17, 11, 0, 0, 0, replayTestLoc),
		time.Date(2026, 12, 17, 11, 1, 0, 0, replayTestLoc),
	)
	if len(after.Details) != 1 || after.Details[0].ID != "701" ||
		after.Details[0].Fields["model"] != "wait-covered" {
		t.Fatalf("details = %+v, want only record 701 from model wait-covered", after.Details)
	}
}

// TestReplaySessionsPriority checks the no-activity explanation order, grid
// cell ends, cross-session ownership and that open intervals end at now.
func TestReplaySessionsPriority(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-priority")
	snapshot := replaySessionsRender(t, ctx, "")
	if len(snapshot.Rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(snapshot.Rows))
	}
	row := replaySessionsRowOf(t, snapshot, "alice")

	expected := map[int]string{
		0: "no-telemetry", 1: "waiting", 2: "unknown", 3: "waiting",
		4: "waiting-decision", 5: "unknown", 6: "waiting-decision",
		7: "waiting", 8: "waiting", 9: "waiting",
		10: "no-telemetry", 11: "no-telemetry",
	}
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, replayTestLoc)
	to := time.Date(2026, 12, 17, 10, 12, 0, 0, replayTestLoc)
	got := replaySessionsGrid(t, row, base)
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

	bob := replaySessionsRowOf(t, snapshot, "bob")
	bobExpected := map[int]string{
		0: "no-telemetry", 1: "no-telemetry", 2: "unknown", 3: "no-telemetry",
		4: "no-telemetry", 5: "unknown", 6: "no-telemetry", 7: "no-telemetry",
		8: "no-telemetry", 9: "no-telemetry", 10: "no-telemetry", 11: "no-telemetry",
	}
	bobGot := replaySessionsGrid(t, bob, base)
	if len(bobGot) != len(bobExpected) {
		t.Fatalf("bob grid cells = %d, want %d", len(bobGot), len(bobExpected))
	}
	for index, want := range bobExpected {
		element, ok := bobGot[index]
		if !ok {
			t.Errorf("bob minute %d missing", index)
			continue
		}
		if element.Kind != want {
			t.Errorf("bob minute %d kind = %q, want %q", index, element.Kind, want)
		}
	}
	for _, index := range []int{1, 4, 7} {
		if bobGot[index].Kind != "no-telemetry" {
			t.Errorf("bob minute %d kind = %q, want no-telemetry", index, bobGot[index].Kind)
		}
	}
	for _, r := range snapshot.Rows {
		replaySessionsAssertGridEnds(t, r, to)
		if r.Session != "alice" && len(replaySessionsKind(r, "wait")) != 0 {
			t.Errorf("%s has wait elements: %+v", r.Session, replaySessionsKind(r, "wait"))
		}
	}
}

// TestReplaySessionsPartialBucket checks that a window end inside a bucket
// truncates the final grid cell's data-end to the window end.
func TestReplaySessionsPartialBucket(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-partial")
	snapshot := replaySessionsRender(t, ctx, "")
	if len(snapshot.Rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(snapshot.Rows))
	}
	row := replaySessionsRowOf(t, snapshot, "alice")
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, replayTestLoc)
	to := time.Date(2026, 12, 17, 10, 12, 30, 0, replayTestLoc)
	got := replaySessionsGrid(t, row, base)
	if len(got) != 13 {
		t.Fatalf("grid cells = %d, want 13", len(got))
	}
	for index := 0; index <= 12; index++ {
		element, ok := got[index]
		if !ok {
			t.Errorf("minute %d missing", index)
			continue
		}
		if element.Kind != "no-telemetry" {
			t.Errorf("minute %d kind = %q, want no-telemetry", index, element.Kind)
		}
	}
	last, ok := got[12]
	if !ok {
		t.Fatal("final grid cell missing")
	}
	if gotStart, wantStart := replaySessionsParseTime(t, last.Start), time.Date(2026, 12, 17, 10, 12, 0, 0, replayTestLoc); !gotStart.Equal(wantStart) {
		t.Errorf("final grid cell start = %v, want %v", gotStart, wantStart)
	}
	if gotEnd, wantEnd := replaySessionsParseTime(t, last.End), to; !gotEnd.Equal(wantEnd) {
		t.Errorf("final grid cell end = %v, want window end %v", gotEnd, wantEnd)
	}
	replaySessionsAssertGridEnds(t, row, to)
}

// TestReplaySessionsIntervals checks that wait segments use occurrence times
// clipped to the window and that resolved pendings stop explaining cells.
func TestReplaySessionsIntervals(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-intervals")
	snapshot := replaySessionsRender(t, ctx, "")
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, replayTestLoc)
	to := time.Date(2026, 12, 17, 10, 10, 0, 0, replayTestLoc)

	alice := replaySessionsRowOf(t, snapshot, "alice")
	aliceExpected := map[int]string{
		0: "waiting", 1: "waiting", 2: "waiting", 3: "waiting", 4: "no-telemetry",
		5: "waiting", 6: "waiting", 7: "waiting", 8: "waiting", 9: "waiting",
	}
	aliceGot := replaySessionsGrid(t, alice, base)
	if len(aliceGot) != len(aliceExpected) {
		t.Fatalf("alice grid cells = %d, want %d", len(aliceGot), len(aliceExpected))
	}
	for index, want := range aliceExpected {
		if aliceGot[index].Kind != want {
			t.Errorf("alice minute %d kind = %q, want %q", index, aliceGot[index].Kind, want)
		}
	}
	waits := map[string]replaySessionsElement{}
	for _, element := range replaySessionsKind(alice, "wait") {
		waits[element.WaitID] = element
	}
	if len(waits) != 2 {
		t.Fatalf("alice waits = %d, want 2", len(waits))
	}
	if got, want := replaySessionsParseTime(t, waits["41"].Start), time.Date(2026, 12, 17, 10, 0, 0, 0, replayTestLoc); !got.Equal(want) {
		t.Errorf("wait 41 start = %v, want clipped occurrence start %v", got, want)
	}
	if got, want := replaySessionsParseTime(t, waits["41"].End), time.Date(2026, 12, 17, 10, 4, 0, 0, replayTestLoc); !got.Equal(want) {
		t.Errorf("wait 41 end = %v, want occurrence end %v", got, want)
	}
	if got, want := replaySessionsParseTime(t, waits["42"].Start), time.Date(2026, 12, 17, 10, 5, 0, 0, replayTestLoc); !got.Equal(want) {
		t.Errorf("wait 42 start = %v, want occurrence start %v", got, want)
	}
	if got, want := replaySessionsParseTime(t, waits["42"].End), time.Date(2026, 12, 17, 10, 10, 0, 0, replayTestLoc); !got.Equal(want) {
		t.Errorf("wait 42 end = %v, want clipped end at to %v", got, want)
	}

	bob := replaySessionsRowOf(t, snapshot, "bob")
	if bobWaits := replaySessionsKind(bob, "wait"); len(bobWaits) != 0 {
		t.Errorf("bob waits = %+v, want none", bobWaits)
	}
	bobExpected := map[int]string{
		0: "no-telemetry", 1: "waiting-decision", 2: "waiting-decision",
		3: "waiting-decision", 4: "no-telemetry", 5: "no-telemetry",
		6: "no-telemetry", 7: "no-telemetry", 8: "no-telemetry", 9: "no-telemetry",
	}
	bobGot := replaySessionsGrid(t, bob, base)
	if len(bobGot) != len(bobExpected) {
		t.Fatalf("bob grid cells = %d, want %d", len(bobGot), len(bobExpected))
	}
	for index, want := range bobExpected {
		if bobGot[index].Kind != want {
			t.Errorf("bob minute %d kind = %q, want %q", index, bobGot[index].Kind, want)
		}
	}
	replaySessionsAssertGridEnds(t, alice, to)
	replaySessionsAssertGridEnds(t, bob, to)
}

func replaySessionsCheckRawDays(t *testing.T, snapshot replaySessionsSnapshot) {
	t.Helper()
	replaySessionsCheckRawDayBounds(
		t,
		snapshot,
		time.Date(2026, 9, 17, 16, 0, 0, 0, time.UTC),
		time.Date(2026, 9, 18, 16, 0, 0, 0, time.UTC),
		time.Date(2026, 9, 18, 16, 0, 0, 0, time.UTC),
		time.Date(2026, 9, 19, 7, 0, 0, 0, time.UTC),
		time.Date(2026, 9, 19, 8, 30, 0, 0, time.UTC),
		time.Date(2026, 9, 19, 8, 35, 0, 0, time.UTC),
	)
}

func replaySessionsCheckRawDayBounds(
	t *testing.T,
	snapshot replaySessionsSnapshot,
	dayStart, dayEnd, deletedStart, deletedEnd, busyStart, busyEnd time.Time,
) {
	t.Helper()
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
	if days[0].Start == "" || days[0].End == "" {
		t.Errorf("day summary missing start/end: %+v", days[0])
	} else {
		if got := replaySessionsParseTime(t, days[0].Start); !got.Equal(dayStart) {
			t.Errorf("day summary start = %v, want service day start %v", got, dayStart)
		}
		if got := replaySessionsParseTime(t, days[0].End); !got.Equal(dayEnd) {
			t.Errorf("day summary end = %v, want service day end %v", got, dayEnd)
		}
	}
	deleted := replaySessionsKind(row, "raw-deleted")
	if len(deleted) != 1 {
		t.Fatalf("raw-deleted segments = %d, want 1", len(deleted))
	}
	if got := replaySessionsParseTime(t, deleted[0].Start); !got.Equal(deletedStart) {
		t.Errorf("raw-deleted start = %v, want %v", got, deletedStart)
	}
	if got := replaySessionsParseTime(t, deleted[0].End); !got.Equal(deletedEnd) {
		t.Errorf("raw-deleted end = %v, want %v", got, deletedEnd)
	}
	busy := replaySessionsKind(row, "busy")
	if len(busy) != 1 {
		t.Fatalf("busy segments = %d, want 1", len(busy))
	}
	if busy[0].Level != "5" {
		t.Errorf("busy level = %q, want 5 from raw buckets only", busy[0].Level)
	}
	if got := replaySessionsParseTime(t, busy[0].Start); !got.Equal(busyStart) {
		t.Errorf("busy start = %v, want %v", got, busyStart)
	}
	if got := replaySessionsParseTime(t, busy[0].End); !got.Equal(busyEnd) {
		t.Errorf("busy end = %v, want %v", got, busyEnd)
	}
	if noTelemetry := replaySessionsKind(row, "no-telemetry"); len(noTelemetry) != 35 {
		t.Errorf("no-telemetry segments = %d, want 35", len(noTelemetry))
	}
	if len(row.Elements) != 38 {
		t.Errorf("engineer-1 elements = %d, want 38", len(row.Elements))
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
		noTelemetry := replaySessionsKind(row, "no-telemetry")
		if len(noTelemetry) != 179 {
			t.Fatalf("no-telemetry segments = %d, want 179", len(noTelemetry))
		}
		if got, want := replaySessionsParseTime(t, noTelemetry[0].Start), time.Date(2026, 9, 19, 7, 0, 0, 0, time.UTC); !got.Equal(want) {
			t.Errorf("first no-telemetry start = %v, want %v", got, want)
		}
		if got, want := replaySessionsParseTime(t, noTelemetry[0].End), time.Date(2026, 9, 19, 7, 1, 0, 0, time.UTC); !got.Equal(want) {
			t.Errorf("first no-telemetry end = %v, want %v", got, want)
		}
		last := noTelemetry[len(noTelemetry)-1]
		if got, want := replaySessionsParseTime(t, last.Start), time.Date(2026, 9, 19, 9, 59, 0, 0, time.UTC); !got.Equal(want) {
			t.Errorf("last no-telemetry start = %v, want %v", got, want)
		}
		if got, want := replaySessionsParseTime(t, last.End), time.Date(2026, 9, 19, 10, 0, 0, 0, time.UTC); !got.Equal(want) {
			t.Errorf("last no-telemetry end = %v, want to %v", got, want)
		}
		if len(row.Elements) != 181 {
			t.Errorf("engineer-1 elements = %d, want 181", len(row.Elements))
		}
	})

	t.Run("whole day before raw_since and raw_since day deleted", func(t *testing.T) {
		replaySessionsLoad(t, ctx, "sessions-raw-days")
		replaySessionsCheckRawDays(t, replaySessionsRender(t, ctx, ""))
	})
}

// TestReplayRawSinceForeignBrowserTimezones checks that day summaries and
// raw-deleted spans follow the service day boundaries in other browser zones.
func TestReplayRawSinceForeignBrowserTimezones(t *testing.T) {
	cases := []struct {
		name        string
		timezone    string
		eastMinutes int
	}{
		{name: "UTC+14", timezone: "Pacific/Kiritimati", eastMinutes: 840},
		{name: "UTC-7", timezone: "America/Los_Angeles", eastMinutes: -420},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := openReplaySessionsPageInTimezone(t, tc.timezone)
			gotEast := evalValue[int](t, ctx, `-new Date("2026-09-19T12:00:00Z").getTimezoneOffset()`)
			if gotEast != tc.eastMinutes {
				t.Fatalf("browser UTC offset = %d minutes, want %d for %s", gotEast, tc.eastMinutes, tc.timezone)
			}
			if gotEast == 480 {
				t.Fatalf("browser timezone must differ from service UTC+8")
			}
			replaySessionsLoad(t, ctx, "sessions-raw-days")
			replaySessionsCheckRawDays(t, replaySessionsRender(t, ctx, ""))
		})
	}
}

// TestReplayRawSinceFixedServiceOffset checks that day summaries and
// raw-deleted spans use a non-default fixed service offset.
func TestReplayRawSinceFixedServiceOffset(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-raw-offset")
	snapshot := replaySessionsRender(t, ctx, "")
	replaySessionsCheckRawDayBounds(
		t,
		snapshot,
		time.Date(2026, 9, 18, 5, 0, 0, 0, time.UTC),
		time.Date(2026, 9, 19, 5, 0, 0, 0, time.UTC),
		time.Date(2026, 9, 19, 5, 0, 0, 0, time.UTC),
		time.Date(2026, 9, 19, 20, 0, 0, 0, time.UTC),
		time.Date(2026, 9, 19, 21, 30, 0, 0, time.UTC),
		time.Date(2026, 9, 19, 21, 35, 0, 0, time.UTC),
	)
}

// TestReplayRawSinceDSTServiceOffset checks that day boundaries follow each
// day's service offset across a daylight-saving transition.
func TestReplayRawSinceDSTServiceOffset(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-raw-dst")
	snapshot := replaySessionsRender(t, ctx, "")
	row := replaySessionsRowOf(t, snapshot, "engineer-1")

	type wantDay struct {
		day        string
		start, end time.Time
		requests   string
		tokens     string
		toolCalls  string
		text       string
	}
	wantDays := []wantDay{
		{
			day:       "2026-10-31",
			start:     time.Date(2026, 10, 31, 7, 0, 0, 0, time.UTC),
			end:       time.Date(2026, 11, 1, 7, 0, 0, 0, time.UTC),
			requests:  "11",
			tokens:    "110",
			toolCalls: "2",
			text:      "2026-10-31: requests 11, tokens 110, tool calls 2",
		},
		{
			day:       "2026-11-01",
			start:     time.Date(2026, 11, 1, 7, 0, 0, 0, time.UTC),
			end:       time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC),
			requests:  "22",
			tokens:    "220",
			toolCalls: "3",
			text:      "2026-11-01: requests 22, tokens 220, tool calls 3",
		},
	}
	days := replaySessionsKind(row, "day-summary")
	if len(days) != len(wantDays) {
		t.Fatalf("day summaries = %+v, want %d entries", days, len(wantDays))
	}
	for i, want := range wantDays {
		got := days[i]
		if got.Day != want.day || got.Requests != want.requests ||
			got.Tokens != want.tokens || got.ToolCalls != want.toolCalls {
			t.Errorf("day summary %d = %+v, want %+v", i, got, want)
		}
		if got.Text != want.text {
			t.Errorf("day summary %s text = %q, want %q", want.day, got.Text, want.text)
		}
		if start := replaySessionsParseTime(t, got.Start); !start.Equal(want.start) {
			t.Errorf("day summary %s start = %v, want %v", want.day, start, want.start)
		}
		if end := replaySessionsParseTime(t, got.End); !end.Equal(want.end) {
			t.Errorf("day summary %s end = %v, want %v", want.day, end, want.end)
		}
	}

	deleted := replaySessionsKind(row, "raw-deleted")
	if len(deleted) != 1 {
		t.Fatalf("raw-deleted segments = %d, want 1", len(deleted))
	}
	if got, want := replaySessionsParseTime(t, deleted[0].Start), time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("raw-deleted start = %v, want %v", got, want)
	}
	if got, want := replaySessionsParseTime(t, deleted[0].End), time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("raw-deleted end = %v, want %v", got, want)
	}

	busy := replaySessionsKind(row, "busy")
	if len(busy) != 1 {
		t.Fatalf("busy segments = %d, want 1", len(busy))
	}
	if busy[0].Level != "5" {
		t.Errorf("busy level = %q, want 5", busy[0].Level)
	}
	if got, want := replaySessionsParseTime(t, busy[0].Start), time.Date(2026, 11, 2, 9, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("busy start = %v, want %v", got, want)
	}
	if got, want := replaySessionsParseTime(t, busy[0].End), time.Date(2026, 11, 2, 9, 35, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("busy end = %v, want %v", got, want)
	}

	noTelemetry := replaySessionsKind(row, "no-telemetry")
	if len(noTelemetry) != 23 {
		t.Fatalf("no-telemetry segments = %d, want 23", len(noTelemetry))
	}
	if got, want := replaySessionsParseTime(t, noTelemetry[0].Start), time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("first no-telemetry start = %v, want %v", got, want)
	}
	if got, want := replaySessionsParseTime(t, noTelemetry[0].End), time.Date(2026, 11, 2, 9, 5, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("first no-telemetry end = %v, want %v", got, want)
	}
	last := noTelemetry[len(noTelemetry)-1]
	if got, want := replaySessionsParseTime(t, last.Start), time.Date(2026, 11, 2, 10, 55, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("last no-telemetry start = %v, want %v", got, want)
	}
	if got, want := replaySessionsParseTime(t, last.End), time.Date(2026, 11, 2, 11, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("last no-telemetry end = %v, want %v", got, want)
	}
	if len(row.Elements) != 27 {
		t.Errorf("engineer-1 elements = %d, want 27", len(row.Elements))
	}
	for _, element := range row.Elements {
		switch element.Kind {
		case "day-summary", "raw-deleted", "busy", "no-telemetry":
		default:
			t.Errorf("unexpected element kind %q at [%s,%s)", element.Kind, element.Start, element.End)
		}
	}
}

// TestReplayRawSinceDSTOffsetSampling checks that differing offsets use the
// preceding day's last offset only when the sampled days are adjacent.
func TestReplayRawSinceDSTOffsetSampling(t *testing.T) {
	ctx := openReplaySessionsPage(t)

	t.Run("adjacent sampled days", func(t *testing.T) {
		replaySessionsLoad(t, ctx, "sessions-raw-dst")
		snapshot := replaySessionsRender(t, ctx, "")
		row := replaySessionsRowOf(t, snapshot, "engineer-1")
		days := replaySessionsKind(row, "day-summary")
		if len(days) != 2 || days[1].Day != "2026-11-01" {
			t.Fatalf("day summaries = %+v, want 2026-10-31 and 2026-11-01", days)
		}
		if got, want := replaySessionsParseTime(t, days[1].Start), time.Date(2026, 11, 1, 7, 0, 0, 0, time.UTC); !got.Equal(want) {
			t.Errorf("2026-11-01 day start = %v, want preceding day offset start %v", got, want)
		}
		if got, want := replaySessionsParseTime(t, days[1].End), time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC); !got.Equal(want) {
			t.Errorf("2026-11-01 day end = %v, want %v", got, want)
		}
	})

	t.Run("non-adjacent sampled days", func(t *testing.T) {
		replaySessionsLoad(t, ctx, "sessions-raw-dst-sparse")
		snapshot := replaySessionsRender(t, ctx, "")
		row := replaySessionsRowOf(t, snapshot, "engineer-1")

		days := replaySessionsKind(row, "day-summary")
		if len(days) != 2 {
			t.Fatalf("day summaries = %d, want 2", len(days))
		}
		wantDays := []struct {
			day              string
			start, end       time.Time
			requests, tokens string
			toolCalls        string
		}{
			{
				day:       "2026-10-31",
				start:     time.Date(2026, 10, 31, 7, 0, 0, 0, time.UTC),
				end:       time.Date(2026, 11, 1, 7, 0, 0, 0, time.UTC),
				requests:  "11",
				tokens:    "110",
				toolCalls: "2",
			},
			{
				day:       "2026-11-01",
				start:     time.Date(2026, 11, 1, 7, 0, 0, 0, time.UTC),
				end:       time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC),
				requests:  "22",
				tokens:    "220",
				toolCalls: "3",
			},
		}
		for i, want := range wantDays {
			got := days[i]
			if got.Day != want.day || got.Requests != want.requests ||
				got.Tokens != want.tokens || got.ToolCalls != want.toolCalls {
				t.Errorf("day summary %d = %+v, want %+v", i, got, want)
			}
			if start := replaySessionsParseTime(t, got.Start); !start.Equal(want.start) {
				t.Errorf("day summary %s start = %v, want %v", want.day, start, want.start)
			}
			if end := replaySessionsParseTime(t, got.End); !end.Equal(want.end) {
				t.Errorf("day summary %s end = %v, want %v", want.day, end, want.end)
			}
		}

		deleted := replaySessionsKind(row, "raw-deleted")
		if len(deleted) != 1 {
			t.Fatalf("raw-deleted segments = %d, want 1", len(deleted))
		}
		if got, want := replaySessionsParseTime(t, deleted[0].Start), time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC); !got.Equal(want) {
			t.Errorf("raw-deleted start = %v, want %v", got, want)
		}
		if got, want := replaySessionsParseTime(t, deleted[0].End), time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC); !got.Equal(want) {
			t.Errorf("raw-deleted end = %v, want %v", got, want)
		}

		busy := replaySessionsKind(row, "busy")
		if len(busy) != 1 {
			t.Fatalf("busy segments = %d, want 1", len(busy))
		}
		if got, want := replaySessionsParseTime(t, busy[0].Start), time.Date(2026, 11, 2, 9, 30, 0, 0, time.UTC); !got.Equal(want) {
			t.Errorf("busy start = %v, want %v", got, want)
		}
		if got, want := replaySessionsParseTime(t, busy[0].End), time.Date(2026, 11, 2, 9, 35, 0, 0, time.UTC); !got.Equal(want) {
			t.Errorf("busy end = %v, want %v", got, want)
		}
		if noTelemetry := replaySessionsKind(row, "no-telemetry"); len(noTelemetry) != 23 {
			t.Errorf("no-telemetry segments = %d, want 23", len(noTelemetry))
		}
		if len(row.Elements) != 27 {
			t.Errorf("engineer-1 elements = %d, want 27", len(row.Elements))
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

// TestReplayDetailsFailures checks that detail read failures show the service
// detail or the network fallback and remove previously shown records.
func TestReplayDetailsFailures(t *testing.T) {
	cases := []struct {
		name string
		step map[string]any
		want string
	}{
		{
			name: "server error with detail",
			step: map[string]any{"status": http.StatusInternalServerError, "detail": "telemetry detail unavailable"},
			want: "telemetry detail unavailable",
		},
		{
			name: "unknown session",
			step: map[string]any{"status": http.StatusNotFound, "detail": "unknown session engineer-1"},
			want: "unknown session engineer-1",
		},
		{
			name: "network error",
			step: map[string]any{"networkError": true},
			want: "Cannot reach the service",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := openReplaySessionsPage(t)
			replaySessionsLoad(t, ctx, "sessions-details")
			replaySessionsSetStepSpecs(t, ctx, map[string]any{
				"status": http.StatusOK,
				"body": replaySessionsDetailPage(
					replaySessionsDetailRecord(701, "model-one", "2026-09-19T16:30:10+08:00"),
				),
			})
			replaySessionsRender(t, ctx, "")
			replaySessionsClickBusy(t, ctx, "engineer-1", 0)
			replaySessionsWaitDetailID(t, ctx, "701")
			before := evalValue[replaySessionsSnapshot](t, ctx, `window.__inspectReplaySessions()`)
			if len(before.Details) != 1 {
				t.Fatalf("details before failure = %d, want 1", len(before.Details))
			}

			replaySessionsSetStepSpecs(t, ctx, tc.step)
			replaySessionsClickBusy(t, ctx, "engineer-1", 0)
			replaySessionsWaitDetailError(t, ctx)
			after := evalValue[replaySessionsSnapshot](t, ctx, `window.__inspectReplaySessions()`)
			if after.DetailError != tc.want {
				t.Errorf("detail error = %q, want %q", after.DetailError, tc.want)
			}
			if len(after.Details) != 0 {
				t.Errorf("details after failure = %+v, want none", after.Details)
			}
			if strings.Contains(after.DetailText, "model-one") {
				t.Errorf("details after failure kept old record: %q", after.DetailText)
			}
		})
	}
}

// TestReplayDetailsModelChange checks that rendering a new model clears shown
// details and ignores delayed responses started for the previous model.
func TestReplayDetailsModelChange(t *testing.T) {
	t.Run("shown details are cleared", func(t *testing.T) {
		ctx := openReplaySessionsPage(t)
		replaySessionsLoad(t, ctx, "sessions-details")
		replaySessionsSetStepSpecs(t, ctx, map[string]any{
			"status": http.StatusOK,
			"body": replaySessionsDetailPage(
				replaySessionsDetailRecord(701, "model-one", "2026-09-19T16:30:10+08:00"),
			),
		})
		replaySessionsRender(t, ctx, "")
		replaySessionsClickBusy(t, ctx, "engineer-1", 0)
		replaySessionsWaitDetailID(t, ctx, "701")

		replaySessionsLoad(t, ctx, "sessions-waits")
		after := replaySessionsRender(t, ctx, "")
		if len(after.Details) != 0 || after.DetailText != "" || after.DetailError != "" {
			t.Errorf(
				"details after model change = %+v text %q error %q, want empty",
				after.Details,
				after.DetailText,
				after.DetailError,
			)
		}
	})

	t.Run("filter selection clears shown details", func(t *testing.T) {
		ctx := openReplaySessionsPage(t)
		replaySessionsLoad(t, ctx, "sessions-details")
		replaySessionsSetStepSpecs(t, ctx, map[string]any{
			"status": http.StatusOK,
			"body": replaySessionsDetailPage(
				replaySessionsDetailRecord(701, "model-one", "2026-09-19T16:30:10+08:00"),
			),
		})
		replaySessionsRender(t, ctx, "")
		replaySessionsClickBusy(t, ctx, "engineer-1", 0)
		replaySessionsWaitDetailID(t, ctx, "701")

		after := replaySessionsRender(t, ctx, "engineer-2")
		if len(after.Details) != 0 || after.DetailText != "" || after.DetailError != "" {
			t.Errorf(
				"details after filter change = %+v text %q error %q, want empty",
				after.Details,
				after.DetailText,
				after.DetailError,
			)
		}
	})

	t.Run("delayed success from previous model is ignored", func(t *testing.T) {
		ctx := openReplaySessionsPage(t)
		replaySessionsLoad(t, ctx, "sessions-details")
		replaySessionsSetStepSpecs(t, ctx, map[string]any{
			"gate":   "stale-success",
			"status": http.StatusOK,
			"body": replaySessionsDetailPage(
				replaySessionsDetailRecord(701, "model-one", "2026-09-19T16:30:10+08:00"),
			),
		})
		replaySessionsRender(t, ctx, "")
		replaySessionsClickBusy(t, ctx, "engineer-1", 0)
		replaySessionsWaitRequests(t, ctx, 1)

		replaySessionsLoad(t, ctx, "sessions-waits")
		before := replaySessionsRender(t, ctx, "")
		if len(before.Details) != 0 || before.DetailText != "" || before.DetailError != "" {
			t.Fatalf(
				"details before stale response = %+v text %q error %q, want empty",
				before.Details,
				before.DetailText,
				before.DetailError,
			)
		}
		replaySessionsReleaseGate(t, ctx, "stale-success")
		replaySessionsWait(t, ctx, 100)
		after := evalValue[replaySessionsSnapshot](t, ctx, `window.__inspectReplaySessions()`)
		if len(after.Details) != 0 || after.DetailText != "" || after.DetailError != "" {
			t.Errorf(
				"details after stale response = %+v text %q error %q, want empty",
				after.Details,
				after.DetailText,
				after.DetailError,
			)
		}
	})

	t.Run("delayed error from previous model is ignored", func(t *testing.T) {
		ctx := openReplaySessionsPage(t)
		replaySessionsLoad(t, ctx, "sessions-details")
		replaySessionsSetStepSpecs(t, ctx, map[string]any{
			"gate":   "stale-error",
			"status": http.StatusInternalServerError,
			"detail": "stale failure",
		})
		replaySessionsRender(t, ctx, "")
		replaySessionsClickBusy(t, ctx, "engineer-1", 0)
		replaySessionsWaitRequests(t, ctx, 1)

		replaySessionsLoad(t, ctx, "sessions-waits")
		replaySessionsRender(t, ctx, "")
		replaySessionsReleaseGate(t, ctx, "stale-error")
		replaySessionsWait(t, ctx, 100)
		after := evalValue[replaySessionsSnapshot](t, ctx, `window.__inspectReplaySessions()`)
		if len(after.Details) != 0 || after.DetailText != "" || after.DetailError != "" {
			t.Errorf(
				"details after stale error = %+v text %q error %q, want empty",
				after.Details,
				after.DetailText,
				after.DetailError,
			)
		}
	})
}

// TestReplayDetailsRepeatClick checks that clicking another busy segment
// clears the first list before fetching and keeps only the second list.
func TestReplayDetailsRepeatClick(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-waits")
	replaySessionsSetStepSpecs(t, ctx,
		map[string]any{
			"status": http.StatusOK,
			"body": replaySessionsDetailPage(
				replaySessionsDetailRecord(701, "model-one", "2026-12-17T11:00:10+08:00"),
			),
		},
		map[string]any{
			"gate":   "second",
			"status": http.StatusOK,
			"body": replaySessionsDetailPage(
				replaySessionsDetailRecord(702, "model-two", "2026-12-17T11:10:10+08:00"),
			),
		},
	)
	replaySessionsRender(t, ctx, "")

	replaySessionsClickBusy(t, ctx, "engineer-1", 0)
	replaySessionsWaitDetailID(t, ctx, "701")
	first := evalValue[replaySessionsSnapshot](t, ctx, `window.__inspectReplaySessions()`)
	if len(first.Details) != 1 || first.Details[0].ID != "701" {
		t.Fatalf("first details = %+v, want only record 701", first.Details)
	}
	if first.RequestCount != 1 {
		t.Fatalf("first request count = %d, want 1", first.RequestCount)
	}
	replaySessionsCheckTelemetryRequest(
		t,
		first.Requests[0],
		"engineer-1",
		time.Date(2026, 12, 17, 11, 0, 0, 0, replayTestLoc),
		time.Date(2026, 12, 17, 11, 1, 0, 0, replayTestLoc),
	)

	replaySessionsClickBusy(t, ctx, "engineer-1", 1)
	replaySessionsWaitRequests(t, ctx, 2)
	during := evalValue[replaySessionsSnapshot](t, ctx, `window.__inspectReplaySessions()`)
	if len(during.Details) != 0 || during.DetailText != "" || during.DetailError != "" {
		t.Errorf(
			"details while second read is pending = %+v text %q error %q, want empty",
			during.Details,
			during.DetailText,
			during.DetailError,
		)
	}

	replaySessionsReleaseGate(t, ctx, "second")
	replaySessionsWaitDetailID(t, ctx, "702")
	after := evalValue[replaySessionsSnapshot](t, ctx, `window.__inspectReplaySessions()`)
	if len(after.Details) != 1 || after.Details[0].ID != "702" {
		t.Fatalf("second details = %+v, want only record 702", after.Details)
	}
	if after.Details[0].Fields["model"] != "model-two" {
		t.Errorf("second detail model = %q, want model-two", after.Details[0].Fields["model"])
	}
	if strings.Contains(after.DetailText, "model-one") {
		t.Errorf("second details kept the first record: %q", after.DetailText)
	}
	if after.RequestCount != 2 {
		t.Fatalf("request count = %d, want 2", after.RequestCount)
	}
	replaySessionsCheckTelemetryRequest(
		t,
		after.Requests[1],
		"engineer-1",
		time.Date(2026, 12, 17, 11, 10, 0, 0, replayTestLoc),
		time.Date(2026, 12, 17, 11, 11, 0, 0, replayTestLoc),
	)
}

// TestReplayDetailsResponseClear checks that a detail response replaces
// anything present in the details element when it arrives.
func TestReplayDetailsResponseClear(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-waits")
	replaySessionsSetStepSpecs(t, ctx, map[string]any{
		"gate":   "replace",
		"status": http.StatusOK,
		"body": replaySessionsDetailPage(
			replaySessionsDetailRecord(702, "model-two", "2026-12-17T11:00:10+08:00"),
		),
	})
	replaySessionsRender(t, ctx, "")
	replaySessionsClickBusy(t, ctx, "engineer-1", 0)
	replaySessionsWaitRequests(t, ctx, 1)
	if !evalValue[bool](t, ctx, `(() => {
    const root = document.getElementById("replay-details");
    const node = document.createElement("p");
    node.dataset.recordName = "stale";
    node.dataset.recordId = "999";
    node.textContent = "stale";
    root.append(node);
    return true;
  })()`) {
		t.Fatal("failed to inject a stale detail node")
	}
	replaySessionsReleaseGate(t, ctx, "replace")
	replaySessionsWaitDetailID(t, ctx, "702")
	after := evalValue[replaySessionsSnapshot](t, ctx, `window.__inspectReplaySessions()`)
	if len(after.Details) != 1 || after.Details[0].ID != "702" {
		t.Fatalf("details after response = %+v, want only record 702", after.Details)
	}
}

// TestReplayDetailsOutOfOrder checks that a later click keeps its details when
// an earlier click's response arrives afterwards.
func TestReplayDetailsOutOfOrder(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-waits")
	replaySessionsSetStepSpecs(t, ctx,
		map[string]any{
			"gate":   "first",
			"status": http.StatusOK,
			"body": replaySessionsDetailPage(
				replaySessionsDetailRecord(701, "model-one", "2026-12-17T11:00:10+08:00"),
			),
		},
		map[string]any{
			"status": http.StatusOK,
			"body": replaySessionsDetailPage(
				replaySessionsDetailRecord(702, "model-two", "2026-12-17T11:10:10+08:00"),
			),
		},
	)
	replaySessionsRender(t, ctx, "")

	replaySessionsClickBusy(t, ctx, "engineer-1", 0)
	replaySessionsWaitRequests(t, ctx, 1)
	replaySessionsClickBusy(t, ctx, "engineer-1", 1)
	replaySessionsWaitDetailID(t, ctx, "702")
	before := evalValue[replaySessionsSnapshot](t, ctx, `window.__inspectReplaySessions()`)
	if len(before.Details) != 1 || before.Details[0].ID != "702" {
		t.Fatalf("details before late response = %+v, want only record 702", before.Details)
	}

	replaySessionsReleaseGate(t, ctx, "first")
	replaySessionsWait(t, ctx, 100)
	after := evalValue[replaySessionsSnapshot](t, ctx, `window.__inspectReplaySessions()`)
	if len(after.Details) != 1 || after.Details[0].ID != "702" {
		t.Fatalf("details after late response = %+v, want only record 702", after.Details)
	}
	if after.DetailError != "" || strings.Contains(after.DetailText, "model-one") {
		t.Errorf("late first response changed details: text %q error %q", after.DetailText, after.DetailError)
	}
}

// TestReplayToolResultSuccessParsing checks that tool_result details accept
// boolean and exact "true"/"false" string success values, keep bool semantics,
// and treat missing or invalid values as unknown unless error fields exist.
func TestReplayToolResultSuccessParsing(t *testing.T) {
	ctx := openReplaySessionsPage(t)
	replaySessionsLoad(t, ctx, "sessions-details")

	cases := []struct {
		name  string
		attrs map[string]any
		want  string
	}{
		{name: "string true", attrs: map[string]any{"tool_name": "A", "success": "true"}, want: "success"},
		{name: "string false", attrs: map[string]any{"tool_name": "B", "success": "false"}, want: "failure"},
		{name: "bool true", attrs: map[string]any{"tool_name": "C", "success": true}, want: "success"},
		{name: "bool false", attrs: map[string]any{"tool_name": "D", "success": false}, want: "failure"},
		{name: "missing", attrs: map[string]any{"tool_name": "E"}, want: "unknown"},
		{name: "uppercase", attrs: map[string]any{"tool_name": "F", "success": "TRUE"}, want: "unknown"},
		{name: "whitespace", attrs: map[string]any{"tool_name": "G", "success": " true "}, want: "unknown"},
		{name: "non true false", attrs: map[string]any{"tool_name": "H", "success": "yes"}, want: "unknown"},
		{name: "numeric", attrs: map[string]any{"tool_name": "I", "success": 1}, want: "unknown"},
		{name: "missing with error", attrs: map[string]any{"tool_name": "J", "error": "boom"}, want: "failure"},
		{name: "invalid with error type", attrs: map[string]any{"tool_name": "K", "success": "bogus", "error_type": "timeout"}, want: "failure"},
	}
	records := make([]map[string]any, 0, len(cases))
	base := time.Date(2026, 9, 19, 16, 30, 10, 0, replayTestLoc)
	for i, tc := range cases {
		records = append(records, map[string]any{
			"id":    600 + i,
			"name":  "tool_result",
			"at":    base.Add(time.Duration(i) * time.Second).Format(time.RFC3339),
			"attrs": tc.attrs,
		})
	}
	replaySessionsSetStepSpecs(t, ctx, map[string]any{
		"status": http.StatusOK,
		"body":   replaySessionsDetailPage(records...),
	})
	replaySessionsRender(t, ctx, "")
	replaySessionsClick(t, ctx, `#replay-sessions article.replay-session[data-session="engineer-1"] [data-kind="busy"]`)
	replaySessionsWaitDetails(t, ctx, len(cases))

	snapshot := evalValue[replaySessionsSnapshot](t, ctx, `window.__inspectReplaySessions()`)
	if len(snapshot.Details) != len(cases) {
		t.Fatalf("detail records = %d, want %d: %+v", len(snapshot.Details), len(cases), snapshot.Details)
	}
	for i, tc := range cases {
		got := snapshot.Details[i]
		if got.Fields["result"] != tc.want || got.ResultAttr != tc.want {
			t.Errorf("%s (%s): result = %q attr = %q, want %q", tc.name, got.Name, got.Fields["result"], got.ResultAttr, tc.want)
		}
	}
}
