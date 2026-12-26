package dashboard

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
)

// redesignNowUnreadFetchSource wraps window.fetch so the page receives the real
// dashboard response with the unread fields of chosen sessions set relative to
// the response's now, and with the optional fields of idle-now removed.
const redesignNowUnreadFetchSource = `(() => {
  const minute = 60000;
  const originalFetch = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const response = await originalFetch(input, init);
    const target = new URL(typeof input === "string" ? input : input.url, window.location.href);
    if (target.pathname !== "/api/v1/dashboard" || response.status !== 200) return response;
    const data = await response.json();
    const now = Date.parse(data.now);
    const at = (offset) => new Date(now + offset).toISOString();
    const overrides = {
      "reader-now": {
        unread: 2, oldest_unread_at: at(-15 * minute), oldest_unoffered_at: null, wake: "subscription",
      },
      "edge-now": {
        unread: 1, oldest_unread_at: at(-10 * minute), oldest_unoffered_at: at(-10 * minute),
      },
      "late-now": {
        unread: 1, oldest_unread_at: at(-10 * minute - 1000),
        oldest_unoffered_at: at(-10 * minute - 1000), wake: "none",
      },
      "idle-now": { unread: 0, oldest_unread_at: null, oldest_unoffered_at: null },
    };
    data.sessions = data.sessions.map((session) => {
      const next = { ...session, ...(overrides[session.name] || {}) };
      if (session.name === "idle-now") {
        delete next.last_queried_at;
        delete next.wake;
      }
      return next;
    });
    return new Response(JSON.stringify(data), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    });
  };
})();`

