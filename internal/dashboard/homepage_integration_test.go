package dashboard

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func homepageIntegrationExtraUnit(id int, project, status string) map[string]any {
	title := fmt.Sprintf("Extra unit %d", id)
	if status != "In progress" {
		title = "Unknown status unit"
	}
	return map[string]any{
		"project": project,
		"item": map[string]any{
			"id":     id,
			"kind":   "unit",
			"title":  title,
			"issue":  fmt.Sprintf("%s#%d", project, id),
			"status": status,
		},
		"session":       "engineer-1",
		"session_role":  "assignee",
		"status_at":     "2026-12-17T09:50:00+08:00",
		"usual_seconds": 3600,
		"usual_count":   1,
		"blocked":       []any{},
		"waits":         []any{},
	}
}

func homepageIntegrationMutatedWalkthrough(t *testing.T, now, question string, extraUnits bool) map[string]any {
	t.Helper()
	doc := sampleDocument(t, "walkthrough")
	doc["now"] = now
	waiting := doc["waiting"].([]any)
	waiting[0].(map[string]any)["question"] = question
	if extraUnits {
		active := doc["active"].(map[string]any)
		units := active["units"].([]any)
		for id := 30; id <= 34; id++ {
			units = append(units, homepageIntegrationExtraUnit(id, "example/app", "In progress"))
		}
		units = append(units, homepageIntegrationExtraUnit(41, "example/app", "Mystery"))
		active["units"] = units
	}
	return doc
}

type homepageControlState struct {
	OpenKeys []string `json:"openKeys"`
	Focus    string   `json:"focus"`
	ScrollY  float64  `json:"scrollY"`
}

