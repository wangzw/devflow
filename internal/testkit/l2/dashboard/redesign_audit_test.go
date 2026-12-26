package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/browser"
)

const redesignAuditL2CaptureScript = `(() => {
	if (globalThis.__auditL2Capture) return;
	const capture = {
		consoleErrors: [],
		violations: [],
		errors: [],
		fetch: { total: 0, pending: 0, calls: [] },
	};
	const originalError = console.error.bind(console);
	console.error = (...args) => {
		capture.consoleErrors.push(args.map((value) => String(value)).join(' '));
		return originalError(...args);
	};
	document.addEventListener('securitypolicyviolation', (event) => {
		capture.violations.push(event.violatedDirective || event.effectiveDirective || 'violation');
	});
	window.addEventListener('error', (event) => {
		capture.errors.push(String(event.message || event.error || 'error'));
	});
	window.addEventListener('unhandledrejection', (event) => {
		capture.errors.push(String(event.reason || 'rejection'));
	});
	const originalFetch = globalThis.fetch.bind(globalThis);
	globalThis.fetch = (...args) => {
		const input = args[0];
		const url = typeof input === 'string' ? input : (input && input.url ? input.url : '');
		const init = args[1] && typeof args[1] === 'object' ? args[1] : {};
		let origin = '';
		try {
			origin = new URL(url, location.href).origin;
		} catch (_) {
			origin = 'invalid';
		}
		const method = typeof init.method === 'string' && init.method ? init.method.toUpperCase() : 'GET';
		capture.fetch.total += 1;
		capture.fetch.pending += 1;
		capture.fetch.calls.push({ url, origin, method });
		const done = () => {
			capture.fetch.pending -= 1;
		};
		try {
			const pending = originalFetch(...args);
			pending.then(done, done);
			return pending;
		} catch (error) {
			done();
			throw error;
		}
	};
	globalThis.__auditL2Capture = capture;
})();`

const redesignAuditL2LanguageScript = `(() => {
	Object.defineProperty(navigator, 'language', { configurable: true, get: () => 'en-US' });
	try { window.localStorage.clear(); } catch (_) {}
})();`

type redesignAuditL2FetchCall struct {
	URL    string `json:"url"`
	Origin string `json:"origin"`
	Method string `json:"method"`
}

type redesignAuditL2Capture struct {
	ConsoleErrors []string `json:"consoleErrors"`
	Violations    []string `json:"violations"`
	Errors        []string `json:"errors"`
	Fetch         struct {
		Total   int                        `json:"total"`
		Pending int                        `json:"pending"`
		Calls   []redesignAuditL2FetchCall `json:"calls"`
	} `json:"fetch"`
}

type redesignAuditL2Fixture struct {
	h            *testkit.Harness
	architect    *testkit.FakeSession
	userDecision int64
	olderAgent   int64
	newestAgent  int64
	activeA      int64
	activeB      int64
	activeW      int64
	itemA        int64
	itemB        int64
	itemW        int64
	finalNow     time.Time
	appProjectID int64
	webProjectID int64
}

func redesignAuditL2Seed(t *testing.T) *redesignAuditL2Fixture {
	t.Helper()
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 720 * time.Hour
		c.Reconcile.Interval = 1000 * time.Hour
	}))
	h.Start()
	h.Register(dataApp)
	h.Register(dataWeb)
	h.Settle()

	architect := h.Session(dataApp, "architect-a")
	engineer := h.Session(dataApp, "engineer-1")
	webArchitect := h.Session(dataWeb, "web-architect")
	webEngineer := h.Session(dataWeb, "web-engineer")

	itemA := dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "anomaly item A"})
	itemB := dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "anomaly item B"})
	itemW := dataCreateItem(t, webArchitect, map[string]any{"kind": "unit", "title": "web anomaly item"})
	dataRecord(t, architect, "dispatched", []int64{itemA}, map[string]any{"assignee": "engineer-1"})
	dataRecord(t, engineer, "started", []int64{itemA}, nil)
	dataRecord(t, webArchitect, "dispatched", []int64{itemW}, map[string]any{"assignee": "web-engineer"})
	dataRecord(t, webEngineer, "started", []int64{itemW}, nil)

	olderAgent := dataDecide(t, architect, map[string]any{
		"item":     strconv.FormatInt(itemA, 10),
		"question": "Which cache should item A use?",
		"options":  []string{"memory", "disk"},
		"choice":   "memory",
		"reason":   "fits the workload",
		"undo":     "switch to disk",
	})
	dataAdvance(t, h, time.Minute)
	for i := 0; i < 15; i++ {
		dataDecide(t, architect, map[string]any{
			"item":     strconv.FormatInt(itemA, 10),
			"source":   "user",
			"question": fmt.Sprintf("Paging user decision %02d", i),
			"choice":   "Ship",
		})
	}
	dataAdvance(t, h, time.Minute)
	userDecision := dataDecide(t, architect, map[string]any{
		"item":     strconv.FormatInt(itemA, 10),
		"source":   "user",
		"question": "Should item A ship now?",
		"choice":   "Ship",
	})
	dataAdvance(t, h, time.Minute)
	newestAgent := dataDecide(t, architect, map[string]any{
		"item":     strconv.FormatInt(itemB, 10),
		"question": "Which worker should item B use?",
		"options":  []string{"pool-a", "pool-b"},
		"choice":   "pool-a",
		"reason":   "pool-a is idle",
		"undo":     "switch back to pool-b",
	})
	dataAdvance(t, h, 10*time.Minute)
	finalNow := h.Clock().Now()

	appProjectID := replayPageProjectID(t, h, dataApp)
	webProjectID := replayPageProjectID(t, h, dataWeb)
	engineerID := replayPagingSessionID(t, h, "engineer-1")
	webEngineerID := replayPagingSessionID(t, h, "web-engineer")
	engineerRaisedTo := fmt.Sprintf("[%d]", engineerID)
	webRaisedTo := fmt.Sprintf("[%d]", webEngineerID)

	convergenceInsertAnomaly(t, h, appProjectID, "overdue", "redesign/old-overdue", itemA,
		finalNow.Add(-40*24*time.Hour), "old overdue outside thirty days", `["assignee"]`,
		finalNow.Add(-40*24*time.Hour), finalNow.Add(-39*24*time.Hour), engineerRaisedTo)
	convergenceInsertAnomaly(t, h, appProjectID, "dependency-never-met", "redesign/old-dependency", itemB,
		finalNow.Add(-10*24*time.Hour), "old dependency outside seven days", `[]`,
		finalNow.Add(-10*24*time.Hour), finalNow.Add(-9*24*time.Hour), `[]`)
	convergenceInsertAnomaly(t, h, appProjectID, "dependency-never-met", "redesign/recent-dependency", itemB,
		finalNow.Add(-4*time.Hour), "recent dependency cleared", `[]`,
		finalNow.Add(-4*time.Hour), finalNow.Add(-3*time.Hour), `[]`)
	dismissedA := convergenceInsertAnomaly(t, h, appProjectID, "overdue", "redesign/dismissed-a", itemA,
		finalNow.Add(-24*time.Hour), "item A overdue before dismissal", `["assignee"]`,
		finalNow.Add(-24*time.Hour), time.Time{}, engineerRaisedTo)
	dismissedB := convergenceInsertAnomaly(t, h, appProjectID, "content-incorrect", "redesign/dismissed-b", itemB,
		finalNow.Add(-2*time.Hour), "item B reported content mismatch", `[]`,
		finalNow.Add(-2*time.Hour), time.Time{}, `[]`)
	activeA := convergenceInsertAnomaly(t, h, appProjectID, "overdue", "redesign/active-a", itemA,
		finalNow.Add(-6*time.Hour), "item A is overdue now", `["assignee"]`,
		finalNow.Add(-5*time.Hour), time.Time{}, engineerRaisedTo)
	activeB := convergenceInsertAnomaly(t, h, appProjectID, "overdue", "redesign/active-b", itemB,
		finalNow.Add(-40*time.Minute), "item B is overdue unassigned", `[]`,
		finalNow.Add(-30*time.Minute), time.Time{}, `[]`)
	activeW := convergenceInsertAnomaly(t, h, webProjectID, "rules-invalid", "redesign/active-web", itemW,
		finalNow.Add(-3*time.Hour), "Project rules file is invalid", `["assignee"]`,
		finalNow.Add(-2*time.Hour), time.Time{}, webRaisedTo)

	var dismissed struct {
		Dismissed []int64 `json:"dismissed"`
		Gone      []int64 `json:"gone"`
	}
	dataDoJSON(t, architect, "reconcile.dismiss", map[string]any{
		"ids":    []int64{dismissedA, dismissedB},
		"reason": "known upstream",
	}, &dismissed)
	if !slices.Equal(dismissed.Dismissed, []int64{dismissedA, dismissedB}) || len(dismissed.Gone) != 0 {
		t.Fatalf("redesign audit: reconcile.dismiss = %+v, want anomalies [%d %d] dismissed", dismissed, dismissedA, dismissedB)
	}
	h.Settle()

	return &redesignAuditL2Fixture{
		h: h, architect: architect,
		userDecision: userDecision, olderAgent: olderAgent, newestAgent: newestAgent,
		activeA: activeA, activeB: activeB, activeW: activeW,
		itemA: itemA, itemB: itemB, itemW: itemW,
		finalNow: finalNow, appProjectID: appProjectID, webProjectID: webProjectID,
	}
}

