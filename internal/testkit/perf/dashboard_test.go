//go:build perf

package perf

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	dashboardLimit          = 200 * time.Millisecond
	dashboardStatsSpan      = 30 * 24 * time.Hour
	dashboardDecisionWindow = 7 * 24 * time.Hour

	dashboardProjects             = 4
	dashboardSessions             = 10
	dashboardOpenItems            = 600
	dashboardOpenItemsFirst       = 300
	dashboardPendings             = 50
	dashboardDecisions            = 500
	dashboardDecisionsFirst       = 12
	dashboardRecentDecisions      = 409
	dashboardRecentDecisionsFirst = 9
	dashboardActiveTasks          = 30
	dashboardActiveUnits          = 180
	dashboardActiveTasksFirst     = 15
	dashboardActiveUnitsFirst     = 90
	dashboardStatDays             = 31
	dashboardTokenMetrics         = 2000
	dashboardRecentTokens         = 1812
	dashboardRecentMetrics        = 65042
	dashboardRecentReturned       = 1198
)

type dashboardData struct {
	Now       string               `json:"now"`
	Projects  []string             `json:"projects"`
	Waiting   []json.RawMessage    `json:"waiting"`
	Active    dashboardActiveView  `json:"active"`
	Anomalies []json.RawMessage    `json:"anomalies"`
	Stats     []dashboardStatsView `json:"stats"`
	Finished  []json.RawMessage    `json:"finished"`
	Decisions []json.RawMessage    `json:"decisions"`
	Sessions  []json.RawMessage    `json:"sessions"`
}

type dashboardActiveView struct {
	Tasks []dashboardTaskView `json:"tasks"`
	Units []json.RawMessage   `json:"units"`
}

type dashboardTaskView struct {
	Units []json.RawMessage `json:"units"`
}

type dashboardStatsView struct {
	Project  string            `json:"project"`
	Phases   []json.RawMessage `json:"phases"`
	Returned struct {
		Count int               `json:"count"`
		Trend []json.RawMessage `json:"trend"`
	} `json:"returned"`
	CI struct {
		MedianSeconds *int64            `json:"median_seconds"`
		Count         int               `json:"count"`
		Trend         []json.RawMessage `json:"trend"`
	} `json:"ci"`
	Tokens struct {
		Sum   int64             `json:"sum"`
		Trend []json.RawMessage `json:"trend"`
	} `json:"tokens"`
}

type dashboardLedgerCounts struct {
	recentReturned map[string]int
	recentTokens   map[string]int64
}

// TestDashboard measures GET /api/v1/dashboard on the full ledger for all
// projects and for the largest project. The ledger has 4 projects, 10
// sessions, 600 open items (300 in the largest project), 50 unresolved pending
// items, 500 decisions (12 in the largest project), 2000 token metrics, and
// 65042 metrics, 1812 token metrics and 1198 returned events in the last
// thirty days. The decisions block lists the last seven days: 409 decisions in
// all and 9 in the largest project.
func TestDashboard(t *testing.T) {
	t.Logf("perf: machine: %d CPUs, %s/%s", runtime.NumCPU(), runtime.GOOS, runtime.GOARCH)
	book := Build(t, Full)
	checkFullBook(t, book)
	counts := checkDashboardLedger(t, book)

	client := &http.Client{Timeout: 30 * time.Second}
	base := book.H.URL() + "/api/v1/dashboard"
	largest := book.Projects[0]
	cases := []struct {
		name   string
		target string
		check  func(*testing.T, dashboardData)
	}{
		{
			name:   "all projects",
			target: base,
			check: func(t *testing.T, data dashboardData) {
				checkDashboardAllResponse(t, data, counts)
			},
		},
		{
			name:   "project " + largest,
			target: base + "?project=" + url.QueryEscape(largest),
			check: func(t *testing.T, data dashboardData) {
				checkDashboardProjectResponse(t, data, largest)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, size := fetchDashboard(t, client, tc.target)
			tc.check(t, data)
			t.Logf("perf: dashboard %s response: %d bytes", tc.name, size)
			Measure(t, "dashboard "+tc.name, dashboardLimit, func() error {
				return requestDashboard(client, tc.target)
			})
		})
	}
}

