package dashboard

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

const (
	refreshPerformanceNow        = "2026-12-17T10:00:00+08:00"
	refreshPerformanceTaskID     = 2000
	refreshPerformanceDecisionID = 4000
)

func refreshPerformanceUnit(id int, project, status, at string) map[string]any {
	return map[string]any{
		"project": project,
		"item": map[string]any{
			"id":     id,
			"kind":   "unit",
			"title":  fmt.Sprintf("Performance unit %d", id),
			"issue":  fmt.Sprintf("%s#%d", project, id),
			"status": status,
		},
		"session":       "engineer-1",
		"session_role":  "assignee",
		"status_at":     at,
		"usual_seconds": 3600,
		"usual_count":   3,
		"blocked":       []any{},
		"waits":         []any{},
	}
}

func refreshPerformanceDecision(project string, id int) map[string]any {
	return map[string]any{
		"project":      project,
		"id":           id,
		"source":       "session",
		"question":     fmt.Sprintf("Performance decision %d?", id),
		"options":      []any{"Yes", "No"},
		"choice":       "Yes",
		"reason":       "Because it keeps the board stable.",
		"undo":         "Undo the choice.",
		"by":           "architect",
		"at":           "2026-12-17T08:00:00+08:00",
		"corrected_at": nil,
		"item":         nil,
	}
}

func refreshPerformanceDocument(t *testing.T) map[string]any {
	t.Helper()
	doc := sampleDocument(t, "walkthrough")
	doc["now"] = refreshPerformanceNow
	doc["projects"] = []any{"example/app", "example/web"}
	active := doc["active"].(map[string]any)

	statuses := []string{"Dispatched", "In progress", "Submitted", "Boarded", "Mystery"}
	units := make([]any, 0, 170)
	for i := 0; i < 170; i++ {
		project := "example/app"
		if i%2 == 1 {
			project = "example/web"
		}
		units = append(units, refreshPerformanceUnit(1000+i, project, statuses[i%len(statuses)], "2026-12-17T07:30:00+08:00"))
	}
	finished := make([]any, 0, 30)
	for i := 0; i < 30; i++ {
		project := "example/app"
		if i%2 == 1 {
			project = "example/web"
		}
		entry := refreshPerformanceUnit(1200+i, project, "Landed", "2026-12-16T07:30:00+08:00")
		entry["ended_at"] = "2026-12-17T07:30:00+08:00"
		entry["task"] = nil
		finished = append(finished, entry)
	}
	active["units"] = units
	doc["finished"] = finished

	taskStatuses := []string{"Landed", "Boarded", "In progress", "Dispatched", "Submitted", "Mystery"}
	tasks := make([]any, 0, 50)
	for i := 0; i < 50; i++ {
		project := "example/app"
		if i%2 == 1 {
			project = "example/web"
		}
		taskID := refreshPerformanceTaskID + i
		allUnits := make([]any, 0, len(taskStatuses))
		for k := range taskStatuses {
			allUnits = append(allUnits, refreshPerformanceUnit(
				3000+i*10+k, project, taskStatuses[(i+k)%len(taskStatuses)], "2026-12-17T07:30:00+08:00",
			))
		}
		tasks = append(tasks, map[string]any{
			"project": project,
			"item": map[string]any{
				"id":     taskID,
				"kind":   "task",
				"title":  fmt.Sprintf("Performance task %d", i),
				"issue":  fmt.Sprintf("%s#%d", project, taskID),
				"status": "In progress",
			},
			"owner":        "architect",
			"summary":      "6 units, 2 landed",
			"waits":        []any{},
			"units":        []any{},
			"all_units":    allUnits,
			"total_units":  6,
			"landed_units": 2,
		})
	}
	active["tasks"] = tasks

	decisions := make([]any, 0, 50)
	for i := 0; i < 50; i++ {
		project := "example/app"
		if i%2 == 1 {
			project = "example/web"
		}
		decisions = append(decisions, refreshPerformanceDecision(project, refreshPerformanceDecisionID+i))
	}
	doc["decisions"] = decisions
	return doc
}

func openRefreshPerformancePage(t *testing.T, doc map[string]any, project string, width, height int) context.Context {
	t.Helper()
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), int64(height))); err != nil {
		t.Fatalf("set viewport: %v", err)
	}
	data := jsLiteral(string(marshalDocument(t, doc)))
	expr := fmt.Sprintf(`(async () => {
		window.__perfData = JSON.parse(%s);
		await window.__render(window.__perfData, %s);
		return true;
	})()`, data, jsLiteral(project))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatal("failed to render refresh performance fixture")
	}
	return ctx
}

func openRefreshPerformanceDetails(t *testing.T, ctx context.Context) {
	t.Helper()
	ok := evalValue[bool](t, ctx, `(() => {
		for (const toggle of document.querySelectorAll(".section-toggle[aria-expanded='false']")) toggle.click();
		for (const selector of [
			'main details[data-key="task:example/app:2000"]',
			'main details[data-key="decision:example/app:4000"]',
			'main details[data-key="stats-method:example/app"]',
			'main details[data-key="chart:example/app:tokens"]',
			'#units details[data-key="units-collapse:in-progress"]',
		]) {
			const details = document.querySelector(selector);
			if (details) details.open = true;
		}
		const card = document.querySelector('#units .unit-card[data-id="1200"]');
		const toggle = card ? card.querySelector(".unit-toggle") : null;
		if (toggle) toggle.click();
		return Boolean(document.querySelector('#units .unit-card[data-id="1200"] .unit-toggle[aria-expanded="true"]'));
	})()`)
	if !ok {
		t.Fatal("failed to open refresh performance details")
	}
}

