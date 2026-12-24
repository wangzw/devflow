package dashboard

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

type flowView struct {
	Time    string   `json:"time"`
	Entries int      `json:"entries"`
	Dimmed  []string `json:"dimmed"`
	Tabs    []string `json:"tabs"`
	Kpis    string   `json:"kpis"`
}

// flowViewScript describes what the whole page shows: the playhead, the
// log's entries, the lanes' dimming, the tabs and the telemetry summary.
const flowViewScript = `(() => {
  const text = (node) => node ? node.textContent.replace(/\s+/g, " ").trim() : "";
  return {
    time: document.getElementById("content").dataset.time || "",
    entries: document.querySelectorAll("#log .rp-entry").length,
    dimmed: Array.from(document.querySelectorAll('#timeline .rp-session[data-dim="true"]')).map((row) => row.dataset.session),
    tabs: Array.from(document.querySelectorAll("#log [role=tab]")).map((tab) => text(tab) + (tab.getAttribute("aria-selected") === "true" ? "*" : "")),
    kpis: text(document.querySelector("#rp-log-panel-telemetry .rp-tele-kpis")),
  };
})()`

func flowState(t *testing.T, p *replayPage) flowView {
	t.Helper()
	return replayEval[flowView](t, p.ctx, flowViewScript)
}

// flowSelectSession chooses name in the log's session filter as a user does.
func flowSelectSession(t *testing.T, p *replayPage, name string) {
	t.Helper()
	replayEval[bool](t, p.ctx, fmt.Sprintf(`(() => {
		const select = document.querySelector("#log .rp-select");
		select.value = %s;
		select.dispatchEvent(new Event("change", { bubbles: true }));
		return true;
	})()`, replayJS(name)))
}

// flowEnd moves the playhead to the end of the range with End on the slider.
func flowEnd(t *testing.T, p *replayPage) {
	t.Helper()
	replayEval[bool](t, p.ctx, `(document.querySelector('#timeline [role="slider"]').focus(), true)`)
	p.key(t, kb.End)
}

// flowClickLane clicks the lane of session at share of the range with the
// mouse.
func flowClickLane(t *testing.T, p *replayPage, session string, share float64) {
	t.Helper()
	point := replayEval[[]float64](t, p.ctx, fmt.Sprintf(`(() => {
		const track = document.querySelector('#timeline .rp-session-track[data-session=' + JSON.stringify(%s) + ']');
		const overlay = document.querySelector("#timeline .rp-overlay").getBoundingClientRect();
		const box = track.getBoundingClientRect();
		return [overlay.left + overlay.width * %g, box.top + 10];
	})()`, replayJS(session), share))
	if _, err := chromedp.Run(p.ctx, chromedp.MouseClickXY(point[0], point[1])); err != nil {
		t.Fatalf("click the lane of %s: %v", session, err)
	}
}