func checkDashboardLedger(t *testing.T, book *Book) dashboardLedgerCounts {
	t.Helper()
	tx := book.H.DB()
	led := testkit.Resolve[ledger.Service](book.H)
	ext := testkit.Resolve[external.Service](book.H)
	sess := testkit.Resolve[session.Service](book.H)

	projects, err := ext.List(tx)
	if err != nil {
		t.Fatalf("perf: listing projects: %v", err)
	}
	if len(projects) != dashboardProjects {
		t.Fatalf("perf: registered projects = %d, want %d", len(projects), dashboardProjects)
	}
	byName := make(map[string]external.Project, len(projects))
	for _, project := range projects {
		byName[project.Name] = project
	}
	firstID := byName[book.Projects[0]].ID
	lastID := byName[book.Projects[len(book.Projects)-1]].ID

	registered, err := sess.All(tx)
	if err != nil {
		t.Fatalf("perf: listing sessions: %v", err)
	}
	if len(registered) != dashboardSessions {
		t.Fatalf("perf: registered sessions = %d, want %d", len(registered), dashboardSessions)
	}

	open := false
	openItems, err := led.List(tx, ledger.Filter{Ended: &open})
	if err != nil {
		t.Fatalf("perf: listing open items: %v", err)
	}
	if len(openItems) != dashboardOpenItems {
		t.Fatalf("perf: open items = %d, want %d", len(openItems), dashboardOpenItems)
	}
	openFirst := 0
	for _, item := range openItems {
		if item.Project == firstID {
			openFirst++
		}
	}
	if openFirst != dashboardOpenItemsFirst {
		t.Fatalf("perf: largest project has %d open items, want %d", openFirst, dashboardOpenItemsFirst)
	}

	pendings, err := led.Pendings(tx, ledger.Filter{Unresolved: true})
	if err != nil {
		t.Fatalf("perf: listing unresolved pending items: %v", err)
	}
	if len(pendings) != dashboardPendings {
		t.Fatalf("perf: unresolved pending items = %d, want %d", len(pendings), dashboardPendings)
	}
	pendingsFirst, pendingsLast := 0, 0
	for _, pending := range pendings {
		switch pending.Project {
		case firstID:
			pendingsFirst++
		case lastID:
			pendingsLast++
		}
	}
	if pendingsFirst != 0 || pendingsLast != dashboardPendings {
		t.Fatalf("perf: unresolved pending items in largest project = %d, last project = %d; want 0, %d",
			pendingsFirst, pendingsLast, dashboardPendings)
	}

	decisions, err := led.Decisions(tx, ledger.Filter{})
	if err != nil {
		t.Fatalf("perf: listing decisions: %v", err)
	}
	if len(decisions) != dashboardDecisions {
		t.Fatalf("perf: decisions = %d, want %d", len(decisions), dashboardDecisions)
	}
	cutoff := book.H.Clock().Now().Add(-dashboardStatsSpan)
	recentDecisions, err := led.Decisions(tx, ledger.Filter{Since: cutoff})
	if err != nil {
		t.Fatalf("perf: listing recent decisions: %v", err)
	}
	if len(recentDecisions) != dashboardDecisions {
		t.Fatalf("perf: decisions in the last thirty days = %d, want %d", len(recentDecisions), dashboardDecisions)
	}
	recentDecisionsFirst := 0
	for _, decision := range recentDecisions {
		if decision.Project == firstID {
			recentDecisionsFirst++
		}
	}
	if recentDecisionsFirst != dashboardDecisionsFirst {
		t.Fatalf("perf: largest project has %d decisions in the last thirty days, want %d",
			recentDecisionsFirst, dashboardDecisionsFirst)
	}
	decisionCutoff := book.H.Clock().Now().Add(-dashboardDecisionWindow)
	visibleDecisions, err := led.Decisions(tx, ledger.Filter{Since: decisionCutoff})
	if err != nil {
		t.Fatalf("perf: listing decisions in the dashboard window: %v", err)
	}
	if len(visibleDecisions) != dashboardRecentDecisions {
		t.Fatalf("perf: decisions in the last seven days = %d, want %d",
			len(visibleDecisions), dashboardRecentDecisions)
	}
	visibleDecisionsFirst := 0
	for _, decision := range visibleDecisions {
		if decision.Project == firstID {
			visibleDecisionsFirst++
		}
	}
	if visibleDecisionsFirst != dashboardRecentDecisionsFirst {
		t.Fatalf("perf: largest project has %d decisions in the last seven days, want %d",
			visibleDecisionsFirst, dashboardRecentDecisionsFirst)
	}

	allTokens, err := led.Metrics(tx, ledger.Filter{MetricName: "tokens"})
	if err != nil {
		t.Fatalf("perf: listing token metrics: %v", err)
	}
	if len(allTokens) != dashboardTokenMetrics {
		t.Fatalf("perf: token metrics = %d, want %d", len(allTokens), dashboardTokenMetrics)
	}
	recentMetrics, err := led.Metrics(tx, ledger.Filter{Since: cutoff})
	if err != nil {
		t.Fatalf("perf: listing recent metrics: %v", err)
	}
	if len(recentMetrics) != dashboardRecentMetrics {
		t.Fatalf("perf: metrics in the last thirty days = %d, want %d", len(recentMetrics), dashboardRecentMetrics)
	}

	counts := dashboardLedgerCounts{
		recentReturned: make(map[string]int, len(projects)),
		recentTokens:   make(map[string]int64, len(projects)),
	}
	recentTokensCount := 0
	recentReturnedTotal := 0
	for _, project := range projects {
		tokens, tokenErr := led.Metrics(tx, ledger.Filter{
			Project:    project.ID,
			Since:      cutoff,
			MetricName: "tokens",
		})
		if tokenErr != nil {
			t.Fatalf("perf: listing recent token metrics of %q: %v", project.Name, tokenErr)
		}
		recentTokensCount += len(tokens)
		if len(tokens) == 0 {
			t.Fatalf("perf: project %q has no token metrics in the last thirty days", project.Name)
		}
		var sum int64
		for _, metric := range tokens {
			sum += int64(metric.Value)
		}
		counts.recentTokens[project.Name] = sum

		returned, returnedErr := led.EventsSince(tx, project.ID, []ledger.Event{ledger.EventReturned}, cutoff)
		if returnedErr != nil {
			t.Fatalf("perf: listing recent returned events of %q: %v", project.Name, returnedErr)
		}
		counts.recentReturned[project.Name] = len(returned)
		recentReturnedTotal += len(returned)
	}
	if recentTokensCount != dashboardRecentTokens {
		t.Fatalf("perf: token metrics in the last thirty days = %d, want %d",
			recentTokensCount, dashboardRecentTokens)
	}
	if recentReturnedTotal != dashboardRecentReturned {
		t.Fatalf("perf: returned events in the last thirty days = %d, want %d",
			recentReturnedTotal, dashboardRecentReturned)
	}
	t.Logf("perf: dashboard ledger counts: projects=%d sessions=%d open=%d (first=%d) pendings=%d decisions=%d (recent=%d, first=%d) tokens=%d (recent=%d) recent metrics=%d recent returned=%d",
		len(projects), len(registered), len(openItems), openFirst, len(pendings),
		len(decisions), len(recentDecisions), recentDecisionsFirst,
		len(allTokens), recentTokensCount, len(recentMetrics), recentReturnedTotal)
	return counts
}