func installRefreshPerformanceSpies(t *testing.T, ctx context.Context) {
	t.Helper()
	if !evalValue[bool](t, ctx, `(() => {
		window.__perfCreateCount = 0;
		window.__perfCloneCount = 0;
		window.__perfOrigCreateElement = document.createElement.bind(document);
		window.__perfOrigCloneNode = Node.prototype.cloneNode;
		document.createElement = function (...args) {
			window.__perfCreateCount += 1;
			return window.__perfOrigCreateElement(...args);
		};
		Node.prototype.cloneNode = function (...args) {
			window.__perfCloneCount += 1;
			return window.__perfOrigCloneNode.apply(this, args);
		};
		return true;
	})()`) {
		t.Fatal("failed to install render spies")
	}
}

func restoreRefreshPerformanceSpies(t *testing.T, ctx context.Context) (int, int) {
	t.Helper()
	counts := evalValue[struct {
		Create int `json:"create"`
		Clone  int `json:"clone"`
	}](t, ctx, `(() => {
		const counts = { create: window.__perfCreateCount || 0, clone: window.__perfCloneCount || 0 };
		if (window.__perfOrigCreateElement) document.createElement = window.__perfOrigCreateElement;
		if (window.__perfOrigCloneNode) Node.prototype.cloneNode = window.__perfOrigCloneNode;
		return counts;
	})()`)
	return counts.Create, counts.Clone
}

func installRefreshPerformanceObservers(t *testing.T, ctx context.Context) {
	t.Helper()
	if !evalValue[bool](t, ctx, `(() => {
		for (const observer of window.__perfObservers || []) observer.disconnect();
		window.__perfObservers = [];
		window.__perfMutations = {};
		window.__perfMainMutations = 0;
		for (const section of document.querySelectorAll("main > section")) {
			const body = section.querySelector("[data-section-body]");
			if (!body) continue;
			window.__perfMutations[section.id] = 0;
			const observer = new MutationObserver((records) => {
				window.__perfMutations[section.id] += records.length;
			});
			observer.observe(body, { subtree: true, childList: true, attributes: true, characterData: true });
			window.__perfObservers.push(observer);
		}
		const main = document.querySelector("main");
		if (main) {
			const observer = new MutationObserver((records) => {
				window.__perfMainMutations += records.length;
			});
			observer.observe(main, { subtree: true, childList: true, attributes: true, characterData: true });
			window.__perfObservers.push(observer);
		}
		return Boolean(main);
	})()`) {
		t.Fatal("failed to install mutation observers")
	}
}

func resetRefreshPerformanceMutations(t *testing.T, ctx context.Context) {
	t.Helper()
	if !evalValue[bool](t, ctx, `(() => {
		for (const key of Object.keys(window.__perfMutations || {})) window.__perfMutations[key] = 0;
		window.__perfMainMutations = 0;
		return true;
	})()`) {
		t.Fatal("failed to reset mutation counts")
	}
}

func readRefreshPerformanceMutations(t *testing.T, ctx context.Context) (map[string]int, int) {
	t.Helper()
	result := evalValue[struct {
		Sections map[string]int `json:"sections"`
		Main     int            `json:"main"`
	}](t, ctx, `(async () => {
		await new Promise((resolve) => requestAnimationFrame(() => resolve(true)));
		return { sections: Object.assign({}, window.__perfMutations || {}), main: window.__perfMainMutations || 0 };
	})()`)
	if result.Sections == nil {
		t.Fatal("mutation counts unavailable")
	}
	return result.Sections, result.Main
}

type refreshPerformanceFixtureCounts struct {
	Cards     int  `json:"cards"`
	Columns   int  `json:"columns"`
	Other     bool `json:"other"`
	Charts    int  `json:"charts"`
	Collapses int  `json:"collapses"`
}

