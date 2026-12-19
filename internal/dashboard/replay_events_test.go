package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/gin-gonic/gin"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

type replayEventsEntry struct {
	Kind       string   `json:"kind"`
	ID         int64    `json:"id"`
	At         string   `json:"at"`
	AtMs       int64    `json:"atMs"`
	Session    string   `json:"session"`
	Sessions   []string `json:"sessions"`
	Action     string   `json:"action"`
	Item       string   `json:"item"`
	Reason     string   `json:"reason"`
	Causes     string   `json:"causes"`
	Text       string   `json:"text"`
	WaitKind   string   `json:"waitKind"`
	WaitTarget string   `json:"waitTarget"`
	Part       string   `json:"part"`
	Backfilled bool     `json:"backfilled"`
}

type replayEventsBuildRun struct {
	Error   string              `json:"error"`
	Entries []replayEventsEntry `json:"entries"`
}

type replayEventsDOMEntry struct {
	Class      string            `json:"class"`
	Kind       string            `json:"kind"`
	ID         string            `json:"id"`
	At         string            `json:"at"`
	Fields     map[string]string `json:"fields"`
	Parts      map[string]string `json:"parts"`
	Backfilled []string          `json:"backfilled"`
}

type replayEventsDOMRun struct {
	Error           string                 `json:"error"`
	ReturnedEntries int                    `json:"returnedEntries"`
	Entries         []replayEventsDOMEntry `json:"entries"`
}

const replayEventsHarnessScript = `(() => {
  window.__replayEventsModel = (doc) => {
    const items = Array.isArray(doc.items) ? doc.items : [];
    return {
      now: new Date(doc.now),
      from: new Date(doc.from),
      to: new Date(doc.to),
      rawSince: new Date(doc.raw_since ?? doc.rawSince),
      bucketSeconds: doc.bucket_seconds ?? doc.bucketSeconds ?? 60,
      projects: Array.isArray(doc.projects) ? doc.projects : [],
      items: new Map(items.map((item) => [item.id, item])),
      initial: Array.isArray(doc.initial) ? doc.initial : [],
      events: Array.isArray(doc.events) ? doc.events : [],
      waits: Array.isArray(doc.waits) ? doc.waits : [],
      pendings: Array.isArray(doc.pendings) ? doc.pendings : [],
      decisions: Array.isArray(doc.decisions) ? doc.decisions : [],
      anomalies: Array.isArray(doc.anomalies) ? doc.anomalies : [],
      gaps: Array.isArray(doc.gaps) ? doc.gaps : [],
      sessions: Array.isArray(doc.sessions) ? doc.sessions : [],
      drops: Array.isArray(doc.drops) ? doc.drops : [],
    };
  };
  window.__replayEventsBuild = (input) => {
    const model = window.__replayEventsModel(input.doc);
    try {
      return { entries: window.__replayEvents.buildEntries(model, input.timeMs, input.session) };
    } catch (error) {
      return { error: String(error && error.stack || error) };
    }
  };
  window.__replayEventsRender = (input) => {
    const root = document.getElementById("replay-events");
    const model = window.__replayEventsModel(input.doc);
    try {
      const returned = window.__replayEvents.renderEvents(root, model, input.timeMs, input.session);
      const entries = Array.from(root.querySelectorAll("article.replay-entry")).map((article) => {
        const fields = {};
        for (const node of article.querySelectorAll("[data-field]")) {
          fields[node.getAttribute("data-field")] = node.textContent;
        }
        const parts = {};
        for (const node of article.querySelectorAll("[data-part]")) {
          parts[node.getAttribute("data-part")] = node.textContent;
        }
        const backfilled = Array.from(
          article.querySelectorAll('[data-backfilled="true"]'),
        ).map((node) => node.textContent);
        return {
          class: article.className,
          kind: article.getAttribute("data-kind"),
          id: article.getAttribute("data-id"),
          at: article.getAttribute("data-at"),
          fields: fields,
          parts: parts,
          backfilled: backfilled,
        };
      });
      return {
        returnedEntries: Array.isArray(returned) ? returned.length : -1,
        entries: entries,
      };
    } catch (error) {
      return { error: String(error && error.stack || error) };
    }
  };
  return true;
})()`

func openReplayEventsPage(t *testing.T) context.Context {
	t.Helper()
	files := http.FileServerFS(WebFS())
	engine := gin.New()
	engine.Use(PageHeaders)
	engine.GET("/*path", func(c *gin.Context) {
		if c.Request.URL.Path == "/" {
			c.Header("Content-Type", "text/html; charset=utf-8")
			_, _ = c.Writer.WriteString(`<!doctype html><html><body><div id="replay-events"></div></body></html>`)
			return
		}
		files.ServeHTTP(c.Writer, c.Request)
	})
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	ctx := browser.New(t)
	if _, err := chromedp.Run(ctx, chromedp.Navigate(server.URL+"/")); err != nil {
		t.Fatalf("failed to open page: %v", err)
	}
	exports := evalValue[[]string](t, ctx, `(async () => {
		window.__replayEvents = await import("/replay/events.js");
		return Object.keys(window.__replayEvents).sort();
	})()`)
	wantExports := []string{"buildEntries", "renderEvents"}
	if !slices.Equal(exports, wantExports) {
		t.Fatalf("events.js exports = %v, want %v", exports, wantExports)
	}
	if !evalValue[bool](t, ctx, replayEventsHarnessScript) {
		t.Fatal("failed to install replay events test harness")
	}
	return ctx
}

func replayEventsSample(t *testing.T, name string) map[string]any {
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

func runReplayEventsBuild(t *testing.T, ctx context.Context, doc map[string]any, timeMs, session any) []replayEventsEntry {
	t.Helper()
	input, err := json.Marshal(map[string]any{
		"doc":     doc,
		"timeMs":  timeMs,
		"session": session,
	})
	if err != nil {
		t.Fatalf("encode buildEntries input: %v", err)
	}
	expr := fmt.Sprintf(`(async () => window.__replayEventsBuild(%s))()`, string(input))
	run := evalValue[replayEventsBuildRun](t, ctx, expr)
	if run.Error != "" {
		t.Fatalf("buildEntries threw: %s", run.Error)
	}
	return run.Entries
}

func runReplayEventsRender(t *testing.T, ctx context.Context, doc map[string]any, timeMs, session any) replayEventsDOMRun {
	t.Helper()
	input, err := json.Marshal(map[string]any{
		"doc":     doc,
		"timeMs":  timeMs,
		"session": session,
	})
	if err != nil {
		t.Fatalf("encode renderEvents input: %v", err)
	}
	expr := fmt.Sprintf(`(async () => window.__replayEventsRender(%s))()`, string(input))
	run := evalValue[replayEventsDOMRun](t, ctx, expr)
	if run.Error != "" {
		t.Fatalf("renderEvents threw: %s", run.Error)
	}
	return run
}

func replayEventsMillis(t *testing.T, value string) int64 {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse time %q: %v", value, err)
	}
	return parsed.UnixMilli()
}

func replayEventsLookup(entries []replayEventsEntry, kind string, id int64, part string) (replayEventsEntry, bool) {
	for _, entry := range entries {
		if entry.Kind == kind && entry.ID == id && entry.Part == part {
			return entry, true
		}
	}
	return replayEventsEntry{}, false
}

func replayEventsMust(t *testing.T, entries []replayEventsEntry, kind string, id int64, part string) replayEventsEntry {
	t.Helper()
	entry, ok := replayEventsLookup(entries, kind, id, part)
	if !ok {
		t.Fatalf("entry %s id %d part %q not found", kind, id, part)
	}
	return entry
}

func replayEventsKeys(entries []replayEventsEntry) []string {
	keys := make([]string, len(entries))
	for i, entry := range entries {
		keys[i] = fmt.Sprintf("%s:%d:%s", entry.Kind, entry.ID, entry.Part)
	}
	return keys
}