// TestHomepageIntegrationWalkthrough exercises the whole served page with
// walkthrough.json under an overridden browser time zone, covering all seven
// sections, task and board controls, lower sections, links/favicon, CSP and
// layout, plus 5-second refresh preservation across open controls and focus.
func TestHomepageIntegrationWalkthrough(t *testing.T) {
	t.Parallel()
	const timezone = "America/Phoenix"
	api := newScriptedAPI()
	base := servePage(t, api)
	ctx, _ := openAppPageAtWithSetup(t, base, "/", nil,
		homepageTimezoneAction(timezone),
		installPersistentConsoleErrorCapture(),
	)

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "content as of 2026-12-16 19:00:00 UTC-07:00")

	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 800)); err != nil {
		t.Fatalf("set desktop viewport: %v", err)
	}
	settleAppFrames(t, ctx)

	for _, id := range []string{"needs", "anomalies", "tasks", "units", "sessions", "decisions", "stats"} {
		bodyText := strings.TrimSpace(queryText(t, ctx, "#"+id+" [data-section-body]"))
		if bodyText == "" {
			t.Errorf("section %s is empty", id)
		}
		if id != "units" {
			if n := countNodes(t, ctx, "#"+id+" [data-empty]"); n != 0 {
				t.Errorf("section %s has %d empty markers, want 0", id, n)
			}
		}
	}
	if n := countNodes(t, ctx, "#units article.unit-card"); n != 7 {
		t.Errorf("unit cards = %d, want 7", n)
	}
	if n := countNodes(t, ctx, "main > section > h2"); n != 7 {
		t.Errorf("section headings = %d, want 7", n)
	}
	if n := countNodes(t, ctx, "#needs .waiting-item"); n != 1 {
		t.Errorf("waiting cards = %d, want 1", n)
	}
	if n := countNodes(t, ctx, "#needs .anomaly"); n != 0 {
		t.Errorf("#needs anomaly cards = %d, want 0", n)
	}
	if n := countNodes(t, ctx, "#anomalies .anomaly"); n != 1 {
		t.Errorf("#anomalies anomaly cards = %d, want 1", n)
	}
	anomalyCard := `#anomalies .anomaly[data-id="3"]`
	for _, want := range []string{
		"example/app", "Anomaly: issue not recorded",
		"issue example/app#57 (Add CSV export) is open and has no recorded item",
		"Active, handled by session", "No item", "architect", "discovered 1 hour ago",
	} {
		assertContains(t, queryText(t, ctx, anomalyCard), want, "Agent anomalies card")
	}
	if got := attrTexts(t, ctx, anomalyCard+" dt"); !slices.Equal(got, []string{"Item", "Handled by", "Discovered"}) {
		t.Errorf("Agent anomalies card labels = %v, want [Item Handled by Discovered]", got)
	}
	if got := queryText(t, ctx, anomalyCard+" .recipients"); got != "architect" {
		t.Errorf("Agent anomalies card Handled by = %q, want architect", got)
	}
	if got := queryText(t, ctx, anomalyCard+" .agent-status"); got != "Active, handled by session" {
		t.Errorf("Agent anomalies card status = %q, want Active, handled by session", got)
	}
	assertContains(t, queryText(t, ctx, "#anomalies .anomalies-note"),
		"These anomalies are handled by agent sessions, not by you.", "Agent anomalies note")

	// Task progress bar, all-unit expansion and the trailing root-unit row.
	taskRow := `#tasks details[data-key="task:example/app:9"]`
	if got := attrValues(t, ctx, taskRow+" .progress-segment", "column"); !slices.Equal(got, []string{"done", "ready-to-land", "done", "in-progress", "queued", "queued"}) {
		t.Errorf("task progress segments = %v", got)
	}
	if got := evalValue[string](t, ctx, `document.querySelector(`+jsLiteral(taskRow+" .progress-bar")+`).getAttribute("aria-label")`); got != "Unit progress: 2 Done, 1 Ready to land, 1 In progress, 2 Queued" {
		t.Errorf("task progress aria-label = %q", got)
	}
	assertContains(t, queryText(t, ctx, taskRow+" .task-landed"), "2 / 6 landed", "task progress")
	if got := evalValue[bool](t, ctx, `(() => {
		const d = document.querySelector('#tasks details[data-key="task:example/app:9"]');
		const s = d.querySelector(':scope > summary');
		s.click();
		return d.open;
	})()`); !got {
		t.Fatal("task row did not expand")
	}
	if got := attrValues(t, ctx, taskRow+" .task-unit", "id"); !slices.Equal(got, []string{"11", "12", "13", "17", "18", "19"}) {
		t.Errorf("expanded task unit ids = %v", got)
	}
	assertContains(t, queryText(t, ctx, taskRow+` .task-unit[data-id="11"]`), "Landed", "ended unit in task expansion")
	rootRow := `#tasks details[data-key="units-without-task"]`
	if got := attrValues(t, ctx, rootRow+" .task-unit", "id"); !slices.Equal(got, []string{"21"}) {
		t.Errorf("root units = %v, want [21]", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const row = document.querySelector('#tasks details[data-key="units-without-task"]');
		return Boolean(row && row.parentElement.lastElementChild === row);
	})()`); !got {
		t.Error("Units without a task is not the last Tasks row")
	}
	assertContains(t, queryText(t, ctx, rootRow+" .task-landed"), "1 open", "root unit row")

	// Board columns and ordering from the real sample.
	wantColumns := []string{"queued", "in-progress", "in-review", "ready-to-land", "done"}
	if got := attrValues(t, ctx, "#units .unit-column", "column"); !slices.Equal(got, wantColumns) {
		t.Errorf("board columns = %v, want %v", got, wantColumns)
	}
	wantCounts := map[string]string{"queued": "2", "in-progress": "2", "in-review": "0", "ready-to-land": "1", "done": "2"}
	for column, want := range wantCounts {
		if got := queryText(t, ctx, fmt.Sprintf(`#units [data-column="%s"] .column-count`, column)); got != want {
			t.Errorf("%s column count = %q, want %q", column, got, want)
		}
	}
	wantCardIDs := map[string][]string{
		"queued":        {"18", "19"},
		"in-progress":   {"17", "21"},
		"in-review":     {},
		"ready-to-land": {"12"},
		"done":          {"13", "11"},
	}
	for column, want := range wantCardIDs {
		if got := attrValues(t, ctx, fmt.Sprintf(`#units [data-column="%s"] .unit-card`, column), "id"); !slices.Equal(got, want) {
			t.Errorf("%s column cards = %v, want %v", column, got, want)
		}
	}
	if n := countNodes(t, ctx, `#units [data-column="other"]`); n != 0 {
		t.Errorf("Other column rendered without unknown units: %d", n)
	}

	// Sessions, decisions, statistics and collapsed trends.
	sessions := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll('#sessions [data-name]')).map((el) => el.dataset.name || '')`)
	if !slices.Equal(sessions, []string{"architect", "engineer-1", "engineer-2"}) {
		t.Errorf("sessions = %v", sessions)
	}
	session := queryText(t, ctx, `#sessions [data-name="engineer-1"]`)
	for _, want := range []string{
		"owner of 0", "assignee of 3", "1 Boarded", "1 In progress", "1 Dispatched",
		"2026-12-16 18:55:00 UTC-07:00", "2026-12-15 18:00:00 UTC-07:00",
		"Waiting for an answer from architect: Which deployment window should we use?, 30 minutes",
	} {
		assertContains(t, session, want, "engineer-1 session")
	}
	assertNotContains(t, session, "Embed web files", "engineer-1 session compactness")

	if got := attrValues(t, ctx, "#decisions details.decision-row", "id"); !slices.Equal(got, []string{"10", "8", "9", "11"}) {
		t.Errorf("decision order = %v", got)
	}
	decision := queryText(t, ctx, `#decisions details[data-key="decision:example/app:9"]`)
	for _, want := range []string{
		"What should the statistics trend chart be drawn with?", "Inline SVG", "source session",
		"decided by Agent", "recorded by architect", "2026-12-16 17:00:00 UTC-07:00", "Unit 17",
		"Question", "Options", "Choice", "Reason", "How to undo", "Decided by", "Recorded by", "Item",
		"It also needs no extra dependencies.",
	} {
		assertContains(t, decision, want, "decision 9")
	}
	corrected := queryText(t, ctx, `#decisions details[data-id="11"] .corrected-indicator`)
	assertContains(t, corrected, "2026-12-16 18:40:00 UTC-07:00", "corrected decision 11")

	statsArticle := `#stats article.stats[data-project="example/app"]`
	for _, want := range []string{
		"example/app", "Time per phase", "Unit (In progress → Submitted)", "median 1 hour, 12 times",
		"Unit (Submitted → Approved)", "Unit (Submitted → Returned)",
		"Returns", "3 times", "CI duration", "median 10 minutes, 20 times",
		"Token usage", "120000", "Input", "60000", "Output", "20000",
		"Cache read", "30000", "Cache creation", "10000",
		"Reported content", "Required", "Missing", "Mismatched", "Corrected",
	} {
		assertContains(t, queryText(t, ctx, statsArticle), want, "Statistics")
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const trends = document.querySelector('#stats details.trends');
		if (!trends) return false;
		const summary = trends.querySelector(':scope > summary');
		return trends.dataset.key === 'stats-trends:example/app' &&
			!trends.open &&
			Boolean(summary) &&
			summary.textContent === 'Trends by day';
	})()`); !got {
		t.Error("Trends by day details missing, not collapsed, or mis-keyed")
	}
	chartLabels := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll('#stats .chart svg')).map((svg) => svg.getAttribute('aria-label') || '')`)
	if len(chartLabels) != 8 {
		t.Errorf("trend charts = %d, want 8", len(chartLabels))
	}
	for _, want := range []string{
		"Time for Unit (In progress → Submitted)", "Time for Unit (Submitted → Approved)",
		"Time for Unit (Submitted → Returned)", "Time for Work item (In progress → Completed)",
		"Time for Task (In progress → Completed)", "Returns", "CI duration", "Token usage",
	} {
		found := false
		for _, label := range chartLabels {
			if strings.Contains(label, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("trend charts have no chart labeled %q: %v", want, chartLabels)
		}
	}

	bodyText := queryText(t, ctx, "body")
	for _, raw := range []string{
		"2026-12-17 09:55:00", "2026-12-17 08:00:00", "2026-12-16 09:00:00",
	} {
		assertNotContains(t, bodyText, raw, "body local times")
	}

	// Links, favicon, CSP, no external subresources and no console errors.
	if got := evalValue[string](t, ctx, `(() => {
		const link = document.querySelector('link[rel="icon"]');
		return link ? (link.getAttribute("href") || "") : "";
	})()`); got != "/favicon.ico" {
		t.Errorf("favicon link href = %q, want /favicon.ico", got)
	}
	issueLink := evalValue[struct {
		Href   string `json:"href"`
		Target string `json:"target"`
		Rel    string `json:"rel"`
	}](t, ctx, `(() => {
		const link = document.querySelector('#tasks details[data-key="task:example/app:9"] a.issue-link');
		return {
			href: link ? (link.getAttribute("href") || "") : "",
			target: link ? (link.getAttribute("target") || "") : "",
			rel: link ? (link.getAttribute("rel") || "") : "",
		};
	})()`)
	if issueLink.Href != "https://github.com/example/app/issues/9" || issueLink.Target != "_blank" || !strings.Contains(issueLink.Rel, "noopener") {
		t.Errorf("task issue link = %+v", issueLink)
	}
	if got := topReplayLink(t, ctx); got != (appTopReplayLink{Href: "/replay/"}) {
		t.Errorf("top replay link = %+v", got)
	}
	if got := navLinks(t, ctx); !slices.Equal(got, []appLink{
		{Href: "/", Text: "All projects", Current: "page"},
		{Href: "/?project=example%2Fapp", Text: "example/app", Current: ""},
		{Href: "/replay/?project=example%2Fapp", Text: "Replay", Current: ""},
	}) {
		t.Errorf("project nav = %+v", got)
	}
	favicon := evalValue[struct {
		Status int `json:"status"`
		Bytes  int `json:"bytes"`
	}](t, ctx, `(async () => {
		const response = await fetch("/favicon.ico");
		const body = await response.arrayBuffer();
		return { status: response.status, bytes: body.byteLength };
	})()`)
	if favicon.Status != http.StatusOK || favicon.Bytes == 0 {
		t.Errorf("GET /favicon.ico = status %d, %d bytes; want 200 with body", favicon.Status, favicon.Bytes)
	}
	subresources := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll('script[src], link[href], img[src], iframe[src]')).map((el) =>
		el.getAttribute("src") || el.getAttribute("href") || "")`)
	if len(subresources) == 0 {
		t.Fatal("page has no subresources")
	}
	for _, ref := range subresources {
		if !strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, "//") {
			t.Errorf("page loads non-local subresource %q", ref)
		}
	}
	crossOrigin := evalValue[[]string](t, ctx, `performance.getEntriesByType('resource')
		.map((entry) => entry.name)
		.filter((name) => !name.startsWith(location.origin))`)
	if len(crossOrigin) != 0 {
		t.Errorf("page requested external resources: %v", crossOrigin)
	}
	if errors := appConsoleErrors(t, ctx); len(errors) != 0 {
		t.Errorf("console errors after walkthrough load = %v, want none", errors)
	}

	// Desktop layout: all board columns share a row and the page does not overflow.
	desktopLayout := evalValue[struct {
		ScrollWidth int       `json:"scrollWidth"`
		InnerWidth  int       `json:"innerWidth"`
		ColumnTops  []float64 `json:"columnTops"`
	}](t, ctx, `(() => {
		const columns = Array.from(document.querySelectorAll('#units .unit-column'));
		return {
			scrollWidth: document.documentElement.scrollWidth,
			innerWidth: window.innerWidth,
			columnTops: columns.map((column) => column.getBoundingClientRect().top),
		};
	})()`)
	if desktopLayout.ScrollWidth > desktopLayout.InnerWidth {
		t.Errorf("desktop scrollWidth = %d, greater than viewport %d", desktopLayout.ScrollWidth, desktopLayout.InnerWidth)
	}
	for _, top := range desktopLayout.ColumnTops[1:] {
		if top != desktopLayout.ColumnTops[0] {
			t.Errorf("desktop board columns are not in one row: tops=%v", desktopLayout.ColumnTops)
			break
		}
	}

	// Open task, decision and trends controls, focus a summary and scroll, then
	// refresh at 5 seconds with a mutated walkthrough sample.
	opened := evalValue[homepageControlState](t, ctx, `(() => {
		const task = document.querySelector('#tasks details[data-key="task:example/app:9"]');
		const decision = document.querySelector('#decisions details[data-key="decision:example/app:9"]');
		const trends = document.querySelector('#stats details[data-key="stats-trends:example/app"]');
		if (!task || !decision || !trends) return { openKeys: [], focus: '', scrollY: -1 };
		task.open = true;
		decision.open = true;
		trends.open = true;
		const summary = decision.querySelector(':scope > summary');
		summary.focus();
		window.scrollTo(0, 500);
		return {
			openKeys: Array.from(document.querySelectorAll('main section details[data-key][open]')).map((el) => el.dataset.key),
			focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
			scrollY: window.scrollY,
		};
	})()`)
	if opened.Focus != "decision:example/app:9" {
		t.Fatalf("focused control = %q, want decision:example/app:9", opened.Focus)
	}
	if opened.ScrollY <= 0 {
		t.Fatalf("page did not scroll, scrollY = %v", opened.ScrollY)
	}

	beforeRefresh := appFetch(t, ctx).Count
	advanceApp(t, ctx, 4900*time.Millisecond)
	assertNoAppRequest(t, ctx, beforeRefresh)
	advanceApp(t, ctx, 100*time.Millisecond)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusOK, "application/json", marshalDocument(t, homepageIntegrationMutatedWalkthrough(
		t, "2026-12-17T10:05:00+08:00", "Updated integration question", true,
	)))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "content as of 2026-12-16 19:05:00 UTC-07:00")

	afterRefresh := evalValue[homepageControlState](t, ctx, `(() => ({
		openKeys: Array.from(document.querySelectorAll('main section details[data-key][open]')).map((el) => el.dataset.key),
		focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
		scrollY: window.scrollY,
	}))()`)
	for _, want := range []string{
		"task:example/app:9", "decision:example/app:9", "stats-trends:example/app",
	} {
		if !slices.Contains(afterRefresh.OpenKeys, want) {
			t.Errorf("open controls after refresh = %v, missing %q", afterRefresh.OpenKeys, want)
		}
	}
	if afterRefresh.Focus != opened.Focus {
		t.Errorf("focus after refresh = %q, want %q", afterRefresh.Focus, opened.Focus)
	}
	if afterRefresh.ScrollY != opened.ScrollY {
		t.Errorf("scrollY after refresh = %v, want %v", afterRefresh.ScrollY, opened.ScrollY)
	}
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Updated integration question", "content after refresh")

	// The refreshed sample adds unknown-status and overflowing-column units:
	// Other appears, and the in-progress remainder sits in a collapse control.
	if got := attrValues(t, ctx, "#units .unit-column", "column"); !slices.Equal(got, []string{"queued", "in-progress", "in-review", "ready-to-land", "done", "other"}) {
		t.Errorf("board columns after refresh = %v", got)
	}
	if got := queryText(t, ctx, `#units [data-column="other"] .column-count`); got != "1" {
		t.Errorf("Other column count = %q, want 1", got)
	}
	otherCard := queryText(t, ctx, `#units [data-column="other"] .unit-card[data-id="41"]`)
	for _, want := range []string{"example/app#41", "Unknown status unit", "Mystery"} {
		assertContains(t, otherCard, want, "Other column card")
	}
	assertContains(t, queryText(t, ctx, `#units [data-column="in-progress"] .column-count`), "7", "in-progress count")
	collapse := `#units details[data-key="units-collapse:in-progress"]`
	assertContains(t, queryText(t, ctx, collapse+" > summary"), "2 more: 2 In progress", "collapse summary")
	if got := attrValues(t, ctx, collapse+" .unit-card", "id"); !slices.Equal(got, []string{"33", "34"}) {
		t.Errorf("collapsed in-progress cards = %v, want [33 34]", got)
	}

	if got := evalValue[bool](t, ctx, `(() => {
		const collapse = document.querySelector('#units details[data-key="units-collapse:in-progress"]');
		if (!collapse) return false;
		collapse.open = true;
		const summary = collapse.querySelector(':scope > summary');
		summary.focus();
		window.scrollTo(0, 450);
		return collapse.open && document.activeElement === summary && window.scrollY > 0;
	})()`); !got {
		t.Fatal("collapse control did not open, focus and scroll")
	}
	secondState := evalValue[homepageControlState](t, ctx, `(() => ({
		openKeys: Array.from(document.querySelectorAll('main section details[data-key][open]')).map((el) => el.dataset.key),
		focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
		scrollY: window.scrollY,
	}))()`)
	if secondState.Focus != "units-collapse:in-progress" {
		t.Fatalf("collapse focus = %q, want units-collapse:in-progress", secondState.Focus)
	}

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	replyApp(t, third, http.StatusOK, "application/json", marshalDocument(t, homepageIntegrationMutatedWalkthrough(
		t, "2026-12-17T10:10:00+08:00", "Refreshed integration question", true,
	)))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "content as of 2026-12-16 19:10:00 UTC-07:00")

	thirdState := evalValue[homepageControlState](t, ctx, `(() => ({
		openKeys: Array.from(document.querySelectorAll('main section details[data-key][open]')).map((el) => el.dataset.key),
		focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
		scrollY: window.scrollY,
	}))()`)
	for _, want := range []string{
		"task:example/app:9", "decision:example/app:9", "stats-trends:example/app", "units-collapse:in-progress",
	} {
		if !slices.Contains(thirdState.OpenKeys, want) {
			t.Errorf("open controls after second refresh = %v, missing %q", thirdState.OpenKeys, want)
		}
	}
	if thirdState.Focus != secondState.Focus {
		t.Errorf("focus after second refresh = %q, want %q", thirdState.Focus, secondState.Focus)
	}
	if thirdState.ScrollY != secondState.ScrollY {
		t.Errorf("scrollY after second refresh = %v, want %v", thirdState.ScrollY, secondState.ScrollY)
	}
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Refreshed integration question", "content after second refresh")

	// 360px layout: no page overflow and fields stack in one column.
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(360, 800)); err != nil {
		t.Fatalf("set narrow viewport: %v", err)
	}
	settleAppFrames(t, ctx)
	narrow := evalValue[struct {
		ScrollWidth     int  `json:"scrollWidth"`
		BodyScrollWidth int  `json:"bodyScrollWidth"`
		InnerWidth      int  `json:"innerWidth"`
		Stacked         bool `json:"stacked"`
		SameLeft        bool `json:"sameLeft"`
	}](t, ctx, `(() => {
		const fields = document.querySelector('#needs .waiting-item .fields');
		const dt = fields.querySelector('dt');
		const dd = fields.querySelector('dd');
		return {
			scrollWidth: document.documentElement.scrollWidth,
			bodyScrollWidth: document.body.scrollWidth,
			innerWidth: window.innerWidth,
			stacked: dd.getBoundingClientRect().top >= dt.getBoundingClientRect().bottom - 1,
			sameLeft: Math.abs(dd.getBoundingClientRect().left - dt.getBoundingClientRect().left) <= 1,
		};
	})()`)
	if narrow.InnerWidth != 360 {
		t.Errorf("narrow viewport width = %d, want 360", narrow.InnerWidth)
	}
	if narrow.ScrollWidth > narrow.InnerWidth || narrow.BodyScrollWidth > narrow.InnerWidth {
		t.Errorf("narrow page scrollWidth = %d / %d, greater than viewport %d", narrow.ScrollWidth, narrow.BodyScrollWidth, narrow.InnerWidth)
	}
	if !narrow.Stacked || !narrow.SameLeft {
		t.Errorf("narrow fields are not in a single column: stacked=%v sameLeft=%v", narrow.Stacked, narrow.SameLeft)
	}
}

