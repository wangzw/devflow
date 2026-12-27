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
	dashboardTokenMetrics         = 2000
	dashboardRecentTokens         = 1812
	dashboardRecentMetrics        = 65042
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
		Sum           int64                     `json:"sum"`
		Input         int64                     `json:"input"`
		Output        int64                     `json:"output"`
		CacheRead     int64                     `json:"cache_read"`
		CacheCreation int64                     `json:"cache_creation"`
		Trend         []dashboardTokenPointView `json:"trend"`
	} `json:"tokens"`
}

type dashboardTokenPointView struct {
	Date          string `json:"date"`
	Sum           int64  `json:"sum"`
	Input         int64  `json:"input"`
	Output        int64  `json:"output"`
	CacheRead     int64  `json:"cache_read"`
	CacheCreation int64  `json:"cache_creation"`
}

type dashboardLedgerCounts struct {
	recentReturned map[string]int
	attributed     map[string]int64
	tokenDays      map[string]map[string]dashboardTokenDayExpectation
	statsDays      int
}

type dashboardSeedLink struct {
	linkID int64
	day    string
	value  int64
}

type dashboardTokenDayExpectation struct {
	Input         int64
	Output        int64
	CacheRead     int64
	CacheCreation int64
}

func (d dashboardTokenDayExpectation) sum() int64 {
	return d.Input + d.Output + d.CacheRead + d.CacheCreation
}

type dashboardTokenDays struct {
	Today       dashboardTokenDayExpectation
	Yesterday   dashboardTokenDayExpectation
	RemovedLink dashboardTokenDayExpectation
}

var dashboardTokenTotalsByProject = map[string]int64{
	"perf/project-1": 40_000,
	"perf/project-2": 80_000,
	"perf/project-3": 120_000,
	"perf/project-4": 160_000,
}

var dashboardTokenDaysByProject = map[string]dashboardTokenDays{
	"perf/project-1": {
		Today:       dashboardTokenDayExpectation{Input: 4_000, Output: 2_000, CacheRead: 3_000, CacheCreation: 1_000},
		Yesterday:   dashboardTokenDayExpectation{Input: 8_000, Output: 4_000, CacheRead: 6_000, CacheCreation: 2_000},
		RemovedLink: dashboardTokenDayExpectation{Input: 4_000, Output: 2_000, CacheRead: 3_000, CacheCreation: 1_000},
	},
	"perf/project-2": {
		Today:       dashboardTokenDayExpectation{Input: 8_000, Output: 4_000, CacheRead: 6_000, CacheCreation: 2_000},
		Yesterday:   dashboardTokenDayExpectation{Input: 16_000, Output: 8_000, CacheRead: 12_000, CacheCreation: 4_000},
		RemovedLink: dashboardTokenDayExpectation{Input: 8_000, Output: 4_000, CacheRead: 6_000, CacheCreation: 2_000},
	},
	"perf/project-3": {
		Today:       dashboardTokenDayExpectation{Input: 12_000, Output: 6_000, CacheRead: 9_000, CacheCreation: 3_000},
		Yesterday:   dashboardTokenDayExpectation{Input: 24_000, Output: 12_000, CacheRead: 18_000, CacheCreation: 6_000},
		RemovedLink: dashboardTokenDayExpectation{Input: 12_000, Output: 6_000, CacheRead: 9_000, CacheCreation: 3_000},
	},
	"perf/project-4": {
		Today:       dashboardTokenDayExpectation{Input: 16_000, Output: 8_000, CacheRead: 12_000, CacheCreation: 4_000},
		Yesterday:   dashboardTokenDayExpectation{Input: 32_000, Output: 16_000, CacheRead: 24_000, CacheCreation: 8_000},
		RemovedLink: dashboardTokenDayExpectation{Input: 16_000, Output: 8_000, CacheRead: 12_000, CacheCreation: 4_000},
	},
}

