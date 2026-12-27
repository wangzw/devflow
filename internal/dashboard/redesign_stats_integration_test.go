package dashboard_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

type statsIntegrationProxy struct {
	target  *url.URL
	reverse *httputil.ReverseProxy
	server  *httptest.Server

	mu       sync.Mutex
	mode     int
	failing  bool
	payloads map[int][]byte
}

func newStatsIntegrationProxy(t *testing.T, targetBase string, payloads map[int][]byte) *statsIntegrationProxy {
	t.Helper()
	target, err := url.Parse(targetBase)
	if err != nil {
		t.Fatalf("parsing Stats proxy target %q: %v", targetBase, err)
	}
	reverse := &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(target)
			request.Out.Host = target.Host
		},
	}
	proxy := &statsIntegrationProxy{
		target:   target,
		reverse:  reverse,
		payloads: payloads,
		mode:     1,
	}
	proxy.server = httptest.NewServer(http.HandlerFunc(proxy.serveHTTP))
	t.Cleanup(proxy.server.Close)
	return proxy
}

func (p *statsIntegrationProxy) URL() string { return p.server.URL }

func (p *statsIntegrationProxy) setMode(mode int) {
	p.mu.Lock()
	p.mode = mode
	p.mu.Unlock()
}

func (p *statsIntegrationProxy) setFailing(failing bool) {
	p.mu.Lock()
	p.failing = failing
	p.mu.Unlock()
}

func (p *statsIntegrationProxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/v1/dashboard" {
		p.mu.Lock()
		failing := p.failing
		body := p.payloads[p.mode]
		p.mu.Unlock()
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if failing {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if body == nil {
			http.Error(w, "missing fixture", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(body)
		return
	}
	p.reverse.ServeHTTP(w, r)
}

func statsFixtureDates() []string {
	start := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	dates := make([]string, 0, 30)
	for i := 0; i < 30; i++ {
		dates = append(dates, start.AddDate(0, 0, i).Format("2006-01-02"))
	}
	return dates
}

func statsFixtureJSON(t *testing.T, variant string) []byte {
	t.Helper()
	dates := statsFixtureDates()
	appLanded, appCompleted := 4, 2
	webLanded, webCompleted := 9, 1
	appReturns, webReturns := 2, 1
	appReported := []int{40, 3, 1, 5}
	webReported := []int{12, 2, 1, 0}
	appPhaseMedian, webPhaseMedian := int64(7200), int64(2400)
	appTokens := []int64{60000, 20000, 30000, 10000}
	webTokens := []int64{3000, 1000, 800, 200}
	lastAppInput := int64(5000)
	lastWebInput := int64(3000)
	if variant == "B" {
		appLanded, webLanded = 7, 12
		appReturns, webReturns = 3, 2
		appReported = []int{41, 2, 0, 6}
		webReported = []int{13, 1, 0, 1}
		appPhaseMedian, webPhaseMedian = int64(5400), int64(3000)
		appTokens = []int64{70000, 20000, 30000, 10000}
		webTokens = []int64{4000, 1000, 1600, 400}
		lastAppInput = int64(15000)
		lastWebInput = int64(4000)
	}
	outcomeTrend := func(landed, completed int) []map[string]any {
		rows := make([]map[string]any, 0, len(dates))
		for i, date := range dates {
			row := map[string]any{
				"date":                 date,
				"units_landed":         0,
				"units_completed":      0,
				"work_items_completed": 0,
				"tasks_completed":      0,
			}
			switch i {
			case 0:
				row["units_landed"] = 1
			case 10:
				row["work_items_completed"] = 1
			case 15:
				row["units_completed"] = completed
			case 20:
				row["work_items_completed"] = 2
				row["tasks_completed"] = 2
			case 29:
				row["units_landed"] = landed - 1
			}
			rows = append(rows, row)
		}
		return rows
	}
	returnedTrend := func(count int) []map[string]any {
		rows := make([]map[string]any, 0, len(dates))
		for i, date := range dates {
			value := 0
			if i == 29 {
				value = count
			}
			rows = append(rows, map[string]any{"date": date, "count": value})
		}
		return rows
	}
	tokenTrend := func(totals []int64, lastInput int64, web bool) []map[string]any {
		rows := make([]map[string]any, 0, len(dates))
		for i, date := range dates {
			row := map[string]any{
				"date": date, "sum": int64(0), "input": int64(0), "output": int64(0),
				"cache_read": int64(0), "cache_creation": int64(0),
			}
			if web {
				if i == 29 {
					row["sum"], row["input"], row["output"], row["cache_read"], row["cache_creation"] = totals[0]+totals[1]+totals[2]+totals[3], totals[0], totals[1], totals[2], totals[3]
				}
			} else {
				switch i {
				case 27:
					row["sum"], row["input"], row["output"], row["cache_read"], row["cache_creation"] = int64(50000), int64(25000), int64(8000), int64(12000), int64(5000)
				case 28:
					row["sum"], row["input"], row["output"], row["cache_read"], row["cache_creation"] = int64(60000), int64(30000), int64(10000), int64(15000), int64(5000)
				case 29:
					row["sum"] = lastInput + 2000 + 3000
					row["input"] = lastInput
					row["output"] = int64(2000)
					row["cache_read"] = int64(3000)
					row["cache_creation"] = int64(0)
				}
			}
			rows = append(rows, row)
		}
		return rows
	}
	windowFixture := func(days, landed, completed int) map[string]any {
		span := dates[len(dates)-days:]
		outcomeRows := make([]map[string]any, 0, days)
		returnedRows := make([]map[string]any, 0, days)
		tokenRows := make([]map[string]any, 0, days)
		for i, date := range span {
			row := map[string]any{
				"date": date, "units_landed": 0, "units_completed": 0,
				"work_items_completed": 0, "tasks_completed": 0,
			}
			if i == len(span)-1 {
				row["units_landed"], row["units_completed"] = landed, completed
			}
			outcomeRows = append(outcomeRows, row)
			returnedRows = append(returnedRows, map[string]any{"date": date, "count": 0})
			tokenRows = append(tokenRows, map[string]any{
				"date": date, "sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0,
			})
		}
		return map[string]any{
			"phases":   []any{},
			"returned": map[string]any{"count": 0, "trend": returnedRows},
			"ci":       map[string]any{"median_seconds": 0, "count": 0, "trend": []any{}},
			"tokens": map[string]any{
				"sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0,
				"attribution": map[string]any{"attributed": 0, "main_sessions": 0, "unlinked_subagents": 0},
				"trend":       tokenRows,
			},
			"reported_content": map[string]any{"required": 0, "missing": 0, "mismatched": 0, "corrected": 0},
			"outcomes": map[string]any{
				"units_landed": landed, "units_completed": completed,
				"work_items_completed": 0, "tasks_completed": 0, "trend": outcomeRows,
			},
		}
	}
	windowUnits := map[string][4]int{
		"example/app": {1, 0, 3, 1},
		"example/web": {2, 0, 5, 1},
	}
	if variant == "B" {
		windowUnits = map[string][4]int{
			"example/app": {2, 0, 4, 1},
			"example/web": {3, 0, 6, 1},
		}
	}
	makeStats := func(project string, landed, completed, returns int, reported []int, tokens []int64, lastInput int64, phaseMedian int64, web bool) map[string]any {
		units := windowUnits[project]
		ciMedian := int64(120)
		ciCount := 3
		ciTrend := []map[string]any{
			{"date": dates[5], "median_seconds": 180, "count": 1},
			{"date": dates[20], "median_seconds": 120, "count": 1},
			{"date": dates[29], "median_seconds": 90, "count": 1},
		}
		if web {
			ciMedian = 60
			ciCount = 1
			ciTrend = []map[string]any{{"date": dates[29], "median_seconds": 60, "count": 1}}
		}
		phases := []map[string]any{
			{
				"kind": "unit", "name": "approved..boarded", "from": "approved", "from_label": "Approved",
				"to": "boarded", "to_label": "Boarded", "median_seconds": phaseMedian, "count": 2,
				"trend": []map[string]any{
					{"date": dates[28], "median_seconds": 3600, "count": 1},
					{"date": dates[29], "median_seconds": phaseMedian * 2, "count": 1},
				},
			},
			{
				"kind": "work-item", "name": "created..completed", "from": "created", "from_label": "Created",
				"to": "completed", "to_label": "Completed", "median_seconds": 3600, "count": 1,
				"trend": []map[string]any{{"date": dates[20], "median_seconds": 3600, "count": 1}},
			},
			{
				"kind": "task", "name": "created..completed", "from": "created", "from_label": "Created",
				"to": "completed", "to_label": "Completed", "median_seconds": 1800, "count": 1,
				"trend": []map[string]any{{"date": dates[29], "median_seconds": 1800, "count": 1}},
			},
		}
		if web {
			phases = []map[string]any{
				{
					"kind": "unit", "name": "started..submitted", "from": "started", "from_label": "In progress",
					"to": "submitted", "to_label": "Submitted", "median_seconds": phaseMedian, "count": 1,
					"trend": []map[string]any{{"date": dates[29], "median_seconds": phaseMedian, "count": 1}},
				},
				{
					"kind": "task", "name": "created..completed", "from": "created", "from_label": "Created",
					"to": "completed", "to_label": "Completed", "median_seconds": 1200, "count": 1,
					"trend": []map[string]any{{"date": dates[29], "median_seconds": 1200, "count": 1}},
				},
			}
		}
		tokenSum := tokens[0] + tokens[1] + tokens[2] + tokens[3]
		attributed := tokens[0]
		unlinked := tokenSum / 8
		mainSessions := tokenSum - attributed - unlinked
		return map[string]any{
			"project": project,
			"outcomes": map[string]any{
				"units_landed":         landed,
				"units_completed":      completed,
				"work_items_completed": 3,
				"tasks_completed":      2,
				"trend":                outcomeTrend(landed, completed),
			},
			"returned": map[string]any{
				"count": returns,
				"trend": returnedTrend(returns),
			},
			"ci": map[string]any{
				"median_seconds": ciMedian,
				"count":          ciCount,
				"trend":          ciTrend,
			},
			"tokens": map[string]any{
				"sum":            tokenSum,
				"input":          tokens[0],
				"output":         tokens[1],
				"cache_read":     tokens[2],
				"cache_creation": tokens[3],
				"attribution": map[string]any{
					"attributed": attributed, "main_sessions": mainSessions, "unlinked_subagents": unlinked,
				},
				"trend": tokenTrend(tokens, lastInput, web),
			},
			"reported_content": map[string]any{
				"required": reported[0], "missing": reported[1],
				"mismatched": reported[2], "corrected": reported[3],
			},
			"phases": phases,
			"windows": map[string]any{
				"1d": windowFixture(1, units[0], units[1]),
				"7d": windowFixture(7, units[2], units[3]),
			},
		}
	}
	raw := map[string]any{
		"now":       "2026-12-20T12:00:00Z",
		"projects":  []string{"example/app", "example/web"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{},
		"stats": []any{
			makeStats("example/app", appLanded, appCompleted, appReturns, appReported, appTokens, lastAppInput, appPhaseMedian, false),
			makeStats("example/web", webLanded, webCompleted, webReturns, webReported, webTokens, lastWebInput, webPhaseMedian, true),
		},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}
	body, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshalling Stats fixture %s: %v", variant, err)
	}
	return body
}

func statsSetTimezone(t *testing.T, timezone string) chromedp.Action[chromedp.Void] {
	t.Helper()
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(ctx, target, emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{
			TimezoneID: timezone,
		})
		return err
	})
}

const statsClockKey = "devflow.testkit.redesign.app-clock"

func statsInstallClock(initial time.Time) chromedp.Action[chromedp.Void] {
	initialMillis := strconv.FormatInt(initial.UnixMilli(), 10)
	source := fmt.Sprintf(`(() => {
  const key = %s;
  const initial = %s;
  Date.now = () => {
    try {
      const raw = window.sessionStorage.getItem(key);
      if (raw === null) {
        window.sessionStorage.setItem(key, initial);
        return initial;
      }
      const parsed = Number(raw);
      return Number.isFinite(parsed) ? parsed : initial;
    } catch (_) {
      return initial;
    }
  };
})();`, jsString(statsClockKey), initialMillis)
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := false
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         source,
			RunImmediately: &runNow,
		})
		return err
	})
}