func assertReplayEventsSessions(t *testing.T, entry replayEventsEntry, wantSession string, wantSessions []string) {
	t.Helper()
	if entry.Session != wantSession {
		t.Errorf("%s id %d part %q session = %q, want %q", entry.Kind, entry.ID, entry.Part, entry.Session, wantSession)
	}
	if !slices.Equal(entry.Sessions, wantSessions) {
		t.Errorf("%s id %d part %q sessions = %v, want %v", entry.Kind, entry.ID, entry.Part, entry.Sessions, wantSessions)
	}
}

func assertReplayEventsAt(t *testing.T, entry replayEventsEntry, wantAt string, wantMs int64) {
	t.Helper()
	if entry.At != wantAt {
		t.Errorf("%s id %d part %q at = %q, want %q", entry.Kind, entry.ID, entry.Part, entry.At, wantAt)
	}
	if entry.AtMs != wantMs {
		t.Errorf("%s id %d part %q atMs = %d, want %d", entry.Kind, entry.ID, entry.Part, entry.AtMs, wantMs)
	}
}

// TestReplayEventsMergesAllRecordKinds checks that events, waits, pendings,
// decisions and anomalies merge into entries with their display fields.
func TestReplayEventsMergesAllRecordKinds(t *testing.T) {
	ctx := openReplayEventsPage(t)
	doc := replayEventsSample(t, "events-model")
	timeMs := replayEventsMillis(t, "2026-12-17T18:00:00+08:00")
	entries := runReplayEventsBuild(t, ctx, doc, timeMs, nil)
	if len(entries) != 35 {
		t.Fatalf("len(entries) = %d, want 35", len(entries))
	}

	event1 := replayEventsMust(t, entries, "event", 1, "")
	assertReplayEventsAt(t, event1, "2026-12-17T10:00:00+08:00", replayEventsMillis(t, "2026-12-17T10:00:00+08:00"))
	assertReplayEventsSessions(t, event1, "engineer-1", []string{"engineer-1"})
	if event1.Action != "In progress" || event1.Item != "Unit 15 Unit fifteen" ||
		event1.Reason != "Starts at the lower bound" || event1.Causes != "No registered cause" ||
		event1.Backfilled {
		t.Errorf("event 1 = %+v", event1)
	}

	event2 := replayEventsMust(t, entries, "event", 2, "")
	assertReplayEventsSessions(t, event2, "service", []string{})
	if event2.Action != "Landed" || event2.Causes != "Train 3 (example/app): landed unit 17" ||
		event2.Reason != "None" {
		t.Errorf("event 2 = %+v", event2)
	}
	if _, ok := replayEventsLookup(entries, "event", 10, ""); ok {
		t.Error("event at the upper bound appeared in results")
	}
	if _, ok := replayEventsLookup(entries, "event", 11, ""); ok {
		t.Error("event before from appeared in results")
	}

	wait11Start := replayEventsMust(t, entries, "wait", 11, "start")
	assertReplayEventsAt(t, wait11Start, "2026-12-17T11:00:00+08:00", replayEventsMillis(t, "2026-12-17T11:00:00+08:00"))
	assertReplayEventsSessions(t, wait11Start, "engineer-1", []string{"engineer-1"})
	if wait11Start.Action != "Waiting" || wait11Start.WaitKind != "Waiting for machine load" ||
		wait11Start.WaitTarget != "" || wait11Start.Item != "Unit 15 Unit fifteen" ||
		wait11Start.Reason != "Two end-to-end test runs are using every core" {
		t.Errorf("wait 11 start = %+v", wait11Start)
	}
	wait11End := replayEventsMust(t, entries, "wait", 11, "end")
	assertReplayEventsAt(t, wait11End, "2026-12-17T11:25:00+08:00", replayEventsMillis(t, "2026-12-17T11:25:00+08:00"))
	assertReplayEventsSessions(t, wait11End, "engineer-1", []string{"engineer-1"})

	wait12Start := replayEventsMust(t, entries, "wait", 12, "start")
	assertReplayEventsSessions(t, wait12Start, "engineer-2", []string{"engineer-2"})
	if wait12Start.WaitKind != "Waiting for an answer from architect-a" ||
		wait12Start.WaitTarget != "architect-a" ||
		wait12Start.Item != "Work item 41 Follow-up work" ||
		wait12Start.Reason != "Need a ruling on the conflict" {
		t.Errorf("wait 12 start = %+v", wait12Start)
	}
	wait12End := replayEventsMust(t, entries, "wait", 12, "end")
	assertReplayEventsAt(t, wait12End, "2026-12-17T13:10:00+08:00", replayEventsMillis(t, "2026-12-17T13:10:00+08:00"))
	assertReplayEventsSessions(t, wait12End, "engineer-2", []string{"engineer-2"})

	wait13Start := replayEventsMust(t, entries, "wait", 13, "start")
	assertReplayEventsSessions(t, wait13Start, "engineer-2", []string{"engineer-2"})
	if wait13Start.WaitKind != "Waiting because of a conflict with Unit 12 Unit twelve example/app#12" ||
		wait13Start.WaitTarget != "Unit 12 Unit twelve example/app#12" {
		t.Errorf("wait 13 start = %+v", wait13Start)
	}
	wait13End := replayEventsMust(t, entries, "wait", 13, "end")
	assertReplayEventsSessions(t, wait13End, "architect-a", []string{"architect-a"})

	wait14Start := replayEventsMust(t, entries, "wait", 14, "start")
	if wait14Start.WaitKind != "Waiting for an external condition" || wait14Start.WaitTarget != "" ||
		wait14Start.Part != "start" {
		t.Errorf("wait 14 start = %+v", wait14Start)
	}
	if _, ok := replayEventsLookup(entries, "wait", 14, "end"); ok {
		t.Error("open wait 14 has an end entry")
	}
	wait15Start := replayEventsMust(t, entries, "wait", 15, "start")
	assertReplayEventsAt(t, wait15Start, "2026-12-17T15:10:00+08:00", replayEventsMillis(t, "2026-12-17T15:10:00+08:00"))
	wait15End := replayEventsMust(t, entries, "wait", 15, "end")
	assertReplayEventsAt(t, wait15End, "2026-12-17T15:20:00+08:00", replayEventsMillis(t, "2026-12-17T15:20:00+08:00"))

	pending21Raise := replayEventsMust(t, entries, "pending", 21, "raise")
	assertReplayEventsAt(t, pending21Raise, "2026-12-17T12:00:00+08:00", replayEventsMillis(t, "2026-12-17T12:00:00+08:00"))
	assertReplayEventsSessions(t, pending21Raise, "architect-a", []string{"architect-a"})
	if pending21Raise.Action != "Pending" || pending21Raise.Item != "Unit 15 Unit fifteen" ||
		pending21Raise.Text != "Deploy to the test environment?" || pending21Raise.Reason != "None" {
		t.Errorf("pending 21 raise = %+v", pending21Raise)
	}
	pending21Resolve := replayEventsMust(t, entries, "pending", 21, "resolve")
	assertReplayEventsAt(t, pending21Resolve, "2026-12-17T12:10:00+08:00", replayEventsMillis(t, "2026-12-17T12:10:00+08:00"))
	assertReplayEventsSessions(t, pending21Resolve, "engineer-1", []string{"engineer-1"})
	if pending21Resolve.Text != "Deploy" || pending21Resolve.Reason != "None" {
		t.Errorf("pending 21 resolve = %+v", pending21Resolve)
	}
	replayEventsMust(t, entries, "pending", 22, "raise")
	if _, ok := replayEventsLookup(entries, "pending", 22, "resolve"); ok {
		t.Error("open pending 22 has a resolve entry")
	}

	decision31 := replayEventsMust(t, entries, "decision", 31, "")
	assertReplayEventsAt(t, decision31, "2026-12-17T12:30:00+08:00", replayEventsMillis(t, "2026-12-17T12:30:00+08:00"))
	assertReplayEventsSessions(t, decision31, "architect-a", []string{"architect-a"})
	if decision31.Action != "Decision" || decision31.Item != "No item" ||
		decision31.Text != "Ship the replay page without diagnostics?: Ship without diagnostics" ||
		decision31.Reason != "Diagnostics can wait" {
		t.Errorf("decision 31 = %+v", decision31)
	}
	if _, ok := replayEventsLookup(entries, "decision", 32, ""); ok {
		t.Error("dismissal decision 32 was listed as a decision")
	}

	anomaly41Raised := replayEventsMust(t, entries, "anomaly", 41, "raised")
	assertReplayEventsAt(t, anomaly41Raised, "2026-12-17T13:00:00+08:00", replayEventsMillis(t, "2026-12-17T13:00:00+08:00"))
	assertReplayEventsSessions(t, anomaly41Raised, "engineer-1", []string{"engineer-1"})
	if anomaly41Raised.Action != "issue-left-open" || anomaly41Raised.Item != "Work item 41 Follow-up work" ||
		anomaly41Raised.Text != "issue 41 is still open" || anomaly41Raised.Reason != "None" {
		t.Errorf("anomaly 41 raised = %+v", anomaly41Raised)
	}
	anomaly41Dismissed := replayEventsMust(t, entries, "anomaly", 41, "dismissed")
	assertReplayEventsAt(t, anomaly41Dismissed, "2026-12-17T13:05:00+08:00", replayEventsMillis(t, "2026-12-17T13:05:00+08:00"))
	assertReplayEventsSessions(t, anomaly41Dismissed, "engineer-1", []string{"engineer-1"})
	if anomaly41Dismissed.Action != "issue-left-open" || anomaly41Dismissed.Reason != "Known upstream issue" {
		t.Errorf("anomaly 41 dismissed = %+v", anomaly41Dismissed)
	}
	anomaly41Cleared := replayEventsMust(t, entries, "anomaly", 41, "cleared")
	assertReplayEventsAt(t, anomaly41Cleared, "2026-12-17T13:20:00+08:00", replayEventsMillis(t, "2026-12-17T13:20:00+08:00"))
	assertReplayEventsSessions(t, anomaly41Cleared, "engineer-1", []string{"engineer-1"})
	if anomaly41Cleared.Reason != "None" || anomaly41Cleared.Action != "issue-left-open" {
		t.Errorf("anomaly 41 cleared = %+v", anomaly41Cleared)
	}

	anomaly42Raised := replayEventsMust(t, entries, "anomaly", 42, "raised")
	assertReplayEventsSessions(t, anomaly42Raised, "architect-a, engineer-2", []string{"architect-a", "engineer-2"})
	if anomaly42Raised.Action != "overdue" || anomaly42Raised.Item != "No item" ||
		anomaly42Raised.Text != "Waiting too long" {
		t.Errorf("anomaly 42 raised = %+v", anomaly42Raised)
	}
	if _, ok := replayEventsLookup(entries, "anomaly", 42, "dismissed"); ok {
		t.Error("open anomaly 42 has a dismissed entry")
	}
	if _, ok := replayEventsLookup(entries, "anomaly", 42, "cleared"); ok {
		t.Error("open anomaly 42 has a cleared entry")
	}

	anomaly43Raised := replayEventsMust(t, entries, "anomaly", 43, "raised")
	assertReplayEventsAt(t, anomaly43Raised, "2026-12-17T15:15:00+08:00", replayEventsMillis(t, "2026-12-17T15:15:00+08:00"))
	assertReplayEventsSessions(t, anomaly43Raised, "engineer-2", []string{"engineer-2"})
	if anomaly43Raised.Action != "unknown-kind-x" ||
		anomaly43Raised.Item != "Unit 12 Unit twelve example/app#12" ||
		anomaly43Raised.Text != "Something unknown happened" {
		t.Errorf("anomaly 43 raised = %+v", anomaly43Raised)
	}
	anomaly43Dismissed := replayEventsMust(t, entries, "anomaly", 43, "dismissed")
	assertReplayEventsAt(t, anomaly43Dismissed, "2026-12-17T15:20:00+08:00", replayEventsMillis(t, "2026-12-17T15:20:00+08:00"))
	if anomaly43Dismissed.Reason != "Not reproducible" || anomaly43Dismissed.Action != "unknown-kind-x" {
		t.Errorf("anomaly 43 dismissed = %+v", anomaly43Dismissed)
	}
	anomaly43Cleared := replayEventsMust(t, entries, "anomaly", 43, "cleared")
	assertReplayEventsAt(t, anomaly43Cleared, "2026-12-17T15:30:00+08:00", replayEventsMillis(t, "2026-12-17T15:30:00+08:00"))
	if anomaly43Cleared.Reason != "None" {
		t.Errorf("anomaly 43 cleared = %+v", anomaly43Cleared)
	}
}