// TestHomepageIntegrationErrorAndStaleRecovery checks that refresh errors and
// missing-section responses keep the displayed homepage content and that a
// later successful refresh replaces it.
func TestHomepageIntegrationErrorAndStaleRecovery(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusInternalServerError, "application/problem+json", []byte(`{"type":"urn:devflow:internal","detail":"boom"}`))
	waitAppState(t, ctx, "stale")
	status := queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "stale after error")
	assertContains(t, status, appLocalTime("2026-12-17T10:00:00+08:00"), "stale after error")
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "content after error")
	assertContains(t, queryText(t, ctx, "#tasks"), "Deliver the Dashboard web page", "content after error")
	if n := appUnexpectedEmptyMarkers(t, ctx); n != 0 {
		t.Errorf("error wrote %d unexpected empty section markers", n)
	}

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	doc := sampleDocument(t, "walkthrough")
	doc["now"] = "2026-12-17T11:00:00+08:00"
	delete(doc, "stats")
	replyApp(t, third, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitAppState(t, ctx, "stale")
	status = queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "stale after missing sections")
	assertContains(t, status, appLocalTime("2026-12-17T10:00:00+08:00"), "stale after missing sections")
	assertNotContains(t, status, appLocalTime("2026-12-17T11:00:00+08:00"), "stale after missing sections")
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "content after missing sections")

	advanceApp(t, ctx, 5*time.Second)
	fourth := waitAppRequest(t, api)
	assertDashboardRequest(t, fourth, "")
	replyApp(t, fourth, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", "Recovered integration question"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Recovered integration question", "content after stale recovery")
	if hidden := sectionHiddenStates(t, ctx); !allFalse(hidden) {
		t.Errorf("section hidden states after recovery = %v, want all visible", hidden)
	}
}