func statsAdvanceClock(t *testing.T, ctx context.Context, at *time.Time, d time.Duration) {
	t.Helper()
	*at = at.Add(d)
	value := strconv.FormatInt(at.UnixMilli(), 10)
	if !redesignEval[bool](t, ctx, fmt.Sprintf(`(() => {
		try {
			window.sessionStorage.setItem(%s, %s);
			return true;
		} catch (_) {
			return false;
		}
	})()`, jsString(statsClockKey), value)) {
		t.Fatalf("failed to advance Stats page clock to %d", at.UnixMilli())
	}
	if err := browser.Advance(ctx, d); err != nil {
		t.Fatalf("advancing page timers by %v: %v", d, err)
	}
}

func statsHTTPGet(t *testing.T, client *http.Client, address string) (int, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
	if err != nil {
		t.Fatalf("building GET %s: %v", address, err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", address, err)
	}
	body, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil {
		t.Fatalf("reading GET %s: %v", address, readErr)
	}
	if closeErr != nil {
		t.Errorf("closing GET %s: %v", address, closeErr)
	}
	return response.StatusCode, body
}

func statsOpenPage(t *testing.T, base, location, timezone string) (context.Context, *redesignNetLog) {
	t.Helper()
	initial := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	actions := []chromedp.Action[chromedp.Void]{
		statsInstallClock(initial),
		redesignLanguageScript("en-US"),
	}
	if timezone != "" {
		actions = append(actions, statsSetTimezone(t, timezone))
	}
	ctx := browser.New(t, browser.WithManualTimers())
	if err := chromedp.Do(ctx, actions...); err != nil {
		t.Fatalf("installing Stats browser setup: %v", err)
	}
	redesignAddInitScript(t, ctx, redesignIntegrationInitSource)
	log := redesignListenNetwork(t, ctx)
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+location)); err != nil {
		t.Fatalf("opening Stats page: %v", err)
	}
	return ctx, log
}

func statsWaitDashboard(t *testing.T, log *redesignNetLog, base, query string, want, status int, timeout time.Duration) []redesignNetRequest {
	t.Helper()
	wantURL := base + "/api/v1/dashboard" + query
	return log.waitFor(t, timeout, fmt.Sprintf("GET %s status %d count %d", wantURL, status, want), func(requests []redesignNetRequest, _ int) bool {
		count := 0
		for _, request := range requests {
			if request.URL == wantURL && request.Status == status {
				count++
			}
		}
		return count >= want
	})
}

func statsWaitObserveRound(t *testing.T, log *redesignNetLog, projects []string, round int, timeout time.Duration) {
	t.Helper()
	log.waitFor(t, timeout, fmt.Sprintf("observe round %d for %v", round, projects), func(requests []redesignNetRequest, _ int) bool {
		for _, project := range projects {
			fleet, report := redesignObserveCountsFrom(requests, project)
			if fleet < round || report < round {
				return false
			}
		}
		return true
	})
}

type statsPageState struct {
	Lang           string   `json:"lang"`
	StatusState    string   `json:"statusState"`
	PanelProject   string   `json:"panelProject"`
	Title          string   `json:"title"`
	CompareRows    []string `json:"compareRows"`
	ComparePressed []string `json:"comparePressed"`
	ChartKeys      []string `json:"chartKeys"`
	ReportedTitle  string   `json:"reportedTitle"`
	ReportedValues []string `json:"reportedValues"`
	KPIUnitsValue  string   `json:"kpiUnitsValue"`
	KPIUnitsNote   string   `json:"kpiUnitsNote"`
	KPITokensValue string   `json:"kpiTokensValue"`
	KPITokensNote  string   `json:"kpiTokensNote"`
	KPICINote      string   `json:"kpiCINote"`
	TokenLabels    []string `json:"tokenLabels"`
	TokenValues    []string `json:"tokenValues"`
	TokenShares    []string `json:"tokenShares"`
	Window         string   `json:"window"`
	MethodOpen     bool     `json:"methodOpen"`
	MethodSummary  string   `json:"methodSummary"`
	UnitsTitle     string   `json:"unitsTitle"`
	UnitsCaption   string   `json:"unitsCaption"`
	UnitsCurrent   string   `json:"unitsCurrent"`
}

func statsReadPageState(t *testing.T, ctx context.Context) statsPageState {
	t.Helper()
	return redesignEval[statsPageState](t, ctx, `(() => {
		const panel = document.querySelector(".stats-project");
		const title = panel ? panel.querySelector(".stats-title") : null;
		const picks = Array.from(document.querySelectorAll(".compare-pick"));
		const charts = Array.from(document.querySelectorAll(".stat-chart"));
		const card = (id) => document.querySelector('.kpi[data-card="' + id + '"]');
		const text = (node, selector) => node && node.querySelector(selector) ? node.querySelector(selector).textContent : "";
		const unitsChart = document.querySelector('[data-chart-key$=":outcomes:units_landed"]');
		const attribution = Array.from(document.querySelectorAll(".stats-tokens .token-attribution > .kpi"));
		return {
			lang: document.documentElement.lang,
			statusState: document.getElementById("status")?.dataset.state || "",
			panelProject: panel ? panel.getAttribute("data-project") || "" : "",
			title: title ? (title.textContent || "").trim() : "",
			compareRows: picks.map((node) => (node.textContent || "").trim()),
			comparePressed: picks.map((node) => node.getAttribute("aria-pressed") || ""),
			chartKeys: charts.map((node) => node.getAttribute("data-chart-key") || ""),
			reportedTitle: (document.querySelector(".reported-content > .panel-head > h2")?.textContent || "").trim(),
			reportedValues: Array.from(document.querySelectorAll(".reported-content dd.reported-content-value"))
				.map((node) => (node.textContent || "").trim()),
			kpiUnitsValue: card("units-finished") ? card("units-finished").querySelector(".kpi-value")?.textContent || "" : "",
			kpiUnitsNote: card("units-finished") ? card("units-finished").querySelector(".kpi-note")?.textContent || "" : "",
			kpiTokensValue: card("tokens") ? card("tokens").querySelector(".kpi-value")?.textContent || "" : "",
			kpiTokensNote: card("tokens") ? card("tokens").querySelector(".kpi-note")?.textContent || "" : "",
			kpiCINote: card("ci-duration") ? card("ci-duration").querySelector(".kpi-note")?.textContent || "" : "",
			tokenLabels: attribution.map((item) => (item.querySelector(".kpi-label")?.textContent || "").trim()),
			tokenValues: attribution.map((item) => (item.querySelector(".kpi-value")?.textContent || "").trim()),
			tokenShares: attribution.map((item) => (item.querySelector(".kpi-note")?.textContent || "").trim()),
			window: text(panel, ".stats-window"),
			methodOpen: Boolean(panel && panel.querySelector("details.method")?.open),
			methodSummary: text(panel, "details.method summary"),
			unitsTitle: text(unitsChart, ".chart-title"),
			unitsCaption: text(unitsChart, "details.trend-details caption"),
			unitsCurrent: text(unitsChart, ".chart-current"),
		};
	})()`)
}

// statsChooseWindow clicks the window button of the Stats view and waits until
// it shows as pressed.
func statsChooseWindow(t *testing.T, ctx context.Context, days int) {
	t.Helper()
	button := fmt.Sprintf(`document.querySelector('[data-focus-key="stats-window:%d"]')`, days)
	redesignEval[bool](t, ctx, fmt.Sprintf(`(() => { %s.click(); return true; })()`, button))
	redesignWait(t, ctx, 10*time.Second, fmt.Sprintf("%d day window chosen", days),
		fmt.Sprintf(`%s?.getAttribute("aria-pressed") === "true"`, button))
	redesignSettleFrames(t, ctx)
}

func statsChartKeyPresent(keys []string, want string) bool {
	for _, key := range keys {
		if key == want {
			return true
		}
	}
	return false
}

func statsProjectChartKeys(project string) []string {
	prefix := "chart:" + project
	return []string{
		prefix + ":outcomes:units_landed",
		prefix + ":outcomes:units_completed",
		prefix + ":outcomes:work_items_completed",
		prefix + ":outcomes:tasks_completed",
		prefix + ":returned",
		prefix + ":ci",
		prefix + ":tokens",
		prefix + ":token-classes",
	}
}

// statsOneDayChartKeys lists the charts of the one day window, which draws no
// daily charts and keeps only the token class ranking.
func statsOneDayChartKeys(project string) []string {
	return []string{"chart:" + project + ":token-classes"}
}