// TestReplayOrderSameTimeAndBounds checks same-time ordering across categories
// and ids, start before end, and the from, to and current-time bounds.
func TestReplayOrderSameTimeAndBounds(t *testing.T) {
	ctx := openReplayEventsPage(t)
	doc := replayEventsSample(t, "events-order")

	allKeys := []string{
		"event:50:",
		"event:9:",
		"event:10:",
		"event:20:",
		"wait:3:start",
		"wait:7:start",
		"wait:7:end",
		"pending:4:raise",
		"pending:4:resolve",
		"decision:2:",
		"anomaly:1:raised",
		"anomaly:1:dismissed",
		"anomaly:1:cleared",
		"event:53:",
		"event:54:",
	}

	cases := []struct {
		name    string
		timeMs  any
		wantKey []string
	}{
		{
			name:    "range end",
			timeMs:  replayEventsMillis(t, "2026-12-17T18:00:00+08:00"),
			wantKey: allKeys,
		},
		{
			name:    "current time includes entry at current",
			timeMs:  replayEventsMillis(t, "2026-12-17T12:30:00+08:00"),
			wantKey: allKeys[:14],
		},
		{
			name:    "current time excludes later entries",
			timeMs:  replayMillisBefore(t, "2026-12-17T12:30:00+08:00"),
			wantKey: allKeys[:13],
		},
		{
			name:    "current time at tie",
			timeMs:  replayEventsMillis(t, "2026-12-17T12:00:00+08:00"),
			wantKey: allKeys[:13],
		},
		{
			name:    "before playback current is from",
			timeMs:  nil,
			wantKey: []string{"event:50:"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries := runReplayEventsBuild(t, ctx, doc, tc.timeMs, nil)
			if got := replayEventsKeys(entries); !slices.Equal(got, tc.wantKey) {
				t.Fatalf("entry keys = %v, want %v", got, tc.wantKey)
			}
		})
	}
}

func replayMillisBefore(t *testing.T, value string) int64 {
	t.Helper()
	return replayEventsMillis(t, value) - 1
}