// TestRedesignNowUnreadAndAttention checks that the real dashboard response
// carries the unread fields of every session and that the Now view served at
// / shows them and applies the ten-minute rule from the response's
// now, in English and in Chinese.
func TestRedesignNowUnreadAndAttention(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	h := testkit.NewHarness(t,
		testkit.WithClockStart(base),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = 24 * time.Hour
			c.Reconcile.Interval = 24 * time.Hour
		}),
	)
	h.Start()
	h.Register(dataApp)
	h.Settle()
	for _, name := range []string{"reader-now", "edge-now", "late-now", "idle-now"} {
		_ = h.Session(dataApp, name)
	}
	h.Settle()

	api := unreadDashboard(t, h.URL(), "")
	if len(api.Sessions) != 4 {
		t.Fatalf("redesign now unread: API sessions = %d, want 4", len(api.Sessions))
	}
	if !api.Now.Equal(h.Clock().Now()) {
		t.Fatalf("redesign now unread: API now = %v, want the service clock %v", api.Now, h.Clock().Now())
	}
	wantOrder := []string{"late-now"}
	for _, session := range api.Sessions {
		if session.Name != "late-now" {
			wantOrder = append(wantOrder, session.Name)
		}
	}
	oldest := api.Now.Add(-15 * time.Minute).UTC()

	ctx, _ := redesignServiceOpen(t, h.URL(), "/", redesignNowUnreadFetchSource)
	pageWait(t, ctx, 10*time.Second, "session cards with unread items", `(() => {
  const cards = document.querySelectorAll("#sessions article.session .session-meta");
  return cards.length === 4 && Array.from(cards).every((node) => (node.textContent || "").includes("Unread"));
})()`)

	type cardsView struct {
		Order      []string `json:"order"`
		Flagged    string   `json:"flagged"`
		LateTone   string   `json:"lateTone"`
		LateFlags  string   `json:"lateFlags"`
		EdgeTone   string   `json:"edgeTone"`
		EdgeFlags  bool     `json:"edgeFlags"`
		ReaderMeta string   `json:"readerMeta"`
		LateMeta   string   `json:"lateMeta"`
		IdleMeta   string   `json:"idleMeta"`
		Oldest     []string `json:"oldest"`
	}
	const readCards = `(() => {
  const card = (name) => document.querySelector("#sessions article.session[data-render-key='session:" + name + "']");
  const text = (node) => (node && node.textContent) || "";
  const rows = (node) => Array.from(node.querySelectorAll(".detail-row")).map((row) => row.querySelector("dt").textContent + ": " + row.querySelector("dd").textContent).join(" | ");
  const times = card("reader-now").querySelectorAll(".session-meta time");
  const oldest = times[times.length - 1];
  return {
    order: Array.from(document.querySelectorAll("#sessions article.session"))
      .map((node) => text(node.querySelector(".session-name"))),
    flagged: text(document.querySelector("#sessions .panel-aside .tag")),
    lateTone: card("late-now").getAttribute("data-tone") || "",
    lateFlags: text(card("late-now").querySelector(".session-flags")),
    edgeTone: card("edge-now").getAttribute("data-tone") || "",
    edgeFlags: Boolean(card("edge-now").querySelector(".session-flags")),
    readerMeta: rows(card("reader-now").querySelector(".session-meta")),
    lateMeta: rows(card("late-now").querySelector(".session-meta")),
    idleMeta: rows(card("idle-now").querySelector(".session-meta")),
    oldest: [oldest.getAttribute("datetime"), oldest.getAttribute("title"), text(oldest)],
  };
})()`
	en := pageEval[cardsView](t, ctx, readCards)
	if strings.Join(en.Order, "|") != strings.Join(wantOrder, "|") || en.Flagged != "1 flagged" {
		t.Errorf("redesign now unread: order/flagged = %v / %q, want %v / 1 flagged", en.Order, en.Flagged, wantOrder)
	}
	if en.LateTone != "warn" || en.LateFlags != "Notifications not offered for over 10m" ||
		en.EdgeTone != "" || en.EdgeFlags {
		t.Errorf("redesign now unread: late tone/flags = %q / %q, edge tone/flags = %q / %v, "+
			"want only ten minutes and one second flagged", en.LateTone, en.LateFlags, en.EdgeTone, en.EdgeFlags)
	}
	wantEnMeta := [3]string{
		"Telemetry: Never | Last queried: Never | Wake: subscription | Unread: 2, oldest 15m ago",
		"Telemetry: Never | Last queried: Never | Wake: none | Unread: 1, oldest 10m ago",
		"Telemetry: Never | Unread: 0",
	}
	if got := [3]string{en.ReaderMeta, en.LateMeta, en.IdleMeta}; got != wantEnMeta {
		t.Errorf("redesign now unread: reader/late/idle meta = %q, want %q", got, wantEnMeta)
	}
	wantOldest := []string{
		oldest.Format("2006-01-02T15:04:05.000Z"),
		unreadLocalTime(t, oldest),
	}
	if len(en.Oldest) != 3 || en.Oldest[0] != wantOldest[0] || en.Oldest[1] != wantOldest[1] ||
		en.Oldest[2] != "15m ago" {
		t.Errorf("redesign now unread: oldest time element = %v, want datetime %s, title %s and 15m ago",
			en.Oldest, wantOldest[0], wantOldest[1])
	}

	redesignNowFocusClick(t, ctx, `#language button[lang="zh-CN"]`)
	pageWait(t, ctx, 10*time.Second, "Chinese session cards", `(() => {
  const meta = document.querySelector("#sessions article.session[data-render-key='session:reader-now'] .session-meta");
  return Boolean(meta && (meta.textContent || "").includes("未读"));
})()`)
	zh := pageEval[cardsView](t, ctx, readCards)
	if zh.ReaderMeta != "遥测: 从未 | 最近查询: 从未 | 唤醒: subscription | 未读: 2，最早 15 分钟前" ||
		zh.LateFlags != "超过 10 分钟未交出通知" {
		t.Errorf("redesign now unread: Chinese reader meta/late flags = %q / %q", zh.ReaderMeta, zh.LateFlags)
	}
	if len(zh.Oldest) != 3 || zh.Oldest[0] != wantOldest[0] || zh.Oldest[1] != wantOldest[1] ||
		zh.Oldest[2] != "15 分钟前" {
		t.Errorf("redesign now unread: Chinese oldest time element = %v, want the same datetime and title, 15 分钟前",
			zh.Oldest)
	}

	redesignServiceAssertClean(t, ctx)
}

// unreadLocalTime formats at the way the page writes a time element's title
// in the browser timezone the page tests set: local date and time followed by
// the UTC offset.
func unreadLocalTime(t *testing.T, at time.Time) string {
	t.Helper()
	location, err := time.LoadLocation(pageBrowserTimezone)
	if err != nil {
		t.Fatalf("redesign now unread: loading timezone %s: %v", pageBrowserTimezone, err)
	}
	local := at.In(location)
	_, offset := local.Zone()
	sign := "+"
	if offset < 0 {
		sign = "-"
		offset = -offset
	}
	return local.Format("2006-01-02 15:04:05") + fmt.Sprintf(" UTC%s%02d:%02d", sign, offset/3600, offset%3600/60)
}