// TestRedesignStatsIntegration checks the Stats view on the real page: the real
// service's zero-valued data, switching projects, views and language, keeping
// state through a failed read, API dates in another timezone and render counts
// on the stress data.
func TestRedesignStatsIntegration(t *testing.T) {
	h := redesignHarness(t, "example/app")
	client := &http.Client{Timeout: 10 * time.Second}

	t.Run("real API zero-valued project", func(t *testing.T) {
		ctx, log := statsOpenPage(t, h.URL(), "/?view=stats", "")
		redesignWait(t, ctx, 10*time.Second, "zero Stats view", `Boolean(document.querySelector(".stats-project[data-project='example/app']"))`)
		statsWaitDashboard(t, log, h.URL(), "", 1, http.StatusOK, 10*time.Second)
		statsWaitObserveRound(t, log, []string{"example/app"}, 1, 10*time.Second)
		redesignSettleFrames(t, ctx)

		status, body := statsHTTPGet(t, client, h.URL()+"/api/v1/dashboard")
		if status != http.StatusOK {
			t.Fatalf("GET real dashboard = %d: %s", status, body)
		}
		type trendDates struct {
			Trend []struct {
				Date string `json:"date"`
			} `json:"trend"`
		}
		var raw struct {
			Stats []struct {
				Project  string     `json:"project"`
				Outcomes trendDates `json:"outcomes"`
				Windows  map[string]struct {
					Outcomes trendDates `json:"outcomes"`
				} `json:"windows"`
			} `json:"stats"`
		}
		if err := json.Unmarshal(body, &raw); err != nil {
			t.Fatalf("decoding real dashboard: %v", err)
		}
		if len(raw.Stats) != 1 || raw.Stats[0].Project != "example/app" || len(raw.Stats[0].Outcomes.Trend) != 30 ||
			len(raw.Stats[0].Windows["1d"].Outcomes.Trend) != 1 {
			t.Fatalf("real empty-project stats = %+v, want one zero-valued entry with 30 and 1 day trends", raw.Stats)
		}
		today := raw.Stats[0].Windows["1d"].Outcomes.Trend[0].Date
		wantWindow := fmt.Sprintf("Window: %s (today, local calendar day)", today)
		zero := statsReadPageState(t, ctx)
		if zero.PanelProject != "example/app" || zero.Window != wantWindow ||
			zero.KPIUnitsValue != "0" || zero.KPIUnitsNote != "0 landed · 0 completed" ||
			zero.KPITokensValue != "0" || zero.KPITokensNote != "0 tokens" ||
			zero.KPICINote != "No merge train checks in this window" {
			t.Errorf("zero Stats page state = %+v", zero)
		}
		if strings.Join(zero.ReportedValues, "|") != "0|0|0|0" {
			t.Errorf("zero Reported content values = %v", zero.ReportedValues)
		}
		wantKeys := statsOneDayChartKeys("example/app")
		if strings.Join(zero.ChartKeys, "|") != strings.Join(wantKeys, "|") {
			t.Errorf("zero Stats chart keys = %v, want %v", zero.ChartKeys, wantKeys)
		}
		zeroTexts := redesignEval[struct {
			ClassesEmpty string `json:"classesEmpty"`
			PhaseEmpty   string `json:"phaseEmpty"`
			CIChart      int    `json:"ciChart"`
			ClassShares  string `json:"classShares"`
			FlowNote     string `json:"flowNote"`
			Sparklines   int    `json:"sparklines"`
		}](t, ctx, `(() => ({
			classesEmpty: (document.querySelector('[data-chart-key="chart:example/app:token-classes"] .chart-empty')?.textContent || "").trim(),
			phaseEmpty: (document.querySelector(".stats-cycle-time .phase-none")?.textContent || "").trim(),
			ciChart: document.querySelectorAll('[data-chart-key="chart:example/app:ci"]').length,
			classShares: Array.from(document.querySelectorAll('[data-chart-key="chart:example/app:token-classes"] .meter-row'))
				.map((row) => row.querySelector(".meter-value").textContent + " " + row.querySelector(".meter-share").textContent).join("|"),
			flowNote: (document.querySelector(".stats-flow-quality .flow-daily-note")?.textContent || "").trim(),
			sparklines: document.querySelectorAll(".stats-view svg.spark").length,
		}))()`)
		if zeroTexts.ClassesEmpty != "" || zeroTexts.ClassShares != "0 —|0 —|0 —|0 —" ||
			zeroTexts.PhaseEmpty != "No phase durations in this window." || zeroTexts.CIChart != 0 ||
			zeroTexts.FlowNote != "Daily charts appear for 7 or 30 days." || zeroTexts.Sparklines != 0 {
			t.Errorf("zero Stats states = %+v, want the one day note, no daily charts or trend lines and four zero token class rows", zeroTexts)
		}
		redesignAssertClean(t, ctx)
	})

	h.Register("example/web")
	h.Settle()
	proxy := newStatsIntegrationProxy(t, h.URL(), map[int][]byte{
		1: statsFixtureJSON(t, "A"),
		2: statsFixtureJSON(t, "B"),
	})
	base := proxy.URL()

	t.Run("selection and language switch", func(t *testing.T) {
		proxy.setMode(1)
		proxy.setFailing(false)
		ctx, log := statsOpenPage(t, base, "/?view=stats", "")
		redesignWaitStatus(t, ctx, 10*time.Second, "ok")
		redesignWait(t, ctx, 10*time.Second, "Stats view", `Boolean(document.querySelector(".stats-project[data-project='example/app']"))`)
		statsWaitDashboard(t, log, base, "", 1, http.StatusOK, 10*time.Second)
		statsWaitObserveRound(t, log, []string{"example/app", "example/web"}, 1, 10*time.Second)
		redesignSettleFrames(t, ctx)
		log.waitIdle(t, 10*time.Second, "initial Stats page requests")
		statsChooseWindow(t, ctx, 30)

		state := statsReadPageState(t, ctx)
		if state.Lang != "en" || state.StatusState != "ok" ||
			state.PanelProject != "example/app" || state.Title != "example/app" {
			t.Errorf("initial Stats page = %+v", state)
		}
		if strings.Join(state.CompareRows, "|") != "example/app|example/web" ||
			strings.Join(state.ComparePressed, "|") != "true|false" {
			t.Errorf("initial compare rows = %v pressed %v", state.CompareRows, state.ComparePressed)
		}
		if state.Window != "Window: 2026-11-21 to 2026-12-20 (last 30 local calendar days)" {
			t.Errorf("initial window = %q", state.Window)
		}
		wantKeys := statsProjectChartKeys("example/app")
		if len(state.ChartKeys) != len(wantKeys) {
			t.Errorf("initial chart keys = %v, want %v", state.ChartKeys, wantKeys)
		}
		for _, key := range wantKeys {
			if !statsChartKeyPresent(state.ChartKeys, key) {
				t.Errorf("initial Stats missing chart key %q in %v", key, state.ChartKeys)
			}
		}
		if state.KPIUnitsValue != "6" || state.KPIUnitsNote != "4 landed · 2 completed" ||
			state.KPITokensValue != "120K" || state.KPITokensNote != "120,000 tokens" ||
			state.KPICINote != "median of 3 runs" {
			t.Errorf("initial KPI values = units %q/%q tokens %q/%q ci %q",
				state.KPIUnitsValue, state.KPIUnitsNote, state.KPITokensValue, state.KPITokensNote, state.KPICINote)
		}
		if strings.Join(state.TokenLabels, "|") != "Attributed|Main sessions|Unlinked subagents" ||
			strings.Join(state.TokenValues, "|") != "60.0K|45.0K|15.0K" ||
			strings.Join(state.TokenShares, "|") != "50.0%|37.5%|12.5%" {
			t.Errorf("initial token attribution = labels %v values %v shares %v",
				state.TokenLabels, state.TokenValues, state.TokenShares)
		}
		if state.UnitsCaption != "Units landed · Date range: 2026-11-21 to 2026-12-20" ||
			state.UnitsCurrent != "3 per day · 12-20" {
			t.Errorf("initial outcome chart = %q/%q", state.UnitsCaption, state.UnitsCurrent)
		}
		if state.ReportedTitle != "Reported content" || strings.Join(state.ReportedValues, "|") != "40|3|1|5" {
			t.Errorf("initial Reported content = title %q values %v", state.ReportedTitle, state.ReportedValues)
		}
		if state.MethodOpen || state.MethodSummary != "How these numbers are counted" {
			t.Errorf("initial method = open %t summary %q", state.MethodOpen, state.MethodSummary)
		}

		statsInstallBuildCounter(t, ctx)
		urlBefore := redesignEval[string](t, ctx, `window.location.href`)
		redesignEval[bool](t, ctx, `(() => {
			document.querySelector('[data-focus-key="stats-project:example/web"]').click();
			return true;
		})()`)
		redesignWait(t, ctx, 10*time.Second, "web project selected", `document.querySelector(".stats-project")?.getAttribute("data-project") === "example/web" && document.querySelector(".stats-title")?.textContent === "example/web"`)
		redesignSettleFrames(t, ctx)
		log.waitIdle(t, 10*time.Second, "selection requests")
		if counts := statsTakeBuildCounts(t, ctx); counts.Blocks != 1 || counts.Builds != 1 {
			t.Errorf("selecting a project asked for the Stats blocks %d times and built the view %d times, want once each",
				counts.Blocks, counts.Builds)
		}
		selected := statsReadPageState(t, ctx)
		if strings.Join(selected.ComparePressed, "|") != "false|true" {
			t.Errorf("compare pressed after selection = %v", selected.ComparePressed)
		}
		if selected.KPIUnitsValue != "10" || selected.KPIUnitsNote != "9 landed · 1 completed" ||
			selected.KPITokensNote != "5,000 tokens" ||
			strings.Join(selected.ReportedValues, "|") != "12|2|1|0" {
			t.Errorf("web Stats after selection = %+v", selected)
		}
		if strings.Join(selected.TokenLabels, "|") != "Attributed|Main sessions|Unlinked subagents" ||
			strings.Join(selected.TokenValues, "|") != "3,000|1,375|625" ||
			strings.Join(selected.TokenShares, "|") != "60.0%|27.5%|12.5%" {
			t.Errorf("web token attribution = labels %v values %v shares %v",
				selected.TokenLabels, selected.TokenValues, selected.TokenShares)
		}
		wantWebKeys := statsProjectChartKeys("example/web")
		if len(selected.ChartKeys) != len(wantWebKeys) {
			t.Errorf("web chart keys = %v, want %v", selected.ChartKeys, wantWebKeys)
		}
		for _, key := range wantWebKeys {
			if !statsChartKeyPresent(selected.ChartKeys, key) {
				t.Errorf("web Stats missing chart key %q in %v", key, selected.ChartKeys)
			}
		}

		// Chinese switch updates Stats text and html lang without any request.
		beforeLanguage := log.sentByPageCount()
		redesignEval[bool](t, ctx, `(() => {
			document.querySelector('#language [data-focus-key="language:zh"]').click();
			return true;
		})()`)
		redesignWait(t, ctx, 10*time.Second, "Chinese Stats", `document.documentElement.lang === "zh-CN" && document.querySelector(".stats-project")?.getAttribute("data-project") === "example/web" && document.querySelector('[data-chart-key="chart:example/web:outcomes:units_landed"] .chart-title')?.textContent === "落地的单元"`)
		redesignSettleFrames(t, ctx)
		log.waitIdle(t, 10*time.Second, "language switch requests")
		zh := statsReadPageState(t, ctx)
		if zh.Lang != "zh-CN" || zh.Title != "example/web" ||
			strings.Join(zh.ComparePressed, "|") != "false|true" ||
			strings.Join(zh.ReportedValues, "|") != "12|2|1|0" {
			t.Errorf("Chinese Stats state = %+v", zh)
		}
		if zh.KPIUnitsValue != "10" || zh.KPIUnitsNote != "9 个落地 · 1 个完成" ||
			zh.KPITokensNote != "5,000 个 token" || zh.KPICINote != "1 次运行的中位数" ||
			zh.UnitsTitle != "落地的单元" ||
			zh.UnitsCaption != "落地的单元 · 日期范围：2026-11-21 到 2026-12-20" ||
			zh.UnitsCurrent != "8 个/天 · 12-20" ||
			zh.ReportedTitle != "自报内容" || zh.MethodSummary != "这些数字怎么算" {
			t.Errorf("Chinese Stats labels = %+v", zh)
		}
		if strings.Join(zh.TokenLabels, "|") != "按 agent 归属|主会话|没有归属的 subagent" ||
			strings.Join(zh.TokenValues, "|") != "3,000|1,375|625" ||
			strings.Join(zh.TokenShares, "|") != "60.0%|27.5%|12.5%" {
			t.Errorf("Chinese token attribution = labels %v values %v shares %v",
				zh.TokenLabels, zh.TokenValues, zh.TokenShares)
		}
		if got := log.sentByPageCount(); got != beforeLanguage {
			t.Errorf("language switch made %d requests, want 0", got-beforeLanguage)
		}
		if got := redesignEval[string](t, ctx, `window.location.href`); got != urlBefore {
			t.Errorf("language switch changed address from %q to %q", urlBefore, got)
		}
		redesignAssertClean(t, ctx)
	})

	t.Run("header Stats tab and project filter switch", func(t *testing.T) {
		proxy.setMode(1)
		proxy.setFailing(false)
		ctx, log := statsOpenPage(t, base, "/", "")
		redesignWaitStatus(t, ctx, 10*time.Second, "ok")
		redesignWait(t, ctx, 10*time.Second, "header Stats tab", `Boolean(document.querySelector('#views [data-focus-key="nav:stats"]'))`)
		statsWaitDashboard(t, log, base, "", 1, http.StatusOK, 10*time.Second)
		statsWaitObserveRound(t, log, []string{"example/app", "example/web"}, 1, 10*time.Second)
		redesignSettleFrames(t, ctx)
		log.waitIdle(t, 10*time.Second, "default view requests")
		beforeTab := log.sentByPageCount()
		redesignEval[bool](t, ctx, `(() => {
			document.querySelector('#views [data-focus-key="nav:stats"]').click();
			return true;
		})()`)
		redesignWait(t, ctx, 10*time.Second, "Stats tab content", `(() => {
			const params = new URLSearchParams(window.location.search);
			return params.get("view") === "stats" && !params.has("project") &&
				document.querySelector('.stats-project[data-project="example/app"]') !== null &&
				document.querySelector('#views [data-focus-key="nav:stats"]')?.getAttribute("aria-current") === "page";
		})()`)
		redesignSettleFrames(t, ctx)
		log.waitIdle(t, 10*time.Second, "Stats tab requests")
		if got := log.sentByPageCount(); got != beforeTab {
			t.Errorf("opening Stats tab made %d requests, want 0", got-beforeTab)
		}
		statsChooseWindow(t, ctx, 30)
		tabState := statsReadPageState(t, ctx)
		if tabState.PanelProject != "example/app" || len(tabState.CompareRows) != 2 || tabState.KPIUnitsValue != "6" {
			t.Errorf("Stats tab state = %+v", tabState)
		}

		// Switching the header project filter requests the project view and
		// shows that project directly without the compare table or title.
		beforeSwitch := log.sentByPageCount()
		redesignEval[bool](t, ctx, `(() => {
			const select = document.querySelector("#projects select.project-select");
			if (select) {
				select.value = "example/web";
				select.dispatchEvent(new Event("change", { bubbles: true }));
			} else {
				document.querySelector('#projects [data-project="example/web"]').click();
			}
			return true;
		})()`)
		redesignWait(t, ctx, 10*time.Second, "header project switch Stats", `(() => {
			const params = new URLSearchParams(window.location.search);
			return params.get("project") === "example/web" && params.get("view") === "stats" &&
				document.querySelector('.stats-project[data-project="example/web"]') !== null &&
				document.querySelector(".stats-projects") === null &&
				document.querySelector(".stats-title") === null &&
				document.getElementById("status")?.dataset.state === "ok";
		})()`)
		statsWaitDashboard(t, log, base, "?project=example%2Fweb", 1, http.StatusOK, 10*time.Second)
		statsWaitObserveRound(t, log, []string{"example/web"}, 2, 10*time.Second)
		redesignSettleFrames(t, ctx)
		log.waitIdle(t, 10*time.Second, "header project switch requests")
		switched := statsReadPageState(t, ctx)
		if switched.PanelProject != "example/web" || switched.Title != "" || len(switched.CompareRows) != 0 ||
			switched.KPIUnitsValue != "10" {
			t.Errorf("header project switch Stats = %+v", switched)
		}
		want := statsProjectChartKeys("example/web")
		if len(switched.ChartKeys) != len(want) {
			t.Errorf("header project switch chart keys = %v, want %v", switched.ChartKeys, want)
		}
		if after := log.sentByPageCount(); after <= beforeSwitch {
			t.Errorf("header project switch made no new request: before %d after %d", beforeSwitch, after)
		}
		redesignAssertClean(t, ctx)
	})

	t.Run("failure keeps Stats state and recovery updates", func(t *testing.T) {
		proxy.setMode(1)
		proxy.setFailing(false)
		ctx, log := statsOpenPage(t, base, "/?view=stats", "")
		redesignWaitStatus(t, ctx, 10*time.Second, "ok")
		redesignWait(t, ctx, 10*time.Second, "Stats loaded", `Boolean(document.querySelector(".stats-project[data-project='example/app']"))`)
		statsWaitDashboard(t, log, base, "", 1, http.StatusOK, 10*time.Second)
		statsWaitObserveRound(t, log, []string{"example/app", "example/web"}, 1, 10*time.Second)
		redesignSettleFrames(t, ctx)
		statsChooseWindow(t, ctx, 30)

		redesignEval[bool](t, ctx, `(() => {
			document.querySelector('[data-focus-key="stats-project:example/web"]').click();
			return true;
		})()`)
		redesignWait(t, ctx, 10*time.Second, "web selected", `document.querySelector(".stats-project")?.getAttribute("data-project") === "example/web"`)
		redesignEval[bool](t, ctx, `(() => {
			const method = document.querySelector('details[data-state-key="stats-method:example/web"]');
			method.querySelector("summary").click();
			return true;
		})()`)
		redesignWait(t, ctx, 10*time.Second, "method opened", `document.querySelector('details[data-state-key="stats-method:example/web"]')?.open === true`)
		redesignEval[bool](t, ctx, `(() => {
			const row = document.querySelector('details.phase-row[data-state-key="stats-phase:example/web:unit:started..submitted"]');
			row.querySelector("summary").click();
			return true;
		})()`)
		redesignWait(t, ctx, 10*time.Second, "phase opened", `document.querySelector('details.phase-row[data-state-key="stats-phase:example/web:unit:started..submitted"]')?.open === true && Boolean(document.querySelector('[data-chart-key="chart:example/web:phase:unit:started..submitted"]'))`)
		redesignEval[bool](t, ctx, `(() => {
			const details = document.querySelector('[data-chart-key="chart:example/web:tokens"] details.trend-details');
			details.querySelector("summary").click();
			return true;
		})()`)
		redesignWait(t, ctx, 10*time.Second, "token table opened", `document.querySelector('[data-chart-key="chart:example/web:tokens"] details.trend-details')?.open === true`)
		redesignEval[bool](t, ctx, `(() => {
			window.scrollTo(0, 360);
			const plot = document.querySelector('[data-chart-key="chart:example/web:tokens"] .chart-plot');
			plot.focus({ preventScroll: true });
			window.__statsIntegrationRefs = {
				panel: document.querySelector(".stats-project"),
				title: document.querySelector(".stats-title"),
				method: document.querySelector('details[data-state-key="stats-method:example/web"]'),
				phase: document.querySelector('details.phase-row[data-state-key="stats-phase:example/web:unit:started..submitted"]'),
				phaseChart: document.querySelector('[data-chart-key="chart:example/web:phase:unit:started..submitted"]'),
				tokens: document.querySelector('[data-chart-key="chart:example/web:tokens"]'),
				table: document.querySelector('[data-chart-key="chart:example/web:tokens"] details.trend-details'),
				plot: plot,
				pick: document.querySelector('[data-focus-key="stats-project:example/web"]'),
			};
			return true;
		})()`)
		redesignWait(t, ctx, 10*time.Second, "plot focused and scrolled", `document.activeElement?.getAttribute("data-focus-key") === "chart-plot:chart:example/web:tokens" && window.scrollY >= 100`)
		redesignSettleFrames(t, ctx)
		before := statsReadPageState(t, ctx)
		beforeSnapshot := redesignEval[struct {
			ScrollY          float64 `json:"scrollY"`
			FocusKey         string  `json:"focusKey"`
			TableRows        int     `json:"tableRows"`
			TableFirst       string  `json:"tableFirst"`
			TableLast        string  `json:"tableLast"`
			PhaseRows        int     `json:"phaseRows"`
			MethodOpen       bool    `json:"methodOpen"`
			MethodParagraphs int     `json:"methodParagraphs"`
			PhaseOpen        bool    `json:"phaseOpen"`
			TableOpen        bool    `json:"tableOpen"`
			Selected         bool    `json:"selected"`
			PhaseChart       bool    `json:"phaseChart"`
		}](t, ctx, `(() => {
			const refs = window.__statsIntegrationRefs;
			const rows = refs.table.querySelectorAll("tbody tr");
			const first = rows[0] ? Array.from(rows[0].querySelectorAll("td")).map((td) => td.textContent) : [];
			const last = rows.length ? Array.from(rows[rows.length - 1].querySelectorAll("td")).map((td) => td.textContent) : [];
			return {
				scrollY: window.scrollY,
				focusKey: document.activeElement?.getAttribute("data-focus-key") || "",
				tableRows: rows.length,
				tableFirst: first.join("|"),
				tableLast: last.join("|"),
				phaseRows: refs.phase.querySelectorAll(".stat-chart tbody tr").length,
				methodOpen: refs.method.open,
				methodParagraphs: refs.method.querySelectorAll(".stats-method-text").length,
				phaseOpen: refs.phase.open,
				tableOpen: refs.table.open,
				selected: refs.pick.getAttribute("aria-pressed") === "true",
				phaseChart: Boolean(refs.phaseChart && refs.phaseChart.isConnected),
			};
		})()`)
		if before.PanelProject != "example/web" || before.KPIUnitsValue != "10" ||
			!beforeSnapshot.Selected || !beforeSnapshot.MethodOpen || !beforeSnapshot.PhaseOpen ||
			!beforeSnapshot.TableOpen || !beforeSnapshot.PhaseChart || beforeSnapshot.TableRows != 30 {
			t.Fatalf("pre-failure state = %+v snapshot=%+v", before, beforeSnapshot)
		}
		if beforeSnapshot.TableFirst != "2026-11-21|0|0|0|0|0" || beforeSnapshot.TableLast != "2026-12-20|5,000|3,000|1,000|800|200" {
			t.Errorf("pre-failure token table rows = %q .. %q", beforeSnapshot.TableFirst, beforeSnapshot.TableLast)
		}

		proxy.setFailing(true)
		redesignEval[bool](t, ctx, `(() => { document.getElementById("refresh-now").click(); return true; })()`)
		statsWaitDashboard(t, log, base, "", 1, http.StatusServiceUnavailable, 10*time.Second)
		redesignWaitStatus(t, ctx, 10*time.Second, "stale")
		redesignSettleFrames(t, ctx)
		log.waitIdle(t, 10*time.Second, "failed refresh requests")
		failed := statsReadPageState(t, ctx)
		if failed.PanelProject != "example/web" || failed.KPIUnitsValue != "10" ||
			strings.Join(failed.ReportedValues, "|") != "12|2|1|0" ||
			failed.UnitsTitle != "Units landed" || failed.UnitsCurrent != "8 per day · 12-20" {
			t.Errorf("content changed on failed refresh = %+v", failed)
		}
		afterFailure := redesignEval[struct {
			SameRefs         bool    `json:"sameRefs"`
			ScrollY          float64 `json:"scrollY"`
			FocusKey         string  `json:"focusKey"`
			MethodOpen       bool    `json:"methodOpen"`
			MethodParagraphs int     `json:"methodParagraphs"`
			PhaseOpen        bool    `json:"phaseOpen"`
			TableOpen        bool    `json:"tableOpen"`
			PhaseChart       bool    `json:"phaseChart"`
			Selected         bool    `json:"selected"`
			TableRows        int     `json:"tableRows"`
		}](t, ctx, `(() => {
			const refs = window.__statsIntegrationRefs;
			return {
				sameRefs: refs.panel === document.querySelector(".stats-project") &&
					refs.title === document.querySelector(".stats-title") &&
					refs.method === document.querySelector('details[data-state-key="stats-method:example/web"]') &&
					refs.phase === document.querySelector('details.phase-row[data-state-key="stats-phase:example/web:unit:started..submitted"]') &&
					refs.phaseChart === document.querySelector('[data-chart-key="chart:example/web:phase:unit:started..submitted"]') &&
					refs.tokens === document.querySelector('[data-chart-key="chart:example/web:tokens"]') &&
					refs.table === document.querySelector('[data-chart-key="chart:example/web:tokens"] details.trend-details') &&
					refs.plot === document.querySelector('[data-chart-key="chart:example/web:tokens"] .chart-plot') &&
					refs.pick === document.querySelector('[data-focus-key="stats-project:example/web"]'),
				scrollY: window.scrollY,
				focusKey: document.activeElement?.getAttribute("data-focus-key") || "",
				methodOpen: refs.method.open,
				methodParagraphs: refs.method.querySelectorAll(".stats-method-text").length,
				phaseOpen: refs.phase.open,
				tableOpen: refs.table.open,
				phaseChart: Boolean(refs.phaseChart && refs.phaseChart.isConnected),
				selected: refs.pick.getAttribute("aria-pressed") === "true",
				tableRows: refs.table.querySelectorAll("tbody tr").length,
			};
		})()`)
		if !afterFailure.SameRefs || afterFailure.ScrollY != beforeSnapshot.ScrollY ||
			afterFailure.FocusKey != beforeSnapshot.FocusKey || !afterFailure.MethodOpen ||
			afterFailure.MethodParagraphs != 5 || !afterFailure.PhaseOpen || !afterFailure.TableOpen || !afterFailure.PhaseChart ||
			!afterFailure.Selected || afterFailure.TableRows != beforeSnapshot.TableRows {
			t.Errorf("failed refresh did not preserve Stats DOM/state: before=%+v after=%+v", beforeSnapshot, afterFailure)
		}

		// Recover with changed Stats: selected project, open disclosures, table,
		// focus and scroll stay; displayed values and table rows update.
		proxy.setMode(2)
		proxy.setFailing(false)
		redesignEval[bool](t, ctx, `(() => { document.getElementById("refresh-now").click(); return true; })()`)
		statsWaitDashboard(t, log, base, "", 2, http.StatusOK, 10*time.Second)
		redesignWait(t, ctx, 10*time.Second, "recovered Stats", `document.getElementById("status")?.dataset.state === "ok" && document.querySelector('.kpi[data-card="units-finished"] .kpi-value')?.textContent === "13"`)
		redesignWait(t, ctx, 10*time.Second, "recovered table", `(() => { const table = document.querySelector('[data-chart-key="chart:example/web:tokens"] details.trend-details'); return table?.open === true && Array.from(table.querySelectorAll("tbody tr")).pop()?.textContent?.includes("7,000"); })()`)
		redesignSettleFrames(t, ctx)
		recovered := statsReadPageState(t, ctx)
		if recovered.StatusState != "ok" || recovered.PanelProject != "example/web" ||
			recovered.KPIUnitsValue != "13" || recovered.KPIUnitsNote != "12 landed · 1 completed" ||
			strings.Join(recovered.ReportedValues, "|") != "13|1|0|1" ||
			recovered.KPITokensNote != "7,000 tokens" || recovered.UnitsCurrent != "11 per day · 12-20" {
			t.Errorf("recovered Stats page = %+v", recovered)
		}
		afterRecovery := redesignEval[struct {
			MethodOpen       bool    `json:"methodOpen"`
			MethodParagraphs int     `json:"methodParagraphs"`
			PhaseOpen        bool    `json:"phaseOpen"`
			TableOpen        bool    `json:"tableOpen"`
			PhaseChart       bool    `json:"phaseChart"`
			Selected         bool    `json:"selected"`
			FocusKey         string  `json:"focusKey"`
			ScrollY          float64 `json:"scrollY"`
			TableRows        int     `json:"tableRows"`
			TableFirst       string  `json:"tableFirst"`
			TableLast        string  `json:"tableLast"`
			PhaseTitle       string  `json:"phaseTitle"`
			PhaseCurrent     string  `json:"phaseCurrent"`
		}](t, ctx, `(() => {
			const method = document.querySelector('details[data-state-key="stats-method:example/web"]');
			const phase = document.querySelector('details.phase-row[data-state-key="stats-phase:example/web:unit:started..submitted"]');
			const phaseChart = document.querySelector('[data-chart-key="chart:example/web:phase:unit:started..submitted"]');
			const table = document.querySelector('[data-chart-key="chart:example/web:tokens"] details.trend-details');
			const rows = table ? table.querySelectorAll("tbody tr") : [];
			const first = rows[0] ? Array.from(rows[0].querySelectorAll("td")).map((td) => td.textContent) : [];
			const last = rows.length ? Array.from(rows[rows.length - 1].querySelectorAll("td")).map((td) => td.textContent) : [];
			return {
				methodOpen: Boolean(method && method.open),
				methodParagraphs: method ? method.querySelectorAll(".stats-method-text").length : 0,
				phaseOpen: Boolean(phase && phase.open),
				tableOpen: Boolean(table && table.open),
				phaseChart: Boolean(phaseChart && phaseChart.isConnected),
				selected: document.querySelector('[data-focus-key="stats-project:example/web"]')?.getAttribute("aria-pressed") === "true",
				focusKey: document.activeElement?.getAttribute("data-focus-key") || "",
				scrollY: window.scrollY,
				tableRows: rows.length,
				tableFirst: first.join("|"),
				tableLast: last.join("|"),
				phaseTitle: (phaseChart?.querySelector(".chart-title")?.textContent || "").trim(),
				phaseCurrent: (phaseChart?.querySelector(".chart-current")?.textContent || "").trim(),
			};
		})()`)
		if !afterRecovery.MethodOpen || afterRecovery.MethodParagraphs != 5 || !afterRecovery.PhaseOpen || !afterRecovery.TableOpen ||
			!afterRecovery.PhaseChart || !afterRecovery.Selected ||
			afterRecovery.FocusKey != beforeSnapshot.FocusKey ||
			afterRecovery.ScrollY != beforeSnapshot.ScrollY ||
			afterRecovery.TableRows != 30 ||
			afterRecovery.TableFirst != "2026-11-21|0|0|0|0|0" ||
			afterRecovery.TableLast != "2026-12-20|7,000|4,000|1,000|1,600|400" ||
			afterRecovery.PhaseTitle != "" ||
			afterRecovery.PhaseCurrent != "50m median · 12-20" {
			t.Errorf("recovered Stats retained state = %+v", afterRecovery)
		}
		redesignAssertClean(t, ctx)
	})

	t.Run("window choice is local and survives refresh, failure and view change", func(t *testing.T) {
		proxy.setMode(1)
		proxy.setFailing(false)
		ctx, log := statsOpenPage(t, base, "/?view=stats", "")
		redesignWaitStatus(t, ctx, 10*time.Second, "ok")
		redesignWait(t, ctx, 10*time.Second, "Stats loaded", `Boolean(document.querySelector(".stats-project[data-project='example/app']"))`)
		statsWaitDashboard(t, log, base, "", 1, http.StatusOK, 10*time.Second)
		statsWaitObserveRound(t, log, []string{"example/app", "example/web"}, 1, 10*time.Second)
		redesignSettleFrames(t, ctx)
		log.waitIdle(t, 10*time.Second, "initial Stats page requests")

		pressed := func() string {
			return redesignEval[string](t, ctx, `Array.from(document.querySelectorAll(".segmented [data-key^=\"stats-window:\"][aria-pressed=true]")).map((node) => node.getAttribute("data-key")).join("|")`)
		}
		kpiUnits := func() string { return statsReadPageState(t, ctx).KPIUnitsValue }
		if pressed() != "stats-window:1" || kpiUnits() != "1" {
			t.Fatalf("default window = %q with %q units, want one day with 1", pressed(), kpiUnits())
		}

		beforeChoice := log.sentByPageCount()
		urlBefore := redesignEval[string](t, ctx, `window.location.href`)
		statsChooseWindow(t, ctx, 7)
		log.waitIdle(t, 10*time.Second, "window choice requests")
		if got := kpiUnits(); got != "4" {
			t.Errorf("units after choosing 7 days = %q, want 4", got)
		}
		if got := log.sentByPageCount(); got != beforeChoice {
			t.Errorf("choosing a window made %d requests, want 0", got-beforeChoice)
		}
		if got := redesignEval[string](t, ctx, `window.location.href`); got != urlBefore {
			t.Errorf("choosing a window changed address from %q to %q", urlBefore, got)
		}

		page := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		refresh := func() {
			for step := 0; step < 5; step++ {
				statsAdvanceClock(t, ctx, &page, time.Second)
			}
		}
		proxy.setMode(2)
		refresh()
		statsWaitDashboard(t, log, base, "", 2, http.StatusOK, 10*time.Second)
		redesignWait(t, ctx, 10*time.Second, "refreshed Stats", `document.querySelector('.kpi[data-card="units-finished"] .kpi-value')?.textContent === "5"`)
		redesignSettleFrames(t, ctx)
		log.waitIdle(t, 10*time.Second, "refresh requests")
		if got := pressed(); got != "stats-window:7" {
			t.Errorf("window after an automatic refresh = %q, want 7 days", got)
		}

		proxy.setFailing(true)
		refresh()
		statsWaitDashboard(t, log, base, "", 1, http.StatusServiceUnavailable, 10*time.Second)
		redesignWaitStatus(t, ctx, 10*time.Second, "stale")
		redesignSettleFrames(t, ctx)
		log.waitIdle(t, 10*time.Second, "failed refresh requests")
		if got := pressed(); got != "stats-window:7" || kpiUnits() != "5" {
			t.Errorf("after a failed read the window is %q with %q units, want 7 days with 5", got, kpiUnits())
		}
		proxy.setFailing(false)

		redesignEval[bool](t, ctx, `(() => { document.querySelector('#views [data-focus-key="nav:work"]').click(); return true; })()`)
		redesignWait(t, ctx, 10*time.Second, "Work view", `document.querySelector('#views [data-focus-key="nav:work"]')?.getAttribute("aria-current") === "page" && document.querySelector(".stats-project") === null`)
		redesignEval[bool](t, ctx, `(() => { document.querySelector('#views [data-focus-key="nav:stats"]').click(); return true; })()`)
		redesignWait(t, ctx, 10*time.Second, "Stats view again", `Boolean(document.querySelector(".stats-project[data-project='example/app']"))`)
		redesignSettleFrames(t, ctx)
		if got := pressed(); got != "stats-window:7" || kpiUnits() != "5" {
			t.Errorf("after leaving and returning the window is %q with %q units, want 7 days with 5", got, kpiUnits())
		}
		redesignAssertClean(t, ctx)
	})

	// The browser runs eight hours behind UTC, where reading an API date as
	// UTC midnight would show the day before.
	t.Run("browser timezone keeps API date strings", func(t *testing.T) {
		proxy.setMode(1)
		proxy.setFailing(false)
		dates := statsFixtureDates()
		ctx, log := statsOpenPage(t, base, "/?view=stats", "America/Los_Angeles")
		redesignWaitStatus(t, ctx, 10*time.Second, "ok")
		redesignWait(t, ctx, 10*time.Second, "timezone Stats", `Boolean(document.querySelector(".stats-project[data-project='example/app']"))`)
		statsWaitDashboard(t, log, base, "", 1, http.StatusOK, 10*time.Second)
		statsWaitObserveRound(t, log, []string{"example/app", "example/web"}, 1, 10*time.Second)
		redesignSettleFrames(t, ctx)
		log.waitIdle(t, 10*time.Second, "timezone requests")
		statsChooseWindow(t, ctx, 30)
		got := redesignEval[struct {
			Offset     int      `json:"offset"`
			Window     string   `json:"window"`
			Range      string   `json:"range"`
			PointDates []string `json:"pointDates"`
			DateLabels []string `json:"dateLabels"`
			TableDates []string `json:"tableDates"`
			TableRows  int      `json:"tableRows"`
			TokenDates []string `json:"tokenDates"`
		}](t, ctx, `(() => {
			const units = document.querySelector('[data-chart-key="chart:example/app:outcomes:units_landed"]');
			const points = Array.from(units.querySelectorAll("[data-point]")).map((node) => node.getAttribute("data-date") || "");
			const labels = Array.from(units.querySelectorAll(".chart-tick-date")).map((node) => (node.textContent || "").trim());
			const tableRows = Array.from(units.querySelectorAll("details.trend-details tbody tr"));
			const tableDates = tableRows.map((row) => (row.querySelector("td")?.textContent || "").trim());
			const tokenRows = Array.from(document.querySelectorAll('[data-chart-key="chart:example/app:tokens"] details.trend-details tbody tr'));
			return {
				offset: new Date("2026-12-20T12:00:00Z").getTimezoneOffset(),
				window: (document.querySelector(".stats-window")?.textContent || "").trim(),
				range: (units.querySelector("details.trend-details caption")?.textContent || "").trim(),
				pointDates: [points[0] || "", points[points.length - 1] || ""],
				dateLabels: labels,
				tableDates: tableDates,
				tableRows: tableRows.length,
				tokenDates: tokenRows.map((row) => (row.querySelector("td")?.textContent || "").trim()),
			};
		})()`)
		if got.Offset != 480 {
			t.Errorf("browser timezone offset = %d, want 480", got.Offset)
		}
		if got.Window != "Window: 2026-11-21 to 2026-12-20 (last 30 local calendar days)" ||
			got.Range != "Units landed · Date range: 2026-11-21 to 2026-12-20" {
			t.Errorf("window/range = %q / %q", got.Window, got.Range)
		}
		if strings.Join(got.PointDates, "|") != "2026-11-21|2026-12-20" {
			t.Errorf("point dates = %v", got.PointDates)
		}
		if strings.Join(got.DateLabels, "|") != "11-21|12-20" {
			t.Errorf("date labels = %v", got.DateLabels)
		}
		if strings.Join(got.TableDates, "|") != strings.Join(dates, "|") || got.TableRows != len(dates) {
			t.Errorf("outcome table dates = %v rows %d, want API dates", got.TableDates, got.TableRows)
		}
		if strings.Join(got.TokenDates, "|") != strings.Join(dates, "|") {
			t.Errorf("token table dates = %v, want API dates", got.TokenDates)
		}
		redesignAssertClean(t, ctx)
	})
	t.Run("stress render counts", statsRunStress)
}