func redesignAuditL2CaptureRead(t *testing.T, ctx context.Context) redesignAuditL2Capture {
	t.Helper()
	return pageEval[redesignAuditL2Capture](t, ctx, `(() => {
		const capture = globalThis.__auditL2Capture;
		return capture ? capture : {
			consoleErrors: [], violations: [], errors: [],
			fetch: { total: 0, pending: 0, calls: [] },
		};
	})()`)
}

func redesignAuditL2AssertClean(t *testing.T, ctx context.Context) {
	t.Helper()
	capture := redesignAuditL2CaptureRead(t, ctx)
	if len(capture.ConsoleErrors) != 0 {
		t.Errorf("redesign audit: console errors = %v", capture.ConsoleErrors)
	}
	if len(capture.Violations) != 0 {
		t.Errorf("redesign audit: CSP violations = %v", capture.Violations)
	}
	if len(capture.Errors) != 0 {
		t.Errorf("redesign audit: page errors = %v", capture.Errors)
	}
}

func redesignAuditL2OpenPage(t *testing.T, h *testkit.Harness) (context.Context, *pageRequestLog) {
	t.Helper()
	ctx := browser.New(t, browser.WithManualTimers())
	pageSetBrowserTimezone(t, ctx, pageBrowserTimezone)
	requests := pageListenRequests(t, ctx)
	pageInstallScriptOnNewDocument(t, ctx, redesignAuditL2CaptureScript)
	pageInstallScriptOnNewDocument(t, ctx, redesignAuditL2LanguageScript)
	pageNavigate(t, ctx, h.URL()+"/?view=audit")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	pageWait(t, ctx, 10*time.Second, "redesign audit shell", `(() => {
		const status = document.getElementById('status');
		const nav = document.querySelector('#views [data-focus-key="nav:audit"]');
		const statusTime = document.getElementById('status-time');
		return Boolean(status && status.dataset.state === 'ok' &&
			nav && nav.getAttribute('aria-current') === 'page' &&
			document.getElementById('decisions') && document.getElementById('anomalies') &&
			statusTime && (statusTime.getAttribute('title') || '') !== '');
	})()`)
	pageWait(t, ctx, 10*time.Second, "redesign audit initial fetches settle", `(() => {
		const capture = globalThis.__auditL2Capture;
		return Boolean(capture && capture.fetch.total >= 5 && capture.fetch.pending === 0);
	})()`)
	pageNextFrames(t, ctx)
	return ctx, requests
}

func redesignAuditL2ClickFocus(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const node = Array.from(document.querySelectorAll('[data-focus-key]'))
			.find((item) => item.getAttribute('data-focus-key') === %s);
		if (!node) return false;
		node.click();
		return true;
	})()`, pageJS(key))
	if !pageEval[bool](t, ctx, expr) {
		t.Fatalf("redesign audit: cannot click focus key %s", key)
	}
}

func redesignAuditL2ClickSummary(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const details = Array.from(document.querySelectorAll('details[data-state-key]'))
			.find((node) => node.getAttribute('data-state-key') === %s);
		if (!details) return false;
		const summary = details.querySelector(':scope > summary');
		if (!summary) return false;
		if (!details.open) summary.click();
		return true;
	})()`, pageJS(key))
	if !pageEval[bool](t, ctx, expr) {
		t.Fatalf("redesign audit: cannot open summary %s", key)
	}
	pageWait(t, ctx, 10*time.Second, "summary open "+key, fmt.Sprintf(`(() => {
		const details = Array.from(document.querySelectorAll('details[data-state-key]'))
			.find((node) => node.getAttribute('data-state-key') === %s);
		if (!details || !details.open) return false;
		const summary = details.querySelector(':scope > summary');
		return Boolean(summary && summary.getAttribute('aria-expanded') === 'true');
	})()`, pageJS(key)))
	pageNextFrames(t, ctx)
}