// TestReplayOrderEntryKindBounds checks the from, to and current-time bounds
// for every entry kind, waits filtered by display time and anomaly dismissal
// filtering independent of the anomaly's other parts.
func TestReplayOrderEntryKindBounds(t *testing.T) {
	ctx := openReplayEventsPage(t)
	doc := replayEventsSample(t, "events-boundaries")

	allKeys := []string{
		"event:102:",
		"wait:201:end",
		"wait:202:start",
		"pending:301:resolve",
		"pending:302:raise",
		"decision:402:",
		"anomaly:502:raised",
		"anomaly:502:dismissed",
		"anomaly:502:cleared",
		"anomaly:507:dismissed",
		"wait:208:start",
		"anomaly:508:raised",
		"anomaly:509:dismissed",
		"anomaly:508:cleared",
		"wait:211:start",
		"pending:308:raise",
		"wait:210:start",
		"event:103:",
		"wait:205:start",
		"wait:211:end",
		"pending:305:raise",
		"pending:308:resolve",
		"decision:403:",
		"anomaly:505:raised",
		"anomaly:505:dismissed",
		"anomaly:505:cleared",
		"anomaly:510:raised",
		"event:104:",
		"wait:205:end",
		"wait:206:start",
		"pending:305:resolve",
		"pending:306:raise",
		"decision:404:",
		"anomaly:506:raised",
		"anomaly:506:dismissed",
		"anomaly:506:cleared",
		"anomaly:510:dismissed",
		"anomaly:510:cleared",
		"wait:208:end",
	}

	cases := []struct {
		name    string
		timeMs  any
		wantKey []string
	}{
		{
			name:    "range end and current after to",
			timeMs:  replayEventsMillis(t, "2026-12-17T19:00:00+08:00"),
			wantKey: allKeys,
		},
		{
			name:    "current at 14 excludes later entries",
			timeMs:  replayEventsMillis(t, "2026-12-17T14:00:00+08:00"),
			wantKey: allKeys[:27],
		},
		{
			name:    "current before 14 excludes entries at 14",
			timeMs:  replayMillisBefore(t, "2026-12-17T14:00:00+08:00"),
			wantKey: allKeys[:17],
		},
		{
			name:    "current defaults to from",
			timeMs:  nil,
			wantKey: allKeys[:10],
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries := runReplayEventsBuild(t, ctx, doc, tc.timeMs, nil)
			if got := replayEventsKeys(entries); !slices.Equal(got, tc.wantKey) {
				t.Fatalf("entry keys = %v, want %v", got, tc.wantKey)
			}
		})
	}

	atRangeEnd := runReplayEventsBuild(t, ctx, doc, replayEventsMillis(t, "2026-12-17T19:00:00+08:00"), nil)
	replayEventsMust(t, atRangeEnd, "wait", 208, "start")
	replayEventsMust(t, atRangeEnd, "wait", 208, "end")
	replayEventsMust(t, atRangeEnd, "wait", 210, "start")
	for _, rejected := range []struct {
		kind string
		id   int64
		part string
	}{
		{"wait", 209, "start"},
		{"wait", 209, "end"},
		{"anomaly", 508, "dismissed"},
		{"anomaly", 509, "raised"},
		{"anomaly", 509, "cleared"},
	} {
		if _, ok := replayEventsLookup(atRangeEnd, rejected.kind, rejected.id, rejected.part); ok {
			t.Errorf("%s id %d part %q appeared in results", rejected.kind, rejected.id, rejected.part)
		}
	}
	atCurrent := runReplayEventsBuild(t, ctx, doc, replayEventsMillis(t, "2026-12-17T14:00:00+08:00"), nil)
	replayEventsMust(t, atCurrent, "wait", 210, "start")
	if _, ok := replayEventsLookup(atCurrent, "wait", 208, "end"); ok {
		t.Error("wait 208 end after current appeared in results")
	}
}

// TestReplayEventsSessionAttribution checks that each entry is attributed to
// the sessions in the attribution table.
func TestReplayEventsSessionAttribution(t *testing.T) {
	ctx := openReplayEventsPage(t)
	doc := replayEventsSample(t, "events-model")
	timeMs := replayEventsMillis(t, "2026-12-17T18:00:00+08:00")
	entries := runReplayEventsBuild(t, ctx, doc, timeMs, nil)

	checks := []struct {
		kind     string
		id       int64
		part     string
		session  string
		sessions []string
	}{
		{"event", 1, "", "engineer-1", []string{"engineer-1"}},
		{"event", 2, "", "service", []string{}},
		{"event", 12, "", "engineer-1", []string{"engineer-1"}},
		{"event", 15, "", "engineer-1", []string{"engineer-1"}},
		{"event", 16, "", "engineer-1", []string{"engineer-1"}},
		{"event", 3, "", "engineer-1", []string{"engineer-1"}},
		{"event", 4, "", "engineer-2", []string{"engineer-2"}},
		{"event", 5, "", "architect-a", []string{"architect-a"}},
		{"event", 6, "", "architect-a", []string{"architect-a"}},
		{"event", 7, "", "engineer-2", []string{"engineer-2"}},
		{"event", 17, "", "engineer-1", []string{"engineer-1"}},
		{"event", 8, "", "engineer-1", []string{"engineer-1"}},
		{"event", 9, "", "architect-a", []string{"architect-a"}},
		{"event", 14, "", "engineer-1", []string{"engineer-1"}},
		{"event", 13, "", "engineer-2", []string{"engineer-2"}},
		{"wait", 11, "start", "engineer-1", []string{"engineer-1"}},
		{"wait", 11, "end", "engineer-1", []string{"engineer-1"}},
		{"wait", 12, "start", "engineer-2", []string{"engineer-2"}},
		{"wait", 12, "end", "engineer-2", []string{"engineer-2"}},
		{"wait", 13, "start", "engineer-2", []string{"engineer-2"}},
		{"wait", 13, "end", "architect-a", []string{"architect-a"}},
		{"wait", 14, "start", "engineer-1", []string{"engineer-1"}},
		{"wait", 15, "start", "engineer-2", []string{"engineer-2"}},
		{"wait", 15, "end", "engineer-2", []string{"engineer-2"}},
		{"pending", 21, "raise", "architect-a", []string{"architect-a"}},
		{"pending", 21, "resolve", "engineer-1", []string{"engineer-1"}},
		{"pending", 22, "raise", "architect-a", []string{"architect-a"}},
		{"decision", 31, "", "architect-a", []string{"architect-a"}},
		{"anomaly", 41, "raised", "engineer-1", []string{"engineer-1"}},
		{"anomaly", 41, "dismissed", "engineer-1", []string{"engineer-1"}},
		{"anomaly", 41, "cleared", "engineer-1", []string{"engineer-1"}},
		{"anomaly", 42, "raised", "architect-a, engineer-2", []string{"architect-a", "engineer-2"}},
		{"anomaly", 43, "raised", "engineer-2", []string{"engineer-2"}},
		{"anomaly", 43, "dismissed", "engineer-2", []string{"engineer-2"}},
		{"anomaly", 43, "cleared", "engineer-2", []string{"engineer-2"}},
	}
	for _, tc := range checks {
		entry := replayEventsMust(t, entries, tc.kind, tc.id, tc.part)
		assertReplayEventsSessions(t, entry, tc.session, tc.sessions)
	}
}