func statsStressProjects() []string {
	return []string{
		"acme/data-pipeline-with-a-very-long-repository-name",
		"acme/alpha-service",
		"acme/beta-service",
		"acme/gamma-service",
		"acme/delta-service",
		"acme/epsilon-service",
		"acme/zeta-service",
		"acme/eta-service",
	}
}

func statsStressTargets(projects []string, project string) []string {
	return []string{
		"main",
		"release/2026.12",
		"hotfix/urgent-rollback-of-the-notification-contract",
	}
}

func statsStressHash(seed int) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 40)
	for index := range out {
		out[index] = digits[(seed*7+index*11+seed*index%13)%len(digits)]
	}
	return string(out)
}

func statsStressProjectIndex(projects []string, project string) int {
	for index, candidate := range projects {
		if candidate == project {
			return index
		}
	}
	return 0
}

func statsStressFixtureJSON(t *testing.T, projects []string, unitCount int) []byte {
	t.Helper()
	const (
		longTitle = "Migrate the notification delivery pipeline to the unified event contract, including retries, shelving, wake confirmation and every legacy call site that still reads the old list endpoint, without changing behavior for projects that have not enabled the train module"
		cjkTitle  = "统一通知事件契约并迁移全部旧调用点，覆盖重试、搁置与唤醒确认，不改变未启用合并列车的项目的行为"
	)
	dates := statsFixtureDates()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	at := func(minutes float64) string {
		return now.Add(-time.Duration(minutes * float64(time.Minute))).Truncate(time.Second).Format(time.RFC3339)
	}
	architects := []string{"architect-a", "architect-b", "architect-c", "architect-d"}
	engineers := make([]string, 0, 41)
	for index := 0; index < 41; index++ {
		engineers = append(engineers, fmt.Sprintf("engineer-%02d", index+1))
	}
	statuses := []string{
		"Created", "Created", "Created", "Created", "Created", "Dispatched", "Dispatched",
		"In progress", "In progress", "Returned", "Submitted", "Approved", "Boarded",
		"Unboarded", "Created", "Dispatched", "In progress", "Submitted", "Created", "Boarded",
	}
	verbs := []string{"Add", "Fix", "Refactor", "Remove", "Test", "Expose"}
	nouns := []string{"peers wake", "segment recipients", "CI history", "issue comments", "shelved changes", "train events", "session addresses"}
	areas := []string{"storage", "queries", "handlers", "schema", "integration", "metrics"}
	anomalyKinds := []string{
		"overdue", "shared-idle-prerequisite", "target-commit-unrecorded", "ref-unrecorded",
		"over-limit", "content-incorrect", "wait-overdue", "issue-state-mismatch",
		"origin-unknown", "branch-missing", "commits-after-submit", "issue-unrecorded",
	}
	reasonFor := func(index int) string {
		return fmt.Sprintf("Deferred batch %d: these units stay behind the current fixes by the user's priority decision, with unmet recorded dependencies; the owner dispatches them when priority and dependencies allow. No user action is needed.", index+1)
	}
	itemSeq := 100
	newItem := func(project, kind, status string, order int) map[string]any {
		itemSeq++
		title := fmt.Sprintf("%s %s %s", verbs[order%len(verbs)], nouns[order%len(nouns)], areas[order%len(areas)])
		if order%29 == 0 {
			title = longTitle
		} else if order%31 == 0 {
			title = cjkTitle
		}
		return map[string]any{
			"id":     itemSeq,
			"kind":   kind,
			"title":  title,
			"issue":  fmt.Sprintf("%s#%d", project, itemSeq),
			"status": status,
		}
	}
	ownerUnits := map[string][]any{}
	assigneeUnits := map[string][]any{}
	unitSeq := 0
	newUnit := func(project string, earlier []map[string]any) map[string]any {
		unitSeq++
		seq := unitSeq
		status := statuses[(seq*7+seq/5)%len(statuses)]
		queued := status == "Created" || status == "Dispatched"
		session := engineers[(seq-1)%len(engineers)]
		role := "assignee"
		if status == "Created" {
			session = architects[seq%len(architects)]
			role = "owner"
		}
		item := newItem(project, "unit", status, seq)
		blocked := make([]any, 0)
		if queued && len(earlier) > 0 && seq%4 != 0 {
			count := 1 + seq%3
			for step := 0; step < count; step++ {
				dependency := earlier[(seq+step*7)%len(earlier)]
				dependencyItem, ok := dependency["item"].(map[string]any)
				if !ok || dependencyItem == nil {
					continue
				}
				blocked = append(blocked, map[string]any{
					"kind": "dependency",
					"text": fmt.Sprintf("waiting for Unit %v to land", dependencyItem["id"]),
					"item": dependencyItem,
				})
			}
		}
		waits := make([]any, 0)
		if seq%25 == 0 {
			waits = append(waits, map[string]any{
				"project":        project,
				"id":             9000 + seq,
				"kind":           []string{"answer", "load", "conflict", "external"}[seq%4],
				"waited_session": architects[seq%len(architects)],
				"waited_item":    nil,
				"reason":         "The owner has to answer an open question about the contract before the next work item can start.",
				"started_at":     at(5 + float64(seq%300)),
				"work_item":      nil,
			})
		}
		var usual any = int64(120 + (seq*53)%3000)
		if seq%10 == 0 {
			usual = nil
		}
		entry := map[string]any{
			"project":       project,
			"item":          item,
			"session":       session,
			"session_role":  role,
			"status_at":     at(1 + float64((seq*37)%4000)),
			"usual_seconds": usual,
			"usual_count":   5 + (seq*29)%300,
			"blocked":       blocked,
			"waits":         waits,
		}
		ref := map[string]any{"project": project, "item": item}
		if role == "owner" {
			ownerUnits[session] = append(ownerUnits[session], ref)
		} else {
			assigneeUnits[session] = append(assigneeUnits[session], ref)
		}
		return entry
	}
	taskUnitsTotal := unitCount * 5 / 6
	if taskUnitsTotal < 60 {
		taskUnitsTotal = 60
	}
	if taskUnitsTotal > unitCount {
		taskUnitsTotal = unitCount
	}
	rootCount := unitCount - taskUnitsTotal
	tasks := make([]any, 0, 60)
	taskMaps := make([]map[string]any, 0, 60)
	baseTaskUnits := taskUnitsTotal / 60
	remainder := taskUnitsTotal % 60
	for index := 0; index < 60; index++ {
		project := projects[index%len(projects)]
		taskItem := newItem(project, "task", "Created", index*7+1)
		size := baseTaskUnits
		if index < remainder {
			size++
		}
		openMaps := make([]map[string]any, 0, size)
		openUnits := make([]any, 0, size)
		for unitIndex := 0; unitIndex < size; unitIndex++ {
			entry := newUnit(project, openMaps)
			openMaps = append(openMaps, entry)
			openUnits = append(openUnits, entry)
		}
		landedCount := (index * 5) % 12
		landedUnits := make([]any, 0, landedCount)
		for landedIndex := 0; landedIndex < landedCount; landedIndex++ {
			item := newItem(project, "unit", "Landed", landedIndex)
			session := engineers[(index*7+landedIndex)%len(engineers)]
			entry := map[string]any{
				"project":       project,
				"item":          item,
				"session":       session,
				"session_role":  "assignee",
				"status_at":     at(float64((index*11 + landedIndex*7) % 9000)),
				"usual_seconds": nil,
				"usual_count":   0,
				"blocked":       []any{},
				"waits":         []any{},
			}
			landedUnits = append(landedUnits, entry)
			assigneeUnits[session] = append(assigneeUnits[session], map[string]any{"project": project, "item": item})
		}
		allUnits := make([]any, 0, len(landedUnits)+len(openUnits))
		allUnits = append(allUnits, landedUnits...)
		allUnits = append(allUnits, openUnits...)
		task := map[string]any{
			"project":      project,
			"item":         taskItem,
			"owner":        architects[index%len(architects)],
			"summary":      fmt.Sprintf("%d units", len(allUnits)),
			"waits":        []any{},
			"units":        openUnits,
			"total_units":  len(allUnits),
			"landed_units": landedCount,
			"all_units":    allUnits,
		}
		tasks = append(tasks, task)
		taskMaps = append(taskMaps, task)
	}
	rootUnits := make([]any, 0, rootCount)
	rootEarlier := make([]map[string]any, 0, rootCount)
	for index := 0; index < rootCount; index++ {
		entry := newUnit(projects[index%len(projects)], rootEarlier)
		rootUnits = append(rootUnits, entry)
		rootEarlier = append(rootEarlier, entry)
	}
	waiting := make([]any, 0, 12)
	for index := 0; index < 12; index++ {
		project := projects[index%len(projects)]
		task := taskMaps[index%len(taskMaps)]
		item := task["item"]
		if units, ok := task["units"].([]any); ok && len(units) > 0 {
			if unit, ok := units[0].(map[string]any); ok {
				item = unit["item"]
			}
		}
		question := fmt.Sprintf("Question %d: may the container service be redeployed from main now?", index+1)
		if index%4 == 0 {
			question = longTitle + "?"
		}
		contextText := "The service on main carries three landed fixes. Two units are still on the merge train and one of them changes the schema, so a redeploy now needs a second one after it lands. "
		if index%3 == 0 {
			contextText = strings.Repeat(contextText, 4)
		}
		waiting = append(waiting, map[string]any{
			"project":        project,
			"id":             index + 1,
			"kind":           []string{"blocker", "decision", "decision"}[index%3],
			"question":       question,
			"context":        contextText,
			"options":        []any{"Redeploy now", "Wait for the train to drain", "Redeploy tonight"},
			"recommendation": "Wait for the train to drain; it is about forty minutes.",
			"raised_by":      architects[index%len(architects)],
			"raised_at":      at(20 + float64(index*95)),
			"item":           item,
		})
	}
	anomalies := make([]any, 0, 400)
	for index := 0; index < 400; index++ {
		kind := anomalyKinds[(index*index+index*7)%len(anomalyKinds)]
		project := projects[(index*3)%len(projects)]
		recipients := make([]any, 0)
		if index%13 != 0 {
			recipients = append(recipients, architects[index%len(architects)])
		}
		anomalies = append(anomalies, map[string]any{
			"project":    project,
			"id":         index + 1,
			"kind":       kind,
			"item":       nil,
			"text":       fmt.Sprintf("Unit %d matches %s: the expected event was not recorded within the time limit set by the project rules.", 200+index, kind),
			"since":      at(float64((index * 97) % 6000)),
			"recipients": recipients,
		})
	}
	byKind := make([]any, 0, len(anomalyKinds))
	for index, kind := range anomalyKinds {
		byKind = append(byKind, map[string]any{
			"kind":      kind,
			"raised":    4000 - index*310,
			"cleared":   600 - index*40,
			"dismissed": 3200 - index*260,
			"recurring": 2500 - index*200,
		})
	}
	windowSummary := func(scale int) map[string]any {
		scaledKinds := make([]any, 0, len(byKind))
		for _, rawEntry := range byKind {
			entry := rawEntry.(map[string]any)
			scaledKinds = append(scaledKinds, map[string]any{
				"kind":      entry["kind"],
				"raised":    entry["raised"].(int) * scale,
				"cleared":   entry["cleared"].(int) * scale,
				"dismissed": entry["dismissed"].(int) * scale,
				"recurring": entry["recurring"].(int) * scale,
			})
		}
		topReasons := make([]any, 0, 5)
		for index := 0; index < 5; index++ {
			topReasons = append(topReasons, map[string]any{
				"reason":    reasonFor(index),
				"dismissed": 900 - index*120,
				"kinds":     []any{anomalyKinds[index]},
			})
		}
		return map[string]any{
			"raised":              21000 * scale,
			"cleared":             3400 * scale,
			"dismissed":           16800 * scale,
			"recurring":           12000 * scale,
			"by_kind":             scaledKinds,
			"top_dismiss_reasons": topReasons,
		}
	}
	improvementSignals := make([]any, 0, 300)
	for index := 0; index < 300; index++ {
		improvementSignals = append(improvementSignals, map[string]any{
			"reason":    reasonFor(index),
			"dismissed": 600 - index,
			"kinds":     []any{anomalyKinds[index%len(anomalyKinds)], anomalyKinds[(index+3)%len(anomalyKinds)]},
			"last_at":   at(float64(index * 40)),
		})
	}
	activeDetails := make([]any, 0, 400)
	for index := 0; index < 400; index++ {
		relatedReason := ""
		relatedCount := 0
		if index%4 == 0 {
			relatedReason = reasonFor(index % 40)
			relatedCount = 3
		}
		activeDetails = append(activeDetails, map[string]any{
			"id":                     index + 1,
			"recurrence":             index % 6,
			"related_dismiss_reason": relatedReason,
			"related_dismiss_count":  relatedCount,
			"improvement_reason":     "",
			"improvement_dismissed":  0,
		})
	}
	anomalySummary := map[string]any{
		"active":              len(anomalies),
		"windows":             map[string]any{"7d": windowSummary(1), "30d": windowSummary(3)},
		"improvement_signals": improvementSignals,
		"active_details":      activeDetails,
	}
	decisions := make([]any, 0, 6000)
	for index := 0; index < 6000; index++ {
		category := "anomaly_dismissal"
		if index%20 == 0 {
			category = "user"
		} else if index%20 < 3 {
			category = "agent"
		}
		source := "session"
		if category == "user" {
			source = "user"
		}
		question := fmt.Sprintf("Decision %d: which contract version applies to the wake confirmation?", index+1)
		if category == "anomaly_dismissal" {
			question = fmt.Sprintf("Dismiss anomaly %d?", index%400+1)
		} else if index%7 == 0 {
			question = fmt.Sprintf("Decision %d: %s?", index+1, longTitle)
		}
		choice := "Implement everything else to the integer contract and treat zero as omission until the upstream change lands."
		reason := "It keeps the existing call sites working while the new contract lands."
		undo := ""
		switch category {
		case "anomaly_dismissal":
			choice = "Dismiss"
			reason = reasonFor((index / 14) % 40)
		case "agent":
			undo = "Revert the unit."
		}
		decidedAt := at(5 + float64(index)*1.6)
		if category == "anomaly_dismissal" {
			decidedAt = at(float64(10 + (index/14)*9))
		}
		var correctedAt any = nil
		if index%240 == 0 {
			correctedAt = at(3)
		}
		dismissIDs := make([]any, 0)
		if category == "anomaly_dismissal" {
			dismissIDs = append(dismissIDs, index%400+1)
		}
		decisions = append(decisions, map[string]any{
			"project":             projects[index%len(projects)],
			"id":                  index + 1,
			"source":              source,
			"question":            question,
			"options":             []any{"Option A", "Option B"},
			"choice":              choice,
			"reason":              reason,
			"undo":                undo,
			"by":                  architects[index%len(architects)],
			"at":                  decidedAt,
			"corrected_at":        correctedAt,
			"item":                nil,
			"category":            category,
			"dismiss_anomaly_ids": dismissIDs,
		})
	}
	finished := make([]any, 0, 5000)
	for index := 0; index < 5000; index++ {
		project := projects[index%len(projects)]
		kind := "unit"
		status := "Landed"
		if index%40 == 0 {
			kind = "task"
			status = "Completed"
		} else if index%55 == 0 {
			status = "Withdrawn"
		}
		item := newItem(project, kind, status, index)
		var task any = nil
		if kind != "task" {
			task = taskMaps[index%len(taskMaps)]["item"]
		}
		finished = append(finished, map[string]any{
			"project":  project,
			"item":     item,
			"ended_at": at(3 + float64(index)*2),
			"task":     task,
		})
	}
	allSessions := append(append([]string{}, architects...), engineers...)
	sessions := make([]any, 0, len(allSessions))
	for index, rawName := range allSessions {
		displayName := rawName
		if index == 7 {
			displayName = "engineer-with-an-unusually-long-session-name-for-the-nightly-migration-rehearsal"
		}
		owner := append([]any{}, ownerUnits[rawName]...)
		assignee := append([]any{}, assigneeUnits[rawName]...)
		waitList := make([]any, 0)
		if index%9 == 5 {
			waitList = append(waitList, map[string]any{
				"project":        projects[0],
				"id":             9500 + index,
				"kind":           "answer",
				"waited_session": architects[0],
				"waited_item":    nil,
				"reason":         "Is the CSV export in scope for this task?",
				"started_at":     at(18 + float64(index)),
				"work_item":      nil,
			})
		}
		noTelemetry := index%15 == 4
		var lastReceived any = at(float64((index * 7) % 3))
		if noTelemetry {
			lastReceived = nil
		}
		wake := "peers"
		if index%11 == 0 {
			wake = "ineffective"
		}
		sessions = append(sessions, map[string]any{
			"name":                  displayName,
			"owner_units":           owner,
			"assignee_units":        assignee,
			"waits":                 waitList,
			"last_recorded":         at(float64((index * 13) % 40)),
			"registered_at":         at(600 + float64(index*30)),
			"last_received":         lastReceived,
			"no_telemetry_received": noTelemetry,
			"last_queried_at":       at(float64((index * 5) % 10)),
			"wake":                  wake,
			"unread":                0,
			"oldest_unread_at":      nil,
			"oldest_unoffered_at":   nil,
		})
	}
	shelved := make([]any, 0, 6)
	for index := 0; index < 6; index++ {
		shelved = append(shelved, map[string]any{
			"source":          "github",
			"sequence":        88100 + index,
			"failures":        3 + index,
			"last_error":      "project not found for repository id 99817",
			"first_failed_at": at(float64(900 - index*10)),
			"last_failed_at":  at(float64(40 + index)),
		})
	}
	phaseDefs := []struct {
		kind, from, fromLabel, to, toLabel string
		median                             int64
		count                              int
	}{
		{"unit", "created", "Created", "dispatched", "Dispatched", 293, 3150},
		{"unit", "dispatched", "Dispatched", "started", "In progress", 29, 3151},
		{"unit", "started", "In progress", "submitted", "Submitted", 2234, 5278},
		{"unit", "submitted", "Submitted", "approved", "Approved", 115, 4194},
		{"unit", "submitted", "Submitted", "returned", "Returned", 277, 1084},
		{"unit", "returned", "Returned", "started", "In progress", 14, 1091},
		{"unit", "approved", "Approved", "boarded", "Boarded", 55, 3168},
		{"unit", "approved", "Approved", "started", "In progress", 1646, 423},
		{"unit", "boarded", "Boarded", "landed", "Landed", 589, 3148},
		{"unit", "boarded", "Boarded", "unboarded", "Unboarded", 649, 549},
		{"unit", "unboarded", "Unboarded", "boarded", "Boarded", 138, 529},
		{"unit", "unboarded", "Unboarded", "returned", "Returned", 71, 107},
		{"work-item", "created", "Created", "started", "In progress", 722, 10485},
		{"work-item", "started", "In progress", "completed", "Completed", 319, 10490},
		{"work-item", "completed", "Completed", "reopened", "Reopened", 511, 206},
		{"task", "created", "Created", "completed", "Completed", 1432800, 320},
	}
	entries := make([]any, 0, len(projects))
	for pIndex, project := range projects {
		scale := 40 * (pIndex + 1)
		phases := make([]any, 0, len(phaseDefs))
		for _, definition := range phaseDefs {
			trend := make([]any, 0, len(dates))
			for dayIndex, date := range dates {
				trend = append(trend, map[string]any{
					"date":           date,
					"median_seconds": definition.median * int64(60+(dayIndex*7)%40) / 100,
					"count":          20 + (dayIndex%9)*11,
				})
			}
			phases = append(phases, map[string]any{
				"kind":           definition.kind,
				"name":           definition.from + ".." + definition.to,
				"from":           definition.from,
				"from_label":     definition.fromLabel,
				"to":             definition.to,
				"to_label":       definition.toLabel,
				"median_seconds": definition.median,
				"count":          definition.count,
				"trend":          trend,
			})
		}
		outcomesTrend := make([]any, 0, len(dates))
		returnedTrend := make([]any, 0, len(dates))
		ciTrend := make([]any, 0, len(dates))
		tokensTrend := make([]any, 0, len(dates))
		var unitsLanded, unitsCompleted, workItemsCompleted, tasksCompleted int64
		var returnedTotal int64
		var tokenSum, tokenInput, tokenOutput, tokenCacheRead, tokenCacheCreation int64
		for dayIndex, date := range dates {
			landed := int64(scale * (1 + dayIndex%7))
			completed := int64(dayIndex % 5)
			workItems := int64(scale * 3 * (1 + dayIndex%4))
			tasks := int64(dayIndex % 4)
			unitsLanded += landed
			unitsCompleted += completed
			workItemsCompleted += workItems
			tasksCompleted += tasks
			outcomesTrend = append(outcomesTrend, map[string]any{
				"date":                 date,
				"units_landed":         landed,
				"units_completed":      completed,
				"work_items_completed": workItems,
				"tasks_completed":      tasks,
			})
			returned := int64(scale * (1 + dayIndex%3))
			returnedTotal += returned
			returnedTrend = append(returnedTrend, map[string]any{"date": date, "count": returned})
			ciTrend = append(ciTrend, map[string]any{
				"date":           date,
				"median_seconds": int64(700 + (dayIndex%5)*60),
				"count":          150 + dayIndex,
			})
			input := int64(900000000) * int64(pIndex+1) * int64(12+dayIndex%5)
			output := input / 5
			cacheRead := input * 14
			cacheCreation := int64(0)
			sum := input + output + cacheRead + cacheCreation
			tokenSum += sum
			tokenInput += input
			tokenOutput += output
			tokenCacheRead += cacheRead
			tokenCacheCreation += cacheCreation
			tokensTrend = append(tokensTrend, map[string]any{
				"date":           date,
				"sum":            sum,
				"input":          input,
				"output":         output,
				"cache_read":     cacheRead,
				"cache_creation": cacheCreation,
			})
		}
		entries = append(entries, map[string]any{
			"project": project,
			"outcomes": map[string]any{
				"units_landed":         unitsLanded,
				"units_completed":      unitsCompleted,
				"work_items_completed": workItemsCompleted,
				"tasks_completed":      tasksCompleted,
				"trend":                outcomesTrend,
			},
			"returned": map[string]any{"count": returnedTotal, "trend": returnedTrend},
			"ci":       map[string]any{"median_seconds": int64(742), "count": 5120, "trend": ciTrend},
			"tokens": map[string]any{
				"sum":            tokenSum,
				"input":          tokenInput,
				"output":         tokenOutput,
				"cache_read":     tokenCacheRead,
				"cache_creation": tokenCacheCreation,
				"attribution": map[string]any{
					"attributed":         tokenSum / 2,
					"main_sessions":      tokenSum / 4,
					"unlinked_subagents": tokenSum - tokenSum/2 - tokenSum/4,
				},
				"trend": tokensTrend,
			},
			"reported_content": map[string]any{
				"required":   245300 + pIndex,
				"missing":    212,
				"mismatched": 44,
				"corrected":  2210,
			},
			"phases": phases,
		})
	}
	raw := map[string]any{
		"now":             "2026-12-20T12:00:00Z",
		"projects":        projects,
		"waiting":         waiting,
		"active":          map[string]any{"tasks": tasks, "units": rootUnits},
		"anomalies":       anomalies,
		"anomaly_summary": anomalySummary,
		"stats":           entries,
		"finished":        finished,
		"decisions":       decisions,
		"sessions":        sessions,
		"shelved_changes": shelved,
	}
	body, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshalling Stress Stats fixture: %v", err)
	}
	return body
}

func statsStressWriteJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(value)
}

func newStatsStressServer(t *testing.T, targetBase string, payload []byte, projects []string) *httptest.Server {
	t.Helper()
	target, err := url.Parse(targetBase)
	if err != nil {
		t.Fatalf("parsing Stats stress target %q: %v", targetBase, err)
	}
	reverse := &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(target)
			request.Out.Host = target.Host
		},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		switch {
		case r.URL.Path == "/api/v1/dashboard":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write(payload)
		case r.URL.Path == "/api/v1/observe/trains":
			project := r.URL.Query().Get("project")
			pIndex := statsStressProjectIndex(projects, project)
			names := statsStressTargets(projects, project)
			targets := make([]any, 0, len(names))
			for targetIndex, name := range names {
				phase := "idle"
				openSegments := 0
				failedSegments := 0
				if targetIndex == 0 {
					phase = "running"
					openSegments = 14
					failedSegments = 2
				} else if pIndex == 3 && targetIndex == 1 {
					phase = "failed"
					failedSegments = 1
				}
				targets = append(targets, map[string]any{
					"target":          name,
					"source":          "configured",
					"phase":           phase,
					"cursor":          100 + pIndex,
					"head":            statsStressHash(pIndex*10 + targetIndex),
					"next_base":       statsStressHash(pIndex*10 + targetIndex + 1),
					"open_segments":   openSegments,
					"failed_segments": failedSegments,
					"broken":          pIndex == 5 && targetIndex == 2,
					"paused":          pIndex == 6 && targetIndex == 1,
					"observed_at":     "2026-12-20T11:59:00Z",
				})
			}
			statsStressWriteJSON(w, map[string]any{
				"schema":  "devflow.observe.fleet/v1",
				"targets": targets,
			})
		case strings.HasPrefix(r.URL.Path, "/api/v1/observe/trains/"):
			segment := strings.TrimPrefix(r.URL.Path, "/api/v1/observe/trains/")
			name := strings.ReplaceAll(segment, "~", "/")
			segments := make([]any, 0, 14)
			for index := 0; index < 14; index++ {
				state := "queued"
				phase := "queued"
				switch index {
				case 0:
					state = "checking"
					phase = "checking"
				case 3, 9:
					state = "failed"
				}
				blocker := map[string]any{
					"reason": "waiting_for_predecessor",
					"detail": fmt.Sprintf("waits for segment %d", 949+index),
				}
				if index == 0 {
					blocker = map[string]any{
						"reason": "waiting_for_check",
						"detail": "5 required checks pending: go-test-l2, go-test-scenarios, go-test-ledger, go-test-services, check",
					}
				}
				var failure any = nil
				if index == 3 || index == 9 {
					failure = "check go-test-scenarios failed: 3 scenarios, see the run for details"
				}
				segments = append(segments, map[string]any{
					"id":           950 + index,
					"position":     index + 1,
					"kind":         "segment",
					"state":        state,
					"phase":        phase,
					"tag":          fmt.Sprintf("#%d", 4100+index),
					"requested_by": fmt.Sprintf("engineer-%02d", index%41+1),
					"age_seconds":  300 + index*420,
					"blocker":      blocker,
					"failure":      failure,
				})
			}
			statsStressWriteJSON(w, map[string]any{
				"schema":      "devflow.observe.train/v1",
				"target":      name,
				"cursor":      101,
				"observed_at": "2026-12-20T11:59:30Z",
				"head":        statsStressHash(1),
				"next_base":   statsStressHash(2),
				"phase":       "running",
				"segments":    segments,
				"breakage":    nil,
				"paused":      nil,
				"resources":   []any{},
			})
		case r.URL.Path == "/api/v1/observe/report":
			landed := make([]any, 0, 40)
			base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
			for index := 0; index < 40; index++ {
				landed = append(landed, map[string]any{
					"segment_id":       900 - index,
					"tag":              fmt.Sprintf("#%d", 4000-index),
					"base":             statsStressHash(index),
					"head":             statsStressHash(index + 1),
					"landed_at":        base.Add(-time.Duration(8+index*17) * time.Minute).Format(time.RFC3339),
					"duration_seconds": 500 + (index%7)*90,
				})
			}
			statsStressWriteJSON(w, map[string]any{
				"schema":  "devflow.observe.report/v1",
				"from":    "2026-12-19T12:00:00Z",
				"to":      "2026-12-20T12:00:00Z",
				"targets": []any{map[string]any{"target": "main", "landed": landed}},
				"total":   map[string]any{"landed": len(landed)},
				"errors":  []any{},
			})
		default:
			reverse.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func statsOpenPreviewPage(t *testing.T, base, location, language string, width, height int, initSources ...string) (context.Context, *redesignNetLog) {
	t.Helper()
	initial := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ctx := browser.New(t, browser.WithManualTimers())
	actions := []chromedp.Action[chromedp.Void]{
		chromedp.EmulateViewport(int64(width), int64(height)),
		statsInstallClock(initial),
		redesignLanguageScript(language),
		statsSetTimezone(t, "UTC"),
	}
	if err := chromedp.Do(ctx, actions...); err != nil {
		t.Fatalf("installing Stats preview browser setup: %v", err)
	}
	for _, source := range initSources {
		redesignAddInitScript(t, ctx, source)
	}
	redesignAddInitScript(t, ctx, redesignIntegrationInitSource)
	log := redesignListenNetwork(t, ctx)
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+location)); err != nil {
		t.Fatalf("opening Stats preview page: %v", err)
	}
	return ctx, log
}