// TestDashboardTokenExpectations checks that the literal project token tables
// have three positive days including the removed link day ten days ago and sum
// to the literal project totals.
func TestDashboardTokenExpectations(t *testing.T) {
	now := time.Date(2026, 1, 5, 1, 0, 0, 0, time.UTC)
	seedDays := dashboardSeedDays(now)
	if len(dashboardTokenTotalsByProject) != dashboardProjects {
		t.Fatalf("literal token totals cover %d projects, want %d", len(dashboardTokenTotalsByProject), dashboardProjects)
	}
	for project, wantTotal := range dashboardTokenTotalsByProject {
		days := dashboardExpectedTokenDays(project, now)
		if len(days) != 3 {
			t.Fatalf("expected token days of %q = %d, want 3", project, len(days))
		}
		if _, ok := days[seedDays[2]]; !ok {
			t.Fatalf("expected token days of %q lack removed link day %s", project, seedDays[2])
		}
		var total int64
		for _, date := range seedDays {
			day, ok := days[date]
			if !ok {
				t.Fatalf("expected token days of %q lack day %s", project, date)
			}
			if day.sum() <= 0 {
				t.Fatalf("expected token day %s of %q has non-positive total %d", date, project, day.sum())
			}
			total += day.sum()
		}
		if total != wantTotal {
			t.Fatalf("literal token days of %q sum to %d, want %d", project, total, wantTotal)
		}
	}
	if got, want := dashboardTokenDaysByProject["perf/project-1"].RemovedLink,
		(dashboardTokenDayExpectation{Input: 4_000, Output: 2_000, CacheRead: 3_000, CacheCreation: 1_000}); got != want {
		t.Fatalf("removed link day token classes = %+v, want %+v", got, want)
	}
}

// TestDashboard measures GET /api/v1/dashboard on the full ledger for all
// projects and for the largest project. The ledger has 4 projects, 10
// sessions, 600 open items (300 in the largest project), 50 unresolved pending
// items, 500 decisions (12 in the largest project), 2000 token metrics, and
// 65042 metrics and 1812 token metrics in the last thirty days. Each project has
// seeded agent links with attributed telemetry link tokens on three days; returned
// events are counted on units ended in the local thirty calendar-day window. The
// decisions block lists the last seven days:
// 409 decisions in all and 9 in the largest project.
func TestDashboard(t *testing.T) {
	t.Logf("perf: machine: %d CPUs, %s/%s", runtime.NumCPU(), runtime.GOOS, runtime.GOARCH)
	book := sharedFullBook(t)
	checkFullBook(t, book)
	seedDashboardTokenAttribution(t, book)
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
				checkDashboardProjectResponse(t, data, largest, counts)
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
		attributed:     make(map[string]int64, len(projects)),
		tokenDays:      make(map[string]map[string]dashboardTokenDayExpectation, len(projects)),
	}
	now := book.H.Clock().Now()
	seedDays := dashboardSeedDays(now)
	periodStart, periodEnd := dashboardStatsPeriod(now)
	counts.statsDays = dashboardCalendarDays(periodStart, periodEnd)
	ended := true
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

		expectedTotal, ok := dashboardTokenTotalsByProject[project.Name]
		if !ok {
			t.Fatalf("perf: project %q has no literal token total expectation", project.Name)
		}
		days := dashboardExpectedTokenDays(project.Name, now)
		if len(days) != 3 {
			t.Fatalf("perf: expected token days of %q = %d, want 3", project.Name, len(days))
		}
		if _, ok := days[seedDays[2]]; !ok {
			t.Fatalf("perf: expected token days of %q lack removed link day %s", project.Name, seedDays[2])
		}
		var dayTotal int64
		for _, day := range days {
			dayTotal += day.sum()
		}
		if dayTotal != expectedTotal {
			t.Fatalf("perf: literal token days of %q sum to %d, want %d", project.Name, dayTotal, expectedTotal)
		}
		counts.attributed[project.Name] = expectedTotal
		counts.tokenDays[project.Name] = days

		units, unitsErr := led.List(tx, ledger.Filter{
			Project:    project.ID,
			Kinds:      []ledger.Kind{ledger.KindUnit},
			Ended:      &ended,
			EndedSince: periodStart,
			EndedUntil: periodEnd,
		})
		if unitsErr != nil {
			t.Fatalf("perf: listing period ended units of %q: %v", project.Name, unitsErr)
		}
		selected := make([]ledger.ItemID, 0, len(units))
		for _, unit := range units {
			if unit.Status == ledger.EventLanded || unit.Status == ledger.EventCompleted {
				selected = append(selected, unit.ID)
			}
		}
		eventsByItem, eventsErr := led.EventsMany(tx, selected)
		if eventsErr != nil {
			t.Fatalf("perf: loading period unit events of %q: %v", project.Name, eventsErr)
		}
		returnedCount := 0
		for _, id := range selected {
			for _, event := range eventsByItem[id] {
				if event.Event == ledger.EventReturned {
					returnedCount++
				}
			}
		}
		counts.recentReturned[project.Name] = returnedCount
		recentReturnedTotal += returnedCount
	}
	if recentTokensCount != dashboardRecentTokens {
		t.Fatalf("perf: token metrics in the last thirty days = %d, want %d",
			recentTokensCount, dashboardRecentTokens)
	}
	if recentReturnedTotal == 0 {
		t.Fatal("perf: no returned events on units ended in the last thirty local calendar days")
	}
	t.Logf("perf: dashboard ledger counts: projects=%d sessions=%d open=%d (first=%d) pendings=%d decisions=%d (recent=%d, first=%d) tokens=%d (recent=%d) attributed_tokens=%v recent metrics=%d recent returned=%d",
		len(projects), len(registered), len(openItems), openFirst, len(pendings),
		len(decisions), len(recentDecisions), recentDecisionsFirst,
		len(allTokens), recentTokensCount, counts.attributed, len(recentMetrics), recentReturnedTotal)
	return counts
}