// TestReplayFilterSessionsAndAll checks session filtering and the
// all-sessions view across entry kinds and shared dismissals.
func TestReplayFilterSessionsAndAll(t *testing.T) {
	ctx := openReplayEventsPage(t)
	doc := replayEventsSample(t, "events-model")
	timeMs := replayEventsMillis(t, "2026-12-17T18:00:00+08:00")

	all := runReplayEventsBuild(t, ctx, doc, timeMs, nil)
	allEmpty := runReplayEventsBuild(t, ctx, doc, timeMs, "")
	if !slices.Equal(replayEventsKeys(all), replayEventsKeys(allEmpty)) {
		t.Fatalf("all session keys = %v, empty session keys = %v", replayEventsKeys(all), replayEventsKeys(allEmpty))
	}
	if len(all) != 35 {
		t.Fatalf("len(all) = %d, want 35", len(all))
	}

	sessionCases := []struct {
		session string
		want    []string
	}{
		{
			session: "engineer-1",
			want: []string{
				"event:1:",
				"event:12:",
				"event:15:",
				"event:16:",
				"wait:11:start",
				"wait:11:end",
				"event:3:",
				"pending:21:resolve",
				"event:17:",
				"anomaly:41:raised",
				"anomaly:41:dismissed",
				"anomaly:41:cleared",
				"event:8:",
				"wait:14:start",
				"event:14:",
			},
		},
		{
			session: "engineer-2",
			want: []string{
				"event:4:",
				"event:7:",
				"wait:12:start",
				"wait:12:end",
				"wait:13:start",
				"anomaly:42:raised",
				"wait:15:start",
				"anomaly:43:raised",
				"wait:15:end",
				"anomaly:43:dismissed",
				"anomaly:43:cleared",
				"event:13:",
			},
		},
		{
			session: "architect-a",
			want: []string{
				"event:5:",
				"event:6:",
				"pending:21:raise",
				"decision:31:",
				"wait:13:end",
				"event:9:",
				"pending:22:raise",
				"anomaly:42:raised",
			},
		},
	}
	for _, tc := range sessionCases {
		t.Run(tc.session, func(t *testing.T) {
			entries := runReplayEventsBuild(t, ctx, doc, timeMs, tc.session)
			if got := replayEventsKeys(entries); !slices.Equal(got, tc.want) {
				t.Errorf("%s filter keys = %v, want %v", tc.session, got, tc.want)
			}
			for _, entry := range entries {
				if !slices.Contains(entry.Sessions, tc.session) {
					t.Errorf("%s filter returned entry with sessions %v", tc.session, entry.Sessions)
				}
			}
		})
	}

	if serviceEntries := runReplayEventsBuild(t, ctx, doc, timeMs, "service"); len(serviceEntries) != 0 {
		t.Errorf("service filter returned %v, want no entries", replayEventsKeys(serviceEntries))
	}
	if unknownEntries := runReplayEventsBuild(t, ctx, doc, timeMs, "unknown-session"); len(unknownEntries) != 0 {
		t.Errorf("unknown session filter returned %v, want no entries", replayEventsKeys(unknownEntries))
	}

	shared := replayEventsSample(t, "events-shared-dismissal")
	wantSharedAll := []string{
		"anomaly:41:raised",
		"anomaly:42:raised",
		"anomaly:41:dismissed",
		"decision:9:",
		"anomaly:43:raised",
		"anomaly:43:dismissed",
		"anomaly:45:raised",
		"anomaly:46:raised",
		"anomaly:45:dismissed",
		"decision:12:",
	}
	if got := replayEventsKeys(runReplayEventsBuild(t, ctx, shared, timeMs, nil)); !slices.Equal(got, wantSharedAll) {
		t.Errorf("shared dismissal all keys = %v, want %v", got, wantSharedAll)
	}

	sharedCases := []struct {
		session string
		want    []string
	}{
		{"engineer-1", []string{"anomaly:41:raised", "anomaly:41:dismissed", "decision:12:"}},
		{"architect-a", []string{"anomaly:42:raised", "anomaly:41:dismissed", "decision:9:", "anomaly:46:raised", "anomaly:45:dismissed"}},
		{"engineer-2", []string{"anomaly:43:raised", "anomaly:43:dismissed", "anomaly:45:raised", "anomaly:45:dismissed"}},
		{"engineer-3", []string{}},
	}
	for _, tc := range sharedCases {
		t.Run("shared "+tc.session, func(t *testing.T) {
			got := replayEventsKeys(runReplayEventsBuild(t, ctx, shared, timeMs, tc.session))
			if len(got) == 0 && len(tc.want) == 0 {
				return
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("session %s keys = %v, want %v", tc.session, got, tc.want)
			}
		})
	}
}

// TestReplayEventsReasonsCausesAndBackfill checks reason and note fallback,
// cause text and both backfill conditions.
func TestReplayEventsReasonsCausesAndBackfill(t *testing.T) {
	ctx := openReplayEventsPage(t)
	doc := replayEventsSample(t, "events-model")
	timeMs := replayEventsMillis(t, "2026-12-17T18:00:00+08:00")
	entries := runReplayEventsBuild(t, ctx, doc, timeMs, nil)

	noteCases := []struct {
		id   int64
		want string
	}{
		{3, "Tests failed on the review machine"},
		{4, "Left the train to fix a conflict"},
		{5, "Superseded by another unit"},
		{6, "Follow-up needed"},
		{7, "None"},
	}
	for _, tc := range noteCases {
		entry := replayEventsMust(t, entries, "event", tc.id, "")
		if entry.Reason != tc.want {
			t.Errorf("event %d reason = %q, want %q", tc.id, entry.Reason, tc.want)
		}
	}

	event8 := replayEventsMust(t, entries, "event", 8, "")
	if event8.Reason != "All three work items are complete and targeted tests pass" {
		t.Errorf("event 8 reason = %q", event8.Reason)
	}
	if want := "Decision 31 (example/app): Ship the replay page?; Unit 7 (example/app#7) Submitted (deleted)"; event8.Causes != want {
		t.Errorf("event 8 causes = %q, want %q", event8.Causes, want)
	}
	if got := replayEventsMust(t, entries, "event", 9, "").Causes; got != "No registered cause" {
		t.Errorf("event 9 causes = %q, want No registered cause", got)
	}
	if got := replayEventsMust(t, entries, "event", 2, "").Causes; got != "Train 3 (example/app): landed unit 17" {
		t.Errorf("event 2 causes = %q", got)
	}

	event12 := replayEventsMust(t, entries, "event", 12, "")
	if !event12.Backfilled {
		t.Error("event 12 backfilled = false, want true for backfilled flag")
	}
	assertReplayEventsAt(t, event12, "2026-12-17T10:30:00+08:00", replayEventsMillis(t, "2026-12-17T10:30:00+08:00"))
	event13 := replayEventsMust(t, entries, "event", 13, "")
	if !event13.Backfilled {
		t.Error("event 13 backfilled = false, want true for occurred_at before at")
	}
	assertReplayEventsAt(t, event13, "2026-12-17T17:30:00+08:00", replayEventsMillis(t, "2026-12-17T17:30:00+08:00"))
	event14 := replayEventsMust(t, entries, "event", 14, "")
	if !event14.Backfilled {
		t.Error("event 14 backfilled = false, want true for occurred_at before at")
	}
	assertReplayEventsAt(t, event14, "2026-12-17T14:40:00+08:00", replayEventsMillis(t, "2026-12-17T14:40:00+08:00"))
	if replayEventsMust(t, entries, "event", 15, "").Backfilled {
		t.Error("event 15 backfilled = true, want false when occurred_at equals at")
	}
	event16 := replayEventsMust(t, entries, "event", 16, "")
	if event16.Backfilled {
		t.Error("event 16 backfilled = true, want false when occurred_at is after at")
	}
	assertReplayEventsAt(t, event16, "2026-12-17T10:40:00+08:00", replayEventsMillis(t, "2026-12-17T10:40:00+08:00"))
	if replayEventsMust(t, entries, "event", 1, "").Backfilled {
		t.Error("event 1 backfilled = true, want false")
	}

	inline := replayEventsInlineDoc([]map[string]any{
		{
			"id": 201, "at": "2026-12-17T10:10:00+08:00", "occurred_at": nil,
			"display_at": "2026-12-17T10:10:00+08:00", "by": "engineer-1",
			"item":  map[string]any{"id": 1, "kind": "unit", "title": "Unit one", "issue": nil, "status": "Created"},
			"event": "returned", "commit": "", "note": "Ignored note", "reason": "Explicit return reason",
			"causes": []any{}, "corrected_at": nil, "backfilled": false,
		},
		{
			"id": 202, "at": "2026-12-17T10:15:00+08:00", "occurred_at": nil,
			"display_at": "2026-12-17T10:15:00+08:00", "by": "engineer-1",
			"item":  map[string]any{"id": 1, "kind": "unit", "title": "Unit one", "issue": nil, "status": "Created"},
			"event": "returned", "commit": "", "note": "", "reason": "",
			"causes": []any{}, "corrected_at": nil, "backfilled": false,
		},
		{
			"id": 203, "at": "2026-12-17T10:20:00+08:00", "occurred_at": "2026-12-17T10:30:00+08:00",
			"display_at": "2026-12-17T10:30:00+08:00", "by": "engineer-1",
			"item":  map[string]any{"id": 1, "kind": "unit", "title": "Unit one", "issue": nil, "status": "Created"},
			"event": "submitted", "commit": "", "note": "", "reason": "Flag wins",
			"causes": []any{}, "corrected_at": nil, "backfilled": true,
		},
	})
	inlineEntries := runReplayEventsBuild(t, ctx, inline, timeMs, nil)
	if got := replayEventsMust(t, inlineEntries, "event", 201, "").Reason; got != "Explicit return reason" {
		t.Errorf("inline returned 201 reason = %q, want Explicit return reason", got)
	}
	if got := replayEventsMust(t, inlineEntries, "event", 202, "").Reason; got != "None" {
		t.Errorf("inline returned 202 reason = %q, want None", got)
	}
	event203 := replayEventsMust(t, inlineEntries, "event", 203, "")
	if !event203.Backfilled {
		t.Error("inline event 203 backfilled = false, want true when backfilled flag is set")
	}
	assertReplayEventsAt(t, event203, "2026-12-17T10:30:00+08:00", replayEventsMillis(t, "2026-12-17T10:30:00+08:00"))
}