func statsAssertTrainDetailCount(t *testing.T, log *redesignNetLog, base string, want int) {
	t.Helper()
	prefix := base + "/api/v1/observe/trains/"
	count := 0
	for _, request := range log.snapshot() {
		if strings.HasPrefix(request.URL, prefix) && request.Status == http.StatusOK {
			count++
		}
	}
	if count != want {
		t.Errorf("train detail responses = %d, want %d: TrainView is requested only in Work's Board layout", count, want)
	}
}

type statsBuildCounts struct {
	Blocks   int `json:"blocks"`
	Builds   int `json:"builds"`
	Added    int `json:"added"`
	Removed  int `json:"removed"`
	Elements int `json:"elements"`
}

// statsInstallBuildCounter counts the calls of the Stats view's blocks and
// the builds of its block, by wrapping the registry entry the kernel renders,
// and the elements added to and removed from the page content.
func statsInstallBuildCounter(t *testing.T, ctx context.Context) {
	t.Helper()
	if !redesignEval[bool](t, ctx, `(async () => {
		const views = await import("/redesign/views.js");
		const entry = views.VIEWS.find((view) => view.key === "stats");
		const content = document.getElementById("content");
		if (!entry || !content) return false;
		const counts = { blocks: 0, builds: 0, added: 0, removed: 0 };
		const blocks = entry.blocks;
		entry.blocks = function (...args) {
			counts.blocks += 1;
			return blocks.apply(this, args).map((block) => ({
				...block,
				build() {
					counts.builds += 1;
					return block.build();
				},
			}));
		};
		const elements = (nodes) => Array.from(nodes)
			.reduce((sum, node) => sum + (node.nodeType === 1 ? 1 + node.querySelectorAll("*").length : 0), 0);
		const take = (records) => {
			for (const record of records) {
				counts.added += elements(record.addedNodes);
				counts.removed += elements(record.removedNodes);
			}
		};
		const observer = new MutationObserver(take);
		observer.observe(content, { childList: true, subtree: true });
		window.__statsBuildCounts = () => {
			take(observer.takeRecords());
			const view = content.querySelector(".stats-view");
			const result = { ...counts, elements: view ? view.querySelectorAll("*").length : 0 };
			counts.blocks = 0;
			counts.builds = 0;
			counts.added = 0;
			counts.removed = 0;
			return result;
		};
		return true;
	})()`) {
		t.Fatal("the Stats build counter could not be installed")
	}
}