func dashboardStatsPeriod(now time.Time) (time.Time, time.Time) {
	local := now.In(time.Local)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	start := today.AddDate(0, 0, -29)
	end := today.AddDate(0, 0, 1)
	return time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.Local),
		time.Date(end.Year(), end.Month(), end.Day(), 0, 0, 0, 0, time.Local)
}

func dashboardCalendarDays(start, end time.Time) int {
	days := 0
	for day := start; day.Before(end); day = day.AddDate(0, 0, 1) {
		days++
	}
	return days
}

func dashboardSeedDays(now time.Time) [3]string {
	localNow := now.In(time.Local)
	today := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, time.UTC)
	return [3]string{
		today.Format("2006-01-02"),
		today.AddDate(0, 0, -1).Format("2006-01-02"),
		today.AddDate(0, 0, -10).Format("2006-01-02"),
	}
}

func dashboardExpectedTokenDays(project string, now time.Time) map[string]dashboardTokenDayExpectation {
	expected, ok := dashboardTokenDaysByProject[project]
	if !ok {
		return nil
	}
	days := dashboardSeedDays(now)
	return map[string]dashboardTokenDayExpectation{
		days[0]: expected.Today,
		days[1]: expected.Yesterday,
		days[2]: expected.RemovedLink,
	}
}