func replayEventsInlineDoc(events []map[string]any) map[string]any {
	return map[string]any{
		"now":            "2026-12-17T18:00:00+08:00",
		"from":           "2026-12-17T10:00:00+08:00",
		"to":             "2026-12-17T18:00:00+08:00",
		"projects":       []string{"example/app"},
		"bucket_seconds": 60,
		"raw_since":      "2026-09-19T15:00:00+08:00",
		"items":          []any{},
		"initial":        []any{},
		"events":         events,
		"waits":          []any{},
		"pendings":       []any{},
		"decisions":      []any{},
		"anomalies":      []any{},
		"gaps":           []any{},
		"sessions":       []any{},
		"drops":          []any{},
	}
}

// TestReplayEventsSubMillisecondPrecision checks that sub-millisecond
// timestamps order entries and drive the backfill comparison.
func TestReplayEventsSubMillisecondPrecision(t *testing.T) {
	ctx := openReplayEventsPage(t)
	doc := replayEventsInlineDoc([]map[string]any{
		{
			"id": 301, "at": "2026-12-17T03:00:01.000900Z",
			"occurred_at": "2026-12-17T03:00:01.000100Z",
			"display_at":  "2026-12-17T03:00:01.000100Z", "by": "engineer-1",
			"item":  map[string]any{"id": 1, "kind": "unit", "title": "Unit one", "issue": nil, "status": "Submitted"},
			"event": "submitted", "commit": "", "note": "", "reason": "Sub-millisecond backfill",
			"causes": []any{}, "corrected_at": nil, "backfilled": false,
		},
		{
			"id": 302, "at": "2026-12-17T03:00:00.000900Z", "occurred_at": nil,
			"display_at": "2026-12-17T03:00:00.000900Z", "by": "engineer-1",
			"item":  map[string]any{"id": 1, "kind": "unit", "title": "Unit one", "issue": nil, "status": "In progress"},
			"event": "started", "commit": "", "note": "", "reason": "Later in the same millisecond",
			"causes": []any{}, "corrected_at": nil, "backfilled": false,
		},
	})
	doc["waits"] = []any{
		map[string]any{
			"id": 303, "item": map[string]any{"id": 1, "kind": "unit", "title": "Unit one", "issue": nil, "status": "In progress"},
			"kind": "load", "waited_session": nil, "waited_item": nil, "reason": "Earlier in the same millisecond",
			"started_at": "2026-12-17T03:00:00.000100Z", "started_by": "engineer-1",
			"start_occurred_at": nil, "ended_at": nil, "ended_by": nil, "ended_how": nil, "end_occurred_at": nil,
		},
	}
	timeMs := replayEventsMillis(t, "2026-12-17T18:00:00+08:00")
	entries := runReplayEventsBuild(t, ctx, doc, timeMs, nil)
	wantKeys := []string{"wait:303:start", "event:302:", "event:301:"}
	if got := replayEventsKeys(entries); !slices.Equal(got, wantKeys) {
		t.Errorf("entry keys = %v, want %v", got, wantKeys)
	}
	event301 := replayEventsMust(t, entries, "event", 301, "")
	if !event301.Backfilled {
		t.Error("event 301 backfilled = false, want true for sub-millisecond occurred_at before at")
	}
	if event301.At != "2026-12-17T03:00:01.000100Z" {
		t.Errorf("event 301 at = %q, want display time", event301.At)
	}
}

// TestReplayEventsRFC3339SmallYear checks that RFC 3339 years below 100 keep
// their year instead of shifting into the 1900s.
func TestReplayEventsRFC3339SmallYear(t *testing.T) {
	ctx := openReplayEventsPage(t)
	doc := replayEventsInlineDoc([]map[string]any{
		{
			"id": 601, "at": "0026-12-17T10:30:00+08:00", "occurred_at": nil,
			"display_at": "0026-12-17T10:30:00+08:00", "by": "engineer-1",
			"item":  map[string]any{"id": 1, "kind": "unit", "title": "Unit one", "issue": nil, "status": "In progress"},
			"event": "started", "commit": "", "note": "", "reason": "Small year",
			"causes": []any{}, "corrected_at": nil, "backfilled": false,
		},
	})
	doc["now"] = "0026-12-17T18:00:00+08:00"
	doc["from"] = "0026-12-17T10:00:00+08:00"
	doc["to"] = "0026-12-17T18:00:00+08:00"
	doc["raw_since"] = "0026-09-19T15:00:00+08:00"
	timeMs := replayEventsMillis(t, "0026-12-17T18:00:00+08:00")
	entries := runReplayEventsBuild(t, ctx, doc, timeMs, nil)
	wantKeys := []string{"event:601:"}
	if got := replayEventsKeys(entries); !slices.Equal(got, wantKeys) {
		t.Fatalf("entry keys = %v, want %v", got, wantKeys)
	}
	event601 := replayEventsMust(t, entries, "event", 601, "")
	assertReplayEventsAt(t, event601, "0026-12-17T10:30:00+08:00", replayEventsMillis(t, "0026-12-17T10:30:00+08:00"))
}

// TestReplayEventsSharedDismissal checks that a shared dismissal decision is
// omitted and its anomalies merge into one dismissal entry.
func TestReplayEventsSharedDismissal(t *testing.T) {
	ctx := openReplayEventsPage(t)
	doc := replayEventsSample(t, "events-shared-dismissal")
	timeMs := replayEventsMillis(t, "2026-12-17T18:00:00+08:00")
	entries := runReplayEventsBuild(t, ctx, doc, timeMs, nil)

	decisionCount := 0
	dismissedCount := 0
	for _, entry := range entries {
		if entry.Kind == "decision" {
			decisionCount++
		}
		if entry.Kind == "anomaly" && entry.Part == "dismissed" {
			dismissedCount++
		}
	}
	if decisionCount != 2 {
		t.Errorf("decision entries = %d, want 2", decisionCount)
	}
	if dismissedCount != 3 {
		t.Errorf("dismissed entries = %d, want 3", dismissedCount)
	}
	if _, ok := replayEventsLookup(entries, "decision", 7, ""); ok {
		t.Error("shared dismissal decision 7 was listed as a decision")
	}
	if _, ok := replayEventsLookup(entries, "decision", 10, ""); ok {
		t.Error("missing dismissal decision 10 was listed as a decision")
	}
	replayEventsMust(t, entries, "decision", 9, "")
	replayEventsMust(t, entries, "decision", 12, "")

	merged7 := replayEventsMust(t, entries, "anomaly", 41, "dismissed")
	assertReplayEventsAt(t, merged7, "2026-12-17T13:08:00+08:00", replayEventsMillis(t, "2026-12-17T13:08:00+08:00"))
	assertReplayEventsSessions(t, merged7, "engineer-1, architect-a", []string{"engineer-1", "architect-a"})
	if merged7.Action != "issue-left-open, overdue" ||
		merged7.Text != "issue 41 is still open; Unit 12 has waited too long" ||
		merged7.Reason != "Shared decision reason" ||
		merged7.Item != "Unit 1 Unit one; Unit 2 Unit two" {
		t.Errorf("merged dismissal 7 = %+v", merged7)
	}
	if _, ok := replayEventsLookup(entries, "anomaly", 42, "dismissed"); ok {
		t.Error("anomaly 42 got its own dismissal entry while sharing decision 7")
	}
	replayEventsMust(t, entries, "anomaly", 41, "raised")
	replayEventsMust(t, entries, "anomaly", 42, "raised")

	merged10 := replayEventsMust(t, entries, "anomaly", 45, "dismissed")
	assertReplayEventsAt(t, merged10, "2026-12-17T14:10:00+08:00", replayEventsMillis(t, "2026-12-17T14:10:00+08:00"))
	assertReplayEventsSessions(t, merged10, "engineer-2, architect-a", []string{"engineer-2", "architect-a"})
	if merged10.Action != "overdue" || merged10.Text != "Anomaly 45; Anomaly 46" ||
		merged10.Reason != "Fallback shared reason" || merged10.Item != "No item" {
		t.Errorf("merged dismissal 10 = %+v", merged10)
	}
	if _, ok := replayEventsLookup(entries, "anomaly", 46, "dismissed"); ok {
		t.Error("anomaly 46 got its own dismissal entry while sharing decision 10")
	}

	single43 := replayEventsMust(t, entries, "anomaly", 43, "dismissed")
	assertReplayEventsAt(t, single43, "2026-12-17T13:20:00+08:00", replayEventsMillis(t, "2026-12-17T13:20:00+08:00"))
	assertReplayEventsSessions(t, single43, "engineer-2", []string{"engineer-2"})
	if single43.Action != "issue-closed-early" || single43.Text != "Separate anomaly" ||
		single43.Reason != "Not reproducible" || single43.Item != "No item" {
		t.Errorf("single dismissal 43 = %+v", single43)
	}
}