// statsTakeBuildCounts returns the counts since the last call and starts new ones.
func statsTakeBuildCounts(t *testing.T, ctx context.Context) statsBuildCounts {
	t.Helper()
	return redesignEval[statsBuildCounts](t, ctx, `window.__statsBuildCounts()`)
}

// statsOpenStressPage serves the stress data to the real page and waits for
// the first refresh round and its observe requests to settle.
func statsOpenStressPage(t *testing.T, language string, width int, initSources ...string) (context.Context, *redesignNetLog, string, []string) {
	t.Helper()
	projects := statsStressProjects()
	payload := statsStressFixtureJSON(t, projects, 1900)
	harness := redesignHarness(t, projects...)
	server := newStatsStressServer(t, harness.URL(), payload, projects)
	ctx, log := statsOpenPreviewPage(t, server.URL, "/?view=stats", language, width, 900, initSources...)
	redesignWait(t, ctx, 10*time.Second, "Stress Stats compare table", `document.querySelectorAll(".stats-projects tbody tr").length === 8`)
	statsChooseWindow(t, ctx, 30)
	redesignWait(t, ctx, 10*time.Second, "Stress Stats loaded", `(() => {
		const panel = document.querySelector(".stats-project");
		return Boolean(panel && document.querySelectorAll(".stat-chart").length >= 8);
	})()`)
	statsWaitDashboard(t, log, server.URL, "", 1, http.StatusOK, 10*time.Second)
	statsWaitObserveRound(t, log, projects, 1, 10*time.Second)
	log.waitIdle(t, 10*time.Second, "initial Stress Stats requests")
	statsAssertTrainDetailCount(t, log, server.URL, 0)
	redesignSettleFrames(t, ctx)
	return ctx, log, server.URL, projects
}

