package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// replayLogPrelude loads the page's stylesheets, the log, model and i18n
// modules into a blank page, adds a log root of the demo's size and installs
// window.__rl. rl.mount(raw, {time, pinned}) builds the model of raw (or
// keeps the last one when raw is null), re-creates the log with the shared ui
// map as the page does for a language switch, and moves it to time. The
// actions record their calls in rl.calls; rl.settled counts the telemetry
// reads that have finished, before the log sees their result, and rl.signals
// holds the abort signal each read was given, in order.
const replayLogPrelude = `(async () => {
  const [log, model, i18n] = await Promise.all([import("/replay/log.js"), import("/replay/model.js"), import("/shared/i18n.js")]);
  for (const href of ["/shared/tokens.css", "/shared/base.css", "/shared/components.css", "/replay/replay.css", "/replay/log.css"]) {
    const link = document.createElement("link");
    link.rel = "stylesheet";
    link.href = href;
    const loaded = new Promise((resolve, reject) => {
      link.addEventListener("load", resolve, { once: true });
      link.addEventListener("error", reject, { once: true });
    });
    document.head.append(link);
    await loaded;
  }
  document.body.className = "rp";
  const root = document.createElement("aside");
  root.id = "log";
  root.className = "panel rp-side";
  root.style.height = "687px";
  root.style.width = "420px";
  document.body.append(root);
  const rl = { log, replayModel: model, i18n, root, ui: new Map(), calls: [], settled: 0, signals: [], view: null, model: null };
  const actions = {};
  for (const name of ["selectRange", "play", "pause", "toggle", "step", "seek", "setSpeed", "setZoom", "setUnitFilter", "pinSession", "revealUnit", "showTelemetry", "showDay"]) {
    actions[name] = (...args) => {
      rl.calls.push({ name, args: JSON.parse(JSON.stringify(args === undefined ? [] : args)) });
    };
  }
  rl.actions = actions;
  rl.mount = (raw, options) => {
    const opts = options || {};
    if (rl.view) {
      rl.view.destroy();
    }
    if (raw) {
      rl.model = model.buildReplay(raw);
    }
    const time = Number.isFinite(opts.time) ? opts.time : rl.model.from;
    rl.view = log.createLog(root, rl.model, {
      ui: rl.ui,
      ctx: { single: true, project: "example/app" },
      actions,
      time,
      pinned: opts.pinned || "",
      fetchTelemetry: (query, after, fetchOptions) => {
        rl.signals.push(fetchOptions && fetchOptions.signal ? fetchOptions.signal : null);
        return model.fetchTelemetry(query, after, fetchOptions).finally(() => {
          rl.settled += 1;
        });
      },
    });
    rl.view.setTime(time);
    return true;
  };
  rl.at = (value) => Date.parse(value);
  window.__rl = rl;
  return true;
})()`

// replayLogSnapshotScript describes what the log region shows: the tabs, the
// filters, the count line, the earlier control and each entry as text.
const replayLogSnapshotScript = `(() => {
  const root = document.getElementById("log");
  const text = (node) => node ? node.textContent.replace(/\s+/g, " ").trim() : "";
  const words = (node) => Array.from(node.childNodes).map((child) => text(child)).filter(Boolean).join(" ");
  const part = (node) => node.classList.contains("rp-item") ? words(node) : text(node);
  const tabs = Array.from(root.querySelectorAll("[role=tab]")).map((tab) => text(tab) + (tab.getAttribute("aria-selected") === "true" ? "*" : ""));
  const select = root.querySelector(".rp-select");
  const earlier = root.querySelector(".rp-earlier");
  return {
    tabs,
    options: select ? Array.from(select.options).map((option) => option.value + "=" + text(option)) : [],
    selected: select ? select.value : "",
    chips: Array.from(root.querySelectorAll(".rp-chips .rp-chip")).map((chip) => words(chip) + (chip.getAttribute("aria-pressed") === "true" ? "*" : "")),
    count: text(root.querySelector(".rp-log-count")),
    empty: text(root.querySelector(".rp-entries > .empty")),
    earlier: earlier && !earlier.hidden ? text(earlier) : "",
    entries: Array.from(root.querySelectorAll(".rp-entry")).map((node) => {
      const time = node.querySelector(".rp-entry-time");
      const head = node.querySelector(".rp-entry-head");
      const body = node.querySelector(".rp-entry-body");
      return {
        key: node.dataset.key || "",
        kind: node.dataset.kind || "",
        open: node.dataset.open || "",
        time: text(time),
        title: time ? time.getAttribute("title") || "" : "",
        head: head ? Array.from(head.children).map(part).join(" | ") : "",
        lines: body ? Array.from(body.children).filter((child) => child !== head && child.tagName !== "UL" && !child.classList.contains("rp-fold")).map(words) : [],
        members: Array.from(node.querySelectorAll(".rp-members li")).map(text),
        href: node.querySelector(".rp-item a.ref")?.getAttribute("href") || "",
      };
    }),
  };
})()`

type replayLogEntry struct {
	Key     string   `json:"key"`
	Kind    string   `json:"kind"`
	Open    string   `json:"open"`
	Time    string   `json:"time"`
	Title   string   `json:"title"`
	Head    string   `json:"head"`
	Lines   []string `json:"lines"`
	Members []string `json:"members"`
	Href    string   `json:"href"`
}

type replayLogSnapshot struct {
	Tabs     []string         `json:"tabs"`
	Options  []string         `json:"options"`
	Selected string           `json:"selected"`
	Chips    []string         `json:"chips"`
	Count    string           `json:"count"`
	Empty    string           `json:"empty"`
	Earlier  string           `json:"earlier"`
	Entries  []replayLogEntry `json:"entries"`
}

func (s replayLogSnapshot) keys() []string {
	out := make([]string, 0, len(s.Entries))
	for _, entry := range s.Entries {
		out = append(out, entry.Key)
	}
	return out
}

func (s replayLogSnapshot) entry(key string) (replayLogEntry, bool) {
	for _, entry := range s.Entries {
		if entry.Key == key {
			return entry, true
		}
	}
	return replayLogEntry{}, false
}

// openReplayLog opens a blank page of the embedded files with the scripted
// data interface and installs the log harness and the model test builders.
func openReplayLog(t *testing.T, opts ...replayPageOption) *replayPage {
	t.Helper()
	p := openReplayPage(t, "/", opts...)
	if _, err := chromedp.Run(p.ctx, chromedp.EmulateViewport(1440, 900)); err != nil {
		t.Fatalf("set viewport: %v", err)
	}
	if !replayEval[bool](t, p.ctx, replayLogPrelude) {
		t.Fatal("install the log harness")
	}
	if !replayEval[bool](t, p.ctx, replayModelPrelude) {
		t.Fatal("install the model builders")
	}
	return p
}

// logRun evaluates body as an async function with rl (the log harness), fx
// (the model builders) and input (value encoded as JSON) in scope.
func logRun[T any](t *testing.T, p *replayPage, input any, body string) T {
	t.Helper()
	encoded, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("encode input: %v", err)
	}
	return replayEval[T](t, p.ctx, fmt.Sprintf(`(async () => {
		const rl = window.__rl;
		const fx = window.__fx;
		const input = %s;
		%s
	})()`, encoded, body))
}

func replayLogMount(t *testing.T, p *replayPage, doc any, at string) {
	t.Helper()
	logRun[bool](t, p, map[string]any{"doc": doc, "at": at}, `return rl.mount(input.doc, { time: input.at ? rl.at(input.at) : undefined });`)
}

func replayLogSeek(t *testing.T, p *replayPage, at string) {
	t.Helper()
	logRun[bool](t, p, at, `rl.view.setTime(rl.at(input)); return true;`)
}

func replayLogState(t *testing.T, p *replayPage) replayLogSnapshot {
	t.Helper()
	return replayEval[replayLogSnapshot](t, p.ctx, replayLogSnapshotScript)
}

// replayLogMouseClick clicks the middle of the element matching selector
// with the mouse, as a user does, which also moves focus to it.
func replayLogMouseClick(t *testing.T, p *replayPage, selector string) {
	t.Helper()
	point := replayEval[struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}](t, p.ctx, fmt.Sprintf(`(() => {
		const node = document.querySelector(%s);
		if (!node) return { x: 0, y: 0 };
		node.scrollIntoView({ block: "center" });
		const box = node.getBoundingClientRect();
		const x = box.left + box.width / 2;
		const y = box.top + box.height / 2;
		const hit = document.elementFromPoint(x, y);
		return hit && node.contains(hit) ? { x, y } : { x: 0, y: 0 };
	})()`, replayJS(selector)))
	if point.X <= 0 || point.Y <= 0 {
		t.Fatalf("%s is not clickable in the viewport", selector)
	}
	if _, err := chromedp.Run(p.ctx, chromedp.MouseClickXY(point.X, point.Y)); err != nil {
		t.Fatalf("mouse click on %s: %v", selector, err)
	}
}

type replayLogCall struct {
	Name string `json:"name"`
	Args []any  `json:"args"`
}

func replayLogCalls(t *testing.T, p *replayPage) []replayLogCall {
	t.Helper()
	return logRun[[]replayLogCall](t, p, nil, `const calls = rl.calls.slice(); rl.calls.length = 0; return calls;`)
}

const replayLogSampleEnd = "2026-12-17T18:00:00Z"