// TestReplaySharedDismissalBounds checks range and current-time bounds for
// shared dismissal groups and that out-of-bounds anomalies do not join them.
func TestReplaySharedDismissalBounds(t *testing.T) {
	ctx := openReplayEventsPage(t)
	doc := replayEventsSample(t, "events-shared-boundaries")

	allKeys := []string{
		"anomaly:711:dismissed",
		"anomaly:724:dismissed",
		"anomaly:723:dismissed",
		"anomaly:717:dismissed",
	}
	cases := []struct {
		name    string
		timeMs  any
		wantKey []string
	}{
		{
			name:    "current after to",
			timeMs:  replayEventsMillis(t, "2026-12-17T19:00:00+08:00"),
			wantKey: allKeys,
		},
		{
			name:    "current at shared decision",
			timeMs:  replayEventsMillis(t, "2026-12-17T14:00:00+08:00"),
			wantKey: allKeys,
		},
		{
			name:    "current after future member dismissal",
			timeMs:  replayEventsMillis(t, "2026-12-17T14:05:00+08:00"),
			wantKey: allKeys,
		},
		{
			name:    "current before shared decision",
			timeMs:  replayEventsMillis(t, "2026-12-17T13:59:00+08:00"),
			wantKey: allKeys[:3],
		},
		{
			name:    "current defaults to from",
			timeMs:  nil,
			wantKey: allKeys[:1],
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries := runReplayEventsBuild(t, ctx, doc, tc.timeMs, nil)
			if got := replayEventsKeys(entries); !slices.Equal(got, tc.wantKey) {
				t.Fatalf("entry keys = %v, want %v", got, tc.wantKey)
			}
		})
	}

	atRangeEnd := runReplayEventsBuild(t, ctx, doc, replayEventsMillis(t, "2026-12-17T19:00:00+08:00"), nil)
	merged701 := replayEventsMust(t, atRangeEnd, "anomaly", 711, "dismissed")
	assertReplayEventsAt(t, merged701, "2026-12-17T10:00:00+08:00", replayEventsMillis(t, "2026-12-17T10:00:00+08:00"))
	if merged701.Text != "Anomaly 711; Anomaly 712" || merged701.Reason != "At from" {
		t.Errorf("merged dismissal 701 = %+v", merged701)
	}
	merged706 := replayEventsMust(t, atRangeEnd, "anomaly", 724, "dismissed")
	assertReplayEventsAt(t, merged706, "2026-12-17T12:00:00+08:00", replayEventsMillis(t, "2026-12-17T12:00:00+08:00"))
	if merged706.Text != "Anomaly 724; Anomaly 725" || merged706.Reason != "Mixed members" {
		t.Errorf("merged dismissal 706 = %+v", merged706)
	}
	single723 := replayEventsMust(t, atRangeEnd, "anomaly", 723, "dismissed")
	assertReplayEventsAt(t, single723, "2026-12-17T13:10:00+08:00", replayEventsMillis(t, "2026-12-17T13:10:00+08:00"))
	if single723.Text != "Anomaly 723" || single723.Reason != "Outside members" {
		t.Errorf("single dismissal 723 = %+v", single723)
	}
	merged704End := replayEventsMust(t, atRangeEnd, "anomaly", 717, "dismissed")
	assertReplayEventsAt(t, merged704End, "2026-12-17T14:00:00+08:00", replayEventsMillis(t, "2026-12-17T14:00:00+08:00"))
	if merged704End.Text != "Anomaly 717; Anomaly 718; Anomaly 720" || merged704End.Reason != "Current shared" {
		t.Errorf("merged dismissal 704 at range end = %+v", merged704End)
	}
	for _, id := range []int64{721, 722, 726} {
		if _, ok := replayEventsLookup(atRangeEnd, "anomaly", id, "dismissed"); ok {
			t.Errorf("out-of-range anomaly %d was merged into a dismissal entry", id)
		}
	}

	atCurrent := runReplayEventsBuild(t, ctx, doc, replayEventsMillis(t, "2026-12-17T14:00:00+08:00"), nil)
	merged704Current := replayEventsMust(t, atCurrent, "anomaly", 717, "dismissed")
	if merged704Current.Text != "Anomaly 717; Anomaly 720" {
		t.Errorf("merged dismissal 704 at current = %+v", merged704Current)
	}
}