// statsStressRounds advances the page clock through 16 seconds, waits for each
// 5-second refresh round to settle and then calls each with the round number.
func statsStressRounds(t *testing.T, ctx context.Context, log *redesignNetLog, base string, projects []string, each func(round int)) {
	t.Helper()
	at := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	round := 1
	for step := 1; step <= 16; step++ {
		statsAdvanceClock(t, ctx, &at, time.Second)
		if step%5 != 0 {
			continue
		}
		round++
		statsWaitDashboard(t, log, base, "", round, http.StatusOK, 10*time.Second)
		statsWaitObserveRound(t, log, projects, round, 10*time.Second)
		log.waitIdle(t, 10*time.Second, fmt.Sprintf("Stress Stats round %d requests", round))
		statsAssertTrainDetailCount(t, log, base, 0)
		redesignSettleFrames(t, ctx)
		if each != nil {
			each(round)
		}
	}
	redesignSettleFrames(t, ctx)
}

type statsStressDrawn struct {
	CompareRows  int   `json:"compareRows"`
	PhaseRows    int   `json:"phaseRows"`
	Charts       int   `json:"charts"`
	DailyPoints  []int `json:"dailyPoints"`
	MeterRows    int   `json:"meterRows"`
	Sparklines   int   `json:"sparklines"`
	OpenDisclose int   `json:"openDisclose"`
}

func statsRunStress(t *testing.T) {
	ctx, log, base, projects := statsOpenStressPage(t, "en-US", 1440)
	statsInstallBuildCounter(t, ctx)

	drawn := redesignEval[statsStressDrawn](t, ctx, `(() => ({
		compareRows: document.querySelectorAll(".stats-projects tbody tr").length,
		phaseRows: document.querySelectorAll(".stats-cycle-time details.phase-row").length,
		charts: document.querySelectorAll(".stats-project .stat-chart").length,
		dailyPoints: Array.from(document.querySelectorAll(".stats-project .stat-chart svg.chart-svg"))
			.map((svg) => svg.querySelectorAll("rect.chart-hit[data-point]").length),
		meterRows: document.querySelectorAll(".stats-tokens .meter-row").length,
		sparklines: document.querySelectorAll(".stats-view svg.spark").length,
		openDisclose: document.querySelectorAll(".stats-view details[open]").length,
	}))()`)
	wantPoints := []int{30, 30, 30, 30, 30, 30, 30}
	if drawn.CompareRows != 8 || drawn.PhaseRows != 16 || drawn.Charts != 8 || drawn.MeterRows != 4 ||
		drawn.Sparklines != 8*3+6+16 || drawn.OpenDisclose != 0 || fmt.Sprint(drawn.DailyPoints) != fmt.Sprint(wantPoints) {
		t.Errorf("Stats stress drawing = %+v, want 8 compare rows, 16 phase rows, 8 charts with 30 days on each daily chart, 4 token class rows, 46 sparklines, nothing open", drawn)
	}

	initial := statsTakeBuildCounts(t, ctx)
	t.Logf("Stats stress view after the first round: %d elements", initial.Elements)
	if initial.Elements > 2000 {
		t.Errorf("Stats stress view has %d elements, want at most 2000", initial.Elements)
	}

	rounds := 0
	statsStressRounds(t, ctx, log, base, projects, func(round int) {
		rounds++
		counts := statsTakeBuildCounts(t, ctx)
		t.Logf("Stats stress round %d: %d builds, %d elements added, %d removed", round, counts.Builds, counts.Added, counts.Removed)
		if counts.Builds > 1 {
			t.Errorf("Stats stress round %d built the view %d times, want at most once", round, counts.Builds)
		}
	})
	if rounds != 3 {
		t.Errorf("Stats stress ran %d refresh rounds in 16 seconds, want 3", rounds)
	}
	redesignAssertClean(t, ctx)
}