func checkDashboardAllResponse(t *testing.T, data dashboardData, counts dashboardLedgerCounts) {
	t.Helper()
	if len(data.Projects) != dashboardProjects {
		t.Fatalf("perf: dashboard projects = %d, want %d", len(data.Projects), dashboardProjects)
	}
	if len(data.Sessions) != dashboardSessions {
		t.Fatalf("perf: dashboard sessions = %d, want %d", len(data.Sessions), dashboardSessions)
	}
	if len(data.Waiting) != dashboardPendings {
		t.Fatalf("perf: dashboard waiting = %d, want %d", len(data.Waiting), dashboardPendings)
	}
	if len(data.Decisions) != dashboardRecentDecisions {
		t.Fatalf("perf: dashboard decisions = %d, want %d", len(data.Decisions), dashboardRecentDecisions)
	}
	if tasks, units := dashboardActiveCounts(data); tasks != dashboardActiveTasks || units != dashboardActiveUnits {
		t.Fatalf("perf: dashboard active tasks = %d, units = %d; want %d, %d",
			tasks, units, dashboardActiveTasks, dashboardActiveUnits)
	}
	if len(data.Finished) == 0 {
		t.Fatal("perf: dashboard has no recently finished items")
	}
	if len(data.Stats) != dashboardProjects {
		t.Fatalf("perf: dashboard stats = %d, want %d", len(data.Stats), dashboardProjects)
	}
	for _, stats := range data.Stats {
		checkDashboardStats(t, stats)
		if stats.Returned.Count != counts.recentReturned[stats.Project] {
			t.Fatalf("perf: dashboard returned count of %q = %d, want %d",
				stats.Project, stats.Returned.Count, counts.recentReturned[stats.Project])
		}
		if stats.Tokens.Sum != counts.recentTokens[stats.Project] {
			t.Fatalf("perf: dashboard token sum of %q = %d, want %d",
				stats.Project, stats.Tokens.Sum, counts.recentTokens[stats.Project])
		}
	}
}