// TestHomepageIntegrationUnknownProjectAndNoProjects checks the unknown-project
// and empty-sample states and their recovery through normal refreshes.
func TestHomepageIntegrationUnknownProjectAndNoProjects(t *testing.T) {
	t.Parallel()

	t.Run("unknown project", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := openAppPage(t, api, "/?project=missing%2Frepo")

		first := waitAppRequest(t, api)
		assertDashboardRequest(t, first, "project=missing%2Frepo")
		replyApp(t, first, http.StatusNotFound, "application/problem+json",
			[]byte(`{"type":"urn:devflow:unknown-project","detail":"available projects: example/app"}`))
		waitAppState(t, ctx, "unknown-project")
		if hidden := sectionHiddenStates(t, ctx); !allTrue(hidden) {
			t.Errorf("section hidden states = %v, want all hidden", hidden)
		}
		status := queryStatusText(t, ctx)
		assertContains(t, status, "missing/repo", "unknown-project status")
		assertContains(t, status, "available projects: example/app", "unknown-project status")
		if got := evalValue[string](t, ctx, `document.querySelector('#status a[href="/"]')?.textContent || ""`); got != "All projects" {
			t.Errorf("unknown-project All projects link = %q", got)
		}

		advanceApp(t, ctx, 5*time.Second)
		second := waitAppRequest(t, api)
		assertDashboardRequest(t, second, "project=missing%2Frepo")
		replyApp(t, second, http.StatusOK, "application/json", appSampleProjectWithNow(t, "missing/repo", "2026-12-17T10:00:00+08:00", ""))
		waitAppState(t, ctx, "ok")
		waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
		if hidden := sectionHiddenStates(t, ctx); !allFalse(hidden) {
			t.Errorf("section hidden states after recovery = %v, want all visible", hidden)
		}
		assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "content after unknown-project recovery")
	})

	t.Run("no projects", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := openAppPage(t, api, "/")

		first := waitAppRequest(t, api)
		assertDashboardRequest(t, first, "")
		replySample(t, first, "empty")
		waitAppState(t, ctx, "no-projects")
		assertContains(t, queryStatusText(t, ctx), "No projects registered", "no-projects status")
		wantEmpties := map[string][]string{
			"needs":     {"Nothing is waiting for you."},
			"anomalies": {"No anomalies."},
			"tasks":     {"No open task."},
			"units":     {"None", "None", "None", "None", "None"},
			"sessions":  {"None"},
			"decisions": {"None"},
			"stats":     {"None"},
		}
		for id, want := range wantEmpties {
			if got := attrTexts(t, ctx, fmt.Sprintf("#%s [data-empty]", id)); !slices.Equal(got, want) {
				t.Errorf("section %s empty markers = %v, want %v", id, got, want)
			}
		}

		advanceApp(t, ctx, 5*time.Second)
		second := waitAppRequest(t, api)
		assertDashboardRequest(t, second, "")
		replySample(t, second, "walkthrough")
		waitAppState(t, ctx, "ok")
		waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
		assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "content after projects recover")
		if got := navLinks(t, ctx); len(got) != 3 {
			t.Errorf("project nav after projects recover = %+v, want All projects, project and Replay links", got)
		}
	})
}