type redesignAuditL2DetailsView struct {
	Found  bool              `json:"found"`
	Open   bool              `json:"open"`
	Labels []string          `json:"labels"`
	Rows   map[string]string `json:"rows"`
}

func redesignAuditL2ReadDetails(t *testing.T, ctx context.Context, stateKey string) redesignAuditL2DetailsView {
	t.Helper()
	return pageEval[redesignAuditL2DetailsView](t, ctx, fmt.Sprintf(`(() => {
		const details = Array.from(document.querySelectorAll('details[data-state-key]'))
			.find((node) => node.getAttribute('data-state-key') === %s);
		if (!details) return { found: false, open: false, labels: [], rows: {} };
		const labels = [];
		const rows = {};
		for (const row of details.querySelectorAll('.disclosure-body dl.details .detail-row')) {
			const label = row.querySelector('dt') ? row.querySelector('dt').textContent : '';
			const value = row.querySelector('dd') ? row.querySelector('dd').textContent : '';
			labels.push(label);
			rows[label] = value;
		}
		return { found: true, open: Boolean(details.open), labels, rows };
	})()`, pageJS(stateKey)))
}

type redesignAuditL2FilterButton struct {
	Key     string `json:"key"`
	Pressed string `json:"pressed"`
	Label   string `json:"label"`
	Count   string `json:"count"`
}

type redesignAuditL2Controls struct {
	Buttons []redesignAuditL2FilterButton `json:"buttons"`
}

func redesignAuditL2ReadControls(t *testing.T, ctx context.Context) redesignAuditL2Controls {
	t.Helper()
	return pageEval[redesignAuditL2Controls](t, ctx, `(() => ({
		buttons: Array.from(document.querySelectorAll('#decisions .segmented button[data-key^="decision-filter:"]')).map((button) => ({
			key: button.getAttribute('data-focus-key') || '',
			pressed: button.getAttribute('aria-pressed') || '',
			label: button.firstChild && button.firstChild.nodeType === 3 ? button.firstChild.textContent.trim() : '',
			count: button.querySelector('.count') ? button.querySelector('.count').textContent : '',
		})),
	}))()`)
}

type redesignAuditL2Group struct {
	Key            string `json:"key"`
	Project        string `json:"project"`
	Kind           string `json:"kind"`
	Recipients     string `json:"recipients"`
	Open           bool   `json:"open"`
	CountText      string `json:"countText"`
	ProjectBadge   string `json:"projectBadge"`
	KindText       string `json:"kindText"`
	RecipientsText string `json:"recipientsText"`
	Unassigned     bool   `json:"unassigned"`
	SummaryText    string `json:"summaryText"`
}

func redesignAuditL2ReadGroups(t *testing.T, ctx context.Context) []redesignAuditL2Group {
	t.Helper()
	return pageEval[[]redesignAuditL2Group](t, ctx, `Array.from(document.querySelectorAll('#anomalies details.anomaly-group')).map((group) => {
		const summary = group.querySelector(':scope > summary');
		const project = group.querySelector(':scope > summary .project');
		const kind = group.querySelector(':scope > summary .anomaly-kind');
		const count = group.querySelector(':scope > summary .anomaly-group-summary > .count');
		const recipients = group.querySelector(':scope > summary .anomaly-group-recipients');
		return {
			key: group.getAttribute('data-state-key') || '',
			project: group.getAttribute('data-project') || '',
			kind: group.getAttribute('data-kind') || '',
			recipients: group.getAttribute('data-recipients') || '',
			open: Boolean(group.open),
			countText: count ? count.textContent : '',
			projectBadge: project ? project.textContent : '',
			kindText: kind ? kind.textContent : '',
			recipientsText: recipients ? recipients.textContent : '',
			unassigned: Boolean(group.querySelector(':scope > summary .unassigned-marker')),
			summaryText: summary ? summary.textContent : '',
		};
	})`)
}

type redesignAuditL2Card struct {
	StateKey    string `json:"stateKey"`
	ID          string `json:"id"`
	Open        bool   `json:"open"`
	Description string `json:"description"`
	ItemText    string `json:"itemText"`
	SummaryText string `json:"summaryText"`
}

func redesignAuditL2ReadCards(t *testing.T, ctx context.Context, groupKey string) []redesignAuditL2Card {
	t.Helper()
	return pageEval[[]redesignAuditL2Card](t, ctx, fmt.Sprintf(`(() => {
		const group = Array.from(document.querySelectorAll('#anomalies details.anomaly-group'))
			.find((node) => node.getAttribute('data-state-key') === %s);
		if (!group) return [];
		const pager = group.querySelector(':scope > .disclosure-body > .pager');
		if (!pager) return [];
		return Array.from(pager.children)
			.filter((child) => child.tagName === 'ARTICLE' && child.classList.contains('anomaly'))
			.map((article) => {
				const details = article.querySelector('details.disclosure');
				const summary = details ? details.querySelector(':scope > summary') : null;
				return {
					stateKey: details ? (details.getAttribute('data-state-key') || '') : '',
					id: article.getAttribute('data-id') || '',
					open: Boolean(details && details.open),
					description: summary && summary.querySelector('.anomaly-text') ? summary.querySelector('.anomaly-text').textContent : '',
					itemText: summary && summary.querySelector('.anomaly-item') ? summary.querySelector('.anomaly-item').textContent : '',
					summaryText: summary ? summary.textContent : '',
				};
			});
	})()`, pageJS(groupKey)))
}

type redesignAuditL2ConvergenceKPI struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type redesignAuditL2Convergence struct {
	Found        bool                            `json:"found"`
	Window       string                          `json:"window"`
	Buttons      []string                        `json:"buttons"`
	KPIs         []redesignAuditL2ConvergenceKPI `json:"kpis"`
	Rows         []string                        `json:"rows"`
	Reasons      []string                        `json:"reasons"`
	Signals      []string                        `json:"signals"`
	ReasonsText  []string                        `json:"reasonsText"`
	SignalsText  []string                        `json:"signalsText"`
	ReasonsEmpty string                          `json:"reasonsEmpty"`
	SignalsEmpty string                          `json:"signalsEmpty"`
}