// TestReplayEventsRenderDOM checks that renderEvents renders entries with the
// expected identifiers, fields, parts and backfill marker.
func TestReplayEventsRenderDOM(t *testing.T) {
	ctx := openReplayEventsPage(t)
	doc := replayEventsSample(t, "events-model")
	timeMs := replayEventsMillis(t, "2026-12-17T18:00:00+08:00")

	entries := runReplayEventsBuild(t, ctx, doc, timeMs, nil)
	run := runReplayEventsRender(t, ctx, doc, timeMs, nil)
	if run.ReturnedEntries != len(entries) || len(run.Entries) != len(entries) {
		t.Fatalf("render returned %d and rendered %d entries, want %d", run.ReturnedEntries, len(run.Entries), len(entries))
	}
	for i, dom := range run.Entries {
		entry := entries[i]
		if dom.Class != "replay-entry" || dom.Kind != entry.Kind ||
			dom.ID != fmt.Sprint(entry.ID) || dom.At != entry.At {
			t.Errorf("DOM entry %d = %+v, want kind %s id %d at %s", i, dom, entry.Kind, entry.ID, entry.At)
		}
	}

	domEvent8 := replayEventsDOMFind(t, run.Entries, "event", "8", "")
	wantEvent8Fields := map[string]string{
		"time":    "2026-12-17 13:30:00",
		"session": "engineer-1",
		"action":  "Submitted",
		"item":    "Unit 12 Unit twelve example/app#12",
		"reason":  "All three work items are complete and targeted tests pass",
		"causes":  "Decision 31 (example/app): Ship the replay page?; Unit 7 (example/app#7) Submitted (deleted)",
	}
	assertReplayEventsMap(t, "event 8 fields", domEvent8.Fields, wantEvent8Fields)
	if len(domEvent8.Parts) != 0 || len(domEvent8.Backfilled) != 0 {
		t.Errorf("event 8 parts = %v backfilled = %v, want none", domEvent8.Parts, domEvent8.Backfilled)
	}

	domEvent12 := replayEventsDOMFind(t, run.Entries, "event", "12", "")
	if !slices.Equal(domEvent12.Backfilled, []string{"Backfilled"}) {
		t.Errorf("event 12 backfilled = %v, want [Backfilled]", domEvent12.Backfilled)
	}

	domEvent2 := replayEventsDOMFind(t, run.Entries, "event", "2", "")
	if domEvent2.Fields["session"] != "service" || domEvent2.Fields["action"] != "Landed" {
		t.Errorf("event 2 fields = %v", domEvent2.Fields)
	}

	domWait12Start := replayEventsDOMFind(t, run.Entries, "wait", "12", "start")
	wantWait12StartFields := map[string]string{
		"time":        "2026-12-17 13:00:00",
		"session":     "engineer-2",
		"action":      "Waiting",
		"item":        "Work item 41 Follow-up work",
		"wait-kind":   "Waiting for an answer from architect-a",
		"wait-target": "architect-a",
		"reason":      "Need a ruling on the conflict",
	}
	assertReplayEventsMap(t, "wait 12 start fields", domWait12Start.Fields, wantWait12StartFields)
	assertReplayEventsMap(t, "wait 12 start parts", domWait12Start.Parts, map[string]string{"start": "Started"})

	domWait11Start := replayEventsDOMFind(t, run.Entries, "wait", "11", "start")
	wantWait11StartFields := map[string]string{
		"time":      "2026-12-17 11:00:00",
		"session":   "engineer-1",
		"action":    "Waiting",
		"item":      "Unit 15 Unit fifteen",
		"wait-kind": "Waiting for machine load",
		"reason":    "Two end-to-end test runs are using every core",
	}
	assertReplayEventsMap(t, "wait 11 start fields", domWait11Start.Fields, wantWait11StartFields)
	assertReplayEventsMap(t, "wait 11 start parts", domWait11Start.Parts, map[string]string{"start": "Started"})

	domWait12End := replayEventsDOMFind(t, run.Entries, "wait", "12", "end")
	if domWait12End.Fields["session"] != "engineer-2" || domWait12End.Fields["time"] != "2026-12-17 13:10:00" {
		t.Errorf("wait 12 end fields = %v", domWait12End.Fields)
	}
	assertReplayEventsMap(t, "wait 12 end parts", domWait12End.Parts, map[string]string{"end": "Ended"})

	domPendingRaise := replayEventsDOMFind(t, run.Entries, "pending", "21", "raise")
	assertReplayEventsMap(t, "pending 21 raise parts", domPendingRaise.Parts, map[string]string{"raise": "Raised"})
	domPendingResolve := replayEventsDOMFind(t, run.Entries, "pending", "21", "resolve")
	wantPendingFields := map[string]string{
		"time":    "2026-12-17 12:10:00",
		"session": "engineer-1",
		"action":  "Pending",
		"item":    "Unit 15 Unit fifteen",
		"text":    "Deploy",
		"reason":  "None",
	}
	assertReplayEventsMap(t, "pending 21 resolve fields", domPendingResolve.Fields, wantPendingFields)
	assertReplayEventsMap(t, "pending 21 resolve parts", domPendingResolve.Parts, map[string]string{"resolve": "Resolved"})

	domDecision31 := replayEventsDOMFind(t, run.Entries, "decision", "31", "")
	wantDecisionFields := map[string]string{
		"time":    "2026-12-17 12:30:00",
		"session": "architect-a",
		"action":  "Decision",
		"item":    "No item",
		"text":    "Ship the replay page without diagnostics?: Ship without diagnostics",
		"reason":  "Diagnostics can wait",
	}
	assertReplayEventsMap(t, "decision 31 fields", domDecision31.Fields, wantDecisionFields)
	if len(domDecision31.Parts) != 0 {
		t.Errorf("decision 31 parts = %v, want none", domDecision31.Parts)
	}

	domAnomalyRaised := replayEventsDOMFind(t, run.Entries, "anomaly", "41", "raised")
	assertReplayEventsMap(t, "anomaly 41 raised parts", domAnomalyRaised.Parts, map[string]string{"raised": "Raised"})

	domAnomalyDismissed := replayEventsDOMFind(t, run.Entries, "anomaly", "41", "dismissed")
	wantAnomalyFields := map[string]string{
		"time":    "2026-12-17 13:05:00",
		"session": "engineer-1",
		"action":  "issue-left-open",
		"item":    "Work item 41 Follow-up work",
		"text":    "issue 41 is still open",
		"reason":  "Known upstream issue",
	}
	assertReplayEventsMap(t, "anomaly 41 dismissed fields", domAnomalyDismissed.Fields, wantAnomalyFields)
	assertReplayEventsMap(t, "anomaly 41 dismissed parts", domAnomalyDismissed.Parts, map[string]string{"dismissed": "Dismissed"})

	domAnomalyCleared := replayEventsDOMFind(t, run.Entries, "anomaly", "41", "cleared")
	assertReplayEventsMap(t, "anomaly 41 cleared parts", domAnomalyCleared.Parts, map[string]string{"cleared": "Cleared"})

	filteredEntries := runReplayEventsBuild(t, ctx, doc, timeMs, "engineer-2")
	filteredRun := runReplayEventsRender(t, ctx, doc, timeMs, "engineer-2")
	if filteredRun.ReturnedEntries != len(filteredEntries) || len(filteredRun.Entries) != len(filteredEntries) {
		t.Fatalf("filtered render returned %d and rendered %d entries, want %d",
			filteredRun.ReturnedEntries, len(filteredRun.Entries), len(filteredEntries))
	}
	for i, dom := range filteredRun.Entries {
		entry := filteredEntries[i]
		if dom.Kind != entry.Kind || dom.ID != fmt.Sprint(entry.ID) || dom.At != entry.At {
			t.Errorf("filtered DOM entry %d = %+v, want kind %s id %d at %s", i, dom, entry.Kind, entry.ID, entry.At)
		}
		if dom.Fields["session"] == "service" {
			t.Errorf("filtered DOM entry %d is a service entry", i)
		}
	}
	replayEventsDOMFind(t, filteredRun.Entries, "wait", "12", "end")

	emptyRun := runReplayEventsRender(t, ctx, doc, timeMs, "service")
	if emptyRun.ReturnedEntries != 0 || len(emptyRun.Entries) != 0 {
		t.Errorf("service render returned %d and rendered %d entries, want none",
			emptyRun.ReturnedEntries, len(emptyRun.Entries))
	}
}

func replayEventsDOMFind(t *testing.T, entries []replayEventsDOMEntry, kind, id, part string) replayEventsDOMEntry {
	t.Helper()
	for _, entry := range entries {
		if entry.Kind != kind || entry.ID != id {
			continue
		}
		if part == "" {
			if len(entry.Parts) == 0 {
				return entry
			}
			continue
		}
		if _, ok := entry.Parts[part]; ok {
			return entry
		}
	}
	t.Fatalf("DOM entry %s id %s part %q not found", kind, id, part)
	return replayEventsDOMEntry{}
}

func assertReplayEventsMap(t *testing.T, label string, got, want map[string]string) {
	t.Helper()
	gotKeys := make([]string, 0, len(got))
	for key := range got {
		gotKeys = append(gotKeys, key)
	}
	sort.Strings(gotKeys)
	wantKeys := make([]string, 0, len(want))
	for key := range want {
		wantKeys = append(wantKeys, key)
	}
	sort.Strings(wantKeys)
	if !slices.Equal(gotKeys, wantKeys) {
		t.Errorf("%s keys = %v, want %v", label, gotKeys, wantKeys)
	}
	for key, wantValue := range want {
		if got[key] != wantValue {
			t.Errorf("%s[%q] = %q, want %q", label, key, got[key], wantValue)
		}
	}
}