// TestRefreshPerformanceUnchangedRefresh checks that a large dashboard fixture
// renders zero DOM mutations and zero node allocation or cloning when only now
// advances without crossing a displayed duration boundary, keeping every node,
// open detail and tooltip in place. The timing guard is secondary: it warms up
// once, measures 20 renders, and bounds the median and P95 with CI headroom so
// shared runner jitter does not fail the deterministic checks above.
func TestRefreshPerformanceUnchangedRefresh(t *testing.T) {
	t.Parallel()
	doc := refreshPerformanceDocument(t)
	ctx := openRefreshPerformancePage(t, doc, "", 1280, 800)
	openRefreshPerformanceDetails(t, ctx)

	counts := evalValue[refreshPerformanceFixtureCounts](t, ctx, `(() => ({
		cards: document.querySelectorAll("#units .unit-card").length,
		columns: document.querySelectorAll("#units .unit-column").length,
		other: document.querySelector("#units [data-column='other']") !== null,
		charts: document.querySelectorAll("#stats .stat-chart").length,
		collapses: document.querySelectorAll("#units details[data-key^='units-collapse:']").length,
	}))()`)
	if counts.Cards < 200 || counts.Columns != 6 || !counts.Other || counts.Charts != 14 || counts.Collapses < 5 {
		t.Fatalf("performance fixture counts = %+v, want 200 cards, 6 columns, Other, 14 charts and collapses", counts)
	}

	if !evalValue[bool](t, ctx, `(() => {
		window.__perfRefs = {
			waiting: document.querySelector("#needs .waiting-item"),
			anomaly: document.querySelector("#anomalies .anomaly"),
			task: document.querySelector('#tasks details[data-key="task:example/app:2000"]'),
			board: document.querySelector("#units .units-board"),
			columns: new Map(Array.from(document.querySelectorAll("#units .unit-column")).map((column) => [column.dataset.column, column])),
			cards: new Map(Array.from(document.querySelectorAll("#units .unit-card")).map((card) => [card.dataset.renderKey, card])),
			collapse: document.querySelector('#units details[data-key="units-collapse:in-progress"]'),
			session: document.querySelector("#sessions .session-card"),
			decision: document.querySelector('#decisions details[data-key="decision:example/app:4000"]'),
			stats: document.querySelector('#stats article.stats[data-project="example/app"]'),
			chart: document.querySelector('#stats details[data-key="chart:example/app:tokens"]'),
			segment: document.querySelector('#tasks details[data-key="task:example/app:2000"] .progress-segment'),
			breakdown: document.querySelector('#tasks details[data-key="task:example/app:2000"] .progress-breakdown'),
			bodies: Array.from(document.querySelectorAll("main > section > [data-section-body]")),
		};
		const refs = window.__perfRefs;
		return Boolean(refs.waiting && refs.anomaly && refs.task && refs.board && refs.collapse && refs.session &&
			refs.decision && refs.stats && refs.chart && refs.segment && refs.breakdown && refs.bodies.length === 7);
	})()`) {
		t.Fatal("failed to capture performance fixture references")
	}

	installRefreshPerformanceObservers(t, ctx)
	installRefreshPerformanceSpies(t, ctx)
	recorded := evalValue[struct {
		Create        int       `json:"create"`
		Clone         int       `json:"clone"`
		Times         []float64 `json:"times"`
		Median        float64   `json:"median"`
		P95           float64   `json:"p95"`
		SameWaiting   bool      `json:"sameWaiting"`
		SameAnomaly   bool      `json:"sameAnomaly"`
		SameTask      bool      `json:"sameTask"`
		SameBoard     bool      `json:"sameBoard"`
		SameColumns   bool      `json:"sameColumns"`
		SameCards     bool      `json:"sameCards"`
		SameCollapse  bool      `json:"sameCollapse"`
		SameSession   bool      `json:"sameSession"`
		SameDecision  bool      `json:"sameDecision"`
		SameStats     bool      `json:"sameStats"`
		SameChart     bool      `json:"sameChart"`
		SameSegment   bool      `json:"sameSegment"`
		SameBreakdown bool      `json:"sameBreakdown"`
		SameBodies    bool      `json:"sameBodies"`
		OpenTask      bool      `json:"openTask"`
		OpenDecision  bool      `json:"openDecision"`
		OpenTrends    bool      `json:"openTrends"`
		OpenChart     bool      `json:"openChart"`
		OpenCollapse  bool      `json:"openCollapse"`
		OpenCard      bool      `json:"openCard"`
		SegmentTitle  string    `json:"segmentTitle"`
		Breakdown     string    `json:"breakdown"`
	}](t, ctx, `(async () => {
		window.__perfData.now = "2026-12-17T10:00:01+08:00";
		await window.__render(window.__perfData, "");
		window.__perfCreateCount = 0;
		window.__perfCloneCount = 0;
		const times = [];
		for (let i = 0; i < 20; i += 1) {
			const start = performance.now();
			await window.__render(window.__perfData, "");
			times.push(performance.now() - start);
		}
		await new Promise((resolve) => requestAnimationFrame(() => resolve(true)));
		const sorted = times.slice().sort((a, b) => a - b);
		const mid = Math.floor(sorted.length / 2);
		const median = sorted.length % 2 === 0 ? (sorted[mid - 1] + sorted[mid]) / 2 : sorted[mid];
		const p95 = sorted[Math.min(sorted.length - 1, Math.ceil(sorted.length * 0.95) - 1)];
		const refs = window.__perfRefs;
		const columns = Array.from(document.querySelectorAll("#units .unit-column"));
		const cards = Array.from(document.querySelectorAll("#units .unit-card"));
		const bodies = Array.from(document.querySelectorAll("main > section > [data-section-body]"));
		const task = document.querySelector('#tasks details[data-key="task:example/app:2000"]');
		const decision = document.querySelector('#decisions details[data-key="decision:example/app:4000"]');
		const trends = document.querySelector('#stats details[data-key="stats-method:example/app"]');
		const chart = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		const collapse = document.querySelector('#units details[data-key="units-collapse:in-progress"]');
		const cardToggle = document.querySelector('#units .unit-card[data-id="1200"] .unit-toggle');
		const segment = document.querySelector('#tasks details[data-key="task:example/app:2000"] .progress-segment');
		const breakdown = document.querySelector('#tasks details[data-key="task:example/app:2000"] .progress-breakdown');
		return {
			create: window.__perfCreateCount,
			clone: window.__perfCloneCount,
			times,
			median,
			p95,
			sameWaiting: refs.waiting === document.querySelector("#needs .waiting-item"),
			sameAnomaly: refs.anomaly === document.querySelector("#anomalies .anomaly"),
			sameTask: refs.task === task,
			sameBoard: refs.board === document.querySelector("#units .units-board"),
			sameColumns: columns.length === refs.columns.size && columns.every((column) => refs.columns.get(column.dataset.column) === column),
			sameCards: cards.length === refs.cards.size && cards.every((card) => refs.cards.get(card.dataset.renderKey) === card),
			sameCollapse: refs.collapse === collapse,
			sameSession: refs.session === document.querySelector("#sessions .session-card"),
			sameDecision: refs.decision === decision,
			sameStats: refs.stats === document.querySelector('#stats article.stats[data-project="example/app"]'),
			sameChart: refs.chart === chart,
			sameSegment: refs.segment === segment,
			sameBreakdown: refs.breakdown === breakdown,
			sameBodies: bodies.length === refs.bodies.length && bodies.every((body, index) => refs.bodies[index] === body),
			openTask: Boolean(task && task.open),
			openDecision: Boolean(decision && decision.open),
			openTrends: Boolean(trends && trends.open),
			openChart: Boolean(chart && chart.open),
			openCollapse: Boolean(collapse && collapse.open),
			openCard: Boolean(cardToggle && cardToggle.getAttribute("aria-expanded") === "true"),
			segmentTitle: segment ? (segment.getAttribute("title") || "") : "",
			breakdown: breakdown ? (breakdown.textContent || "") : "",
		};
	})()`)
	create, clone := restoreRefreshPerformanceSpies(t, ctx)
	if create != recorded.Create || clone != recorded.Clone {
		t.Fatalf("restored spy counts = %d/%d, recorded %d/%d", create, clone, recorded.Create, recorded.Clone)
	}
	if recorded.Create != 0 || recorded.Clone != 0 {
		t.Errorf("unchanged refresh created %d elements and cloned %d nodes, want 0/0", recorded.Create, recorded.Clone)
	}
	sections, mainMutations := readRefreshPerformanceMutations(t, ctx)
	if mainMutations != 0 {
		t.Errorf("unchanged refresh recorded %d mutations in main, want 0", mainMutations)
	}
	for id, count := range sections {
		if count != 0 {
			t.Errorf("unchanged refresh mutated section %s %d times, want 0", id, count)
		}
	}
	if len(sections) != 7 {
		t.Errorf("observed sections = %v, want all seven", sections)
	}
	if !recorded.SameWaiting || !recorded.SameAnomaly || !recorded.SameTask || !recorded.SameBoard ||
		!recorded.SameColumns || !recorded.SameCards || !recorded.SameCollapse || !recorded.SameSession ||
		!recorded.SameDecision || !recorded.SameStats || !recorded.SameChart || !recorded.SameSegment ||
		!recorded.SameBreakdown || !recorded.SameBodies {
		t.Errorf("unchanged refresh replaced nodes: %+v", recorded)
	}
	if !recorded.OpenTask || !recorded.OpenDecision || !recorded.OpenTrends || !recorded.OpenChart ||
		!recorded.OpenCollapse || !recorded.OpenCard {
		t.Errorf("unchanged refresh changed open state: %+v", recorded)
	}
	if recorded.SegmentTitle == "" {
		t.Error("progress segment tooltip title was lost after unchanged refresh")
	}
	if recorded.Breakdown != "1 Done, 1 Ready to land, 1 In review, 1 In progress, 1 Queued, 1 Other" {
		t.Errorf("progress breakdown text after unchanged refresh = %q", recorded.Breakdown)
	}
	t.Logf("unchanged renders times ms = %v, median = %.2fms, p95 = %.2fms", recorded.Times, recorded.Median, recorded.P95)
	if recorded.Median > 100 {
		t.Errorf("unchanged refresh median = %.2fms, want at most 100ms", recorded.Median)
	}
	if recorded.P95 > 150 {
		t.Errorf("unchanged refresh P95 = %.2fms, want at most 150ms", recorded.P95)
	}
}