func redesignAuditL2ReadConvergence(t *testing.T, ctx context.Context) redesignAuditL2Convergence {
	t.Helper()
	return pageEval[redesignAuditL2Convergence](t, ctx, `(() => {
		const section = document.querySelector('#anomalies .anomaly-section[data-section="convergence"]');
		if (!section) return { found: false };
		const activeWindow = section.querySelector('.segmented button[aria-pressed="true"]');
		const reasonSection = document.querySelector('#anomalies .anomaly-section[data-section="reasons"]');
		const signalSection = document.querySelector('#anomalies .anomaly-section[data-section="signals"]');
		return {
			found: true,
			window: activeWindow ? (activeWindow.getAttribute('data-focus-key') || '') : '',
			buttons: Array.from(section.querySelectorAll('.segmented button')).map((node) => node.textContent || ''),
			kpis: Array.from(section.querySelectorAll('.kpis .kpi')).map((kpi) => ({
				label: kpi.querySelector('.kpi-label') ? kpi.querySelector('.kpi-label').textContent : '',
				value: kpi.querySelector('.kpi-value') ? kpi.querySelector('.kpi-value').textContent : '',
			})),
			rows: Array.from(section.querySelectorAll('table.grid-table tbody tr')).map((row) =>
				Array.from(row.querySelectorAll('th, td')).map((cell) => cell.textContent || '').join('|')),
			reasons: Array.from(reasonSection ? reasonSection.querySelectorAll('ul.reasons .reason-text') : []).map((node) => node.textContent || ''),
			signals: Array.from(signalSection ? signalSection.querySelectorAll('ul.reasons .reason-text') : []).map((node) => node.textContent || ''),
			reasonsText: Array.from(reasonSection ? reasonSection.querySelectorAll('ul.reasons li') : []).map((node) => node.textContent || ''),
			signalsText: Array.from(signalSection ? signalSection.querySelectorAll('ul.reasons li') : []).map((node) => node.textContent || ''),
			reasonsEmpty: reasonSection && reasonSection.querySelector('.empty') ? reasonSection.querySelector('.empty').textContent : '',
			signalsEmpty: signalSection && signalSection.querySelector('.empty') ? signalSection.querySelector('.empty').textContent : '',
		};
	})()`)
}

func redesignAuditL2AssertRequests(t *testing.T, requests *pageRequestLog, baseURL string) int {
	t.Helper()
	entries := requests.snapshot()
	parsedBase, err := url.Parse(baseURL)
	if err != nil {
		t.Fatalf("redesign audit: parsing base URL: %v", err)
	}
	for _, entry := range entries {
		if entry.Method != http.MethodGet {
			t.Errorf("redesign audit: request %s %s did not use GET", entry.Method, entry.URL)
		}
		parsed, parseErr := url.Parse(entry.URL)
		if parseErr != nil {
			t.Errorf("redesign audit: parsing request URL %q: %v", entry.URL, parseErr)
			continue
		}
		if parsed.Scheme != parsedBase.Scheme || parsed.Host != parsedBase.Host {
			t.Errorf("redesign audit: request %s crossed origin %s", entry.URL, baseURL)
		}
	}
	return len(entries)
}

