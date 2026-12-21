package dashboard

import (
	"bytes"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/browser"
)

// TestPageAutoRefresh checks REQ-dashboard-004: an open page refreshes on its
// own with real timers and shows Submitted after a session records submission.
func TestPageAutoRefresh(t *testing.T) {
	h := pageStartHarness(t)
	architect := h.Session(pageProject, "architect-a")
	engineer := h.Session(pageProject, "engineer-1")
	unit := pageCreateUnit(t, architect, "refresh unit")
	pageRecordEvents(t, architect, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-1"})
	pageRecordEvents(t, engineer, "started", []int64{unit}, nil)
	h.Settle()

	ctx := browser.New(t)
	pageNavigate(t, ctx, h.URL()+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	cardSelector := fmt.Sprintf(`article.unit-card[data-id="%d"]`, unit)
	pageWaitTextContains(t, ctx, 10*time.Second, "initial unit status",
		fmt.Sprintf(`#units .column-in-progress %s .status-pill`, cardSelector), "In progress")

	pageRecordEvents(t, engineer, "submitted", []int64{unit}, map[string]any{"note": "ready for review"})
	h.Settle()

	pageWaitTextContains(t, ctx, 20*time.Second, "page refresh to Submitted",
		fmt.Sprintf(`#units .column-in-review %s .status-pill`, cardSelector), "Submitted")
}

type pageSectionWithCollapse struct {
	pageSection
	HasToggle   bool   `json:"hasToggle"`
	Expanded    string `json:"expanded"`
	Controls    string `json:"controls"`
	BodyID      string `json:"bodyId"`
	BodyHidden  bool   `json:"bodyHidden"`
	BodyDisplay string `json:"bodyDisplay"`
	Count       string `json:"count"`
}

// TestPageSectionOrder checks REQ-dashboard-005 and REQ-dashboard-019: with
// real data, the page shows the seven sections in the required order, Needs
// you has no anomaly cards while Agent anomalies shows them, and Decisions
// shows the newest decision first with its source and correction.
func TestPageSectionOrder(t *testing.T) {
	h := pageStartHarness(t)
	architect := h.Session(pageProject, "architect-a")
	engineer := h.Session(pageProject, "engineer-1")

	task := pageCreateItems(t, architect, []map[string]any{{"kind": "task", "title": "ordering task"}}).Items[0].ID
	unit := pageCreateItems(t, architect, []map[string]any{{
		"kind":   "unit",
		"title":  "ordering active unit",
		"parent": strconv.FormatInt(task, 10),
	}}).Items[0].ID
	pageRecordEvents(t, architect, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-1"})
	pageRecordEvents(t, engineer, "started", []int64{unit}, nil)
	pageRecordEvents(t, engineer, "submitted", []int64{unit}, map[string]any{"note": "ready for review"})

	pending := pageRecordID(t, architect, "ledger.raise", map[string]any{
		"item":           strconv.FormatInt(unit, 10),
		"kind":           "decision",
		"question":       "Which layout should the page use?",
		"context":        "The page has two layout options.",
		"options":        []string{"single column", "two columns"},
		"recommendation": "single column",
	})
	decision := pageRecordID(t, architect, "ledger.decide", map[string]any{
		"item":     strconv.FormatInt(unit, 10),
		"question": "Which heading style?",
		"options":  []string{"plain", "bold"},
		"choice":   "plain",
		"reason":   "keeps the page consistent",
		"undo":     "change the heading style back",
	})
	dataAdvance(t, h, time.Minute)
	userDecisionAt := h.Clock().Now()
	userDecision := pageRecordID(t, architect, "ledger.decide", map[string]any{
		"item":     strconv.FormatInt(unit, 10),
		"source":   "user",
		"question": "Which export format should the page use?",
		"choice":   "CSV",
	})
	dataAdvance(t, h, 2*time.Minute)
	correctedAt := h.Clock().Now()
	pageCallOK(t, architect, "ledger.correct", map[string]any{
		"decision": userDecision,
		"why":      "The recorded export format was wrong",
		"choice":   "JSON",
	})
	dashboard := dataGetDashboard(t, h.URL(), pageProject)
	if len(dashboard.Decisions) != 2 || dashboard.Decisions[0].ID != userDecision || dashboard.Decisions[1].ID != decision {
		t.Fatalf("page: decision order = %+v, want user decision %d before session decision %d", dashboard.Decisions, userDecision, decision)
	}
	userResp := dataFindDecision(t, dashboard.Decisions, userDecision)
	if userResp.Source != "user" || userResp.By != "architect-a" ||
		userResp.Options == nil || len(userResp.Options) != 0 ||
		userResp.Reason != "" || userResp.Undo != "" || userResp.Choice != "JSON" {
		t.Fatalf("page: user decision response = %+v, want source user and corrected choice", userResp)
	}
	if userResp.CorrectedAt == nil {
		t.Fatalf("page: user decision response = %+v, want corrected_at set", userResp)
	}
	if !userResp.CorrectedAt.Equal(correctedAt) {
		t.Fatalf("page: user decision corrected_at = %s, want %s", userResp.CorrectedAt, correctedAt)
	}
	finished := pageCreateUnit(t, architect, "ordering finished unit")
	pageRecordEvents(t, architect, "completed", []int64{finished}, nil)
	waitsInsertAnomaly(t, h, pageProject, "wait-overdue", h.Clock().Now())
	h.Settle()

	ctx := browser.New(t, browser.WithManualTimers())
	pageSetBrowserTimezone(t, ctx, pageBrowserTimezone)
	pageNavigate(t, ctx, h.URL()+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	pageWaitTextContains(t, ctx, 10*time.Second, "waiting entry",
		fmt.Sprintf(`#needs article.waiting-item[data-id="%d"]`, pending), "Which layout should the page use?")
	pageWaitTextContains(t, ctx, 10*time.Second, "active unit",
		fmt.Sprintf(`#units article.unit-card[data-id="%d"]`, unit), "ordering active unit")
	pageWaitTextContains(t, ctx, 10*time.Second, "finished unit",
		fmt.Sprintf(`#units article.unit-card[data-id="%d"]`, finished), "ordering finished unit")
	pageWaitTextContains(t, ctx, 10*time.Second, "decision",
		fmt.Sprintf(`#decisions details.decision-item[data-id="%d"]`, decision), "Which heading style?")
	userSelector := fmt.Sprintf(`#decisions details.decision-item[data-id="%d"]`, userDecision)
	decisionSelector := fmt.Sprintf(`#decisions details.decision-item[data-id="%d"]`, decision)
	pageWaitTextContains(t, ctx, 10*time.Second, "user decision", userSelector, "JSON")
	decisionOrder := pageEval[[]string](t, ctx, `Array.from(document.querySelectorAll("#decisions details.decision-item")).map((node) => node.dataset.id)`)
	if got, want := strings.Join(decisionOrder, "|"), fmt.Sprintf("%d|%d", userDecision, decision); got != want {
		t.Errorf("page: decision order = %q, want %q", got, want)
	}
	pageWaitTextContains(t, ctx, 10*time.Second, "session",
		`#sessions article.item.session[data-name="architect-a"]`, "architect-a")
	pageWaitTextContains(t, ctx, 10*time.Second, "agent anomaly",
		`#anomalies article.anomaly .kind-tag`, "Anomaly: waiting longer than the time limit")
	if n := pageEval[int](t, ctx, `document.querySelectorAll("#needs article.anomaly").length`); n != 0 {
		t.Errorf("page: Needs you shows %d anomaly cards, want 0", n)
	}

	userLabels := pageEval[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((node) => (node.textContent || "").trim())`,
		pageJS(userSelector+" dt"),
	))
	if got, want := strings.Join(userLabels, "|"), "Question|Choice|Decided by|Recorded by|Item"; got != want {
		t.Errorf("page: user decision labels = %q, want %q", got, want)
	}
	if got := strings.TrimSpace(pageText(t, ctx, userSelector+" .decision-source")); got != "user" {
		t.Errorf("page: user decision source = %q, want user", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, userSelector+" .decision-who")); got != "User" {
		t.Errorf("page: user decision summary decided by = %q, want User", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, userSelector+" .decided-by")); got != "User" {
		t.Errorf("page: user decision decided by = %q, want User", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, userSelector+" .by")); got != "architect-a" {
		t.Errorf("page: user decision recorded by = %q, want architect-a", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, userSelector+" .choice")); got != "JSON" {
		t.Errorf("page: user decision choice = %q, want JSON", got)
	}
	wantAt := pageLocalTime(t, userDecisionAt, pageBrowserTimezone)
	if got := strings.TrimSpace(pageText(t, ctx, userSelector+" .at")); got != wantAt {
		t.Errorf("page: user decision time = %q, want %q", got, wantAt)
	}
	wantCorrected := pageLocalTime(t, correctedAt, pageBrowserTimezone)
	if got := strings.TrimSpace(pageText(t, ctx, userSelector+" .corrected-at")); got != wantCorrected {
		t.Errorf("page: user decision corrected time = %q, want %q", got, wantCorrected)
	}
	userArticle := strings.ToLower(pageText(t, ctx, userSelector))
	for _, forbidden := range []string{"options", "reason", "how to undo", "no options", "none", "null", "undefined", "nan"} {
		if strings.Contains(userArticle, forbidden) {
			t.Errorf("page: user decision article mentions %q: %s", forbidden, userArticle)
		}
	}
	if got := strings.TrimSpace(pageText(t, ctx, fmt.Sprintf(`#decisions details.decision-item[data-id="%d"] .decided-by`, decision))); got != "Agent" {
		t.Errorf("page: agent decision decided by = %q, want Agent", got)
	}

	sections := pageEval[[]pageSectionWithCollapse](t, ctx, `Array.from(document.querySelectorAll("main > section")).map((section) => {
		const toggle = section.querySelector(":scope > h2 > .section-toggle");
		const body = section.querySelector(":scope > [data-section-body]");
		const controls = toggle ? (toggle.getAttribute("aria-controls") || "") : "";
		const target = controls === "" ? null : document.getElementById(controls);
		const count = section.querySelector(":scope > h2 [data-section-count]");
		return {
			id: section.id,
			heading: (section.querySelector(":scope > h2")?.textContent || "").trim(),
			top: section.getBoundingClientRect().top,
			hidden: section.hidden,
			hasToggle: Boolean(toggle),
			expanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			controls: controls,
			bodyId: target ? target.id : "",
			bodyHidden: body ? body.hidden : false,
			bodyDisplay: body ? getComputedStyle(body).display : "",
			count: count ? count.textContent : "",
		};
	})`)
	wantIDs := []string{"needs", "anomalies", "tasks", "units", "sessions", "decisions", "stats"}
	wantHeadings := []string{
		"Needs you (1)",
		"Agent anomalies (1)",
		"Tasks (1)",
		"Units",
		"Sessions",
		"Decisions (2)",
		"Statistics",
	}
	wantCounts := map[string]string{
		"needs":     "(1)",
		"anomalies": "(1)",
		"tasks":     "(1)",
		"decisions": "(2)",
	}
	if len(sections) != len(wantIDs) {
		t.Fatalf("page: sections = %+v, want %d sections", sections, len(wantIDs))
	}
	lastTop := 0.0
	for i, section := range sections {
		if section.ID != wantIDs[i] {
			t.Errorf("page: section %d id = %q, want %q", i, section.ID, wantIDs[i])
		}
		if section.Heading != wantHeadings[i] {
			t.Errorf("page: section %d heading = %q, want %q", i, section.Heading, wantHeadings[i])
		}
		if section.Hidden {
			t.Errorf("page: section %d (%s) is hidden", i, section.ID)
		}
		if wantCount, collapsible := wantCounts[section.ID]; collapsible {
			if !section.HasToggle || section.Expanded != "false" || section.Controls != section.ID+"-body" ||
				section.BodyID != section.ID+"-body" || !section.BodyHidden || section.BodyDisplay != "none" ||
				section.Count != wantCount {
				t.Errorf("page: section %d (%s) initial collapse state = %+v, want count %q collapsed", i, section.ID, section, wantCount)
			}
		} else if section.HasToggle || section.BodyHidden || section.BodyDisplay == "none" || section.Count != "" {
			t.Errorf("page: section %d (%s) should stay open without a toggle: %+v", i, section.ID, section)
		}
		if i > 0 && section.Top <= lastTop {
			t.Errorf("page: section %d (%s) top = %v, want greater than previous top %v", i, section.ID, section.Top, lastTop)
		}
		lastTop = section.Top
	}

	if expanded := pageEval[bool](t, ctx, `(() => {
		const ids = ["needs", "anomalies", "tasks", "decisions"];
		for (const id of ids) {
			const toggle = document.querySelector("#" + id + " > h2 > .section-toggle");
			if (!toggle) return false;
			toggle.click();
		}
		return ids.every((id) => {
			const toggle = document.querySelector("#" + id + " > h2 > .section-toggle");
			const body = document.getElementById(id + "-body");
			return Boolean(toggle && toggle.getAttribute("aria-expanded") === "true" && body && !body.hidden &&
				getComputedStyle(body).display !== "none" && body.getClientRects().length > 0);
		});
	})()`); !expanded {
		t.Fatal("page: collapsible sections did not expand")
	}
	for _, row := range []string{decisionSelector, userSelector} {
		if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
			const details = document.querySelector(%s);
			if (!details) return false;
			details.open = true;
			return details.open;
		})()`, pageJS(row))) {
			t.Fatalf("page: decision row %s did not open", row)
		}
	}
	if visible := pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const check = (selector) => {
			const node = document.querySelector(selector);
			return Boolean(node && node.getClientRects().length > 0);
		};
		return check(%s) && check(%s) && check(%s) && check(%s);
	})()`,
		pageJS(fmt.Sprintf(`#needs article.waiting-item[data-id="%d"]`, pending)),
		pageJS(`#anomalies article.anomaly .kind-tag`),
		pageJS(decisionSelector),
		pageJS(userSelector+` dt`),
	)); !visible {
		t.Error("page: expanded sections do not show their waiting, anomaly and decision content")
	}
}

// TestPageBoardedUnit checks REQ-dashboard-017: a boarded unit shows its
// boarded elapsed time and no merge-train queue position or check results.
func TestPageBoardedUnit(t *testing.T) {
	h := pageStartHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 2 * time.Hour
		c.Reconcile.Interval = 2 * time.Hour
	}))
	architect := h.Session(pageProject, "architect-a")
	engineer := h.Session(pageProject, "engineer-1")

	repo := h.Repo(pageProject)
	dir := repo.Path()
	heads := repo.RemoteHeads()
	base := heads["main"]
	if base == "" {
		t.Fatalf("page: project %q has no main branch: %+v", pageProject, heads)
	}
	const branch = "page-boarded"
	if _, err := repo.Git(dir, "checkout", "-q", "-b", branch); err != nil {
		t.Fatalf("page: creating branch %q: %v", branch, err)
	}
	commit := repo.Commit(dir, map[string]string{"feature.txt": "boarded feature\n"})

	unit := pageCreateUnit(t, architect, "boarded unit")
	pageRecordEvents(t, architect, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-1"})
	pageRecordEvents(t, engineer, "started", []int64{unit}, map[string]any{"branch": branch})
	pageRecordEvents(t, engineer, "submitted", []int64{unit}, map[string]any{"commit": commit})
	pageRecordEvents(t, architect, "approved", []int64{unit}, map[string]any{"commit": commit})
	pageRecordEvents(t, engineer, "boarded", []int64{unit}, map[string]any{
		"branch": branch,
		"commit": commit,
		"base":   base,
	})
	h.Settle()
	h.Clock().Advance(40 * time.Minute)
	h.Settle()

	ctx := browser.New(t, browser.WithManualTimers())
	pageNavigate(t, ctx, h.URL()+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	articleSelector := fmt.Sprintf(`#units .column-ready-to-land article.unit-card[data-id="%d"]`, unit)
	pageWaitTextContains(t, ctx, 10*time.Second, "boarded unit", articleSelector+` .status-pill`, "Boarded")

	status := strings.TrimSpace(pageText(t, ctx, articleSelector+` .status-pill`))
	session := strings.TrimSpace(pageText(t, ctx, articleSelector+` .session`))
	timing := strings.TrimSpace(pageText(t, ctx, articleSelector+` .timing`))
	const wantTiming = "40 minutes, no usual duration"
	if status != "Boarded" || session != "engineer-1" || timing != wantTiming {
		t.Fatalf("page: boarded unit status/session/timing = %q/%q/%q, want %q/%q/%q",
			status, session, timing, "Boarded", "engineer-1", wantTiming)
	}
	articleText := strings.ToLower(pageText(t, ctx, articleSelector))
	for _, forbidden := range []string{"queue", "position", "check", "merge-train", "merge train"} {
		if strings.Contains(articleText, forbidden) {
			t.Errorf("page: boarded unit article mentions %q: %s", forbidden, articleText)
		}
	}
}

// TestPageReadOnlyClicks checks REQ-dashboard-001: clicking every clickable
// element sends only GET requests and leaves the ledger unchanged.
func TestPageReadOnlyClicks(t *testing.T) {
	h := pageStartHarness(t)
	h.Register(pageOtherProject)
	h.Settle()
	architect := h.Session(pageProject, "architect-a")
	engineer := h.Session(pageProject, "engineer-1")
	unit := pageCreateUnit(t, architect, "read only unit")
	pageRecordEvents(t, architect, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-1"})
	pageRecordEvents(t, engineer, "started", []int64{unit}, nil)
	h.Settle()
	before := pageShowRaw(t, architect)

	ctx := browser.New(t, browser.WithManualTimers())
	requests := pageListenRequests(t, ctx)
	base := h.URL()
	pageNavigate(t, ctx, base+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	pageWaitTextContains(t, ctx, 10*time.Second, "read only unit",
		fmt.Sprintf(`#units .column-in-progress article.unit-card[data-id="%d"]`, unit), "In progress")

	links := pageLinks(t, ctx)
	hrefs := make(map[string]bool, len(links))
	for _, link := range links {
		hrefs[link.Href] = true
	}
	for _, want := range []string{"/", "/?project=example%2Fapp", "/?project=example%2Fweb"} {
		if !hrefs[want] {
			t.Fatalf("page: links = %+v, want link %q", links, want)
		}
	}
	for i := range links {
		pageNavigate(t, ctx, base+"/")
		pageWaitStatus(t, ctx, 10*time.Second, "ok")
		pageClickLinkByIndex(t, ctx, i)
		pageWaitAfterClick(t, ctx, 10*time.Second, "ok")
	}

	pageNavigate(t, ctx, base+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	if clicked := pageClickNonLinkElements(t, ctx); clicked == 0 {
		t.Fatal("page: no clickable non-link element found")
	}
	pageNextFrames(t, ctx)

	pageNavigate(t, ctx, base+"/?project=missing%2Frepo")
	pageWaitStatus(t, ctx, 10*time.Second, "unknown-project")
	pageClickSelector(t, ctx, `#status a[href="/"]`)
	pageWaitAfterClick(t, ctx, 10*time.Second, "ok")

	entries := requests.snapshot()
	if len(entries) == 0 {
		t.Fatal("page: the browser recorded no requests")
	}
	sawDocument := false
	sawDashboard := false
	for _, entry := range entries {
		if entry.Method != http.MethodGet {
			t.Errorf("page: request %s %s did not use GET", entry.Method, entry.URL)
		}
		parsed, err := url.Parse(entry.URL)
		if err != nil {
			t.Errorf("page: parsing request URL %q: %v", entry.URL, err)
			continue
		}
		switch parsed.Path {
		case "/":
			sawDocument = true
		case "/api/v1/dashboard":
			sawDashboard = true
		}
	}
	if !sawDocument || !sawDashboard {
		t.Errorf("page: recorded requests missing document=%v dashboard=%v: %+v", sawDocument, sawDashboard, entries)
	}

	h.Settle()
	after := pageShowRaw(t, architect)
	if !bytes.Equal(before, after) {
		t.Fatalf("page: ledger.show changed after page interactions\nbefore: %s\nafter: %s", before, after)
	}
}

// TestPageServiceStopped checks the stopped-service behavior in
// design-dashboard.md: the open page keeps its content with its time, and
// recovers on its own after the service starts again.
func TestPageServiceStopped(t *testing.T) {
	h := pageStartHarness(t)
	architect := h.Session(pageProject, "architect-a")
	engineer := h.Session(pageProject, "engineer-1")
	unit := pageCreateUnit(t, architect, "stop start unit")
	pageRecordEvents(t, architect, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-1"})
	pageRecordEvents(t, engineer, "started", []int64{unit}, nil)
	h.Settle()

	ctx := browser.New(t, browser.WithManualTimers())
	pageNavigate(t, ctx, h.URL()+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	articleSelector := fmt.Sprintf(`#units .column-in-progress article.unit-card[data-id="%d"]`, unit)
	pageWaitTextContains(t, ctx, 10*time.Second, "unit content", articleSelector, "In progress")
	contentBefore := pageText(t, ctx, articleSelector)
	timeBefore := strings.TrimSpace(pageText(t, ctx, "#status-time"))
	if !strings.HasPrefix(timeBefore, "content as of ") {
		t.Fatalf("page: initial status time = %q, want content as of ...", timeBefore)
	}

	h.Stop()
	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("page: advancing timers after stop: %v", err)
	}
	pageWaitStatus(t, ctx, 10*time.Second, "stale")
	if status := pageText(t, ctx, "#status"); !strings.Contains(status, "Cannot reach the service") {
		t.Errorf("page: stale status = %q, want Cannot reach the service", status)
	}
	if contentAfter := pageText(t, ctx, articleSelector); contentAfter != contentBefore {
		t.Errorf("page: content after stop = %q, want %q", contentAfter, contentBefore)
	}
	if timeAfter := strings.TrimSpace(pageText(t, ctx, "#status-time")); timeAfter != timeBefore {
		t.Errorf("page: stale content time = %q, want %q", timeAfter, timeBefore)
	}

	h.Start()
	h.Settle()
	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("page: advancing timers after start: %v", err)
	}
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	if status := pageText(t, ctx, "#status"); !strings.Contains(status, "Updated") {
		t.Errorf("page: recovered status = %q, want Updated", status)
	}
	pageWaitTextContains(t, ctx, 10*time.Second, "content after restart", articleSelector, "In progress")
}

type pageCSPProbe struct {
	Found             bool   `json:"found"`
	Text              string `json:"text"`
	ChildElements     int    `json:"childElements"`
	BodyHasText       bool   `json:"bodyHasText"`
	InlineScripts     int    `json:"inlineScripts"`
	InlineRan         bool   `json:"inlineRan"`
	ListenerInstalled bool   `json:"listenerInstalled"`
	Violations        int    `json:"violations"`
}

// TestPageContentSecurityPolicy checks that the real page response carries the
// Content Security Policy and nosniff headers, that a title containing a
// script tag is rendered as text without executing, and that the page reports
// no policy violations.
func TestPageContentSecurityPolicy(t *testing.T) {
	h := pageStartHarness(t)
	status, header, _ := pageHTTPGet(t, h.URL()+"/")
	if status != http.StatusOK {
		t.Fatalf("page: GET / answered %d, want 200", status)
	}
	const wantCSP = "default-src 'self'; frame-ancestors 'none'"
	if got := header.Get("Content-Security-Policy"); got != wantCSP {
		t.Errorf("page: Content-Security-Policy = %q, want %q", got, wantCSP)
	}
	if got := header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("page: X-Content-Type-Options = %q, want nosniff", got)
	}

	architect := h.Session(pageProject, "architect-a")
	engineer := h.Session(pageProject, "engineer-1")
	title := `unit <script>window.__devflowCspExecuted = true</script>`
	unit := pageCreateUnit(t, architect, title)
	pageRecordEvents(t, architect, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-1"})
	pageRecordEvents(t, engineer, "started", []int64{unit}, nil)
	h.Settle()

	ctx := browser.New(t, browser.WithManualTimers())
	pageInstallScriptOnNewDocument(t, ctx, `(() => {
		window.__pageCspListenerInstalled = true;
		window.__pageCspViolationCount = 0;
		document.addEventListener("securitypolicyviolation", () => {
			window.__pageCspViolationCount += 1;
		});
	})();`)
	pageNavigate(t, ctx, h.URL()+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	pageWaitTextContains(t, ctx, 10*time.Second, "script title rendered as text",
		fmt.Sprintf(`#units .column-in-progress article.unit-card[data-id="%d"]`, unit), title)
	pageNextFrames(t, ctx)

	probe := pageEval[pageCSPProbe](t, ctx, fmt.Sprintf(`(() => {
		const title = %s;
		const nodes = Array.from(document.querySelectorAll("#units article.unit-card .title"));
		const node = nodes.find((item) => item.textContent === title);
		const scripts = Array.from(document.querySelectorAll("script"));
		return {
			found: node !== undefined,
			text: node ? node.textContent : "",
			childElements: node ? node.children.length : -1,
			bodyHasText: (document.body.textContent || "").includes(title),
			inlineScripts: scripts.filter((script) => !script.src && (script.textContent || "").trim() !== "").length,
			inlineRan: Boolean(window.__devflowCspExecuted),
			listenerInstalled: Boolean(window.__pageCspListenerInstalled),
			violations: typeof window.__pageCspViolationCount === "number" ? window.__pageCspViolationCount : -1,
		};
	})()`, pageJS(title)))
	if !probe.Found {
		t.Errorf("page: title element not found; probe = %+v", probe)
	}
	if probe.Text != title {
		t.Errorf("page: title text = %q, want %q", probe.Text, title)
	}
	if probe.ChildElements != 0 {
		t.Errorf("page: title has %d child elements, want none", probe.ChildElements)
	}
	if !probe.BodyHasText {
		t.Error("page: body text does not contain the literal script title")
	}
	if probe.InlineScripts != 0 {
		t.Errorf("page: found %d inline script elements, want none", probe.InlineScripts)
	}
	if probe.InlineRan {
		t.Error("page: script in the title executed")
	}
	if !probe.ListenerInstalled {
		t.Error("page: securitypolicyviolation listener was not installed")
	}
	if probe.Violations != 0 {
		t.Errorf("page: reported %d Content Security Policy violations, want 0", probe.Violations)
	}
}