type refreshPerformanceSingleChange struct {
	Create          int            `json:"create"`
	Clone           int            `json:"clone"`
	Mutations       map[string]int `json:"mutations"`
	MainMutations   int            `json:"mainMutations"`
	CardsSame       bool           `json:"cardsSame"`
	ColumnsSame     bool           `json:"columnsSame"`
	BoardSame       bool           `json:"boardSame"`
	OtherBodiesSame bool           `json:"otherBodiesSame"`
	ChangedTitle    string         `json:"changedTitle"`
	ActionFocus     string         `json:"actionFocus"`
	BoardScroll     float64        `json:"boardScroll"`
	ScrollY         float64        `json:"scrollY"`
	Selection       string         `json:"selection"`
	OpenTask        bool           `json:"openTask"`
	OpenDecision    bool           `json:"openDecision"`
	OpenTrends      bool           `json:"openTrends"`
	OpenChart       bool           `json:"openChart"`
	OpenCollapse    bool           `json:"openCollapse"`
	OpenCard        bool           `json:"openCard"`
	SegmentTitle    string         `json:"segmentTitle"`
	Breakdown       string         `json:"breakdown"`
}

// TestRefreshPerformanceSingleCardChange checks that changing one unit card in
// the large fixture updates only the units section, reuses unchanged card,
// column and tooltip nodes, creates fewer elements than a full render, and
// preserves focus, selection, inner and window scroll, open state and tooltips.
func TestRefreshPerformanceSingleCardChange(t *testing.T) {
	t.Parallel()
	doc := refreshPerformanceDocument(t)
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(700, 800)); err != nil {
		t.Fatalf("set viewport: %v", err)
	}
	data := jsLiteral(string(marshalDocument(t, doc)))
	baseline := evalValue[struct {
		Create int `json:"create"`
		Clone  int `json:"clone"`
	}](t, ctx, fmt.Sprintf(`(async () => {
		window.__perfData = JSON.parse(%s);
		window.__perfCreateCount = 0;
		window.__perfCloneCount = 0;
		const originalCreate = document.createElement.bind(document);
		const originalClone = Node.prototype.cloneNode;
		document.createElement = function (...args) {
			window.__perfCreateCount += 1;
			return originalCreate(...args);
		};
		Node.prototype.cloneNode = function (...args) {
			window.__perfCloneCount += 1;
			return originalClone.apply(this, args);
		};
		try {
			await window.__render(window.__perfData, "");
		} finally {
			document.createElement = originalCreate;
			Node.prototype.cloneNode = originalClone;
		}
		return { create: window.__perfCreateCount, clone: window.__perfCloneCount };
	})()`, data))
	if baseline.Create == 0 {
		t.Fatal("baseline full render created no elements")
	}
	openRefreshPerformanceDetails(t, ctx)
	expandUnitColumn(t, ctx, "done")
	expandUnitColumn(t, ctx, "other")
	before := evalValue[struct {
		BoardScroll float64 `json:"boardScroll"`
		ScrollY     float64 `json:"scrollY"`
		Selection   string  `json:"selection"`
		Focus       string  `json:"focus"`
	}](t, ctx, `(() => {
		window.__perfRefs = {
			board: document.querySelector("#units .units-board"),
			columns: new Map(Array.from(document.querySelectorAll("#units .unit-column")).map((column) => [column.dataset.column, column])),
			cards: new Map(Array.from(document.querySelectorAll("#units .unit-card")).map((card) => [card.dataset.renderKey, card])),
			otherBodies: Array.from(document.querySelectorAll("main > section"))
				.filter((section) => section.id !== "units")
				.map((section) => section.querySelector("[data-section-body]").firstElementChild),
		};
		const board = window.__perfRefs.board;
		board.scrollLeft = 140;
		const units = document.getElementById("units");
		window.scrollTo(0, units.getBoundingClientRect().top + window.scrollY + 40);
		const title = document.querySelector('#units .unit-card[data-id="1004"] .title');
		let selection = "";
		if (title && title.firstChild) {
			const range = document.createRange();
			range.setStart(title.firstChild, 0);
			range.setEnd(title.firstChild, Math.min(4, title.firstChild.textContent.length));
			const current = window.getSelection();
			current.removeAllRanges();
			current.addRange(range);
			selection = current.toString();
		}
		const toggle = document.querySelector('#units .unit-card[data-id="1200"] .unit-toggle');
		if (toggle) toggle.focus();
		return {
			boardScroll: board.scrollLeft,
			scrollY: window.scrollY,
			selection,
			focus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "") : "",
		};
	})()`)
	if before.BoardScroll <= 0 || before.ScrollY <= 0 || before.Selection == "" ||
		before.Focus != "unit-toggle:unit:finished:example/app:1200" {
		t.Fatalf("single card setup = %+v", before)
	}

	installRefreshPerformanceObservers(t, ctx)
	installRefreshPerformanceSpies(t, ctx)
	after := evalValue[refreshPerformanceSingleChange](t, ctx, `(async () => {
		const card = window.__perfData.finished.find((entry) => entry.item && entry.item.id === 1200);
		if (card) card.item.title = "Changed performance card";
		window.__perfCreateCount = 0;
		window.__perfCloneCount = 0;
		await window.__render(window.__perfData, "");
		await new Promise((resolve) => requestAnimationFrame(() => resolve(true)));
		const refs = window.__perfRefs;
		const columns = Array.from(document.querySelectorAll("#units .unit-column"));
		const cards = Array.from(document.querySelectorAll("#units .unit-card"));
		const otherBodies = Array.from(document.querySelectorAll("main > section"))
			.filter((section) => section.id !== "units")
			.map((section) => section.querySelector("[data-section-body]").firstElementChild);
		const task = document.querySelector('#tasks details[data-key="task:example/app:2000"]');
		const decision = document.querySelector('#decisions details[data-key="decision:example/app:4000"]');
		const trends = document.querySelector('#stats details[data-key="stats-method:example/app"]');
		const chart = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		const collapse = document.querySelector('#units details[data-key="units-collapse:in-progress"]');
		const cardToggle = document.querySelector('#units .unit-card[data-id="1200"] .unit-toggle');
		const segment = document.querySelector('#tasks details[data-key="task:example/app:2000"] .progress-segment');
		const breakdown = document.querySelector('#tasks details[data-key="task:example/app:2000"] .progress-breakdown');
		return {
			create: window.__perfCreateCount,
			clone: window.__perfCloneCount,
			mutations: Object.assign({}, window.__perfMutations || {}),
			mainMutations: window.__perfMainMutations || 0,
			cardsSame: cards.length === refs.cards.size && cards.every((node) => refs.cards.get(node.dataset.renderKey) === node),
			columnsSame: columns.length === refs.columns.size && columns.every((node) => refs.columns.get(node.dataset.column) === node),
			boardSame: refs.board === document.querySelector("#units .units-board"),
			otherBodiesSame: otherBodies.length === refs.otherBodies.length &&
				otherBodies.every((node, index) => node === refs.otherBodies[index]),
			changedTitle: (document.querySelector('#units .unit-card[data-id="1200"] .title') || {}).textContent || "",
			actionFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "") : "",
			boardScroll: (document.querySelector("#units .units-board") || {}).scrollLeft || 0,
			scrollY: window.scrollY,
			selection: window.getSelection().toString(),
			openTask: Boolean(task && task.open),
			openDecision: Boolean(decision && decision.open),
			openTrends: Boolean(trends && trends.open),
			openChart: Boolean(chart && chart.open),
			openCollapse: Boolean(collapse && collapse.open),
			openCard: Boolean(cardToggle && cardToggle.getAttribute("aria-expanded") === "true"),
			segmentTitle: segment ? (segment.getAttribute("title") || "") : "",
			breakdown: breakdown ? (breakdown.textContent || "") : "",
		};
	})()`)
	create, clone := restoreRefreshPerformanceSpies(t, ctx)
	if create != after.Create || clone != after.Clone {
		t.Fatalf("restored spy counts = %d/%d, recorded %d/%d", create, clone, after.Create, after.Clone)
	}
	if after.ChangedTitle != "Changed performance card" {
		t.Errorf("changed card title = %q, want Changed performance card", after.ChangedTitle)
	}
	if !after.CardsSame || !after.ColumnsSame || !after.BoardSame || !after.OtherBodiesSame {
		t.Errorf("single card change replaced stable nodes: %+v", after)
	}
	if after.Create == 0 || after.Create >= baseline.Create {
		t.Errorf("single card change created %d elements, want fewer than full render %d", after.Create, baseline.Create)
	}
	if after.Clone != 0 {
		t.Errorf("single card change cloned %d nodes, want 0", after.Clone)
	}
	for id, count := range after.Mutations {
		if id != "units" && count != 0 {
			t.Errorf("single card change mutated section %s %d times, want 0", id, count)
		}
	}
	if after.Mutations["units"] == 0 || after.MainMutations == 0 {
		t.Errorf("single card change did not update units: mutations=%v main=%d", after.Mutations, after.MainMutations)
	}
	if after.ActionFocus != before.Focus {
		t.Errorf("focus inside changed card = %q, want %q", after.ActionFocus, before.Focus)
	}
	if after.Selection != before.Selection {
		t.Errorf("selection after single card change = %q, want %q", after.Selection, before.Selection)
	}
	if after.BoardScroll != before.BoardScroll || after.ScrollY != before.ScrollY {
		t.Errorf("scroll after single card change = %v/%v, want %v/%v",
			after.BoardScroll, after.ScrollY, before.BoardScroll, before.ScrollY)
	}
	if !after.OpenTask || !after.OpenDecision || !after.OpenTrends || !after.OpenChart ||
		!after.OpenCollapse || !after.OpenCard {
		t.Errorf("single card change closed details: %+v", after)
	}
	if after.SegmentTitle == "" || after.Breakdown == "" {
		t.Errorf("single card change lost progress tooltip or breakdown: %q / %q", after.SegmentTitle, after.Breakdown)
	}
	t.Logf("single card change created %d elements vs full render %d (clone %d)", after.Create, baseline.Create, after.Clone)
}