// TestReplayFlowSample checks, on the sample day, how the page joins the
// timeline and the log: the log's session filter dims the other lanes, an
// entry's time moves the playhead, and a click on an active segment of a lane
// reads its telemetry into the log's Telemetry tab.
func TestReplayFlowSample(t *testing.T) {
	t.Parallel()
	p := openPlayer(t, replaySampleDoc())
	flowEnd(t, p)
	if view := flowState(t, p); view.Entries != 46 || view.Time != "2026-12-17T18:00:00.000Z" {
		t.Fatalf("at the end: %d entries at %q, want 46 at 18:00", view.Entries, view.Time)
	}

	flowSelectSession(t, p, "engineer-2")
	filtered := flowState(t, p)
	slices.Sort(filtered.Dimmed)
	if filtered.Entries == 0 || filtered.Entries >= 46 || !slices.Equal(filtered.Dimmed, []string{"architect-a", "engineer-1"}) {
		t.Errorf("engineer-2 only: %d entries, dimmed lanes %q, want fewer entries and the other lanes dimmed", filtered.Entries, filtered.Dimmed)
	}
	flowSelectSession(t, p, "")
	if all := flowState(t, p); all.Entries != 46 || len(all.Dimmed) != 0 {
		t.Errorf("all sessions again: %d entries, dimmed %q", all.Entries, all.Dimmed)
	}

	p.click(t, "#log .rp-entry:last-child .rp-entry-time")
	if got := flowState(t, p).Time; got != "2026-12-17T10:05:00.000Z" {
		t.Errorf("after the oldest entry's time: playhead %q, want 10:05:00", got)
	}

	flowClickLane(t, p, "engineer-1", (4*60+10.5)/480)
	req := p.api.Expect(t, "/api/v1/replay/telemetry")
	if req.RawQuery != "session=engineer-1&from=2026-12-17T14%3A10%3A00.000Z&to=2026-12-17T14%3A11%3A00.000Z" {
		t.Errorf("telemetry query after a click on the lane = %q, want the active segment", req.RawQuery)
	}
	req.JSON(t, http.StatusOK, replayTestdata(t, "log-telemetry"))
	p.waitFor(t, "the segment's records", `document.querySelectorAll("#rp-log-panel-telemetry .rp-records > li").length === 18`)
	if view := flowState(t, p); !slices.Equal(view.Tabs, []string{"Log", "Telemetry*"}) || !strings.Contains(view.Kpis, "3 failed") {
		t.Errorf("telemetry details: tabs %q, summary %q, want the Telemetry tab with 3 failed", view.Tabs, view.Kpis)
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

// flowChineseScript collects, in the Chinese interface, the page's own text
// that still has Latin letters beyond the terms the glossary keeps in
// English, and every text with ASCII punctuation or "..." next to Chinese.
const flowChineseScript = `(() => {
  const text = (node) => node ? node.textContent.replace(/\s+/g, " ").trim() : "";
  const kept = /\b(Token|token|Agent|Page Up|Page Down|EN|devflow|UTC|issue|PR)\b/g;
  const own = [
    "#views a", "#status-text", "#status-detail", "#reload", ".skip-link",
    "#range .seg", "#range label", "#range button", "#range .rp-range-note",
    "#transport button", "#rp-counts .rp-count",
    "#timeline .rp-group .rp-label strong", "#timeline .rp-group-track", "#timeline .rp-mark .rp-name",
    "#timeline .rp-state", "#timeline .rp-phase-now", "#timeline .rp-gapband span", "#timeline .rp-inline-toggle",
    "#log [role=tab]", "#log .rp-chip", "#log .rp-log-count", "#log .rp-entry-head .tag", "#log .rp-entry-head .pill",
    "#log .rp-select option[value='']", "#log .rp-earlier",
    "#rp-log-panel-telemetry .kpi-label", "#rp-log-panel-telemetry .kpi-note", "#rp-log-panel-telemetry .rp-filters",
    "#drops",
  ];
  const labelled = [
    "#range", "#transport", "#transport [aria-label]", "#timeline", "#timeline [role=slider]", "#timeline .rp-scroll",
    "#log", "#log [role=tablist]", "#log .rp-chips", "#log .rp-select", "#language", "#projects", "#views",
  ];
  const latin = [];
  for (const selector of own) {
    for (const node of document.querySelectorAll(selector)) {
      const value = text(node);
      if (/[A-Za-z]/.test(value.replace(kept, ""))) latin.push(selector + ": " + value);
    }
  }
  for (const selector of labelled) {
    for (const node of document.querySelectorAll(selector)) {
      const value = node.getAttribute("aria-label") || "";
      if (/[A-Za-z]/.test(value.replace(kept, ""))) latin.push(selector + " aria-label: " + value);
    }
  }
  const punctuation = [];
  const halfWidth = /[\u3400-\u9fff][,;:()!?]|[,;:()!?][\u3400-\u9fff]|\.\.\./;
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    if (halfWidth.test(node.textContent)) punctuation.push(node.parentElement.className + ": " + node.textContent);
  }
  for (const node of document.querySelectorAll("[aria-label], [title], [placeholder]")) {
    for (const name of ["aria-label", "title", "placeholder"]) {
      const value = node.getAttribute(name) || "";
      if (halfWidth.test(value)) punctuation.push(name + ": " + value);
    }
  }
  if (halfWidth.test(document.title)) punctuation.push("title: " + document.title);
  return { latin, punctuation };
})()`

// TestReplayFlowChinese walks the sample day in the Chinese interface, through
// the timeline, its tooltip, the log with an opened entry and a filter, the
// telemetry details and the units at the playhead, and checks that every
// message the page looked up has a translation, that the page's own text has
// no English beyond the glossary's English terms, that recorded text stays as
// recorded and that punctuation next to Chinese is full width.
func TestReplayFlowChinese(t *testing.T) {
	t.Parallel()
	p := openPlayer(t, replaySampleDoc(), withReplayLocale("zh"))
	playerSeek(t, p, 12, 5)
	flowClickLane(t, p, "engineer-1", (4*60+10.5)/480)
	p.api.Expect(t, "/api/v1/replay/telemetry").JSON(t, http.StatusOK, replayTestdata(t, "log-telemetry"))
	p.waitFor(t, "the segment's records", `document.querySelectorAll("#rp-log-panel-telemetry .rp-records > li").length === 18`)
	p.click(t, "#rp-log-panel-telemetry .rp-tele-failures")
	p.click(t, "#log .rp-records > li .rp-record")
	p.click(t, "#rp-log-tab-log")
	flowEnd(t, p)
	p.click(t, "#log .rp-entry .rp-entry-body")
	flowSelectSession(t, p, "engineer-1")
	p.click(t, `#log .rp-chips .rp-chip[data-kind="wait"]`)
	playerSeek(t, p, 14, 57)
	p.click(t, "#rp-at-playhead")
	point := replayEval[[]float64](t, p.ctx, `(() => {
		const box = document.querySelector('#timeline .rp-unit[data-unit="15"] .rp-phase').getBoundingClientRect();
		return [box.left + box.width / 2, box.top + box.height / 2];
	})()`)
	if _, err := chromedp.Run(p.ctx, chromedp.MouseEvent(chromedp.MouseMoved, point[0], point[1])); err != nil {
		t.Fatalf("hover a phase: %v", err)
	}
	if tip := replayEval[string](t, p.ctx, `document.querySelector(".tip[role=tooltip]")?.textContent || ""`); tip == "" {
		t.Error("no tooltip over a phase")
	}

	if missing := replayEval[[]string](t, p.ctx, `import("/shared/i18n.js").then((mod) => Array.from(mod.missingKeys()))`); len(missing) != 0 {
		t.Errorf("messages without a Chinese translation: %q", missing)
	}
	got := replayEval[struct {
		Latin       []string `json:"latin"`
		Punctuation []string `json:"punctuation"`
	}](t, p.ctx, flowChineseScript)
	if len(got.Latin) != 0 {
		t.Errorf("page text left in English: %q", got.Latin)
	}
	if len(got.Punctuation) != 0 {
		t.Errorf("half-width punctuation next to Chinese: %q", got.Punctuation)
	}
	if title := replayEval[string](t, p.ctx, `document.querySelector('#timeline .rp-unit[data-unit="15"] .rp-title').textContent`); title != "Token usage by class" {
		t.Errorf("recorded title in Chinese = %q, want it as recorded", title)
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

// TestReplayFlowDaySummary checks on the whole page that a click on a day
// past raw telemetry retention opens the day's totals in the side panel
// without a request.
func TestReplayFlowDaySummary(t *testing.T) {
	t.Parallel()
	p := openReplayPage(t, "/replay/?project="+url.QueryEscape(replaySampleProject), withReplayTimezone("Asia/Shanghai"))
	playerViewport(t, p, 1440, 900)
	replayAnswerOne(t, p, replayTestdata(t, "sessions-raw-days"))
	flowClickLane(t, p, "engineer-1", 6.0/42)
	p.api.Quiet(t)
	day := replayTelemetryState(t, p)
	if !slices.Equal(day.Tabs, []string{"Log", "Telemetry*"}) || day.Head != "engineer-1 | 2026-09-18" || day.Note != "Raw telemetry of this day is past retention; only the day's totals are kept." {
		t.Errorf("day past retention: tabs %q head %q note %q", day.Tabs, day.Head, day.Note)
	}
	p.assertClean(t)
}

// flowFocusScript describes the focused element for the keyboard walk.
const flowFocusScript = `(() => {
  const node = document.activeElement;
  if (!node || node === document.body) return "body";
  if (node.id) return "#" + node.id;
  const role = node.getAttribute("role");
  if (role) return node.tagName.toLowerCase() + "[role=" + role + "]";
  return node.tagName.toLowerCase() + "." + (node.getAttribute("class") || "").split(" ")[0];
})()`

// flowNamesScript lists the focusable elements without an accessible name.
const flowNamesScript = `(() => {
  const named = (node) => {
    if ((node.getAttribute("aria-label") || "").trim()) return true;
    const by = node.getAttribute("aria-labelledby");
    if (by && by.split(" ").some((id) => (document.getElementById(id)?.textContent || "").trim())) return true;
    if (node.labels && Array.from(node.labels).some((label) => label.textContent.trim())) return true;
    if (node.tagName === "SELECT") return false;
    return node.textContent.trim() !== "";
  };
  const nodes = document.querySelectorAll('a[href], button, input, select, textarea, [tabindex]:not([tabindex="-1"])');
  return Array.from(nodes).filter((node) => !node.closest("[hidden]") && node.getClientRects().length > 0 && !named(node))
    .map((node) => node.outerHTML.slice(0, 120));
})()`

// TestReplayFlowKeyboard checks the page with the keyboard and for screen
// readers: the skip link to main#content, every focusable control named, the
// tab order through the header, the two bars, the timeline's scroll
// container and playhead slider and the log, and the polite status regions.
func TestReplayFlowKeyboard(t *testing.T) {
	t.Parallel()
	p := openPlayer(t, replaySampleDoc())
	if unnamed := replayEval[[]string](t, p.ctx, flowNamesScript); len(unnamed) != 0 {
		t.Errorf("focusable elements without a name: %q", unnamed)
	}

	replayEval[bool](t, p.ctx, `(document.activeElement.blur(), true)`)
	p.key(t, kb.Tab)
	if focused := replayEval[string](t, p.ctx, flowFocusScript); focused != "a.skip-link" {
		t.Fatalf("first Tab focuses %q, want the skip link", focused)
	}
	p.key(t, kb.Enter)
	if focused := replayEval[string](t, p.ctx, flowFocusScript); focused != "#content" {
		t.Errorf("the skip link moves focus to %q, want main#content", focused)
	}

	replayEval[bool](t, p.ctx, `(document.querySelector(".skip-link").focus(), true)`)
	var order []string
	for i := 0; i < 60; i++ {
		p.key(t, kb.Tab)
		order = append(order, replayEval[string](t, p.ctx, flowFocusScript))
	}
	want := []string{
		"#reload", "#range-from", "#range-to", "#rp-prev", "#rp-play", "#rp-next", "#rp-unit-filter", "#rp-at-playhead",
		"div[role=group]", "div[role=slider]", "#rp-log-tab-log",
	}
	at := 0
	for _, focused := range order {
		if at < len(want) && focused == want[at] {
			at++
		}
	}
	if at != len(want) {
		t.Errorf("tab order %q does not visit %q in turn (stopped at %q)", order, want, want[at])
	}
	if slices.Contains(order, "#rp-log-tab-telemetry") {
		t.Errorf("tab order %q stops on the unselected tab", order)
	}

	regions := replayEval[[]string](t, p.ctx, `Array.from(document.querySelectorAll("[role=status]")).map((node) => (node.id || node.className) + ":" + (node.getAttribute("aria-live") || "polite"))`)
	if !slices.Equal(regions, []string{"status:polite", "rp-live:polite"}) {
		t.Errorf("status regions = %q, want the read status and the log's announcements", regions)
	}
	p.assertClean(t)
}