// TestHomepageIntegrationIncompleteModuleRecovery checks that a failed module
// load shows the incomplete hint without content and recovers on the next read
// without reloading the page.
func TestHomepageIntegrationIncompleteModuleRecovery(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	var pageLoads atomic.Int32
	var mu sync.Mutex
	failedOnce := false
	base := servePageWith(t, api, func(r *http.Request, w http.ResponseWriter) bool {
		switch r.URL.Path {
		case "/":
			pageLoads.Add(1)
		case "/render.js":
			mu.Lock()
			first := !failedOnce
			failedOnce = true
			mu.Unlock()
			if first {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return true
			}
		}
		return false
	})
	ctx, _ := openAppPageAtWithSetup(t, base, "/", nil, installPersistentConsoleErrorCapture())

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 1 {
		t.Fatalf("page load count after incomplete render = %d, want 1", got)
	}
	if n := countNodes(t, ctx, "main section [data-empty]"); n != 0 {
		t.Errorf("incomplete render wrote %d empty section markers", n)
	}
	if n := countNodes(t, ctx, "#needs .waiting-item"); n != 0 {
		t.Errorf("incomplete render showed %d waiting items", n)
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", "Restored after incomplete"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	if got := pageLoads.Load(); got != 1 {
		t.Errorf("page reloaded during incomplete recovery: load count = %d, want 1", got)
	}
	for _, id := range []string{"needs", "anomalies", "tasks", "units", "sessions", "decisions", "stats"} {
		if got := strings.TrimSpace(queryText(t, ctx, "#"+id+" [data-section-body]")); got == "" {
			t.Errorf("section %s did not recover after incomplete state", id)
		}
	}
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Restored after incomplete", "content after incomplete recovery")
	if errors := appConsoleErrors(t, ctx); len(errors) == 0 {
		t.Error("expected the failed render module load to be logged")
	}
}