type refreshPerformanceMultiChange struct {
	Mutations     map[string]int `json:"mutations"`
	MainMutations int            `json:"mainMutations"`
	SameCards     bool           `json:"sameCards"`
	SameSession   bool           `json:"sameSession"`
	ActiveFocus   string         `json:"activeFocus"`
	OpenDetails   bool           `json:"openDetails"`
	BoardScroll   float64        `json:"boardScroll"`
	ScrollY       float64        `json:"scrollY"`
	SegmentTitle  string         `json:"segmentTitle"`
	Breakdown     string         `json:"breakdown"`
}

// TestRefreshPerformanceMultiSectionUpdateAndFailure checks that a
// multi-section update patches only changed sections and that a render failure
// part-way through leaves every live section, open state, focus, scroll and
// tooltip untouched.
func TestRefreshPerformanceMultiSectionUpdateAndFailure(t *testing.T) {
	t.Parallel()
	doc := refreshPerformanceDocument(t)
	ctx := openRefreshPerformancePage(t, doc, "", 1280, 800)
	openRefreshPerformanceDetails(t, ctx)
	before := evalValue[struct {
		BoardScroll float64 `json:"boardScroll"`
		ScrollY     float64 `json:"scrollY"`
		Focus       string  `json:"focus"`
	}](t, ctx, `(() => {
		window.__perfRefs = {
			board: document.querySelector("#units .units-board"),
			cards: new Map(Array.from(document.querySelectorAll("#units .unit-card")).map((card) => [card.dataset.renderKey, card])),
			session: document.querySelector("#sessions .session-card"),
			segment: document.querySelector('#tasks details[data-key="task:example/app:2000"] .progress-segment'),
			breakdown: document.querySelector('#tasks details[data-key="task:example/app:2000"] .progress-breakdown'),
			openKeys: Array.from(document.querySelectorAll("main section details[data-key]"))
				.filter((details) => details.open).map((details) => details.dataset.key),
		};
		const board = window.__perfRefs.board;
		board.scrollLeft = 120;
		window.scrollTo(0, 260);
		const summary = document.querySelector('#tasks details[data-key="task:example/app:2000"] > summary');
		if (summary) summary.focus();
		return {
			boardScroll: board.scrollLeft,
			scrollY: window.scrollY,
			focus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "") : "",
		};
	})()`)
	if before.Focus != "task:example/app:2000" || before.ScrollY <= 0 {
		t.Fatalf("multi-section setup = %+v", before)
	}

	installRefreshPerformanceObservers(t, ctx)
	after := evalValue[refreshPerformanceMultiChange](t, ctx, `(async () => {
		window.__perfData.waiting[0].question = "Changed performance waiting question?";
		window.__perfData.anomalies[0].text = "Changed performance anomaly text";
		window.__perfData.active.tasks[0].item.title = "Changed performance task title";
		window.__perfData.decisions[0].question = "Changed performance decision question?";
		window.__perfData.stats[0].tokens.sum = 123456;
		await window.__render(window.__perfData, "");
		await new Promise((resolve) => requestAnimationFrame(() => resolve(true)));
		const refs = window.__perfRefs;
		const cards = Array.from(document.querySelectorAll("#units .unit-card"));
		const openKeys = Array.from(document.querySelectorAll("main section details[data-key]"))
			.filter((details) => details.open).map((details) => details.dataset.key);
		const segment = document.querySelector('#tasks details[data-key="task:example/app:2000"] .progress-segment');
		const breakdown = document.querySelector('#tasks details[data-key="task:example/app:2000"] .progress-breakdown');
		return {
			mutations: Object.assign({}, window.__perfMutations || {}),
			mainMutations: window.__perfMainMutations || 0,
			sameCards: cards.length === refs.cards.size && cards.every((node) => refs.cards.get(node.dataset.renderKey) === node),
			sameSession: refs.session === document.querySelector("#sessions .session-card"),
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "") : "",
			openDetails: refs.openKeys.every((key) => openKeys.includes(key)),
			boardScroll: (document.querySelector("#units .units-board") || {}).scrollLeft || 0,
			scrollY: window.scrollY,
			segmentTitle: segment ? (segment.getAttribute("title") || "") : "",
			breakdown: breakdown ? (breakdown.textContent || "") : "",
		};
	})()`)
	for _, id := range []string{"needs", "anomalies", "tasks", "decisions", "stats"} {
		if after.Mutations[id] == 0 {
			t.Errorf("multi-section update did not mutate changed section %s", id)
		}
	}
	for _, id := range []string{"units", "sessions"} {
		if after.Mutations[id] != 0 {
			t.Errorf("multi-section update mutated unchanged section %s %d times", id, after.Mutations[id])
		}
	}
	if after.MainMutations == 0 {
		t.Error("multi-section update recorded no mutations in main")
	}
	if !after.SameCards || !after.SameSession {
		t.Errorf("multi-section update replaced unchanged nodes: cards=%v session=%v", after.SameCards, after.SameSession)
	}
	if after.ActiveFocus != before.Focus {
		t.Errorf("focus after multi-section update = %q, want %q", after.ActiveFocus, before.Focus)
	}
	if !after.OpenDetails {
		t.Error("multi-section update closed open details")
	}
	if after.BoardScroll != before.BoardScroll || after.ScrollY != before.ScrollY {
		t.Errorf("scroll after multi-section update = %v/%v, want %v/%v",
			after.BoardScroll, after.ScrollY, before.BoardScroll, before.ScrollY)
	}
	if after.SegmentTitle == "" || after.Breakdown == "" {
		t.Errorf("multi-section update lost progress tooltip or breakdown: %q / %q", after.SegmentTitle, after.Breakdown)
	}
	if got := queryText(t, ctx, `#needs .waiting-item[data-id="1"]`); !strings.Contains(got, "Changed performance waiting question?") {
		t.Errorf("needs content after multi-section update = %q", got)
	}
	if got := queryText(t, ctx, `#stats [data-card="tokens"] .stat-value`); got != "123.5K tokens" {
		t.Errorf("stats token total after multi-section update = %q, want 123.5K tokens", got)
	}
	preFailure := evalValue[struct {
		Sections    []string `json:"sections"`
		Hidden      []bool   `json:"hidden"`
		OpenKeys    []string `json:"openKeys"`
		Focus       string   `json:"focus"`
		ScrollY     float64  `json:"scrollY"`
		BoardScroll float64  `json:"boardScroll"`
	}](t, ctx, `(() => ({
		sections: Array.from(document.querySelectorAll("main > section")).map((section) => section.innerHTML),
		hidden: Array.from(document.querySelectorAll("main > section")).map((section) => section.hidden),
		openKeys: Array.from(document.querySelectorAll("main section details[data-key]"))
			.filter((details) => details.open).map((details) => details.dataset.key),
		focus: document.activeElement && document.activeElement.dataset
			? (document.activeElement.dataset.focusKey || "") : "",
		scrollY: window.scrollY,
		boardScroll: (document.querySelector("#units .units-board") || {}).scrollLeft || 0,
	}))()`)

	resetRefreshPerformanceMutations(t, ctx)
	failure := evalValue[struct {
		Message string `json:"message"`
	}](t, ctx, `(async () => {
		window.__perfData.waiting[0].question = "Failed waiting question?";
		window.__perfData.decisions[0].question = "Failed decision question?";
		window.__perfData.stats[0].tokens.sum = 999999;
		const original = document.getElementById.bind(document);
		document.getElementById = function (id) {
			if (id === "sessions") throw new Error("candidate failed");
			return original(id);
		};
		let message = "";
		try {
			await window.__render(window.__perfData, "");
		} catch (error) {
			message = String(error && error.message ? error.message : error);
		} finally {
			document.getElementById = original;
		}
		return { message };
	})()`)
	if !strings.Contains(failure.Message, "candidate failed") {
		t.Fatalf("render failure message = %q, want candidate failed", failure.Message)
	}
	sections, mainMutations := readRefreshPerformanceMutations(t, ctx)
	if mainMutations != 0 {
		t.Errorf("failed render recorded %d mutations in main, want 0", mainMutations)
	}
	for id, count := range sections {
		if count != 0 {
			t.Errorf("failed render mutated section %s %d times, want 0", id, count)
		}
	}
	restored := evalValue[struct {
		Sections     []string `json:"sections"`
		Hidden       []bool   `json:"hidden"`
		OpenKeys     []string `json:"openKeys"`
		Focus        string   `json:"focus"`
		ScrollY      float64  `json:"scrollY"`
		BoardScroll  float64  `json:"boardScroll"`
		BoardSame    bool     `json:"boardSame"`
		SameCards    bool     `json:"sameCards"`
		SameSession  bool     `json:"sameSession"`
		SegmentTitle string   `json:"segmentTitle"`
		Breakdown    string   `json:"breakdown"`
	}](t, ctx, `(() => {
		const refs = window.__perfRefs;
		const cards = Array.from(document.querySelectorAll("#units .unit-card"));
		const segment = document.querySelector('#tasks details[data-key="task:example/app:2000"] .progress-segment');
		const breakdown = document.querySelector('#tasks details[data-key="task:example/app:2000"] .progress-breakdown');
		return {
			sections: Array.from(document.querySelectorAll("main > section")).map((section) => section.innerHTML),
			hidden: Array.from(document.querySelectorAll("main > section")).map((section) => section.hidden),
			openKeys: Array.from(document.querySelectorAll("main section details[data-key]"))
				.filter((details) => details.open).map((details) => details.dataset.key),
			focus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "") : "",
			scrollY: window.scrollY,
			boardScroll: (document.querySelector("#units .units-board") || {}).scrollLeft || 0,
			boardSame: refs.board === document.querySelector("#units .units-board"),
			sameCards: cards.length === refs.cards.size && cards.every((node) => refs.cards.get(node.dataset.renderKey) === node),
			sameSession: refs.session === document.querySelector("#sessions .session-card"),
			segmentTitle: segment ? (segment.getAttribute("title") || "") : "",
			breakdown: breakdown ? (breakdown.textContent || "") : "",
		};
	})()`)
	if !slices.Equal(restored.Sections, preFailure.Sections) {
		t.Error("failed render changed section HTML")
	}
	if !slices.Equal(restored.Hidden, preFailure.Hidden) {
		t.Errorf("failed render changed section hidden states: %v, want %v", restored.Hidden, preFailure.Hidden)
	}
	if !slices.Equal(restored.OpenKeys, preFailure.OpenKeys) {
		t.Errorf("failed render changed open details: %v, want %v", restored.OpenKeys, preFailure.OpenKeys)
	}
	if restored.Focus != preFailure.Focus {
		t.Errorf("failed render changed focus from %q to %q", preFailure.Focus, restored.Focus)
	}
	if restored.ScrollY != preFailure.ScrollY {
		t.Errorf("failed render changed scrollY from %v to %v", preFailure.ScrollY, restored.ScrollY)
	}
	if !restored.BoardSame || restored.BoardScroll != preFailure.BoardScroll {
		t.Errorf("failed render changed units board: same=%v scroll=%v want %v",
			restored.BoardSame, restored.BoardScroll, preFailure.BoardScroll)
	}
	if !restored.SameCards || !restored.SameSession {
		t.Errorf("failed render replaced nodes: cards=%v session=%v", restored.SameCards, restored.SameSession)
	}
	if restored.SegmentTitle == "" || restored.Breakdown == "" {
		t.Errorf("failed render lost progress tooltip or breakdown: %q / %q", restored.SegmentTitle, restored.Breakdown)
	}
}