func seedDashboardTokenAttribution(t *testing.T, book *Book) {
	t.Helper()
	tx := book.H.DB()
	now := book.H.Clock().Now()
	days := dashboardSeedDays(now)
	var sessionID int64
	if err := tx.Raw(`SELECT id FROM sessions ORDER BY id ASC LIMIT 1`).Scan(&sessionID).Error; err != nil {
		t.Fatalf("perf: finding a session for dashboard tokens: %v", err)
	}
	if sessionID == 0 {
		t.Fatal("perf: ledger has no session for dashboard tokens")
	}
	projects, err := testkit.Resolve[external.Service](book.H).List(tx)
	if err != nil {
		t.Fatalf("perf: listing projects for dashboard tokens: %v", err)
	}
	var seeded []dashboardSeedLink
	for i, project := range projects {
		var itemID int64
		if err := tx.Raw(`SELECT id FROM items WHERE project_id = ? AND kind IN ('unit', 'work-item') ORDER BY id ASC LIMIT 1`, project.ID).Scan(&itemID).Error; err != nil {
			t.Fatalf("perf: finding an item of %q for dashboard tokens: %v", project.Name, err)
		}
		if itemID == 0 {
			t.Fatalf("perf: project %q has no item for dashboard tokens", project.Name)
		}
		var activeID int64
		if err := tx.Raw(
			`INSERT INTO agent_links (project_id, item_id, kind, ref, at, "by")
			 VALUES (?, ?, 'workflow', ?, ?, ?) RETURNING id`,
			project.ID, itemID, fmt.Sprintf("wf_dashboard_%d", i+1), now.Add(-2*time.Hour).UTC(), sessionID,
		).Scan(&activeID).Error; err != nil {
			t.Fatalf("perf: inserting dashboard workflow link of %q: %v", project.Name, err)
		}
		if activeID == 0 {
			t.Fatalf("perf: inserting dashboard workflow link of %q returned zero ID", project.Name)
		}
		var removedID int64
		if err := tx.Raw(
			`INSERT INTO agent_links (project_id, item_id, kind, ref, at, "by", removed_at, removed_by, remove_reason)
			 VALUES (?, ?, 'agent', ?, ?, ?, ?, ?, ?) RETURNING id`,
			project.ID, itemID, fmt.Sprintf("adashboard_%d", i+1),
			now.Add(-3*time.Hour).UTC(), sessionID, now.Add(-time.Hour).UTC(), sessionID, "dashboard attribution fixture",
		).Scan(&removedID).Error; err != nil {
			t.Fatalf("perf: inserting dashboard removed link of %q: %v", project.Name, err)
		}
		if removedID == 0 {
			t.Fatalf("perf: inserting dashboard removed link of %q returned zero ID", project.Name)
		}
		base := int64((i + 1) * 1000)
		seeded = append(seeded,
			dashboardSeedLink{linkID: activeID, day: days[0], value: base},
			dashboardSeedLink{linkID: activeID, day: days[1], value: 2 * base},
			dashboardSeedLink{linkID: removedID, day: days[2], value: base},
		)
	}
	for _, link := range seeded {
		for _, tokenType := range []struct {
			name     string
			value    int64
			requests int64
		}{
			{"input", 4 * link.value, 3},
			{"output", 2 * link.value, 0},
			{"cache_read", 3 * link.value, 0},
			{"cache_creation", link.value, 0},
		} {
			if err := tx.Exec(
				`INSERT INTO telemetry_link_tokens (link_id, session_id, day, "type", tokens, requests)
				 VALUES (?, ?, ?, ?, ?, ?)`,
				link.linkID, sessionID, link.day, tokenType.name, tokenType.value, tokenType.requests,
			).Error; err != nil {
				t.Fatalf("perf: inserting dashboard link tokens: %v", err)
			}
		}
	}
	book.H.Settle()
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
		checkDashboardStats(t, stats, counts.statsDays, counts.tokenDays[stats.Project])
		if stats.Returned.Count != counts.recentReturned[stats.Project] {
			t.Fatalf("perf: dashboard returned count of %q = %d, want %d",
				stats.Project, stats.Returned.Count, counts.recentReturned[stats.Project])
		}
		if stats.Tokens.Sum != counts.attributed[stats.Project] {
			t.Fatalf("perf: dashboard token sum of %q = %d, want %d",
				stats.Project, stats.Tokens.Sum, counts.attributed[stats.Project])
		}
	}
}