// TestPageRedesignAudit checks the redesigned Audit view against the data of a real service, read-only, including the view's state kept while the service is down and after it restarts.
func TestPageRedesignAudit(t *testing.T) {
	fx := redesignAuditL2Seed(t)
	h := fx.h
	beforeRaw := pageShowRaw(t, fx.architect)

	dashStatus, _, dashRaw := pageHTTPGet(t, h.URL()+"/api/v1/dashboard")
	if dashStatus != http.StatusOK {
		t.Fatalf("redesign audit: GET /api/v1/dashboard answered %d, want 200", dashStatus)
	}
	var dashMap map[string]any
	if err := json.Unmarshal(dashRaw, &dashMap); err != nil {
		t.Fatalf("redesign audit: decoding dashboard JSON: %v", err)
	}
	if value, ok := dashMap["shelved_changes"]; ok && value != nil {
		if list, isList := value.([]any); !isList || len(list) != 0 {
			t.Errorf("redesign audit: real dashboard shelf = %+v, want missing or empty", value)
		}
	}

	ctx, requests := redesignAuditL2OpenPage(t, h)
	redesignAuditL2AssertRequests(t, requests, h.URL())
	redesignAuditL2AssertClean(t, ctx)

	panels := pageEval[struct {
		DecisionTitle string `json:"decisionTitle"`
		AnomalyTitle  string `json:"anomalyTitle"`
		AnomalyCount  string `json:"anomalyCount"`
		AnomalyNote   string `json:"anomalyNote"`
		ShelvedNotice int    `json:"shelvedNotice"`
	}](t, ctx, `(() => {
		const decisions = document.getElementById('decisions');
		const anomalies = document.getElementById('anomalies');
		const decisionTitle = decisions ? decisions.querySelector(':scope > header.panel-head h2') : null;
		const anomalyTitle = anomalies ? anomalies.querySelector(':scope > header.panel-head h2') : null;
		return {
			decisionTitle: decisionTitle ? decisionTitle.firstChild.textContent.trim() : '',
			anomalyTitle: anomalyTitle ? anomalyTitle.firstChild.textContent.trim() : '',
			anomalyCount: anomalies && anomalies.querySelector(':scope > header.panel-head h2 .count') ? anomalies.querySelector(':scope > header.panel-head h2 .count').textContent : '',
			anomalyNote: anomalies && anomalies.querySelector(':scope > .panel-note') ? anomalies.querySelector(':scope > .panel-note').textContent : '',
			shelvedNotice: anomalies ? anomalies.querySelectorAll(':scope > .notice').length : -1,
		};
	})()`)
	if panels.DecisionTitle != "Decisions" || panels.AnomalyTitle != "Agent anomalies" ||
		panels.AnomalyCount != "3" || panels.ShelvedNotice != 0 || panels.AnomalyNote != "" {
		t.Errorf("redesign audit: panels = %+v", panels)
	}

	controls := redesignAuditL2ReadControls(t, ctx)
	wantFilters := []redesignAuditL2FilterButton{
		{Key: "decision-filter:all", Pressed: "true", Label: "All", Count: "20"},
		{Key: "decision-filter:user", Pressed: "false", Label: "User", Count: "16"},
		{Key: "decision-filter:agent", Pressed: "false", Label: "Agent", Count: "2"},
		{Key: "decision-filter:anomaly_dismissal", Pressed: "false", Label: "Dismissals", Count: "2"},
	}
	if !slices.Equal(controls.Buttons, wantFilters) {
		t.Errorf("redesign audit: filter controls = %+v, want %+v", controls.Buttons, wantFilters)
	}
	decisionSummary := pageEval[struct {
		UserRows    int    `json:"userRows"`
		AgentRows   int    `json:"agentRows"`
		UserPager   string `json:"userPager"`
		FoldCount   string `json:"foldCount"`
		FoldNote    string `json:"foldNote"`
		FoldOpen    bool   `json:"foldOpen"`
		FoldPresent bool   `json:"foldPresent"`
	}](t, ctx, `(() => {
		const userGroup = document.querySelector('#decisions [data-decision-group="user"]');
		const agentGroup = document.querySelector('#decisions [data-decision-group="agent"]');
		const fold = document.querySelector('#decisions details[data-state-key="decisions:dismissals"]');
		const pager = document.querySelector('[data-focus-key="pager:decisions:user"]');
		const summary = fold ? fold.querySelector(':scope > summary .group-summary') : null;
		return {
			userRows: userGroup ? userGroup.querySelectorAll('details[data-state-key]').length : -1,
			agentRows: agentGroup ? agentGroup.querySelectorAll('details[data-state-key]').length : -1,
			userPager: pager ? pager.textContent : '',
			foldCount: summary && summary.querySelector('.count') ? summary.querySelector('.count').textContent : '',
			foldNote: summary && summary.querySelector('.muted') ? summary.querySelector('.muted').textContent : '',
			foldOpen: Boolean(fold && fold.open),
			foldPresent: Boolean(fold),
		};
	})()`)
	if decisionSummary.UserRows != 15 || decisionSummary.AgentRows != 2 ||
		decisionSummary.UserPager != "Show 1 more1 not shown" ||
		!decisionSummary.FoldPresent || decisionSummary.FoldOpen ||
		decisionSummary.FoldCount != "2" ||
		decisionSummary.FoldNote != "in 1 batch by time and reason" {
		t.Errorf("redesign audit: initial decisions = %+v", decisionSummary)
	}

	userRowKey := fmt.Sprintf("decision:%s:%d", dataApp, fx.userDecision)
	redesignAuditL2ClickSummary(t, ctx, userRowKey)
	userRowText := pageEval[string](t, ctx, fmt.Sprintf(`(() => {
		const details = Array.from(document.querySelectorAll('details[data-state-key]'))
			.find((node) => node.getAttribute('data-state-key') === %s);
		const summary = details ? details.querySelector(':scope > summary') : null;
		return summary ? summary.textContent : '';
	})()`, pageJS(userRowKey)))
	if !strings.Contains(userRowText, "Should item A ship now?") ||
		!strings.Contains(userRowText, "Chose Ship") ||
		!strings.Contains(userRowText, "User") ||
		!strings.Contains(userRowText, dataApp) {
		t.Errorf("redesign audit: user decision summary = %q", userRowText)
	}
	userDetails := redesignAuditL2ReadDetails(t, ctx, userRowKey)
	if !userDetails.Found || !userDetails.Open ||
		!slices.Equal(userDetails.Labels, []string{"Choice", "Item", "Source", "Decided by", "Recorded"}) ||
		userDetails.Rows["Choice"] != "Ship" || userDetails.Rows["Source"] != "user" ||
		userDetails.Rows["Decided by"] != "User" || !strings.Contains(userDetails.Rows["Item"], "anomaly item A") {
		t.Errorf("redesign audit: user decision details = %+v", userDetails)
	}

	agentRowKey := fmt.Sprintf("decision:%s:%d", dataApp, fx.newestAgent)
	redesignAuditL2ClickSummary(t, ctx, agentRowKey)
	agentDetails := redesignAuditL2ReadDetails(t, ctx, agentRowKey)
	if !agentDetails.Found || !agentDetails.Open ||
		agentDetails.Rows["Choice"] != "pool-a" ||
		agentDetails.Rows["Options"] != "pool-apool-b" ||
		agentDetails.Rows["Reason"] != "pool-a is idle" ||
		agentDetails.Rows["How to undo"] != "switch back to pool-b" ||
		!strings.Contains(agentDetails.Rows["Item"], "anomaly item B") ||
		agentDetails.Rows["Source"] != "session" ||
		agentDetails.Rows["Decided by"] != "Agent" {
		t.Errorf("redesign audit: agent decision details = %+v", agentDetails)
	}

	redesignAuditL2ClickSummary(t, ctx, "decisions:dismissals")
	batchKey := pageEval[string](t, ctx, `(() => {
		const fold = document.querySelector('#decisions details[data-state-key="decisions:dismissals"]');
		const batch = fold ? fold.querySelector('details[data-state-key^="dismissal:"]') : null;
		return batch ? (batch.getAttribute('data-state-key') || '') : '';
	})()`)
	if batchKey == "" {
		t.Fatal("redesign audit: dismissal batch not found")
	}
	type batchView struct {
		Summary string `json:"summary"`
		Rows    int    `json:"rows"`
		Pager   string `json:"pager"`
	}
	readBatch := func() batchView {
		return pageEval[batchView](t, ctx, fmt.Sprintf(`(() => {
			const batch = Array.from(document.querySelectorAll('details[data-state-key]'))
				.find((node) => node.getAttribute('data-state-key') === %s);
			if (!batch) return { summary: '', rows: 0, pager: '' };
			const summary = batch.querySelector(':scope > summary');
			const pager = batch.querySelector(':scope > .disclosure-body > .pager');
			const more = pager ? pager.querySelector('.pager-more') : null;
			return {
				summary: summary ? summary.textContent : '',
				rows: pager ? Array.from(pager.children).filter((child) => child.tagName === 'DETAILS').length : 0,
				pager: more ? more.textContent : '',
			};
		})()`, pageJS(batchKey)))
	}
	if batch := readBatch(); !strings.Contains(batch.Summary, "2 dismissals · 2 anomalies") ||
		!strings.Contains(batch.Summary, "known upstream") || batch.Rows != 0 || batch.Pager != "" {
		t.Errorf("redesign audit: initial batch = %+v", batch)
	}
	redesignAuditL2ClickSummary(t, ctx, batchKey)
	if batch := readBatch(); batch.Rows != 2 || batch.Pager != "" {
		t.Errorf("redesign audit: opened batch = %+v, want two rows without pager", batch)
	}
	batchMemberKey := pageEval[string](t, ctx, fmt.Sprintf(`(() => {
		const batch = Array.from(document.querySelectorAll('details[data-state-key]'))
			.find((node) => node.getAttribute('data-state-key') === %s);
		const row = batch ? batch.querySelector('.disclosure-body details[data-state-key^="decision:"]') : null;
		return row ? (row.getAttribute('data-state-key') || '') : '';
	})()`, pageJS(batchKey)))
	if batchMemberKey == "" {
		t.Fatal("redesign audit: dismissal batch member not found")
	}
	redesignAuditL2ClickSummary(t, ctx, batchMemberKey)
	memberSummary := pageEval[string](t, ctx, fmt.Sprintf(`(() => {
		const details = Array.from(document.querySelectorAll('details[data-state-key]'))
			.find((node) => node.getAttribute('data-state-key') === %s);
		const summary = details ? details.querySelector(':scope > summary') : null;
		return summary ? summary.textContent : '';
	})()`, pageJS(batchMemberKey)))
	if !strings.Contains(memberSummary, "Chose Do not handle") {
		t.Errorf("redesign audit: dismissal member summary = %q", memberSummary)
	}
	memberDetails := redesignAuditL2ReadDetails(t, ctx, batchMemberKey)
	if !memberDetails.Found || !memberDetails.Open ||
		memberDetails.Rows["Source"] != "session" ||
		memberDetails.Rows["Decided by"] != "Agent" ||
		memberDetails.Rows["Reason"] != "known upstream" ||
		memberDetails.Rows["Choice"] != "Do not handle" {
		t.Errorf("redesign audit: dismissal member details = %+v", memberDetails)
	}

	convergence := redesignAuditL2ReadConvergence(t, ctx)
	if !convergence.Found || convergence.Window != "anomaly-window:1" ||
		!slices.Equal(convergence.Buttons, []string{"1 day", "7 days", "30 days"}) {
		t.Fatalf("redesign audit: default convergence window = %+v", convergence)
	}
	redesignAuditL2ClickFocus(t, ctx, "anomaly-window:7")
	pageWait(t, ctx, 10*time.Second, "window 7 days active",
		`document.querySelector('[data-focus-key="anomaly-window:7"]')?.getAttribute('aria-pressed') === 'true'`)
	pageNextFrames(t, ctx)
	convergence = redesignAuditL2ReadConvergence(t, ctx)
	if convergence.Window != "anomaly-window:7" ||
		len(convergence.KPIs) != 4 || len(convergence.Rows) == 0 ||
		len(convergence.Reasons) == 0 || convergence.Reasons[0] != "known upstream" ||
		len(convergence.Signals) == 0 || convergence.Signals[0] != "known upstream" {
		t.Fatalf("redesign audit: 7-day convergence = %+v", convergence)
	}
	sevenRaised := convergence.KPIs[0].Value
	redesignAuditL2ClickFocus(t, ctx, "anomaly-window:30")
	pageWait(t, ctx, 10*time.Second, "window 30 days active", fmt.Sprintf(`(() => {
		const button = document.querySelector('[data-focus-key="anomaly-window:30"]');
		const value = document.querySelector('#anomalies .anomaly-section[data-section="convergence"] .kpi-value');
		return Boolean(button && button.getAttribute('aria-pressed') === 'true' && value && value.textContent !== %s);
	})()`, pageJS(sevenRaised)))
	pageNextFrames(t, ctx)
	convergence30 := redesignAuditL2ReadConvergence(t, ctx)
	if convergence30.Window != "anomaly-window:30" || convergence30.KPIs[0].Value == sevenRaised ||
		len(convergence30.Reasons) == 0 || convergence30.Reasons[0] != "known upstream" ||
		len(convergence30.Signals) == 0 || convergence30.Signals[0] != "known upstream" {
		t.Errorf("redesign audit: 30d convergence = %+v, 7d raised=%s", convergence30, sevenRaised)
	}

	groups := redesignAuditL2ReadGroups(t, ctx)
	wantGroupKeys := []string{
		"anomaly-group:example/app:overdue:unassigned",
		"anomaly-group:example/app:overdue:engineer-1",
		"anomaly-group:example/web:rules-invalid:web-engineer",
	}
	if len(groups) != len(wantGroupKeys) {
		t.Fatalf("redesign audit: anomaly groups = %+v, want %d groups", groups, len(wantGroupKeys))
	}
	for _, key := range wantGroupKeys {
		if !slices.ContainsFunc(groups, func(group redesignAuditL2Group) bool { return group.Key == key }) {
			t.Errorf("redesign audit: missing anomaly group %q in %+v", key, groups)
		}
	}
	if groups[0].Key != "anomaly-group:example/app:overdue:unassigned" || !groups[0].Unassigned ||
		groups[0].Project != dataApp || groups[0].Kind != "overdue" {
		t.Errorf("redesign audit: first anomaly group = %+v, want unassigned example/app overdue", groups[0])
	}
	var webGroup redesignAuditL2Group
	for _, group := range groups {
		if group.Key == "anomaly-group:example/web:rules-invalid:web-engineer" {
			webGroup = group
		}
	}
	if webGroup.ProjectBadge != dataWeb || webGroup.KindText != "invalid rules file" ||
		!strings.Contains(webGroup.RecipientsText, "web-engineer") ||
		webGroup.CountText != "1" {
		t.Errorf("redesign audit: web group = %+v", webGroup)
	}
	groupKey := "anomaly-group:example/app:overdue:engineer-1"
	redesignAuditL2ClickSummary(t, ctx, groupKey)
	cards := redesignAuditL2ReadCards(t, ctx, groupKey)
	if len(cards) != 1 || cards[0].ID != strconv.FormatInt(fx.activeA, 10) ||
		cards[0].Description != "item A is overdue now" {
		t.Fatalf("redesign audit: assigned overdue cards = %+v", cards)
	}
	if !strings.Contains(cards[0].SummaryText, "recurred 1 time") || strings.Contains(cards[0].SummaryText, "recurred 1 times") {
		t.Errorf("redesign audit: assigned card summary = %q, want the singular recurrence", cards[0].SummaryText)
	}
	cardKey := cards[0].StateKey
	redesignAuditL2ClickSummary(t, ctx, cardKey)
	assignedDetails := redesignAuditL2ReadDetails(t, ctx, cardKey)
	if !assignedDetails.Found || !assignedDetails.Open ||
		assignedDetails.Rows["Handled by"] != "engineer-1" ||
		!strings.Contains(assignedDetails.Rows["Last recorded"], "engineer-1") ||
		assignedDetails.Rows["Age grade"] != "aging" ||
		assignedDetails.Rows["Next step"] != "Complete the expected event or report the blocker." ||
		assignedDetails.Rows["Close when"] != "The expected event is recorded or the item ends." ||
		!strings.Contains(assignedDetails.Rows["Related dismiss reason"], "known upstream") ||
		!strings.Contains(assignedDetails.Rows["Improvement tracker"], "known upstream") ||
		!strings.Contains(assignedDetails.Rows["Improvement tracker"], "dismissed 2 times") {
		t.Errorf("redesign audit: assigned card details = %+v", assignedDetails)
	}
	unassignedGroupKey := "anomaly-group:example/app:overdue:unassigned"
	redesignAuditL2ClickSummary(t, ctx, unassignedGroupKey)
	unassignedCards := redesignAuditL2ReadCards(t, ctx, unassignedGroupKey)
	if len(unassignedCards) != 1 || unassignedCards[0].ID != strconv.FormatInt(fx.activeB, 10) {
		t.Fatalf("redesign audit: unassigned cards = %+v", unassignedCards)
	}
	redesignAuditL2ClickSummary(t, ctx, unassignedCards[0].StateKey)
	unassignedDetails := redesignAuditL2ReadDetails(t, ctx, unassignedCards[0].StateKey)
	if unassignedDetails.Rows["Handled by"] != "None" ||
		unassignedDetails.Rows["Next step"] != "Assign an owner or assignee session to handle it." ||
		unassignedDetails.Rows["Age grade"] != "fresh" {
		t.Errorf("redesign audit: unassigned card details = %+v", unassignedDetails)
	}
	if afterRaw := pageShowRaw(t, fx.architect); string(afterRaw) != string(beforeRaw) {
		t.Errorf("redesign audit: browser interactions changed ledger data")
	}

	redesignAuditL2ClickFocus(t, ctx, "pager:decisions:user")
	pageWait(t, ctx, 10*time.Second, "user pager shows all rows", `(() => {
		const group = document.querySelector('#decisions [data-decision-group="user"]');
		const pager = document.querySelector('[data-focus-key="pager:decisions:user"]');
		return Boolean(group && group.querySelectorAll('details[data-state-key]').length === 16 && !pager);
	})()`)
	pageNextFrames(t, ctx)
	refs := pageEval[struct {
		Decisions     bool   `json:"decisions"`
		Anomalies     bool   `json:"anomalies"`
		UserGroup     bool   `json:"userGroup"`
		UserRow       bool   `json:"userRow"`
		Group         bool   `json:"group"`
		Card          bool   `json:"card"`
		UserRows      int    `json:"userRows"`
		UserRowOpen   bool   `json:"userRowOpen"`
		GroupOpen     bool   `json:"groupOpen"`
		CardOpen      bool   `json:"cardOpen"`
		AnomalyCount  string `json:"anomalyCount"`
		ShelvedNotice int    `json:"shelvedNotice"`
		UserPagerGone bool   `json:"userPagerGone"`
	}](t, ctx, `(() => {
		const decisions = document.getElementById('decisions');
		const anomalies = document.getElementById('anomalies');
		const userGroup = document.querySelector('#decisions [data-decision-group="user"]');
		const findDetails = (key) => Array.from(document.querySelectorAll('details[data-state-key]'))
			.find((node) => node.getAttribute('data-state-key') === key) || null;
		const userRow = findDetails(`+pageJS(userRowKey)+`);
		const group = findDetails(`+pageJS(groupKey)+`);
		const card = findDetails(`+pageJS(cardKey)+`);
		window.__auditL2Refs = { decisions, anomalies, userGroup, userRow, group, card };
		return {
			decisions: Boolean(decisions), anomalies: Boolean(anomalies),
			userGroup: Boolean(userGroup), userRow: Boolean(userRow),
			group: Boolean(group), card: Boolean(card),
			userRows: userGroup ? userGroup.querySelectorAll('details[data-state-key]').length : -1,
			userRowOpen: Boolean(userRow && userRow.open),
			groupOpen: Boolean(group && group.open),
			cardOpen: Boolean(card && card.open),
			anomalyCount: anomalies && anomalies.querySelector(':scope > header.panel-head h2 .count') ? anomalies.querySelector(':scope > header.panel-head h2 .count').textContent : '',
			shelvedNotice: anomalies ? anomalies.querySelectorAll(':scope > .notice').length : -1,
			userPagerGone: !document.querySelector('[data-focus-key="pager:decisions:user"]'),
		};
	})()`)
	if !refs.Decisions || !refs.Anomalies || !refs.UserGroup || !refs.UserRow || !refs.Group || !refs.Card ||
		refs.UserRows != 16 || !refs.UserRowOpen || !refs.GroupOpen || !refs.CardOpen ||
		refs.AnomalyCount != "3" || refs.ShelvedNotice != 0 || !refs.UserPagerGone {
		t.Fatalf("redesign audit: state before failure = %+v", refs)
	}

	// A new anomaly becomes available while the service is down; recovery should show it.
	convergenceInsertAnomaly(t, h, fx.appProjectID, "content-incorrect", "redesign/recovery", fx.itemB,
		fx.finalNow.Add(-10*time.Minute), "recovered anomaly after restart", `[]`,
		fx.finalNow.Add(-5*time.Minute), time.Time{}, `[]`)
	h.Stop()
	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("redesign audit: advancing timers after stop: %v", err)
	}
	pageWaitStatus(t, ctx, 10*time.Second, "stale")
	pageNextFrames(t, ctx)
	staleRefs := pageEval[struct {
		Same          bool   `json:"same"`
		UserRows      int    `json:"userRows"`
		UserRowOpen   bool   `json:"userRowOpen"`
		GroupOpen     bool   `json:"groupOpen"`
		CardOpen      bool   `json:"cardOpen"`
		AnomalyCount  string `json:"anomalyCount"`
		UserPagerGone bool   `json:"userPagerGone"`
	}](t, ctx, `(() => {
		const old = window.__auditL2Refs || {};
		const decisions = document.getElementById('decisions');
		const anomalies = document.getElementById('anomalies');
		const userGroup = document.querySelector('#decisions [data-decision-group="user"]');
		const findDetails = (key) => Array.from(document.querySelectorAll('details[data-state-key]'))
			.find((node) => node.getAttribute('data-state-key') === key) || null;
		const userRow = findDetails(`+pageJS(userRowKey)+`);
		const group = findDetails(`+pageJS(groupKey)+`);
		const card = findDetails(`+pageJS(cardKey)+`);
		return {
			same: old.decisions === decisions && old.anomalies === anomalies &&
				old.userGroup === userGroup && old.userRow === userRow &&
				old.group === group && old.card === card,
			userRows: userGroup ? userGroup.querySelectorAll('details[data-state-key]').length : -1,
			userRowOpen: Boolean(userRow && userRow.open),
			groupOpen: Boolean(group && group.open),
			cardOpen: Boolean(card && card.open),
			anomalyCount: anomalies && anomalies.querySelector(':scope > header.panel-head h2 .count') ? anomalies.querySelector(':scope > header.panel-head h2 .count').textContent : '',
			userPagerGone: !document.querySelector('[data-focus-key="pager:decisions:user"]'),
		};
	})()`)
	if !staleRefs.Same || staleRefs.UserRows != 16 || !staleRefs.UserRowOpen ||
		!staleRefs.GroupOpen || !staleRefs.CardOpen || staleRefs.AnomalyCount != "3" ||
		!staleRefs.UserPagerGone {
		t.Errorf("redesign audit: stale retention = %+v, want old nodes/open/pager state", staleRefs)
	}

	h.Start()
	h.Settle()
	// The startup reconcile round clears fixture anomalies that have no live rule source;
	// wait for it, then keep the fixture active and expose the anomaly inserted while down.
	h.WaitFor("startup reconcile clears fixture anomalies", func() bool {
		var cleared int64
		err := h.DB().Raw(`SELECT COUNT(*) FROM anomalies
			WHERE "key" IN (?, ?, ?, ?) AND cleared_at IS NOT NULL`,
			"redesign/active-a", "redesign/active-b", "redesign/active-web", "redesign/recovery").Scan(&cleared).Error
		return err == nil && cleared == 4
	})
	update := h.DB().Exec(`UPDATE anomalies SET cleared_at = NULL
		WHERE "key" IN (?, ?, ?, ?)`,
		"redesign/active-a", "redesign/active-b", "redesign/active-web", "redesign/recovery")
	if update.Error != nil {
		t.Fatalf("redesign audit: re-activating fixture anomalies: %v", update.Error)
	}
	var activeCount int64
	if err := h.DB().Raw(`SELECT COUNT(*) FROM anomalies
		WHERE "key" IN (?, ?, ?, ?) AND cleared_at IS NULL`,
		"redesign/active-a", "redesign/active-b", "redesign/active-web", "redesign/recovery").Scan(&activeCount).Error; err != nil {
		t.Fatalf("redesign audit: counting active fixture anomalies: %v", err)
	}
	if activeCount != 4 {
		t.Fatalf("redesign audit: reactivated %d fixture anomalies, want 4", activeCount)
	}
	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("redesign audit: advancing timers after restart: %v", err)
	}
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	pageWait(t, ctx, 10*time.Second, "recovered audit content", `(() => {
		const status = document.getElementById('status');
		const badge = document.querySelector('#views [data-focus-key="nav:audit"] .badge');
		const count = document.querySelector('#anomalies > header.panel-head h2 .count');
		const groups = Array.from(document.querySelectorAll('#anomalies details.anomaly-group'));
		const newGroup = groups.find((group) => group.getAttribute('data-project') === 'example/app' &&
			group.getAttribute('data-kind') === 'content-incorrect');
		return Boolean(status && status.dataset.state === 'ok' &&
			badge && badge.textContent === '4' && count && count.textContent === '4' && newGroup);
	})()`)
	pageNextFrames(t, ctx)
	recovered := pageEval[struct {
		UserRows      int    `json:"userRows"`
		UserRowOpen   bool   `json:"userRowOpen"`
		GroupOpen     bool   `json:"groupOpen"`
		CardOpen      bool   `json:"cardOpen"`
		UserPagerGone bool   `json:"userPagerGone"`
		AnomalyCount  string `json:"anomalyCount"`
	}](t, ctx, `(() => {
		const findDetails = (key) => Array.from(document.querySelectorAll('details[data-state-key]'))
			.find((node) => node.getAttribute('data-state-key') === key) || null;
		const userGroup = document.querySelector('#decisions [data-decision-group="user"]');
		const userRow = findDetails(`+pageJS(userRowKey)+`);
		const group = findDetails(`+pageJS(groupKey)+`);
		const card = findDetails(`+pageJS(cardKey)+`);
		const anomalies = document.getElementById('anomalies');
		return {
			userRows: userGroup ? userGroup.querySelectorAll('details[data-state-key]').length : -1,
			userRowOpen: Boolean(userRow && userRow.open),
			groupOpen: Boolean(group && group.open),
			cardOpen: Boolean(card && card.open),
			userPagerGone: !document.querySelector('[data-focus-key="pager:decisions:user"]'),
			anomalyCount: anomalies && anomalies.querySelector(':scope > header.panel-head h2 .count') ? anomalies.querySelector(':scope > header.panel-head h2 .count').textContent : '',
		};
	})()`)
	if recovered.UserRows != 16 || !recovered.UserRowOpen || !recovered.GroupOpen ||
		!recovered.CardOpen || !recovered.UserPagerGone || recovered.AnomalyCount != "4" {
		t.Errorf("redesign audit: recovered state = %+v, want old open/pager state and count 4", recovered)
	}
	newGroupKey := "anomaly-group:example/app:content-incorrect:unassigned"
	redesignAuditL2ClickSummary(t, ctx, newGroupKey)
	newCards := redesignAuditL2ReadCards(t, ctx, newGroupKey)
	if len(newCards) != 1 || newCards[0].Description != "recovered anomaly after restart" {
		t.Errorf("redesign audit: recovered new anomaly cards = %+v", newCards)
	}
	redesignAuditL2AssertRequests(t, requests, h.URL())
	redesignAuditL2AssertClean(t, ctx)
}