func checkDashboardProjectResponse(t *testing.T, data dashboardData, project string) {
	t.Helper()
	if len(data.Projects) != dashboardProjects {
		t.Fatalf("perf: dashboard projects = %d, want %d", len(data.Projects), dashboardProjects)
	}
	if len(data.Sessions) != dashboardSessions {
		t.Fatalf("perf: dashboard sessions = %d, want %d", len(data.Sessions), dashboardSessions)
	}
	if len(data.Waiting) != 0 {
		t.Fatalf("perf: dashboard waiting for %q = %d, want 0", project, len(data.Waiting))
	}
	if len(data.Decisions) != dashboardRecentDecisionsFirst {
		t.Fatalf("perf: dashboard decisions for %q = %d, want %d", project, len(data.Decisions), dashboardRecentDecisionsFirst)
	}
	if tasks, units := dashboardActiveCounts(data); tasks != dashboardActiveTasksFirst || units != dashboardActiveUnitsFirst {
		t.Fatalf("perf: dashboard active tasks = %d, units = %d; want %d, %d",
			tasks, units, dashboardActiveTasksFirst, dashboardActiveUnitsFirst)
	}
	if len(data.Stats) != 1 || data.Stats[0].Project != project {
		t.Fatalf("perf: dashboard stats entries = %d, want only %q", len(data.Stats), project)
	}
	checkDashboardStats(t, data.Stats[0])
}

func checkDashboardStats(t *testing.T, stats dashboardStatsView) {
	t.Helper()
	if len(stats.Phases) == 0 {
		t.Fatalf("perf: dashboard stats of %q have no phases", stats.Project)
	}
	if len(stats.Returned.Trend) != dashboardStatDays {
		t.Fatalf("perf: dashboard returned trend of %q has %d days, want %d",
			stats.Project, len(stats.Returned.Trend), dashboardStatDays)
	}
	if len(stats.Tokens.Trend) != dashboardStatDays {
		t.Fatalf("perf: dashboard token trend of %q has %d days, want %d",
			stats.Project, len(stats.Tokens.Trend), dashboardStatDays)
	}
	if stats.Tokens.Sum <= 0 {
		t.Fatalf("perf: dashboard token sum of %q = %d, want positive", stats.Project, stats.Tokens.Sum)
	}
}

func dashboardActiveCounts(data dashboardData) (tasks, units int) {
	tasks = len(data.Active.Tasks)
	units = len(data.Active.Units)
	for _, task := range data.Active.Tasks {
		units += len(task.Units)
	}
	return tasks, units
}

func fetchDashboard(t *testing.T, client *http.Client, target string) (dashboardData, int) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("perf: building request for %s: %v", target, err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("perf: GET %s: %v", target, err)
	}
	body, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil {
		t.Fatalf("perf: reading GET %s: %v", target, readErr)
	}
	if closeErr != nil {
		t.Fatalf("perf: closing GET %s: %v", target, closeErr)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("perf: GET %s answered %d: %s", target, response.StatusCode, body)
	}
	if got := response.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("perf: GET %s Cache-Control = %q, want no-store", target, got)
	}
	var data dashboardData
	if err := json.Unmarshal(body, &data); err != nil {
		t.Fatalf("perf: decoding GET %s response: %v", target, err)
	}
	return data, len(body)
}

func requestDashboard(client *http.Client, target string) error {
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(io.Discard, response.Body)
	closeErr := response.Body.Close()
	if copyErr != nil {
		return fmt.Errorf("reading body: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("closing body: %w", closeErr)
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", response.StatusCode)
	}
	if got := response.Header.Get("Cache-Control"); got != "no-store" {
		return fmt.Errorf("Cache-Control = %q, want no-store", got)
	}
	return nil
}