func checkDashboardProjectResponse(t *testing.T, data dashboardData, project string, counts dashboardLedgerCounts) {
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
	checkDashboardStats(t, data.Stats[0], counts.statsDays, counts.tokenDays[project])
	if data.Stats[0].Tokens.Sum != counts.attributed[project] {
		t.Fatalf("perf: dashboard token sum of %q = %d, want %d",
			project, data.Stats[0].Tokens.Sum, counts.attributed[project])
	}
}

func checkDashboardStats(t *testing.T, stats dashboardStatsView, statsDays int, expectedDays map[string]dashboardTokenDayExpectation) {
	t.Helper()
	if len(expectedDays) != 3 {
		t.Fatalf("perf: expected token days of %q = %d, want 3", stats.Project, len(expectedDays))
	}
	if len(stats.Phases) == 0 {
		t.Fatalf("perf: dashboard stats of %q have no phases", stats.Project)
	}
	if len(stats.Returned.Trend) != statsDays {
		t.Fatalf("perf: dashboard returned trend of %q has %d days, want %d",
			stats.Project, len(stats.Returned.Trend), statsDays)
	}
	if len(stats.Tokens.Trend) != statsDays {
		t.Fatalf("perf: dashboard token trend of %q has %d days, want %d",
			stats.Project, len(stats.Tokens.Trend), statsDays)
	}
	if stats.Tokens.Sum <= 0 {
		t.Fatalf("perf: dashboard token sum of %q = %d, want positive", stats.Project, stats.Tokens.Sum)
	}
	if stats.Tokens.Sum != stats.Tokens.Input+stats.Tokens.Output+stats.Tokens.CacheRead+stats.Tokens.CacheCreation {
		t.Fatalf("perf: dashboard token sum of %q = %d, want input+output+cache_read+cache_creation",
			stats.Project, stats.Tokens.Sum)
	}
	var expectedTotal, expectedInput, expectedOutput, expectedCacheRead, expectedCacheCreation int64
	for _, day := range expectedDays {
		expectedTotal += day.sum()
		expectedInput += day.Input
		expectedOutput += day.Output
		expectedCacheRead += day.CacheRead
		expectedCacheCreation += day.CacheCreation
	}
	if stats.Tokens.Sum != expectedTotal {
		t.Fatalf("perf: dashboard token sum of %q = %d, want attributed %d",
			stats.Project, stats.Tokens.Sum, expectedTotal)
	}
	if stats.Tokens.Input != expectedInput || stats.Tokens.Output != expectedOutput ||
		stats.Tokens.CacheRead != expectedCacheRead || stats.Tokens.CacheCreation != expectedCacheCreation {
		t.Fatalf("perf: dashboard token classes of %q = (input %d, output %d, cache_read %d, cache_creation %d), want (%d, %d, %d, %d)",
			stats.Project, stats.Tokens.Input, stats.Tokens.Output, stats.Tokens.CacheRead, stats.Tokens.CacheCreation,
			expectedInput, expectedOutput, expectedCacheRead, expectedCacheCreation)
	}
	seen := make(map[string]bool, len(expectedDays))
	positiveDays := 0
	for _, point := range stats.Tokens.Trend {
		want := expectedDays[point.Date]
		if point.Sum != want.sum() || point.Input != want.Input || point.Output != want.Output ||
			point.CacheRead != want.CacheRead || point.CacheCreation != want.CacheCreation {
			t.Fatalf("perf: dashboard token trend of %q on %s = (sum %d, input %d, output %d, cache_read %d, cache_creation %d), want (%d, %d, %d, %d, %d)",
				stats.Project, point.Date, point.Sum, point.Input, point.Output, point.CacheRead, point.CacheCreation,
				want.sum(), want.Input, want.Output, want.CacheRead, want.CacheCreation)
		}
		if point.Sum > 0 {
			seen[point.Date] = true
			positiveDays++
		}
	}
	if positiveDays != len(expectedDays) || len(seen) != len(expectedDays) {
		t.Fatalf("perf: dashboard token trend of %q has %d positive days matching %d seeded days; want exactly %d positive days",
			stats.Project, positiveDays, len(expectedDays), len(expectedDays))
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