// TestReplayLogEntries checks the log at the end of the sample day: the 46
// entries newest first, what each kind shows (who, what, which item, reason,
// cause or "No registered cause", the backfilled marks, waits, questions,
// decisions and folded anomalies), the counts, and the short times with the
// full time in the tooltip.
func TestReplayLogEntries(t *testing.T) {
	t.Parallel()
	p := openReplayLog(t)
	replayLogMount(t, p, replayTestdata(t, "log-sample"), "")
	start := replayLogState(t, p)
	if len(start.Entries) != 0 || start.Empty != "Nothing has happened yet at this point. Play, or move the playhead." {
		t.Errorf("log at the start = %d entries, empty %q", len(start.Entries), start.Empty)
	}
	if start.Count != "0 of 46 so far" || start.Earlier != "" {
		t.Errorf("count at the start = %q, earlier %q", start.Count, start.Earlier)
	}
	if !slices.Equal(start.Tabs, []string{"Log*", "Telemetry"}) {
		t.Errorf("tabs = %q", start.Tabs)
	}
	if want := []string{"=All sessions", "architect-a=architect-a", "engineer-1=engineer-1", "engineer-2=engineer-2"}; !slices.Equal(start.Options, want) || start.Selected != "" {
		t.Errorf("session filter = %q (%q), want %q", start.Options, start.Selected, want)
	}
	if want := []string{"Events 31*", "Waits 6*", "Questions and decisions 4*", "Anomalies 5*"}; !slices.Equal(start.Chips, want) {
		t.Errorf("kind chips = %q, want %q", start.Chips, want)
	}

	replayLogSeek(t, p, replayLogSampleEnd)
	end := replayLogState(t, p)
	if len(end.Entries) != 46 || end.Count != "46 of 46 so far" || end.Empty != "" {
		t.Fatalf("log at the end = %d entries, count %q, empty %q", len(end.Entries), end.Count, end.Empty)
	}
	keys := end.keys()
	if want := []string{"anomaly:cleared:2", "event::130", "event::131", "anomaly:raised:2", "event::129", "event::128"}; !slices.Equal(keys[:6], want) {
		t.Errorf("newest entries = %q, want %q", keys[:6], want)
	}
	if keys[len(keys)-1] != "event::101" {
		t.Errorf("oldest entry = %q, want event::101", keys[len(keys)-1])
	}
	for i := 1; i < len(end.Entries); i++ {
		if end.Entries[i].Time > end.Entries[i-1].Time {
			t.Errorf("entry %d at %s is above an older one at %s", i, end.Entries[i-1].Time, end.Entries[i].Time)
		}
	}
	// Same instant: the event before the wait, wait 1 before wait 2, newest first.
	if i, j := slices.Index(keys, "wait:start:2"), slices.Index(keys, "wait:end:1"); i < 0 || j != i+1 {
		t.Errorf("entries at 11:00 = %d, %d, want wait 2's start right above wait 1's end", i, j)
	}
	if i, j := slices.Index(keys, "wait:start:3"), slices.Index(keys, "event::115"); i < 0 || j != i+1 {
		t.Errorf("entries at 13:00 = %d, %d, want the wait right above the event", i, j)
	}

	want := []replayLogEntry{
		{
			Key: "anomaly:cleared:2", Time: "17:40:00", Head: "for | architect-a | Anomaly cleared | waiting longer than the time limit",
			Lines: []string{"Unit 15 has waited for review longer than the time limit."},
		},
		{
			Key: "event::130", Time: "17:40:00", Head: "architect-a | Approved | #15 Token usage by class",
			Lines: []string{"Matches the plan.", "No registered cause"}, Href: "https://github.com/example/app/issues/15",
		},
		{
			Key: "event::131", Time: "17:30:00", Head: "engineer-2 | In progress | backfilled | #19 Deploy to the test environment",
			Lines: []string{"Deploy script prepared.", "No registered cause"}, Href: "https://github.com/example/app/issues/19",
		},
		{
			Key: "anomaly:raised:2", Time: "16:55:00", Head: "for | architect-a | Anomaly raised ×3 | waiting longer than the time limit, overdue ×2",
			Lines: []string{}, Members: []string{
				"Unit 15 has waited for review longer than the time limit.",
				"Unit 13 has been in progress longer than the time limit.",
				"Unit 18 has been in progress longer than the time limit.",
			},
		},
		{
			Key: "event::129", Time: "16:55:00", Head: "architect-a | Withdrawn | #16 Legacy chart cleanup",
			Lines: []string{"Superseded by unit 18.", "Cause: Decision 3: Withdraw unit 16?; Pending 1: Keep the legacy chart?; Wait 7: machine load, Two runs use all cores.; Wait 8: unknown"}, Href: "https://github.com/example/app/issues/16",
		},
		{
			Key: "event::128", Time: "14:40:00", Head: "engineer-1 | Submitted | backfilled | #15 Token usage by class",
			Lines: []string{"All four classes ranked; data table added.", "No registered cause"}, Href: "https://github.com/example/app/issues/15",
		},
		{
			Key: "event::126", Time: "14:28:00", Head: "service | Landed | #17 Statistics trend chart",
			Lines: []string{"No reason recorded", "Cause: #17 Boarded"}, Href: "https://github.com/example/app/issues/17",
		},
		{
			Key: "anomaly:cleared:1", Time: "14:05:00", Head: "for | engineer-1 | Anomaly cleared | issue left open",
			Lines: []string{"Issue example/app#41 is still open after Unit 14 landed."},
		},
		{
			Key: "event::123", Time: "13:55:00", Head: "engineer-2 | Completed | work item Draw the daily line",
			Lines: []string{"Daily line drawn.", "No registered cause"},
		},
		{
			Key: "anomaly:dismissed:1", Time: "13:50:00", Head: "for | engineer-1 | Anomaly dismissed | issue left open",
			Lines: []string{"Reason: Issue #41 stays open until the follow-up unit lands.", "Issue example/app#41 is still open after Unit 14 landed."},
		},
		{
			Key: "wait:start:3", Time: "13:00:00", Head: "engineer-1 | Wait started | work item Rank the four token classes",
			Lines: []string{"Waiting for an answer from architect-a", "Which percentile should the phase chart show?"},
		},
		{
			Key: "event::115", Time: "13:00:00", Head: "service | Unboarded | #14 Statistics empty states",
			Lines: []string{"Required check e2e failed on the merge segment.", "Cause: #14 Boarded"}, Href: "https://github.com/example/app/issues/14",
		},
		{
			Key: "decision::2", Time: "12:30:00", Head: "architect-a | User decision",
			Lines: []string{"Should withdrawn units count as finished?: No"},
		},
		{
			Key: "pending:resolve:1", Time: "12:10:00", Head: "architect-a | Resolved | #19 Deploy to the test environment",
			Lines: []string{"The user chose to deploy after 18:00."}, Href: "https://github.com/example/app/issues/19",
		},
		{
			Key: "pending:raise:1", Time: "12:00:00", Head: "architect-a | Needs the user | #19 Deploy to the test environment",
			Lines: []string{"Deploy to the test environment?"}, Href: "https://github.com/example/app/issues/19",
		},
		{
			Key: "wait:end:2", Time: "11:26:00", Head: "engineer-1 | Wait ended | #15 Token usage by class",
			Lines: []string{"Waiting for machine load", "Two end-to-end test runs use all cores."}, Href: "https://github.com/example/app/issues/15",
		},
		{
			Key: "event::106", Time: "11:25:00", Head: "engineer-1 | In progress | #12 Embed web files",
			Lines: []string{"Rework after the return.", "Cause: #12 Returned"}, Href: "https://github.com/example/app/issues/12",
		},
		{
			Key: "wait:end:1", Time: "11:00:00", Head: "engineer-2 | Wait ended | #16 Legacy chart cleanup",
			Lines: []string{"Waiting because of a conflict with #12", "Both units change webfs.go."}, Href: "https://github.com/example/app/issues/16",
		},
		{
			Key: "decision::1", Time: "10:20:00", Head: "architect-a | Agent decision | #17 Statistics trend chart",
			Lines: []string{"What should the trend chart be drawn with?: Inline SVG", "Reason: The page may not load external resources, and SVG stays readable by assistive technology."},
			Href:  "https://github.com/example/app/issues/17",
		},
	}
	for _, w := range want {
		got, ok := end.entry(w.Key)
		if !ok {
			t.Errorf("entry %s missing", w.Key)
			continue
		}
		if got.Time != w.Time || got.Head != w.Head || !slices.Equal(got.Lines, w.Lines) || !slices.Equal(got.Members, w.Members) || got.Href != w.Href {
			t.Errorf("entry %s = %+v\nwant %+v", w.Key, got, w)
		}
	}
	if got, _ := end.entry("event::130"); got.Title != "2026-12-17 17:40:00 UTC+00:00: move the playhead here" {
		t.Errorf("time tooltip = %q", got.Title)
	}
	backfilled := 0
	for _, entry := range end.Entries {
		if strings.Contains(entry.Head, "| backfilled |") {
			backfilled++
		}
	}
	if backfilled != 2 {
		t.Errorf("backfilled entries = %d, want 2", backfilled)
	}

	// Across days the times carry the date.
	doc := replayTestdata(t, "log-sample")
	doc["from"] = "2026-12-16T10:00:00.000Z"
	replayLogMount(t, p, doc, replayLogSampleEnd)
	multi := replayLogState(t, p)
	if got := multi.Entries[len(multi.Entries)-1]; got.Key != "event::101" || got.Time != "12-17 10:05:00" {
		t.Errorf("oldest entry over two days = %s at %q, want 12-17 10:05:00", got.Key, got.Time)
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

// TestReplayLogFilters checks the session filter (only the chosen session's
// entries, service entries only under all sessions, the timeline told through
// pinSession), the four kind chips with their counts, and that entryTimes
// follows the filters.
func TestReplayLogFilters(t *testing.T) {
	t.Parallel()
	p := openReplayLog(t)
	replayLogMount(t, p, replayTestdata(t, "log-sample"), replayLogSampleEnd)
	replayLogCalls(t, p)
	choose := func(value string) {
		t.Helper()
		logRun[bool](t, p, value, `
			const select = rl.root.querySelector(".rp-select");
			select.value = input;
			select.dispatchEvent(new Event("change", { bubbles: true }));
			return true;`)
	}
	choose("engineer-2")
	got := replayLogState(t, p)
	if want := []string{"event::131", "event::127", "event::125", "event::123", "event::122", "wait:end:1", "wait:start:1", "event::101"}; !slices.Equal(got.keys(), want) {
		t.Errorf("engineer-2's entries = %q, want %q", got.keys(), want)
	}
	if got.Count != "8 of 8 so far" || got.Selected != "engineer-2" {
		t.Errorf("count %q selected %q", got.Count, got.Selected)
	}
	if want := []string{"Events 6*", "Waits 2*", "Questions and decisions 0*", "Anomalies 0*"}; !slices.Equal(got.Chips, want) {
		t.Errorf("chips for engineer-2 = %q, want %q", got.Chips, want)
	}
	if calls := replayLogCalls(t, p); len(calls) != 1 || calls[0].Name != "pinSession" || !jsonEqual(calls[0].Args, []any{"engineer-2"}) {
		t.Errorf("calls after choosing a session = %+v, want pinSession(engineer-2)", calls)
	}
	choose("engineer-1")
	for _, entry := range replayLogState(t, p).Entries {
		if strings.HasPrefix(entry.Head, "service |") {
			t.Errorf("service entry %s listed for engineer-1", entry.Key)
		}
	}
	choose("")
	got = replayLogState(t, p)
	if len(got.Entries) != 46 {
		t.Errorf("entries for all sessions = %d, want 46", len(got.Entries))
	}
	if calls := replayLogCalls(t, p); len(calls) != 2 || !jsonEqual(calls[1].Args, []any{""}) {
		t.Errorf("calls = %+v, want pinSession for engineer-1 and for all", calls)
	}

	p.click(t, `#log .rp-chip[data-kind="anomaly"]`)
	got = replayLogState(t, p)
	if len(got.Entries) != 41 || got.Count != "41 of 41 so far" || got.Chips[3] != "Anomalies 5" {
		t.Errorf("without anomalies: %d entries, count %q, chips %q", len(got.Entries), got.Count, got.Chips)
	}
	times := logRun[[]float64](t, p, nil, `return rl.view.entryTimes();`)
	if len(times) != 41 || !slices.IsSorted(times) {
		t.Errorf("entryTimes without anomalies = %d times, sorted %v", len(times), slices.IsSorted(times))
	}
	p.click(t, `#log .rp-chip[data-kind="wait"]`)
	p.click(t, `#log .rp-chip[data-kind="event"]`)
	p.click(t, `#log .rp-chip[data-kind="decision"]`)
	if got := replayLogState(t, p); got.Empty != "Nothing in this range matches the filters." || got.Count != "0 of 0 so far" {
		t.Errorf("with every kind off: empty %q count %q", got.Empty, got.Count)
	}
	if n := logRun[int](t, p, nil, `return rl.view.entryTimes().length;`); n != 0 {
		t.Errorf("entryTimes with every kind off = %d", n)
	}
	p.click(t, `#log .rp-chip[data-kind="event"]`)
	if got := replayLogState(t, p); len(got.Entries) != 31 {
		t.Errorf("events only = %d entries, want 31", len(got.Entries))
	}

	logRun[bool](t, p, nil, `rl.view.pinSession("engineer-2"); return true;`)
	if got := replayLogState(t, p); got.Selected != "engineer-2" || len(got.Entries) != 6 {
		t.Errorf("after pinSession: selected %q, %d entries", got.Selected, len(got.Entries))
	}
	if calls := replayLogCalls(t, p); len(calls) != 0 {
		t.Errorf("pinSession from the page called back %+v", calls)
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

// TestReplayLogPlayheadAndPaging checks that the log lists at most the 120
// entries before the playhead, that "Show earlier entries" adds 120 at a time,
// that moving the playhead keeps the entries that stay and the keyboard focus
// on them, and that playing adds only the new entries.
func TestReplayLogPlayheadAndPaging(t *testing.T) {
	t.Parallel()
	p := openReplayLog(t)
	logRun[bool](t, p, nil, `
		const unit = fx.unit(7);
		const events = [];
		for (let i = 0; i < 300; i += 1) {
			const at = new Date(Date.parse("2026-12-17T10:00:00Z") + (i + 1) * 60000).toISOString();
			events.push(fx.event(at, "engineer-1", unit, i % 2 ? "submitted" : "started", { id: i + 1, reason: "Step " + (i + 1) }));
		}
		return rl.mount(fx.doc({ items: [unit], events }), { time: rl.at("2026-12-17T18:00:00Z") });`)
	got := replayLogState(t, p)
	if len(got.Entries) != 120 || got.Count != "300 of 300 so far" || got.Earlier != "Show earlier entries" {
		t.Fatalf("at the end: %d entries, count %q, earlier %q", len(got.Entries), got.Count, got.Earlier)
	}
	if got.Entries[0].Key != "event::300" || got.Entries[119].Key != "event::181" {
		t.Errorf("window = %s..%s, want event::300..event::181", got.Entries[0].Key, got.Entries[119].Key)
	}
	p.click(t, "#log .rp-earlier")
	if got := replayLogState(t, p); len(got.Entries) != 240 || got.Entries[239].Key != "event::61" || got.Earlier == "" {
		t.Errorf("after one earlier page: %d entries ending %s, earlier %q", len(got.Entries), got.Entries[len(got.Entries)-1].Key, got.Earlier)
	}
	p.click(t, "#log .rp-earlier")
	if got := replayLogState(t, p); len(got.Entries) != 300 || got.Earlier != "" {
		t.Errorf("after two earlier pages: %d entries, earlier %q", len(got.Entries), got.Earlier)
	}

	// Focus an entry's time, move the playhead to it: the entry and its node stay.
	logRun[bool](t, p, nil, `
		const node = rl.root.querySelector('.rp-entry[data-key="event::150"]');
		node.__kept = true;
		node.querySelector(".rp-entry-time").focus();
		rl.view.setTime(rl.at("2026-12-17T12:30:00Z"));
		return true;`)
	kept := logRun[map[string]any](t, p, nil, `
		const node = rl.root.querySelector('.rp-entry[data-key="event::150"]');
		return { kept: Boolean(node && node.__kept), focused: document.activeElement === (node && node.querySelector(".rp-entry-time")), top: rl.root.querySelector(".rp-entry").dataset.key, count: rl.root.querySelectorAll(".rp-entry").length };`)
	if kept["kept"] != true || kept["focused"] != true || kept["top"] != "event::150" || kept["count"] != float64(150) {
		t.Errorf("after moving the playhead back to the focused entry: %v", kept)
	}

	// Playing on adds the new entries on top and keeps the others.
	logRun[bool](t, p, nil, `
		for (const node of rl.root.querySelectorAll(".rp-entry")) node.__old = true;
		rl.view.setTime(rl.at("2026-12-17T12:33:00Z"));
		return true;`)
	played := logRun[map[string]any](t, p, nil, `
		const nodes = Array.from(rl.root.querySelectorAll(".rp-entry"));
		return { keys: nodes.slice(0, 4).map((node) => node.dataset.key), fresh: nodes.filter((node) => !node.__old).length, count: nodes.length };`)
	if !jsonEqual(played["keys"], []string{"event::153", "event::152", "event::151", "event::150"}) || played["fresh"] != float64(3) || played["count"] != float64(153) {
		t.Errorf("after playing three minutes: %v", played)
	}

	// The earlier pages are dropped when the filter changes.
	p.click(t, `#log .rp-chip[data-kind="wait"]`)
	if got := replayLogState(t, p); len(got.Entries) != 120 || got.Earlier == "" {
		t.Errorf("after a filter change: %d entries, earlier %q", len(got.Entries), got.Earlier)
	}
	p.assertClean(t)
}

// TestReplayLogEntryActions checks that an entry's time moves the playhead
// there and reveals the unit's lane, and that clicking an entry's text opens
// and closes it, while the folded anomalies stay in the accessibility tree.
func TestReplayLogEntryActions(t *testing.T) {
	t.Parallel()
	p := openReplayLog(t)
	replayLogMount(t, p, replayTestdata(t, "log-sample"), replayLogSampleEnd)
	replayLogCalls(t, p)
	p.click(t, `#log .rp-entry[data-key="event::101"] .rp-entry-time`)
	calls := replayLogCalls(t, p)
	at := float64(time.Date(2026, 12, 17, 10, 5, 0, 0, time.UTC).UnixMilli())
	if len(calls) != 2 || calls[0].Name != "seek" || !jsonEqual(calls[0].Args, []any{at, map[string]any{"follow": true}}) ||
		calls[1].Name != "revealUnit" || !jsonEqual(calls[1].Args, []any{"17"}) {
		t.Errorf("calls after clicking a unit entry's time = %+v", calls)
	}
	p.click(t, `#log .rp-entry[data-key="anomaly:raised:2"] .rp-entry-time`)
	if calls := replayLogCalls(t, p); len(calls) != 1 || calls[0].Name != "seek" {
		t.Errorf("calls after clicking an anomaly's time = %+v, want only seek", calls)
	}

	members := `(() => {
		const list = document.querySelector('#log .rp-entry[data-key="anomaly:raised:2"] .rp-members');
		const box = list.getBoundingClientRect();
		return { open: list.closest(".rp-entry").dataset.open, height: box.height, display: getComputedStyle(list).display };
	})()`
	type membersView struct {
		Open    string  `json:"open"`
		Height  float64 `json:"height"`
		Display string  `json:"display"`
	}
	closed := replayEval[membersView](t, p.ctx, members)
	if closed.Open != "false" || closed.Height > 1 || closed.Display == "none" {
		t.Errorf("closed members = %+v, want visually hidden but displayed", closed)
	}
	p.click(t, `#log .rp-entry[data-key="anomaly:raised:2"] .rp-entry-body`)
	if open := replayEval[membersView](t, p.ctx, members); open.Open != "true" || open.Height < 40 {
		t.Errorf("open members = %+v", open)
	}
	p.click(t, `#log .rp-entry[data-key="anomaly:raised:2"] .rp-entry-body`)
	if again := replayEval[membersView](t, p.ctx, members); again.Open != "false" || again.Height > 1 {
		t.Errorf("closed again = %+v", again)
	}
	// A click on the time leaves the entry as it is; keyboard focus shows it in full.
	replayLogMouseClick(t, p, `#log .rp-entry[data-key="anomaly:raised:2"] .rp-entry-time`)
	if clicked := replayEval[membersView](t, p.ctx, members); clicked.Height > 1 {
		t.Errorf("members after clicking the time = %+v, want hidden", clicked)
	}
	replayLogCalls(t, p)
	replayEval[bool](t, p.ctx, `(document.querySelector('#log .rp-entry[data-key="event::131"] a.ref').focus(), true)`)
	p.key(t, kb.Tab)
	if focused := replayEval[string](t, p.ctx, `document.activeElement.closest(".rp-entry")?.dataset.key || ""`); focused != "anomaly:raised:2" {
		t.Fatalf("focus after Tab = %q, want the anomaly entry's time", focused)
	}
	if focused := replayEval[membersView](t, p.ctx, members); focused.Height < 40 {
		t.Errorf("members of the entry focused from the keyboard = %+v, want shown", focused)
	}
	if calls := replayLogCalls(t, p); len(calls) != 0 {
		t.Errorf("opening an entry called %+v", calls)
	}
	p.assertClean(t)
}

// replayCorrectionsScript describes the corrections of each decision entry:
// the Corrected mark and its tooltip, the toggle with its name, state and the
// list it controls, whether that list is shown at all (a hidden list is out
// of the accessibility tree too) and its lines.
const replayCorrectionsScript = `(() => {
	const text = (node) => node.textContent.replace(/\s+/g, " ").trim();
	const out = {};
	for (const entry of document.querySelectorAll('#log .rp-entry[data-kind="decision"]')) {
		const tag = Array.from(entry.querySelectorAll(".rp-entry-head .tag")).find((node) => text(node) === "Corrected" || text(node) === "更正过");
		const toggle = entry.querySelector(".rp-corrections-toggle");
		const list = toggle ? document.getElementById(toggle.getAttribute("aria-controls")) : entry.querySelector(".rp-corrections");
		out[entry.dataset.key] = {
			tag: tag ? text(tag) : "",
			title: tag ? tag.getAttribute("title") || "" : "",
			toggle: toggle ? text(toggle) : "",
			expanded: toggle ? toggle.getAttribute("aria-expanded") || "" : "",
			inEntry: Boolean(list && entry.contains(list)),
			shown: Boolean(list && !list.hidden && getComputedStyle(list).display !== "none" && list.getBoundingClientRect().height > 8),
			lines: list ? Array.from(list.querySelectorAll("li")).map((node) => Array.from(node.children).map(text).join(" ")) : [],
			open: entry.dataset.open,
		};
	}
	return out;
})()`

type replayCorrectionsView struct {
	Tag      string   `json:"tag"`
	Title    string   `json:"title"`
	Toggle   string   `json:"toggle"`
	Expanded string   `json:"expanded"`
	InEntry  bool     `json:"inEntry"`
	Shown    bool     `json:"shown"`
	Lines    []string `json:"lines"`
	Open     string   `json:"open"`
}

// TestReplayLogCorrections checks a corrected decision: the Corrected mark as
// soon as the decision has a correction, also one after the playhead or after
// the range, and the corrections behind a toggle of their own that says how
// many there are and carries aria-expanded. Closed, the list is hidden from
// sight and from screen readers; the toggle works by pointer and keyboard,
// moves no playhead, and neither opening the entry, focusing it nor moving
// the playhead opens it. Its state survives the entry leaving the log and a
// language switch.
func TestReplayLogCorrections(t *testing.T) {
	t.Parallel()
	p := openReplayLog(t)
	logRun[bool](t, p, nil, `
		const doc = fx.doc({ decisions: [
			{ id: 5, source: "user", question: "Deploy today?", options: [], choice: "Tomorrow", reason: "", undo: "", by: "architect-a", at: fx.at("11:00"), item: null,
				corrections: [
					{ at: fx.at("12:30"), by: "architect-b", why: "The user changed the day.", before: { choice: "Today", question: "Deploy now?" } },
					{ at: fx.at("12:00"), by: "architect-a", why: "", before: { choice: "Now" } },
				] },
			{ id: 6, source: "session", question: "", options: [], choice: "Merge the two units", reason: "", undo: "", by: "architect-a", at: fx.at("11:10"), item: null,
				corrections: [{ at: "2026-12-18T09:00:00Z", by: "architect-a", why: "Reverted the next morning.", before: { choice: "Keep them apart" } }] },
			{ id: 7, source: "session", question: "", options: [], choice: "Ship", reason: "", undo: "", by: "architect-a", at: fx.at("11:20"), item: null, corrections: [] },
		] });
		return rl.mount(doc, { time: rl.at("2026-12-17T11:30:00Z") });`)
	read := func() map[string]replayCorrectionsView {
		t.Helper()
		return replayEval[map[string]replayCorrectionsView](t, p.ctx, replayCorrectionsScript)
	}
	got := read()
	five := replayCorrectionsView{
		Tag: "Corrected", Title: "Corrected 2026-12-17 12:30:00 UTC+00:00", Toggle: "2 corrections", Expanded: "false", InEntry: true, Shown: false, Open: "false",
		Lines: []string{
			"Corrected 2026-12-17 12:00:00 UTC+00:00 by architect-a Choice before: Now",
			"Corrected 2026-12-17 12:30:00 UTC+00:00 by architect-b: The user changed the day. Question before: Deploy now? Choice before: Today",
		},
	}
	six := replayCorrectionsView{
		Tag: "Corrected", Title: "Corrected 2026-12-18 09:00:00 UTC+00:00", Toggle: "1 correction", Expanded: "false", InEntry: true, Shown: false, Open: "false",
		Lines: []string{"Corrected 2026-12-18 09:00:00 UTC+00:00 by architect-a: Reverted the next morning. Choice before: Keep them apart"},
	}
	same := func(a, b replayCorrectionsView) bool {
		return a.Tag == b.Tag && a.Title == b.Title && a.Toggle == b.Toggle && a.Expanded == b.Expanded && a.InEntry == b.InEntry && a.Shown == b.Shown &&
			a.Open == b.Open && slices.Equal(a.Lines, b.Lines)
	}
	// Both corrections of decision 5 are after the playhead; decision 6's is
	// after the range.
	if !same(got["decision::5"], five) {
		t.Errorf("decision 5 at first = %+v\nwant %+v", got["decision::5"], five)
	}
	if !same(got["decision::6"], six) {
		t.Errorf("decision 6 at first = %+v\nwant %+v", got["decision::6"], six)
	}
	if seven := got["decision::7"]; seven.Tag != "" || seven.Toggle != "" || len(seven.Lines) != 0 {
		t.Errorf("decision 7 without corrections = %+v, want no mark and no toggle", seven)
	}
	if hidden := replayEval[bool](t, p.ctx, `document.querySelector('#log .rp-entry[data-key="decision::5"] .rp-corrections').hidden`); !hidden {
		t.Error("closed corrections are not hidden, so screen readers still read them")
	}

	replayLogMouseClick(t, p, `#log .rp-entry[data-key="decision::5"] .rp-corrections-toggle`)
	got = read()
	if five := got["decision::5"]; five.Expanded != "true" || !five.Shown || five.Open != "false" {
		t.Errorf("decision 5 after a click on its toggle = %+v, want the corrections shown and the entry itself left closed", five)
	}
	if focused := replayEval[string](t, p.ctx, `document.activeElement.className`); !strings.Contains(focused, "rp-corrections-toggle") {
		t.Errorf("focus after the click = %q, want the toggle", focused)
	}
	replayLogMouseClick(t, p, `#log .rp-entry[data-key="decision::5"] .rp-corrections-toggle`)
	if five := read()["decision::5"]; five.Expanded != "false" || five.Shown {
		t.Errorf("decision 5 after a second click = %+v, want closed", five)
	}
	if calls := replayLogCalls(t, p); len(calls) != 0 {
		t.Errorf("the toggle called %+v, want no playhead move", calls)
	}

	replayLogMouseClick(t, p, `#log .rp-entry[data-key="decision::5"] .rp-entry-body > p`)
	if five := read()["decision::5"]; five.Open != "true" || five.Shown {
		t.Errorf("decision 5 opened by its text = %+v, want the entry open and the corrections still closed", five)
	}
	replayEval[bool](t, p.ctx, `(document.querySelector('#log .rp-chips .rp-chip:last-child').focus(), true)`)
	p.key(t, kb.Tab)
	if focused := replayEval[string](t, p.ctx, `document.activeElement.closest(".rp-entry")?.dataset.key || ""`); focused != "decision::7" {
		t.Fatalf("focus after Tab = %q, want the newest entry", focused)
	}
	replayEval[bool](t, p.ctx, `(document.querySelector('#log .rp-entry[data-key="decision::6"] .rp-entry-time').focus(), true)`)
	if six := read()["decision::6"]; six.Shown {
		t.Errorf("decision 6 with its entry focused = %+v, want the corrections closed", six)
	}
	p.key(t, kb.Tab)
	if focused := replayEval[string](t, p.ctx, `document.activeElement.className`); !strings.Contains(focused, "rp-corrections-toggle") {
		t.Fatalf("focus after Tab from the entry's time = %q, want its corrections toggle", focused)
	}
	p.key(t, kb.Enter)
	if six := read()["decision::6"]; six.Expanded != "true" || !six.Shown {
		t.Errorf("decision 6 after Enter = %+v, want open", six)
	}
	p.key(t, " ")
	if six := read()["decision::6"]; six.Expanded != "false" || six.Shown {
		t.Errorf("decision 6 after Space = %+v, want closed", six)
	}
	p.key(t, kb.Enter)

	replayLogSeek(t, p, "2026-12-17T10:30:00Z")
	if left := read(); len(left) != 0 {
		t.Errorf("decisions listed at 10:30 = %v, want none", left)
	}
	replayLogSeek(t, p, "2026-12-17T18:00:00Z")
	got = read()
	if got["decision::6"].Expanded != "true" || !got["decision::6"].Shown || got["decision::5"].Shown {
		t.Errorf("after the playhead moved away and back: 5 %+v, 6 %+v, want only 6 open", got["decision::5"], got["decision::6"])
	}
	if calls := replayLogCalls(t, p); len(calls) != 0 {
		t.Errorf("keyboard use of the toggle called %+v", calls)
	}

	logRun[bool](t, p, nil, `rl.i18n.setLocale("zh"); return rl.mount(null, { time: rl.at("2026-12-17T18:00:00Z") });`)
	got = read()
	logRun[bool](t, p, nil, `rl.i18n.setLocale("en"); localStorage.removeItem("devflow.dashboard.locale"); return true;`)
	if got["decision::6"].Toggle != "1 次更正" || got["decision::6"].Expanded != "true" || !got["decision::6"].Shown ||
		got["decision::5"].Toggle != "2 次更正" || got["decision::5"].Shown {
		t.Errorf("in Chinese: 5 %+v, 6 %+v, want the toggles translated and only 6 still open", got["decision::5"], got["decision::6"])
	}
	p.assertClean(t)
}

type replayTelemetryView struct {
	Tabs      []string `json:"tabs"`
	Panel     string   `json:"panel"`
	Head      string   `json:"head"`
	HeadTitle string   `json:"headTitle"`
	Loading   string   `json:"loading"`
	Notice    string   `json:"notice"`
	Note      string   `json:"note"`
	Kpis      []string `json:"kpis"`
	Tools     []string `json:"tools"`
	Filter    string   `json:"filter"`
	Count     string   `json:"count"`
	Records   []struct {
		Text      string `json:"text"`
		TimeTitle string `json:"timeTitle"`
		Type      string `json:"type"`
		Failed    string `json:"failed"`
		Result    string `json:"result"`
		Critical  bool   `json:"critical"`
		Expanded  string `json:"expanded"`
		Detail    string `json:"detail"`
		Shown     bool   `json:"shown"`
	} `json:"records"`
	More       string `json:"more"`
	MoreFailed string `json:"moreFailed"`
	Status     string `json:"status"`
	Detail     string `json:"detail"`
}

const replayTelemetryScript = `(() => {
  const root = document.getElementById("log");
  const text = (node) => node ? node.textContent.replace(/\s+/g, " ").trim() : "";
  const panel = root.querySelector("#rp-log-panel-telemetry");
  const filter = panel.querySelector(".rp-filters .rp-chip");
  const more = Array.from(panel.querySelectorAll("button")).find((node) => text(node) === "Load more records" || text(node) === "读取更多记录");
  return {
    tabs: Array.from(root.querySelectorAll("[role=tab]")).map((tab) => text(tab) + (tab.getAttribute("aria-selected") === "true" ? "*" : "")),
    panel: panel.hidden ? "hidden" : "shown",
    head: Array.from(panel.querySelectorAll(".rp-tele-head > *")).map(text).join(" | "),
    headTitle: Array.from(panel.querySelectorAll(".rp-tele-head > *")).map((node) => node.getAttribute("title") || "").filter(Boolean).join(" | "),
    loading: text(panel.querySelector(".rp-tele-loading")),
    notice: text(panel.querySelector(".notice")),
    note: text(panel.querySelector(".rp-tele-note")),
    kpis: Array.from(panel.querySelectorAll(".rp-tele-kpis .kpi")).map((node) => Array.from(node.children).map(text).join(" | ") + (node.dataset.tone ? " [" + node.dataset.tone + "]" : "")),
    tools: Array.from(panel.querySelectorAll(".rp-tools .meter-row")).map((row) => Array.from(row.children).map(text).filter(Boolean).join(" | ")),
    filter: filter ? text(filter) + (filter.getAttribute("aria-pressed") === "true" ? "*" : "") : "",
    count: text(panel.querySelector(".rp-filters .muted")),
    records: Array.from(panel.querySelectorAll(".rp-records > li")).map((li) => {
      const row = li.querySelector(".rp-record");
      const detail = li.querySelector(".rp-record-detail");
      return {
        text: Array.from(row.children).map((child) => child.tagName.toLowerCase() === "svg" ? (child.getAttribute("class") || "").replace(/.*icon-/, "") : text(child)).join("|"),
        timeTitle: row.firstElementChild ? row.firstElementChild.getAttribute("title") || "" : "",
        type: li.dataset.type || "",
        failed: li.dataset.failed || "",
        result: text(row.querySelector(".rp-record-result")),
        critical: Boolean(row.querySelector('.rp-record-result .tag[data-tone="critical"]')),
        expanded: row.getAttribute("aria-expanded") || "",
        detail: detail ? Array.from(detail.children).map(text).join(" ") : "",
        shown: Boolean(detail && !detail.hidden && detail.getBoundingClientRect().height > 0),
      };
    }),
    more: more ? text(more) : "",
    moreFailed: text(panel.querySelector(".rp-tele-more-failed")),
    status: text(root.querySelector(".rp-live")),
    detail: text(panel.querySelector(".rp-day-tokens")),
  };
})()`

func replayTelemetryState(t *testing.T, p *replayPage) replayTelemetryView {
	t.Helper()
	return replayEval[replayTelemetryView](t, p.ctx, replayTelemetryScript)
}

func replayLogShowTelemetry(t *testing.T, p *replayPage, session, from, to string) {
	t.Helper()
	logRun[bool](t, p, []string{session, from, to}, `rl.view.showTelemetry(input[0], rl.at(input[1]), rl.at(input[2])); return true;`)
}

// TestReplayLogTelemetry checks the telemetry details of a session segment:
// one GET of the segment, the Telemetry tab while it loads, the summary of
// requests, failures, tokens and tools, the records with durations and
// results and which of them open details, the failures filter, and the polite
// announcement.
func TestReplayLogTelemetry(t *testing.T) {
	t.Parallel()
	p := openReplayLog(t)
	replayLogMount(t, p, replayTestdata(t, "log-sample"), replayLogSampleEnd)
	empty := replayTelemetryState(t, p)
	if empty.Panel != "hidden" {
		t.Errorf("telemetry panel before a choice = %q, want hidden", empty.Panel)
	}
	p.click(t, "#rp-log-tab-telemetry")
	if got := logRun[string](t, p, nil, `return rl.root.querySelector("#rp-log-panel-telemetry .empty").textContent;`); got != "Select an active segment on a session lane to list its model requests and tool calls." {
		t.Errorf("telemetry without a segment = %q", got)
	}
	p.click(t, "#rp-log-tab-log")

	replayLogShowTelemetry(t, p, "engineer-1", "2026-12-17T14:10:00Z", "2026-12-17T14:11:00Z")
	req := p.api.Expect(t, "/api/v1/replay/telemetry")
	if req.RawQuery != "session=engineer-1&from=2026-12-17T14%3A10%3A00.000Z&to=2026-12-17T14%3A11%3A00.000Z" {
		t.Errorf("telemetry query = %q", req.RawQuery)
	}
	loading := replayTelemetryState(t, p)
	if !slices.Equal(loading.Tabs, []string{"Log", "Telemetry*"}) || loading.Panel != "shown" || loading.Head != "engineer-1 | 14:10:00 – 14:11:00" || loading.Loading != "Loading…" {
		t.Errorf("while loading = %+v", loading)
	}
	req.JSON(t, http.StatusOK, replayTestdata(t, "log-telemetry"))
	p.waitFor(t, "telemetry records", `document.querySelectorAll("#log .rp-records > li").length === 18`)
	got := replayTelemetryState(t, p)
	if want := []string{"Model requests | 9 | none failed", "Tool calls | 9 | 3 failed [warn]", "Tokens | 439K | in this segment"}; !slices.Equal(got.Kpis, want) {
		t.Errorf("summary = %q, want %q", got.Kpis, want)
	}
	if want := []string{"Bash | 4 | 3 failed", "Grep | 2", "Agent | 1", "Edit | 1", "Read | 1"}; !slices.Equal(got.Tools, want) {
		t.Errorf("tools = %q, want %q", got.Tools, want)
	}
	if got.Filter != "Failures only" || got.Count != "18 of 18 records" || got.More != "" || got.Loading != "" {
		t.Errorf("filter %q count %q more %q loading %q", got.Filter, got.Count, got.More, got.Loading)
	}
	if got.Status != "Telemetry of engineer-1, 14:10:00 – 14:11:00: 18 records" {
		t.Errorf("announcement = %q", got.Status)
	}
	if want := "2026-12-17 14:10:00 UTC+00:00 – 2026-12-17 14:11:00 UTC+00:00"; got.HeadTitle != want {
		t.Errorf("range tooltip = %q, want the full times %q", got.HeadTitle, want)
	}
	if want := "2026-12-17 14:10:03 UTC+00:00"; got.Records[1].TimeTitle != want {
		t.Errorf("record time tooltip = %q, want the full time %q", got.Records[1].TimeTitle, want)
	}
	wantRows := []string{
		"14:10:00|bot|claude-sonnet-5-5|900ms|ok",
		"14:10:03|wait|Bash|3m|ShellError",
		"14:10:06|bot|claude-opus-5-5|1s|ok",
	}
	for i, want := range wantRows {
		if got.Records[i].Text != want {
			t.Errorf("record %d = %q, want %q", i, got.Records[i].Text, want)
		}
	}
	if r := got.Records[1]; r.Type != "tool" || r.Failed != "true" || !r.Critical || r.Result != "ShellError" {
		t.Errorf("failed tool call = %+v", r)
	}
	if r := got.Records[2]; r.Type != "model" || r.Failed != "false" || r.Critical {
		t.Errorf("model request = %+v", r)
	}
	// Model requests and failed tool calls open their details; other tool
	// calls do not.
	for i, want := range []string{"false", "false", "false", "false", "false", "false", "false", ""} {
		if got.Records[i].Expanded != want || got.Records[i].Shown {
			t.Errorf("record %d expanded %q shown %v, want %q and closed", i, got.Records[i].Expanded, got.Records[i].Shown, want)
		}
	}
	p.click(t, "#rp-log-panel-telemetry .rp-filters .rp-chip")
	filtered := replayTelemetryState(t, p)
	if len(filtered.Records) != 3 || filtered.Filter != "Failures only*" || filtered.Count != "3 of 18 records" {
		t.Errorf("failures only: %d records, filter %q, count %q", len(filtered.Records), filtered.Filter, filtered.Count)
	}
	p.click(t, "#rp-log-tab-log")
	if got := replayLogState(t, p); !slices.Equal(got.Tabs, []string{"Log*", "Telemetry"}) || len(got.Entries) != 46 {
		t.Errorf("back on the log: tabs %q, %d entries", got.Tabs, len(got.Entries))
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

// replayTelemetryRows returns the text of each listed record.
func replayTelemetryRows(view replayTelemetryView) []string {
	rows := make([]string, 0, len(view.Records))
	for _, record := range view.Records {
		rows = append(rows, record.Text)
	}
	return rows
}

// TestReplayLogTelemetryFailedRequest checks that a failed model request is
// listed once and counted once: an api_error with the request_id of an
// api_request is no row of its own, its status code, attempt and error go
// into that request's details, and the request fails even with an empty
// request_status; a cancelled request without an api_error fails once; an
// api_error without its request is a failed request of its own. The summary's
// failures equal the model requests the failures filter lists.
func TestReplayLogTelemetryFailedRequest(t *testing.T) {
	t.Parallel()
	p := openReplayLog(t)
	replayLogMount(t, p, replayTestdata(t, "log-sample"), replayLogSampleEnd)
	replayLogShowTelemetry(t, p, "engineer-1", "2026-12-17T14:10:00Z", "2026-12-17T14:11:00Z")
	request := func(id, second int, tokens, duration float64, requestID, status string) map[string]any {
		return map[string]any{"id": id, "name": "api_request", "at": fmt.Sprintf("2026-12-17T14:10:%02dZ", second), "attrs": map[string]any{
			"model": "claude-opus-5-5", "input_tokens": tokens, "output_tokens": 0, "duration_ms": duration, "request_id": requestID, "request_status": status,
		}}
	}
	apiError := func(id, second int, attrs map[string]any) map[string]any {
		attrs["model"] = "claude-opus-5-5"
		return map[string]any{"id": id, "name": "api_error", "at": fmt.Sprintf("2026-12-17T14:10:%02d.001Z", second), "attrs": attrs}
	}
	p.api.Expect(t, "/api/v1/replay/telemetry").JSON(t, http.StatusOK, map[string]any{
		"records": []any{
			request(1, 5, 110, 900, "req-1", "success"),
			request(2, 20, 50, 400, "req-2", "error"),
			apiError(3, 20, map[string]any{"error": "overloaded_error", "status_code": 529, "attempt": 2, "duration_ms": 400, "request_id": "req-2", "input_tokens": 50}),
			request(4, 25, 30, 300, "req-3", ""),
			apiError(5, 25, map[string]any{"status_code": 500, "attempt": 1, "duration_ms": 300, "request_id": "req-3"}),
			request(6, 30, 20, 100, "req-4", "cancelled"),
			apiError(7, 35, map[string]any{"error": "service unavailable", "status_code": 503, "attempt": 1, "duration_ms": 50}),
			map[string]any{"id": 8, "name": "tool_result", "at": "2026-12-17T14:10:40Z", "attrs": map[string]any{"tool_name": "Read", "success": "true", "duration_ms": "40"}},
		},
		"next": nil,
	})
	p.waitFor(t, "telemetry records", `document.querySelectorAll("#log .rp-records > li").length === 6`)
	got := replayTelemetryState(t, p)
	wantRows := []string{
		"14:10:05|bot|claude-opus-5-5|900ms|ok",
		"14:10:20|bot|claude-opus-5-5|400ms|status 529 · overloaded_error",
		"14:10:25|bot|claude-opus-5-5|300ms|status 500",
		"14:10:30|bot|claude-opus-5-5|100ms|failed",
		"14:10:35|bot|claude-opus-5-5|50ms|status 503 · service unavailable",
		"14:10:40|wait|Read|40ms|ok",
	}
	if rows := replayTelemetryRows(got); !slices.Equal(rows, wantRows) {
		t.Errorf("rows = %q, want %q", rows, wantRows)
	}
	for i, critical := range []bool{false, true, true, true, true, false} {
		if i < len(got.Records) && (got.Records[i].Critical != critical || (got.Records[i].Failed == "true") != critical) {
			t.Errorf("row %d critical %v failed %q, want %v", i, got.Records[i].Critical, got.Records[i].Failed, critical)
		}
	}
	wantKpis := []string{"Model requests | 5 | 4 failed [warn]", "Tool calls | 1 | none failed", "Tokens | 210 | in this segment"}
	if !slices.Equal(got.Kpis, wantKpis) || got.Count != "6 of 6 records" || got.Status != "Telemetry of engineer-1, 14:10:00 – 14:11:00: 6 records" {
		t.Errorf("summary %q, count %q, announcement %q, want %q, 6 of 6 records and 6 records announced", got.Kpis, got.Count, got.Status, wantKpis)
	}
	for _, i := range []int{1, 2} {
		p.click(t, fmt.Sprintf("#log .rp-records > li:nth-child(%d) .rp-record", i+1))
	}
	opened := replayTelemetryState(t, p)
	wantDetails := map[int]string{
		1: "Input 50 · Output 0 · Cache read 0 · Cache creation 0 · Request status: error Status code: 529 · Attempt 2 Error: overloaded_error",
		2: "Input 30 · Output 0 · Cache read 0 · Cache creation 0 Status code: 500 · Attempt 1",
	}
	for i, want := range wantDetails {
		if r := opened.Records[i]; r.Expanded != "true" || !r.Shown || r.Detail != want {
			t.Errorf("row %d details = %+v, want %q shown", i, r, want)
		}
	}
	p.click(t, "#log .rp-records > li:nth-child(3) .rp-record")
	if r := replayTelemetryState(t, p).Records[2]; r.Expanded != "false" || r.Shown {
		t.Errorf("row 2 after a second click = %+v, want closed", r)
	}
	p.click(t, "#rp-log-panel-telemetry .rp-filters .rp-chip")
	filtered := replayTelemetryState(t, p)
	models := 0
	for _, record := range filtered.Records {
		if record.Type == "model" {
			models++
		}
	}
	if want := wantRows[1:5]; !slices.Equal(replayTelemetryRows(filtered), want) || filtered.Count != "4 of 6 records" || models != 4 {
		t.Errorf("failures only = %q (%q), %d model requests, want %q and the summary's 4 failures", replayTelemetryRows(filtered), filtered.Count, models, want)
	}
	if !slices.Equal(filtered.Kpis, wantKpis) {
		t.Errorf("summary with the filter = %q, want it unchanged", filtered.Kpis)
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

// TestReplayLogTelemetryPairAcrossPages checks that the pairing is made again
// when "Load more records" brings a page: an api_error that stood alone on the
// first page becomes the details of its request on the second, and the
// summary and the list follow.
func TestReplayLogTelemetryPairAcrossPages(t *testing.T) {
	t.Parallel()
	p := openReplayLog(t)
	replayLogMount(t, p, replayTestdata(t, "log-sample"), replayLogSampleEnd)
	replayLogShowTelemetry(t, p, "engineer-2", "2026-12-17T11:00:00Z", "2026-12-17T12:00:00Z")
	p.api.Expect(t, "/api/v1/replay/telemetry").JSON(t, http.StatusOK, map[string]any{
		"records": []any{
			map[string]any{"id": 1, "name": "api_request", "at": "2026-12-17T11:01:00Z", "attrs": map[string]any{"model": "m", "input_tokens": 100, "request_id": "req-1", "request_status": "success"}},
			map[string]any{"id": 2, "name": "api_error", "at": "2026-12-17T11:02:00Z", "attrs": map[string]any{"model": "m", "status_code": 500, "attempt": 1, "request_id": "req-2"}},
		},
		"next": map[string]any{"at": "2026-12-17T11:02:00Z", "id": 2},
	})
	p.waitFor(t, "first page", `document.querySelectorAll("#log .rp-records > li").length === 2`)
	first := replayTelemetryState(t, p)
	if rows := replayTelemetryRows(first); !slices.Equal(rows, []string{"11:01:00|bot|m||ok", "11:02:00|bot|m||status 500"}) ||
		first.Kpis[0] != "Model requests | 2 | 1 failed [warn]" || first.Count != "2 of 2 records, more to load" {
		t.Errorf("first page: rows %q, summary %q, count %q", rows, first.Kpis, first.Count)
	}
	p.click(t, "#log .rp-tele-more")
	p.api.Expect(t, "/api/v1/replay/telemetry").JSON(t, http.StatusOK, map[string]any{
		"records": []any{
			map[string]any{"id": 3, "name": "api_request", "at": "2026-12-17T11:02:00.002Z", "attrs": map[string]any{"model": "m", "input_tokens": 40, "request_id": "req-2", "request_status": ""}},
			map[string]any{"id": 4, "name": "tool_result", "at": "2026-12-17T11:03:00Z", "attrs": map[string]any{"tool_name": "Read", "success": true}},
		},
		"next": nil,
	})
	p.waitFor(t, "second page", `document.querySelectorAll("#log .rp-records > li").length === 3`)
	both := replayTelemetryState(t, p)
	if rows := replayTelemetryRows(both); !slices.Equal(rows, []string{"11:01:00|bot|m||ok", "11:02:00|bot|m||status 500", "11:03:00|wait|Read||ok"}) ||
		both.Kpis[0] != "Model requests | 2 | 1 failed [warn]" || both.Kpis[2] != "Tokens | 140 | in this segment" || both.Count != "3 of 3 records" {
		t.Errorf("both pages: rows %q, summary %q, count %q", rows, both.Kpis, both.Count)
	}
	p.click(t, "#rp-log-panel-telemetry .rp-filters .rp-chip")
	if filtered := replayTelemetryState(t, p); !slices.Equal(replayTelemetryRows(filtered), []string{"11:02:00|bot|m||status 500"}) {
		t.Errorf("failures only after the second page = %q, want the one failed request", replayTelemetryRows(filtered))
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

// TestReplayLogTelemetryPages checks that the details read one page, say
// that the summary covers the records read so far, read the next page after
// the service's cursor on "Load more records", and stop when it is done.
func TestReplayLogTelemetryPages(t *testing.T) {
	t.Parallel()
	p := openReplayLog(t)
	replayLogMount(t, p, replayTestdata(t, "log-sample"), replayLogSampleEnd)
	replayLogShowTelemetry(t, p, "engineer-2", "2026-12-17T11:00:00Z", "2026-12-17T12:00:00Z")
	record := func(id int, name string, attrs map[string]any) map[string]any {
		return map[string]any{"id": id, "name": name, "at": fmt.Sprintf("2026-12-17T11:%02d:00Z", id), "attrs": attrs}
	}
	p.api.Expect(t, "/api/v1/replay/telemetry").JSON(t, http.StatusOK, map[string]any{
		"records": []any{
			record(1, "api_request", map[string]any{"model": "m", "input_tokens": 1000}),
			record(2, "tool_result", map[string]any{"tool_name": "Read", "success": "true"}),
		},
		"next": map[string]any{"at": "2026-12-17T11:02:00Z", "id": 2},
	})
	p.waitFor(t, "first page", `document.querySelectorAll("#log .rp-records > li").length === 2`)
	first := replayTelemetryState(t, p)
	if first.More != "Load more records" || first.Count != "2 of 2 records, more to load" || first.Kpis[2] != "Tokens | 1,000 | in the records loaded" {
		t.Errorf("first page: more %q count %q kpis %q", first.More, first.Count, first.Kpis)
	}
	p.click(t, "#log .rp-tele-more")
	refused := p.api.Expect(t, "/api/v1/replay/telemetry")
	refused.JSON(t, http.StatusInternalServerError, map[string]any{"type": "urn:devflow:internal", "detail": "telemetry store busy"})
	p.waitFor(t, "the failed page", `Boolean(document.querySelector("#log .rp-tele-more-failed"))`)
	failed := replayTelemetryState(t, p)
	if len(failed.Records) != 2 || failed.Notice != "" || failed.More != "Load more records" || failed.Count != "2 of 2 records, more to load" ||
		failed.MoreFailed != "telemetry store busy" || failed.Status != "telemetry store busy" {
		t.Errorf("after a failed page: %d records, notice %q, more %q, count %q, failure %q, announcement %q",
			len(failed.Records), failed.Notice, failed.More, failed.Count, failed.MoreFailed, failed.Status)
	}
	p.click(t, "#log .rp-tele-more")
	unreachable := p.api.Expect(t, "/api/v1/replay/telemetry")
	p.api.Abort(t, unreachable)
	p.waitFor(t, "the unreachable page", `document.querySelector("#log .rp-tele-more-failed")?.textContent === "Cannot reach the service"`)
	p.api.Resume()
	if got := replayTelemetryState(t, p); len(got.Records) != 2 || got.More != "Load more records" {
		t.Errorf("after an unreachable page: %d records, more %q", len(got.Records), got.More)
	}
	p.click(t, "#log .rp-tele-more")
	next := p.api.Expect(t, "/api/v1/replay/telemetry")
	if next.RawQuery != refused.RawQuery || next.RawQuery != unreachable.RawQuery {
		t.Errorf("retried query = %q, want the failed ones %q and %q", next.RawQuery, refused.RawQuery, unreachable.RawQuery)
	}
	if got := replayTelemetryState(t, p); got.MoreFailed != "" {
		t.Errorf("failure note while retrying = %q, want none", got.MoreFailed)
	}
	var cursor any
	if err := json.Unmarshal([]byte(next.Query.Get("after")), &cursor); err != nil || !jsonEqual(cursor, map[string]any{"at": "2026-12-17T11:02:00Z", "id": 2}) {
		t.Errorf("after = %q, want the service's cursor", next.Query.Get("after"))
	}
	if next.Query.Get("session") != "engineer-2" || next.Query.Get("from") != "2026-12-17T11:00:00.000Z" || next.Query.Get("to") != "2026-12-17T12:00:00.000Z" {
		t.Errorf("next page query = %q", next.RawQuery)
	}
	next.JSON(t, http.StatusOK, map[string]any{
		"records": []any{record(3, "tool_result", map[string]any{"tool_name": "Bash", "success": false})},
		"next":    nil,
	})
	p.waitFor(t, "second page", `document.querySelectorAll("#log .rp-records > li").length === 3`)
	last := replayTelemetryState(t, p)
	if last.More != "" || last.Count != "3 of 3 records" || last.Kpis[1] != "Tool calls | 2 | 1 failed [warn]" || last.Kpis[2] != "Tokens | 1,000 | in this segment" || last.MoreFailed != "" {
		t.Errorf("after the last page: more %q count %q kpis %q failure %q", last.More, last.Count, last.Kpis, last.MoreFailed)
	}
	if last.Status != "Telemetry of engineer-2, 11:00:00 – 12:00:00: 3 records" {
		t.Errorf("announcement after the last page = %q", last.Status)
	}

	replayLogShowTelemetry(t, p, "engineer-1", "2026-12-17T14:10:00Z", "2026-12-17T14:11:00Z")
	p.api.Expect(t, "/api/v1/replay/telemetry").JSON(t, http.StatusOK, map[string]any{
		"records": []any{map[string]any{"id": 7, "name": "tool_result", "at": "2026-12-17T14:10:30Z", "attrs": map[string]any{"tool_name": "Read", "success": true}}},
		"next":    map[string]any{"at": "2026-12-17T14:10:30Z", "id": 7},
	})
	p.waitFor(t, "one record", `document.querySelector("#log .rp-tele-more") !== null && document.querySelectorAll("#log .rp-records > li").length === 1`)
	if one := replayTelemetryState(t, p); one.Count != "1 of 1 record, more to load" {
		t.Errorf("one record with more to load: count %q", one.Count)
	}
	p.click(t, "#log .rp-tele-more")
	p.api.Expect(t, "/api/v1/replay/telemetry").JSON(t, http.StatusOK, map[string]any{"records": []any{}, "next": nil})
	p.waitFor(t, "no more to load", `document.querySelector("#log .rp-tele-more") === null`)
	if one := replayTelemetryState(t, p); one.Count != "1 of 1 record" || one.Status != "Telemetry of engineer-1, 14:10:00 – 14:11:00: 1 record" {
		t.Errorf("one record: count %q, announcement %q", one.Count, one.Status)
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

// TestReplayLogTelemetryTools checks the tool ranking of the telemetry
// details: the eight most called tools, by count and then by name whatever
// order they first appear in, and one line for the rest with how many tools
// and calls it covers, so the counts add up to the tool calls of the summary.
func TestReplayLogTelemetryTools(t *testing.T) {
	t.Parallel()
	order := []struct {
		tool   string
		failed bool
	}{
		{"WebFetch", true},
		{"Task", false},
		{"Read", false},
		{"Bash", true},
		{"TodoWrite", false},
		{"Bash", true},
		{"Edit", false},
		{"Read", false},
		{"Grep", false},
		{"Agent", false},
		{"Glob", false},
		{"Write", false},
		{"NotebookEdit", false},
		{"Bash", false},
		{"Edit", false},
		{"Grep", false},
		{"Agent", false},
		{"Glob", false},
		{"Write", false},
		{"Read", false},
		{"Bash", false},
		{"Edit", false},
		{"Grep", false},
		{"Read", false},
		{"Bash", false},
	}
	records := make([]any, 0, len(order))
	for i, call := range order {
		records = append(records, map[string]any{
			"id": i + 1, "name": "tool_result", "at": fmt.Sprintf("2026-12-17T14:10:%02dZ", i),
			"attrs": map[string]any{"tool_name": call.tool, "success": !call.failed},
		})
	}
	p := openReplayLog(t)
	replayLogMount(t, p, replayTestdata(t, "log-sample"), replayLogSampleEnd)
	replayLogShowTelemetry(t, p, "engineer-1", "2026-12-17T14:10:00Z", "2026-12-17T14:11:00Z")
	p.api.Expect(t, "/api/v1/replay/telemetry").JSON(t, http.StatusOK, map[string]any{"records": records, "next": nil})
	p.waitFor(t, "telemetry records", fmt.Sprintf(`document.querySelectorAll("#log .rp-records > li").length === %d`, len(records)))
	got := replayTelemetryState(t, p)
	wantTools := []string{
		"Bash | 5 | 2 failed", "Read | 4", "Edit | 3", "Grep | 3", "Agent | 2", "Glob | 2", "Write | 2", "NotebookEdit | 1",
		"3 other tools | 3 | 1 failed",
	}
	if !slices.Equal(got.Tools, wantTools) {
		t.Errorf("tools = %q\nwant %q", got.Tools, wantTools)
	}
	if want := "Tool calls | 25 | 3 failed [warn]"; got.Kpis[1] != want {
		t.Errorf("tool calls tile = %q, want %q", got.Kpis[1], want)
	}
	sum := 0
	for _, row := range got.Tools {
		n, err := strconv.Atoi(strings.Split(row, " | ")[1])
		if err != nil {
			t.Fatalf("tool row %q has no count: %v", row, err)
		}
		sum += n
	}
	if sum != len(records) {
		t.Errorf("tool rows add up to %d, want the %d tool calls", sum, len(records))
	}
	p.assertClean(t)
}

// TestReplayLogTelemetryFailures checks a failed first read of a segment's
// details: the panel keeps the session and the range at its top, says that
// the details could not be read and why, with the service's error detail or
// the fallback text, and offers a retry that reads the same segment again,
// while the log stays as it was. It also checks that a new choice clears the
// details, that clicking a segment again reads it again, that replies
// arriving late for an earlier choice are dropped and their reads aborted, that
// a language switch during a read sends no new request and shows the read's
// records, and that a log destroyed for a new replay aborts its read.
func TestReplayLogTelemetryFailures(t *testing.T) {
	t.Parallel()
	p := openReplayLog(t)
	replayLogMount(t, p, replayTestdata(t, "log-sample"), replayLogSampleEnd)
	entries := len(replayLogState(t, p).Entries)
	replayLogShowTelemetry(t, p, "engineer-1", "2026-12-17T14:10:00Z", "2026-12-17T14:11:00Z")
	refused := p.api.Expect(t, "/api/v1/replay/telemetry")
	refused.JSON(t, http.StatusBadRequest, map[string]any{
		"type": "urn:devflow:invalid-argument", "detail": "from and to must be at most one day apart",
	})
	p.waitFor(t, "error detail", `Boolean(document.querySelector("#rp-log-panel-telemetry .notice"))`)
	retry := `(() => { const node = document.querySelector("#rp-log-panel-telemetry .rp-tele-retry"); return node ? node.tagName + "|" + node.textContent.trim() : ""; })()`
	failed := replayTelemetryState(t, p)
	if failed.Notice != "Telemetry details unavailable: from and to must be at most one day apart" || len(failed.Records) != 0 ||
		failed.Head != "engineer-1 | 14:10:00 – 14:11:00" || failed.Status != failed.Notice {
		t.Errorf("after a refused request: %+v", failed)
	}
	if button := replayEval[string](t, p.ctx, retry); button != "BUTTON|Retry" {
		t.Errorf("retry control = %q, want a Retry button", button)
	}
	if after := len(replayLogState(t, p).Entries); after != entries {
		t.Errorf("log entries after the failed read = %d, want the %d before", after, entries)
	}
	p.click(t, "#rp-log-panel-telemetry .rp-tele-retry")
	retried := p.api.Expect(t, "/api/v1/replay/telemetry")
	if retried.RawQuery != refused.RawQuery {
		t.Errorf("retried query = %q, want the failed one %q", retried.RawQuery, refused.RawQuery)
	}
	if got := replayTelemetryState(t, p); got.Notice != "" || got.Loading != "Loading…" || got.Head != "engineer-1 | 14:10:00 – 14:11:00" {
		t.Errorf("while retrying = %+v, want the segment loading", got)
	}
	retried.JSON(t, http.StatusOK, replayTestdata(t, "log-telemetry"))
	p.waitFor(t, "records after the retry", `document.querySelectorAll("#log .rp-records > li").length === 18`)
	if got := replayTelemetryState(t, p); got.Notice != "" || got.Kpis[0] != "Model requests | 9 | none failed" {
		t.Errorf("after the retry = %+v", got)
	}

	replayLogShowTelemetry(t, p, "engineer-2", "2026-12-17T10:00:00Z", "2026-12-17T10:01:00Z")
	if got := replayTelemetryState(t, p); got.Notice != "" || got.Head != "engineer-2 | 10:00:00 – 10:01:00" || got.Loading != "Loading…" {
		t.Errorf("a new choice = %+v, want the old details cleared", got)
	}
	p.api.Abort(t, p.api.Expect(t, "/api/v1/replay/telemetry"))
	p.waitFor(t, "fallback text", `Boolean(document.querySelector("#rp-log-panel-telemetry .notice"))`)
	if got := replayTelemetryState(t, p); got.Notice != "Telemetry details unavailable: Cannot reach the service" {
		t.Errorf("unreachable = %q", got.Notice)
	}
	p.api.Resume()
	p.api.Quiet(t)

	telemetry := replayTestdata(t, "log-telemetry")
	replayLogShowTelemetry(t, p, "engineer-1", "2026-12-17T14:10:00Z", "2026-12-17T14:11:00Z")
	slow := p.api.Expect(t, "/api/v1/replay/telemetry")
	replayLogShowTelemetry(t, p, "engineer-1", "2026-12-17T14:10:00Z", "2026-12-17T14:11:00Z")
	again := p.api.Expect(t, "/api/v1/replay/telemetry")
	replayLogShowTelemetry(t, p, "architect-a", "2026-12-17T10:20:00Z", "2026-12-17T10:21:00Z")
	latest := p.api.Expect(t, "/api/v1/replay/telemetry")
	latest.JSON(t, http.StatusOK, map[string]any{"records": []any{}, "next": nil})
	p.waitFor(t, "empty segment", `Boolean(document.querySelector("#rp-log-panel-telemetry .rp-tele-empty"))`)
	again.JSON(t, http.StatusOK, telemetry)
	slow.JSON(t, http.StatusOK, telemetry)
	p.waitFor(t, "every reply", `window.__rl.settled === 6`)
	got := replayTelemetryState(t, p)
	if got.Head != "architect-a | 10:20:00 – 10:21:00" || len(got.Records) != 0 || got.Count != "0 of 0 records" {
		t.Errorf("after late replies: %+v", got)
	}
	if got.Status != "Telemetry of architect-a, 10:20:00 – 10:21:00: 0 records" {
		t.Errorf("announcement after late replies = %q, want the latest choice", got.Status)
	}
	if text := logRun[string](t, p, nil, `return rl.root.querySelector("#rp-log-panel-telemetry .rp-tele-empty").textContent;`); text != "No model requests or tool calls in this segment." {
		t.Errorf("empty segment text = %q", text)
	}
	if aborted := logRun[[]any](t, p, nil, `return rl.signals.slice(-3).map((signal) => signal ? signal.aborted : null);`); !jsonEqual(aborted, []any{true, true, false}) {
		t.Errorf("reads replaced by a later choice aborted = %v, want [true true false]", aborted)
	}

	replayLogShowTelemetry(t, p, "engineer-1", "2026-12-17T14:10:00Z", "2026-12-17T14:11:00Z")
	reading := p.api.Expect(t, "/api/v1/replay/telemetry")
	reads := logRun[int](t, p, nil, `return rl.signals.length;`)
	logRun[bool](t, p, nil, `rl.i18n.setLocale("zh"); return rl.mount(null);`)
	if after := logRun[int](t, p, nil, `return rl.signals.length;`); after != reads {
		t.Errorf("reads after a language switch during a read = %d, want the %d before", after, reads)
	}
	reading.JSON(t, http.StatusOK, telemetry)
	p.waitFor(t, "records of the read begun before the switch", `document.querySelectorAll("#log .rp-records > li").length === 18`)
	logRun[bool](t, p, nil, `rl.i18n.setLocale("en"); return rl.mount(null);`)

	replayLogShowTelemetry(t, p, "engineer-2", "2026-12-17T10:00:00Z", "2026-12-17T10:01:00Z")
	p.api.Expect(t, "/api/v1/replay/telemetry")
	logRun[bool](t, p, nil, `rl.view.destroy(); rl.view = null; rl.ui.clear(); return rl.mount(null);`)
	if !logRun[bool](t, p, nil, `const signal = rl.signals.at(-1); return Boolean(signal && signal.aborted);`) {
		t.Error("read of a log destroyed for a new replay is not aborted")
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

// TestReplayLogDaySummary checks that a day past retention shows the day's
// totals of the lane, the token classes and why nothing finer is shown,
// without a request.
func TestReplayLogDaySummary(t *testing.T) {
	t.Parallel()
	p := openReplayLog(t)
	logRun[bool](t, p, nil, `
		const doc = fx.doc({
			from: "2026-09-01T00:00:00Z", to: "2026-09-03T00:00:00Z", now: "2026-12-17T10:00:00Z", raw_since: "2026-09-19T15:00:00Z", bucket_seconds: 3600,
			sessions: [{ session: "engineer-1", buckets: [], days: [
				{ day: "2026-09-01", active_seconds: 7200, requests: 1234, errors: 3, tool_calls: 456, tool_failures: 0, compactions: 1, subagents: 0,
					tokens: { input: 120000, output: 30000, cache_read: 2400000, cache_creation: 5000, sum: 2555000 } },
			] }],
		});
		rl.mount(doc);
		const lane = rl.model.sessions[0];
		rl.view.showDay(lane.name, lane.days[0]);
		return true;`)
	got := replayTelemetryState(t, p)
	if !slices.Equal(got.Tabs, []string{"Log", "Telemetry*"}) || got.Head != "engineer-1 | 2026-09-01" {
		t.Errorf("day summary tabs %q head %q", got.Tabs, got.Head)
	}
	if got.Note != "Raw telemetry of this day is past retention; only the day's totals are kept." {
		t.Errorf("note = %q", got.Note)
	}
	if want := []string{"Model requests | 1,234 | 3 failed [warn]", "Tool calls | 456 | none failed", "Tokens | 2.6M | for the whole day"}; !slices.Equal(got.Kpis, want) {
		t.Errorf("day totals = %q, want %q", got.Kpis, want)
	}
	if got.Detail != "Input 120,000 · Output 30,000 · Cache read 2,400,000 · Cache creation 5,000" {
		t.Errorf("token classes = %q", got.Detail)
	}
	if len(got.Records) != 0 || got.Filter != "" {
		t.Errorf("day summary lists records %+v or a filter %q", got.Records, got.Filter)
	}
	// Active time, compactions and subagents of the day are not shown.
	panel := replayEval[string](t, p.ctx, `document.getElementById("rp-log-panel-telemetry").textContent`)
	for _, absent := range []string{"7,200", "2h", "active", "ompaction", "ubagent"} {
		if strings.Contains(panel, absent) {
			t.Errorf("day summary shows %q: %q", absent, panel)
		}
	}
	// The panel stays on the session and the day over a tab switch and a
	// language switch.
	p.click(t, "#rp-log-tab-log")
	p.click(t, "#rp-log-tab-telemetry")
	if back := replayTelemetryState(t, p); back.Head != "engineer-1 | 2026-09-01" || !slices.Equal(back.Kpis, got.Kpis) {
		t.Errorf("day summary after Log and back = %q %q", back.Head, back.Kpis)
	}
	logRun[bool](t, p, nil, `rl.i18n.setLocale("zh"); return rl.mount(null);`)
	zh := replayTelemetryState(t, p)
	if !slices.Equal(zh.Tabs, []string{"经过", "遥测明细*"}) || zh.Head != "engineer-1 | 2026-09-01" || zh.Note != "这一天的原始遥测已过保留期，只保留了当天的合计。" {
		t.Errorf("Chinese day summary: tabs %q head %q note %q", zh.Tabs, zh.Head, zh.Note)
	}
	if want := []string{"模型请求 | 1,234 | 3 次失败 [warn]", "工具调用 | 456 | 没有失败", "Token | 256 万 | 全天"}; !slices.Equal(zh.Kpis, want) {
		t.Errorf("Chinese day totals = %q, want %q", zh.Kpis, want)
	}
	logRun[bool](t, p, nil, `rl.i18n.setLocale("en"); return rl.mount(null);`)
	if again := replayTelemetryState(t, p); again.Head != "engineer-1 | 2026-09-01" || !slices.Equal(again.Kpis, got.Kpis) {
		t.Errorf("day summary back in English = %q %q", again.Head, again.Kpis)
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

// TestReplayLogTabsKeyboard checks the tabs pattern: roles, the selected tab
// as the only tab stop, panels labelled by their tabs, and the arrow, Home
// and End keys.
func TestReplayLogTabsKeyboard(t *testing.T) {
	t.Parallel()
	p := openReplayLog(t)
	replayLogMount(t, p, replayTestdata(t, "log-sample"), replayLogSampleEnd)
	type tabsView struct {
		List    string   `json:"list"`
		Tabs    []string `json:"tabs"`
		Panels  []string `json:"panels"`
		Focused string   `json:"focused"`
	}
	view := func() tabsView {
		t.Helper()
		return replayEval[tabsView](t, p.ctx, `(() => {
			const root = document.getElementById("log");
			const list = root.querySelector("[role=tablist]");
			return {
				list: list.getAttribute("aria-label") || "",
				tabs: Array.from(list.querySelectorAll("[role=tab]")).map((tab) => [tab.id, tab.getAttribute("aria-selected"), tab.getAttribute("tabindex"), tab.getAttribute("aria-controls")].join(" ")),
				panels: Array.from(root.querySelectorAll("[role=tabpanel]")).map((panel) => [panel.id, panel.getAttribute("aria-labelledby"), panel.hidden ? "hidden" : "shown"].join(" ")),
				focused: document.activeElement ? document.activeElement.id : "",
			};
		})()`)
	}
	got := view()
	want := tabsView{
		List:   "Log and telemetry",
		Tabs:   []string{"rp-log-tab-log true 0 rp-log-panel-log", "rp-log-tab-telemetry false -1 rp-log-panel-telemetry"},
		Panels: []string{"rp-log-panel-log rp-log-tab-log shown", "rp-log-panel-telemetry rp-log-tab-telemetry hidden"},
	}
	if got.List != want.List || !slices.Equal(got.Tabs, want.Tabs) || !slices.Equal(got.Panels, want.Panels) {
		t.Errorf("tabs = %+v\nwant %+v", got, want)
	}
	replayEval[bool](t, p.ctx, `(document.getElementById("rp-log-tab-log").focus(), true)`)
	p.key(t, kb.ArrowRight)
	if got := view(); got.Focused != "rp-log-tab-telemetry" || got.Tabs[1] != "rp-log-tab-telemetry true 0 rp-log-panel-telemetry" || got.Panels[1] != "rp-log-panel-telemetry rp-log-tab-telemetry shown" {
		t.Errorf("after ArrowRight = %+v", got)
	}
	p.key(t, kb.ArrowRight)
	if got := view(); got.Focused != "rp-log-tab-log" || got.Tabs[0] != "rp-log-tab-log true 0 rp-log-panel-log" {
		t.Errorf("ArrowRight wraps = %+v", got)
	}
	p.key(t, kb.End)
	if got := view(); got.Focused != "rp-log-tab-telemetry" {
		t.Errorf("after End = %+v", got)
	}
	p.key(t, kb.Home)
	if got := view(); got.Focused != "rp-log-tab-log" || got.Panels[0] != "rp-log-panel-log rp-log-tab-log shown" {
		t.Errorf("after Home = %+v", got)
	}
	p.key(t, kb.ArrowLeft)
	if got := view(); got.Focused != "rp-log-tab-telemetry" {
		t.Errorf("ArrowLeft wraps = %+v", got)
	}
	if calls := replayLogCalls(t, p); len(calls) != 0 {
		t.Errorf("tab keys called %+v", calls)
	}
	p.assertClean(t)
}

// TestReplayLogLanguageSwitch checks that the log re-created in Chinese
// translates its own text, keeps recorded text as recorded and keeps its
// state: the earlier pages, the session filter, the kind chips, the opened
// entries, the tab, the details read and their filter, without a request.
func TestReplayLogLanguageSwitch(t *testing.T) {
	t.Parallel()
	p := openReplayLog(t)
	logRun[bool](t, p, nil, `
		const doc = fx.doc({ items: [], events: [], sessions: [{ session: "engineer-1", buckets: [], days: [] }, { session: "engineer-2", buckets: [], days: [] }] });
		const unit = fx.unit(7, "Created");
		doc.items.push(unit);
		for (let i = 0; i < 300; i += 1) {
			const at = new Date(Date.parse("2026-12-17T10:00:00Z") + (i + 1) * 60000).toISOString();
			doc.events.push(fx.event(at, i % 2 ? "engineer-2" : "engineer-1", unit, "started", { id: i + 1, reason: "Started" }));
		}
		doc.waits = [{ id: 1, item: unit, kind: "load", waited_session: null, waited_item: null, reason: "Busy", started_at: fx.at("10:30"), started_by: "engineer-1", start_occurred_at: null, ended_at: fx.at("10:40"), ended_by: "engineer-1", ended_how: "other", end_occurred_at: null }];
		return rl.mount(doc, { time: rl.at("2026-12-17T18:00:00Z") });`)
	logRun[bool](t, p, nil, `
		const select = rl.root.querySelector(".rp-select");
		select.value = "engineer-1";
		select.dispatchEvent(new Event("change", { bubbles: true }));
		return true;`)
	p.click(t, `#log .rp-chip[data-kind="wait"]`)
	p.click(t, "#log .rp-earlier")
	p.click(t, `#log .rp-entry[data-key="event::1"] .rp-entry-body`)
	before := replayLogState(t, p)
	if len(before.Entries) != 150 || before.Selected != "engineer-1" || before.Chips[1] != "Waits 2" {
		t.Fatalf("before switching: %d entries, selected %q, chips %q", len(before.Entries), before.Selected, before.Chips)
	}
	replayLogShowTelemetry(t, p, "engineer-1", "2026-12-17T14:10:00Z", "2026-12-17T14:11:00Z")
	p.api.Expect(t, "/api/v1/replay/telemetry").JSON(t, http.StatusOK, replayTestdata(t, "log-telemetry"))
	p.waitFor(t, "records", `document.querySelectorAll("#log .rp-records > li").length === 18`)
	p.click(t, "#rp-log-panel-telemetry .rp-filters .rp-chip")
	p.click(t, "#log .rp-records > li:nth-child(1) .rp-record")

	logRun[bool](t, p, nil, `rl.i18n.setLocale("zh"); return rl.mount(null, { time: rl.at("2026-12-17T18:00:00Z"), pinned: "engineer-1" });`)
	tele := replayTelemetryState(t, p)
	if !slices.Equal(tele.Tabs, []string{"经过", "遥测明细*"}) || len(tele.Records) != 3 || tele.Filter != "只看失败的*" || tele.Count != "18 条记录里的 3 条" {
		t.Errorf("Chinese telemetry: tabs %q, %d records, filter %q, count %q", tele.Tabs, len(tele.Records), tele.Filter, tele.Count)
	}
	if want := []string{"模型请求 | 9 | 没有失败", "工具调用 | 9 | 3 次失败 [warn]", "Token | 43.9 万 | 这一段里"}; !slices.Equal(tele.Kpis, want) {
		t.Errorf("Chinese summary = %q, want %q", tele.Kpis, want)
	}
	if r := tele.Records[0]; r.Text != "14:10:03|wait|Bash|3 分钟|ShellError" || r.Expanded != "true" || !r.Shown || r.Detail != "错误类型：ShellError" {
		t.Errorf("Chinese record = %+v", r)
	}
	p.click(t, "#rp-log-tab-log")
	after := replayLogState(t, p)
	if len(after.Entries) != 150 || after.Selected != "engineer-1" || after.Count != "到这一刻 150 条，共 150 条" {
		t.Errorf("Chinese log: %d entries, selected %q, count %q", len(after.Entries), after.Selected, after.Count)
	}
	if want := []string{"事件 150*", "等待 2", "待定事项和决策 0*", "异常 0*"}; !slices.Equal(after.Chips, want) {
		t.Errorf("Chinese chips = %q, want %q", after.Chips, want)
	}
	if want := []string{"=全部会话", "engineer-1=engineer-1", "engineer-2=engineer-2"}; !slices.Equal(after.Options, want) {
		t.Errorf("Chinese options = %q", after.Options)
	}
	first, _ := after.entry("event::1")
	if first.Open != "true" || first.Head != "engineer-1 | 进行中 | #7 Created" || !slices.Equal(first.Lines, []string{"Started", "没有登记起因"}) {
		t.Errorf("Chinese entry = %+v", first)
	}
	if first.Title != "2026-12-17 10:01:00 UTC+00:00：把播放头移到这里" {
		t.Errorf("Chinese tooltip = %q", first.Title)
	}
	logRun[bool](t, p, nil, `rl.i18n.setLocale("en"); return true;`)
	p.api.Quiet(t)
	p.assertClean(t)
}

// TestReplayLogRecordedTextStaysText checks that ledger and telemetry text is
// shown as text, never parsed as markup.
func TestReplayLogRecordedTextStaysText(t *testing.T) {
	t.Parallel()
	const hostile = `<img src=x id=injected>`
	p := openReplayLog(t)
	logRun[bool](t, p, hostile, `
		const unit = { id: 7, kind: "unit", title: input, issue: "example/app#7", status: "" };
		const doc = fx.doc({
			items: [unit],
			events: [fx.event(fx.at("10:10"), input, unit, "started", { reason: input, causes: [{ kind: "event", id: 1, text: input, deleted: true }] })],
			decisions: [{ id: 1, source: "session", question: input, options: [], choice: input, reason: input, undo: "", by: "architect-a", at: fx.at("10:20"), item: unit,
				corrections: [{ at: fx.at("10:30"), by: input, why: input, before: { choice: input } }] }],
			anomalies: [{ id: 1, kind: input, item: null, text: input, recipients: [input], raised_at: fx.at("10:40"), dismissed_at: null, dismiss_reason: "", dismiss_decision: null, cleared_at: null }],
			sessions: [{ session: input, buckets: [], days: [] }],
		});
		return rl.mount(doc, { time: rl.at("2026-12-17T18:00:00Z") });`)
	replayLogShowTelemetry(t, p, hostile, "2026-12-17T10:10:00Z", "2026-12-17T10:11:00Z")
	req := p.api.Expect(t, "/api/v1/replay/telemetry")
	if req.Query.Get("session") != hostile {
		t.Errorf("session sent = %q", req.Query.Get("session"))
	}
	req.JSON(t, http.StatusOK, map[string]any{"records": []any{
		map[string]any{"id": 1, "name": "api_error", "at": "2026-12-17T10:10:01Z", "attrs": map[string]any{"model": hostile, "error": hostile}},
		map[string]any{"id": 2, "name": "tool_result", "at": "2026-12-17T10:10:02Z", "attrs": map[string]any{"tool_name": hostile, "success": "false", "error_type": hostile}},
	}, "next": nil})
	p.waitFor(t, "records", `document.querySelectorAll("#log .rp-records > li").length === 2`)
	p.click(t, "#log .rp-records > li:nth-child(1) .rp-record")
	p.click(t, "#rp-log-tab-log")
	got := replayLogState(t, p)
	if len(got.Entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(got.Entries))
	}
	if !strings.Contains(got.Entries[2].Head, hostile) || got.Entries[2].Lines[1] != "Cause: "+hostile+" (deleted)" {
		t.Errorf("hostile event = %+v", got.Entries[2])
	}
	if replayEval[bool](t, p.ctx, `Boolean(document.getElementById("injected") || document.querySelector("#log img"))`) {
		t.Error("recorded text created elements")
	}
	if n := replayEval[int](t, p.ctx, `document.getElementById("log").textContent.split("<img src=x id=injected>").length - 1`); n < 12 {
		t.Errorf("hostile text shown %d times, want it as text everywhere", n)
	}
	p.assertClean(t)
}

func TestReplayLogRecordedMarkdown(t *testing.T) {
	t.Parallel()
	p := openReplayLog(t)
	logRun[bool](t, p, nil, `
		const unit = { id: 7, kind: "unit", title: "T", issue: "example/app#7", status: "" };
		const doc = fx.doc({
			items: [unit],
			events: [fx.event(fx.at("10:10"), "service", unit, "returned", { note: "- a\n- b", note_html: "<ul><li>a</li><li>b</li></ul>" })],
		});
		return rl.mount(doc, { time: rl.at("2026-12-17T18:00:00Z") });`)
	got := replayEval[map[string]int](t, p.ctx, `({
		lists: document.querySelectorAll("#log .rp-entry .rp-text ul").length,
		items: document.querySelectorAll("#log .rp-entry .rp-text ul > li").length,
	})`)
	if got["lists"] != 1 || got["items"] != 2 {
		t.Errorf("returned note shows %d lists with %d items, want 1 with 2", got["lists"], got["items"])
	}
	p.assertClean(t)
}
