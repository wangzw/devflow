package dashboard

import (
	"context"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/train"
)

func statsCheck(seconds int, ended time.Time) train.CheckDuration {
	return train.CheckDuration{Started: ended.Add(-time.Duration(seconds) * time.Second), Ended: ended}
}

func statsItem(id ledger.ItemID, kind ledger.Kind, status ledger.Event, endedAt time.Time, events []ledger.EventRecord, metrics []ledger.Metric) statsItemData {
	item := ledger.Item{ID: id, Kind: kind, Status: status}
	if !endedAt.IsZero() {
		item.Ended = true
		item.EndedAt = endedAt
	}
	for i := range metrics {
		if metrics[i].Item == 0 {
			metrics[i].Item = id
		}
		if metrics[i].Kind == "" {
			metrics[i].Kind = kind
		}
	}
	for i := range events {
		if events[i].Item == 0 {
			events[i].Item = id
		}
	}
	return statsItemData{Item: item, Events: events, Metrics: metrics}
}

func statsReturned(itemID ledger.ItemID, at time.Time) ledger.EventRecord {
	return ledger.EventRecord{Item: itemID, Event: ledger.EventReturned, At: at}
}

func statsDatesOf[T any](items []T, dateOf func(T) string) []string {
	dates := make([]string, len(items))
	for i, item := range items {
		dates[i] = dateOf(item)
	}
	return dates
}

func statsAssertDailyDates(t *testing.T, dates []string, wantFirst, wantLast string, wantLen int) {
	t.Helper()
	if len(dates) != wantLen {
		t.Fatalf("trend has %d points, want %d: %v", len(dates), wantLen, dates)
	}
	if dates[0] != wantFirst || dates[len(dates)-1] != wantLast {
		t.Errorf("trend dates span %q..%q, want %q..%q", dates[0], dates[len(dates)-1], wantFirst, wantLast)
	}
	seen := make(map[string]bool, len(dates))
	for i, date := range dates {
		if seen[date] {
			t.Errorf("trend date %q appears more than once", date)
		}
		seen[date] = true
		if i > 0 && date <= dates[i-1] {
			t.Errorf("trend date %q is not after %q", date, dates[i-1])
		}
	}
}

func statsTokenSums(trend wireSlice[tokenTrendPoint]) map[string]int64 {
	sums := make(map[string]int64)
	for _, point := range trend {
		if point.Sum != 0 {
			sums[point.Date] = point.Sum
		}
	}
	return sums
}

func statsTokenDay(attributed, mainSessions, unlinkedSubagents telemetry.Tokens) projectTokenDay {
	return projectTokenDay{
		Attributed:        attributed,
		MainSessions:      mainSessions,
		UnlinkedSubagents: unlinkedSubagents,
	}
}

func statsReturnedCounts(trend wireSlice[returnedTrendPoint]) map[string]int {
	counts := make(map[string]int)
	for _, point := range trend {
		if point.Count != 0 {
			counts[point.Date] = point.Count
		}
	}
	return counts
}

func statsReturnedTrendTotal(trend wireSlice[returnedTrendPoint]) int {
	total := 0
	for _, point := range trend {
		total += point.Count
	}
	return total
}

func statsOutcomeTrend(trend wireSlice[outcomeTrendPoint]) map[string]outcomeTrendPoint {
	counts := make(map[string]outcomeTrendPoint)
	for _, point := range trend {
		if point.UnitsLanded != 0 || point.UnitsCompleted != 0 ||
			point.WorkItemsCompleted != 0 || point.TasksCompleted != 0 {
			counts[point.Date] = point
		}
	}
	return counts
}

// TestStatsTokenUsageFromAgentLinks checks REQ-dashboard-023: token usage
// comes from attributed telemetry link totals, ignores reported ledger tokens,
// and refreshes without rebuilding the statistics cache.
func TestStatsTokenUsageFromAgentLinks(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.now = dataNow
	f.led.lastSeq = 23
	f.led.items = []ledger.Item{{
		ID: 15, Project: app.ID, Kind: ledger.KindUnit, Title: "unit 15",
		Owner: 1, Status: ledger.EventStarted, StatusAt: dataNow.Add(-time.Hour),
	}}
	f.led.metrics = []dataFakeMetric{{
		project: app.ID,
		metric:  ledger.Metric{Item: 15, Kind: ledger.KindUnit, Name: "tokens", Value: 800000, At: dataNow.Add(-time.Hour)},
	}}
	f.led.agentLinks = []ledger.AgentLink{{
		ID: 10, Project: app.ID, Item: 15, Kind: ledger.LinkWorkflow, Ref: "wf_15", At: dataNow.Add(-2 * time.Hour),
	}}
	today := telemetry.Day(dataNow.In(time.Local).Format("2006-01-02"))
	f.tel.linkTokens = []dataLinkTokenRow{{
		link: 10, day: today,
		tokens: telemetry.Tokens{Input: 400000, Output: 200000, CacheRead: 250000, CacheCreation: 150000},
	}}

	first := f.readOK(t, app.Name)
	if len(first.Stats) != 1 || first.Stats[0].Tokens.Sum != 1000000 {
		t.Fatalf("stats = %+v, want attributed token sum 1000000", first.Stats)
	}
	if len(f.led.agentLinkFilters) != 1 || f.led.agentLinkFilters[0].Project != app.ID ||
		f.led.agentLinkFilters[0].Active {
		t.Errorf("AgentLinks filters = %+v, want project %d without Active", f.led.agentLinkFilters, app.ID)
	}
	if len(f.tel.linkTokensCalls) != 1 || !reflect.DeepEqual(f.tel.linkTokensCalls[0].links, []ledger.LinkID{10}) ||
		f.tel.linkTokensCalls[0].from != "2026-11-18" || f.tel.linkTokensCalls[0].to != today {
		t.Errorf("LinkTokensByDay calls = %+v, want links [10] from 2026-11-18 to %s", f.tel.linkTokensCalls, today)
	}
	if len(f.tel.splitTokensCalls) != 1 || len(f.tel.splitTokensCalls[0].sessions) != 0 ||
		f.tel.splitTokensCalls[0].from != "2026-11-18" || f.tel.splitTokensCalls[0].to != today {
		t.Errorf("SessionTokensByDay calls = %+v, want empty sessions from 2026-11-18 to %s", f.tel.splitTokensCalls, today)
	}

	qualityBefore := len(f.rec.qualityCalls)
	f.tel.linkTokens = append(f.tel.linkTokens, dataLinkTokenRow{
		link: 10, day: today, tokens: telemetry.Tokens{Input: 500},
	})
	second := f.readOK(t, app.Name)
	if len(second.Stats) != 1 || second.Stats[0].Tokens.Sum != 1000500 {
		t.Fatalf("stats after telemetry update = %+v, want token sum 1000500", second.Stats)
	}
	if len(f.rec.qualityCalls) != qualityBefore {
		t.Errorf("ContentQuality calls after telemetry update = %d, want %d from the stats cache", len(f.rec.qualityCalls), qualityBefore)
	}
	if len(f.tel.linkTokensCalls) != 2 {
		t.Errorf("LinkTokensByDay calls = %d, want 2 fresh reads", len(f.tel.linkTokensCalls))
	}
	if len(f.tel.splitTokensCalls) != 2 {
		t.Errorf("SessionTokensByDay calls = %d, want 2 fresh reads", len(f.tel.splitTokensCalls))
	}
}

// TestStatsTokenAttributionSelection checks that all project links, including
// removed links and work-item links, are summed while other projects are not,
// and that the four categories add up to the total.
func TestStatsTokenAttributionSelection(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}
	f := dataNewFixture(t, []external.Project{other, app})
	f.now = dataNow
	f.led.metrics = []dataFakeMetric{{
		project: app.ID,
		metric:  ledger.Metric{Name: "tokens", Value: 800000, At: dataNow.Add(-time.Hour)},
	}}
	f.led.agentLinks = []ledger.AgentLink{
		{ID: 20, Project: app.ID, Item: 15, Kind: ledger.LinkWorkflow, Ref: "wf_15", At: dataNow.Add(-3 * time.Hour)},
		{ID: 21, Project: app.ID, Item: 16, Kind: ledger.LinkAgent, Ref: "sub_16", At: dataNow.Add(-3 * time.Hour)},
		{ID: 22, Project: app.ID, Item: 15, Kind: ledger.LinkAgent, Ref: "sub_15", At: dataNow.Add(-3 * time.Hour), RemovedAt: dataNow.Add(-time.Hour)},
		{ID: 23, Project: app.ID, Item: 15, Kind: ledger.LinkWorkflow, Ref: "wf_old", At: dataNow.Add(-3 * time.Hour), RemovedAt: dataNow.Add(-time.Hour)},
		{ID: 30, Project: other.ID, Item: 21, Kind: ledger.LinkWorkflow, Ref: "wf_other", At: dataNow.Add(-3 * time.Hour)},
	}
	nowDay := telemetry.Day(dataNow.In(time.Local).Format("2006-01-02"))
	otherDay := telemetry.Day(dataNow.Add(-24 * time.Hour).In(time.Local).Format("2006-01-02"))
	oldDay := telemetry.Day(dataNow.Add(-31 * 24 * time.Hour).In(time.Local).Format("2006-01-02"))
	f.tel.linkTokens = []dataLinkTokenRow{
		{link: 20, day: nowDay, tokens: telemetry.Tokens{Input: 100, Output: 50, CacheRead: 25, CacheCreation: 25}},
		{link: 21, day: nowDay, tokens: telemetry.Tokens{Input: 80, Output: 20}},
		{link: 22, day: otherDay, tokens: telemetry.Tokens{Input: 300}},
		{link: 23, day: oldDay, tokens: telemetry.Tokens{Input: 999}},
		{link: 30, day: nowDay, tokens: telemetry.Tokens{Input: 5000}},
	}

	resp := f.readOK(t, "")
	byProject := make(map[string]projectStats, len(resp.Stats))
	for _, entry := range resp.Stats {
		byProject[entry.Project] = entry
	}
	got := byProject[app.Name]
	if got.Tokens.Sum != 600 || got.Tokens.Input != 480 || got.Tokens.Output != 70 ||
		got.Tokens.CacheRead != 25 || got.Tokens.CacheCreation != 25 {
		t.Fatalf("app tokens = %+v, want sum 600 with categories 480/70/25/25", got.Tokens)
	}
	if got.Tokens.Sum != got.Tokens.Input+got.Tokens.Output+got.Tokens.CacheRead+got.Tokens.CacheCreation {
		t.Errorf("token sum %d does not equal category totals", got.Tokens.Sum)
	}
	otherStats := byProject[other.Name]
	if otherStats.Tokens.Sum != 5000 || otherStats.Tokens.Input != 5000 {
		t.Errorf("other tokens = %+v, want only its own 5000", otherStats.Tokens)
	}
	if len(f.led.agentLinkFilters) != 2 {
		t.Fatalf("AgentLinks calls = %d, want 2", len(f.led.agentLinkFilters))
	}
	for _, filter := range f.led.agentLinkFilters {
		if filter.Active || filter.Kind != "" || filter.Items != nil || filter.Ref != "" || filter.ID != 0 {
			t.Errorf("AgentLinks filter = %+v, want project-only including removed links", filter)
		}
	}
	if len(f.tel.linkTokensCalls) != 2 {
		t.Fatalf("LinkTokensByDay calls = %d, want 2", len(f.tel.linkTokensCalls))
	}
	found := false
	for _, call := range f.tel.linkTokensCalls {
		if reflect.DeepEqual(call.links, []ledger.LinkID{20, 21, 22, 23}) {
			found = true
			if call.from != "2026-11-18" || call.to != nowDay {
				t.Errorf("app LinkTokensByDay range = %s..%s, want 2026-11-18..%s", call.from, call.to, nowDay)
			}
		}
	}
	if !found {
		t.Errorf("LinkTokensByDay calls = %+v, want app links [20 21 22 23]", f.tel.linkTokensCalls)
	}
	if len(f.tel.splitTokensCalls) != 2 {
		t.Fatalf("SessionTokensByDay calls = %d, want 2", len(f.tel.splitTokensCalls))
	}
	for _, call := range f.tel.splitTokensCalls {
		if len(call.sessions) != 0 || call.from != "2026-11-18" || call.to != nowDay {
			t.Errorf("SessionTokensByDay call = %+v, want empty sessions from 2026-11-18 to %s", call, nowDay)
		}
	}
}

// TestStatsTokenUsageLocalDayRange checks that the telemetry day range follows
// the reader's local time zone at both window ends.
func TestStatsTokenUsageLocalDayRange(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC-5", -5*60*60)
	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.reader.loc = loc
	f.now = time.Date(2026, 12, 17, 2, 0, 0, 0, time.UTC)
	f.led.agentLinks = []ledger.AgentLink{{
		ID: 7, Project: app.ID, Item: 15, Kind: ledger.LinkWorkflow, Ref: "wf_15", At: f.now.Add(-time.Hour),
	}}
	f.tel.linkTokens = []dataLinkTokenRow{
		{link: 7, day: "2026-11-16", tokens: telemetry.Tokens{Input: 100}},
		{link: 7, day: "2026-11-17", tokens: telemetry.Tokens{Input: 200}},
		{link: 7, day: "2026-12-16", tokens: telemetry.Tokens{Output: 300}},
		{link: 7, day: "2026-12-17", tokens: telemetry.Tokens{Input: 900}},
	}

	resp := f.readOK(t, app.Name)
	if len(resp.Stats) != 1 || resp.Stats[0].Tokens.Sum != 500 {
		t.Fatalf("stats = %+v, want 500 from local days 2026-11-17..2026-12-16", resp.Stats)
	}
	if len(f.tel.linkTokensCalls) != 1 ||
		f.tel.linkTokensCalls[0].from != "2026-11-17" || f.tel.linkTokensCalls[0].to != "2026-12-16" {
		t.Errorf("LinkTokensByDay calls = %+v, want range 2026-11-17..2026-12-16", f.tel.linkTokensCalls)
	}
	if len(f.tel.splitTokensCalls) != 1 || len(f.tel.splitTokensCalls[0].sessions) != 0 ||
		f.tel.splitTokensCalls[0].from != "2026-11-17" || f.tel.splitTokensCalls[0].to != "2026-12-16" {
		t.Errorf("SessionTokensByDay calls = %+v, want empty sessions and range 2026-11-17..2026-12-16", f.tel.splitTokensCalls)
	}
	points := make(map[string]tokenTrendPoint, len(resp.Stats[0].Tokens.Trend))
	for _, point := range resp.Stats[0].Tokens.Trend {
		points[point.Date] = point
	}
	if len(resp.Stats[0].Tokens.Trend) != 30 {
		t.Errorf("token trend points = %d, want 30", len(resp.Stats[0].Tokens.Trend))
	}
	if _, ok := points["2026-11-16"]; ok {
		t.Errorf("token trend includes date before local window: %+v", points["2026-11-16"])
	}
	if _, ok := points["2026-12-17"]; ok {
		t.Errorf("token trend includes date after local window: %+v", points["2026-12-17"])
	}
	if points["2026-11-17"].Input != 200 || points["2026-12-16"].Output != 300 ||
		points["2026-11-18"].Sum != 0 {
		t.Errorf("token trend = %+v, want local days at window ends only", resp.Stats[0].Tokens.Trend)
	}
}

// TestStatsEmpty checks the output for a project with no records.
func TestStatsEmpty(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)

	got := buildStats("example/app", nil, nil, nil, reconcile.Quality{}, now, loc, statsFullDays)
	if got.Project != "example/app" {
		t.Errorf("project = %q, want %q", got.Project, "example/app")
	}
	if got.Phases == nil || len(got.Phases) != 0 {
		t.Errorf("phases = %#v, want empty non-nil slice", got.Phases)
	}
	if got.Returned.Count != 0 {
		t.Errorf("returned count = %d, want 0", got.Returned.Count)
	}
	statsAssertDailyDates(t, statsDatesOf(got.Returned.Trend, func(p returnedTrendPoint) string { return p.Date }),
		"2026-11-18", "2026-12-17", 30)
	if len(statsReturnedCounts(got.Returned.Trend)) != 0 {
		t.Errorf("returned trend has nonzero points: %v", got.Returned.Trend)
	}
	if got.CI.MedianSeconds != nil {
		t.Errorf("ci median = %d, want nil", *got.CI.MedianSeconds)
	}
	if got.CI.Count != 0 {
		t.Errorf("ci count = %d, want 0", got.CI.Count)
	}
	if got.CI.Trend == nil || len(got.CI.Trend) != 0 {
		t.Errorf("ci trend = %#v, want empty non-nil slice", got.CI.Trend)
	}
	if got.Tokens.Sum != 0 || got.Tokens.Input != 0 || got.Tokens.Output != 0 ||
		got.Tokens.CacheRead != 0 || got.Tokens.CacheCreation != 0 {
		t.Errorf("tokens = %+v, want zero totals", got.Tokens)
	}
	if got.Tokens.Attribution != (tokenAttributionStats{}) {
		t.Errorf("tokens attribution = %+v, want zero totals", got.Tokens.Attribution)
	}
	statsAssertDailyDates(t, statsDatesOf(got.Tokens.Trend, func(p tokenTrendPoint) string { return p.Date }),
		"2026-11-18", "2026-12-17", 30)
	if len(statsTokenSums(got.Tokens.Trend)) != 0 {
		t.Errorf("token trend has nonzero points: %v", got.Tokens.Trend)
	}
	for _, point := range got.Tokens.Trend {
		if point.Input != 0 || point.Output != 0 || point.CacheRead != 0 || point.CacheCreation != 0 {
			t.Errorf("empty token trend point = %+v, want zero categories", point)
		}
	}
	if got.ReportedContent != (reportedContentStats{}) {
		t.Errorf("reported content = %+v, want zeros", got.ReportedContent)
	}
	if got.Outcomes.UnitsLanded != 0 || got.Outcomes.UnitsCompleted != 0 ||
		got.Outcomes.WorkItemsCompleted != 0 || got.Outcomes.TasksCompleted != 0 {
		t.Errorf("outcomes = %+v, want zero totals", got.Outcomes)
	}
	statsAssertDailyDates(t, statsDatesOf(got.Outcomes.Trend, func(p outcomeTrendPoint) string { return p.Date }),
		"2026-11-18", "2026-12-17", 30)
	for _, point := range got.Outcomes.Trend {
		if point.UnitsLanded != 0 || point.UnitsCompleted != 0 ||
			point.WorkItemsCompleted != 0 || point.TasksCompleted != 0 {
			t.Errorf("empty outcome trend point = %+v, want zeros", point)
		}
	}
}

// TestStatsReportedContent checks that buildStats copies every reported-content
// quality figure into the project statistics without adding a trend.
func TestStatsReportedContent(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	quality := reconcile.Quality{Required: 40, Missing: 3, Mismatched: 1, Corrected: 5}

	got := buildStats("example/app", nil, nil, nil, quality, now, loc, statsFullDays)
	want := reportedContentStats{Required: 40, Missing: 3, Mismatched: 1, Corrected: 5}
	if got.ReportedContent != want {
		t.Errorf("reported content = %+v, want %+v", got.ReportedContent, want)
	}
}

// TestStatsPerItemFullTransitions reproduces the reported discrepancy: phases
// are summed per ended item and grouped by exact from..to transition, while
// withdrawn and open items are excluded.
func TestStatsPerItemFullTransitions(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	ended := time.Date(2026, 12, 16, 12, 0, 0, 0, loc)

	items := []statsItemData{
		statsItem(1, ledger.KindUnit, ledger.EventLanded, ended,
			[]ledger.EventRecord{{
				Item: 1, Event: ledger.EventSubmitted, At: ended,
				Metrics: map[string]float64{"started..submitted": 3},
			}},
			[]ledger.Metric{{Item: 1, Kind: ledger.KindUnit, Name: "started..submitted", Value: 840, At: ended}},
		),
		statsItem(2, ledger.KindUnit, ledger.EventCompleted, ended.Add(time.Hour), nil,
			[]ledger.Metric{{Item: 2, Kind: ledger.KindUnit, Name: "started..submitted", Value: 1000, At: ended}},
		),
		statsItem(3, ledger.KindUnit, ledger.EventLanded, ended, nil,
			[]ledger.Metric{{Item: 3, Kind: ledger.KindUnit, Name: "approved..boarded", Value: 3600, At: ended}},
		),
		statsItem(4, ledger.KindUnit, ledger.EventLanded, ended, nil,
			[]ledger.Metric{{Item: 4, Kind: ledger.KindUnit, Name: "approved..started", Value: 6, At: ended}},
		),
		statsItem(5, ledger.KindUnit, ledger.EventWithdrawn, ended, nil,
			[]ledger.Metric{{Item: 5, Kind: ledger.KindUnit, Name: "started..submitted", Value: 1, At: ended}},
		),
		statsItem(6, ledger.KindUnit, ledger.EventStarted, time.Time{}, nil,
			[]ledger.Metric{{Item: 6, Kind: ledger.KindUnit, Name: "started..submitted", Value: 5000, At: ended}},
		),
		statsItem(7, ledger.KindUnit, ledger.EventLanded, now.AddDate(0, 0, -31), nil,
			[]ledger.Metric{{Item: 7, Kind: ledger.KindUnit, Name: "started..submitted", Value: 9999, At: ended}},
		),
	}

	got := buildStats("example/app", nil, nil, items, reconcile.Quality{}, now, loc, statsFullDays)
	if len(got.Phases) != 3 {
		t.Fatalf("phases = %+v, want 3 transition groups", got.Phases)
	}
	want := []struct {
		kind    ledger.Kind
		name    string
		from    ledger.Event
		to      ledger.Event
		toLabel string
		median  int64
		count   int
	}{
		{ledger.KindUnit, "started..submitted", ledger.EventStarted, ledger.EventSubmitted, "Submitted", 922, 3},
		{ledger.KindUnit, "approved..boarded", ledger.EventApproved, ledger.EventBoarded, "Boarded", 3600, 1},
		{ledger.KindUnit, "approved..started", ledger.EventApproved, ledger.EventStarted, "In progress", 6, 1},
	}
	for i, expected := range want {
		phase := got.Phases[i]
		if phase.Kind != expected.kind || phase.Name != expected.name ||
			phase.From != expected.from || phase.To != expected.to || phase.ToLabel != expected.toLabel ||
			phase.MedianSeconds != expected.median || phase.Count != expected.count {
			t.Errorf("phase %d = (%q, %q, %q, %q, %q, %d, %d), want (%q, %q, %q, %q, %q, %d, %d)",
				i, phase.Kind, phase.Name, phase.From, phase.To, phase.ToLabel, phase.MedianSeconds, phase.Count,
				expected.kind, expected.name, expected.from, expected.to, expected.toLabel, expected.median, expected.count)
		}
		if len(phase.Trend) != 1 || phase.Trend[0].Date != "2026-12-16" ||
			phase.Trend[0].MedianSeconds != expected.median || phase.Trend[0].Count != expected.count {
			t.Errorf("phase %d trend = %+v, want one 2026-12-16 point median %d count %d",
				i, phase.Trend, expected.median, expected.count)
		}
	}
	if got.Phases[1].FromLabel != "Approved" || got.Phases[2].FromLabel != "Approved" {
		t.Errorf("approved transitions labels = %q, %q, want Approved",
			got.Phases[1].FromLabel, got.Phases[2].FromLabel)
	}
}

// TestStatsEndedPeriodSelection checks that phases and returns select ended
// items by EndedAt over thirty local calendar days, regardless of when the
// phase metric or returned event was written, including DST boundaries.
func TestStatsEndedPeriodSelection(t *testing.T) {
	t.Parallel()

	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load America/New_York: %v", err)
	}
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, loc)
	periodStart, periodEnd := statsPeriod(now, loc, statsFullDays)

	items := []statsItemData{
		statsItem(1, ledger.KindUnit, ledger.EventLanded, periodStart,
			nil,
			[]ledger.Metric{{Item: 1, Name: "started..submitted", Value: 10, At: now.AddDate(0, 0, -40)}},
		),
		statsItem(2, ledger.KindUnit, ledger.EventLanded, periodStart.Add(-time.Nanosecond),
			nil,
			[]ledger.Metric{{Item: 2, Name: "started..submitted", Value: 20, At: periodStart}},
		),
		statsItem(3, ledger.KindUnit, ledger.EventLanded, periodEnd,
			nil,
			[]ledger.Metric{{Item: 3, Name: "started..submitted", Value: 30, At: periodEnd}},
		),
		statsItem(4, ledger.KindUnit, ledger.EventCompleted, periodEnd.Add(-time.Second),
			nil,
			[]ledger.Metric{{Item: 4, Name: "started..submitted", Value: 40, At: periodEnd.Add(-time.Second)}},
		),
		statsItem(5, ledger.KindUnit, ledger.EventLanded, time.Date(2026, 3, 8, 3, 30, 0, 0, loc),
			nil,
			[]ledger.Metric{{Item: 5, Name: "started..submitted", Value: 50, At: now}},
		),
		statsItem(6, ledger.KindUnit, ledger.EventStarted, time.Time{},
			nil,
			[]ledger.Metric{{Item: 6, Name: "started..submitted", Value: 60, At: now.Add(-time.Hour)}},
		),
	}

	got := buildStats("example/app", nil, nil, items, reconcile.Quality{}, now, loc, statsFullDays)
	if len(got.Phases) != 1 {
		t.Fatalf("phases = %+v, want one phase group", got.Phases)
	}
	phase := got.Phases[0]
	if phase.MedianSeconds != 40 || phase.Count != 3 {
		t.Errorf("phase = %+v, want median 40 count 3 over units ended at period start, DST day and last second", phase)
	}
	wantTrend := wireSlice[phaseTrendPoint]{
		{Date: "2026-02-09", MedianSeconds: 10, Count: 1},
		{Date: "2026-03-08", MedianSeconds: 50, Count: 1},
		{Date: "2026-03-10", MedianSeconds: 40, Count: 1},
	}
	if !reflect.DeepEqual(phase.Trend, wantTrend) {
		t.Errorf("phase trend = %#v, want %#v", phase.Trend, wantTrend)
	}
	if got.Outcomes.UnitsLanded != 2 || got.Outcomes.UnitsCompleted != 1 {
		t.Errorf("outcomes = %+v, want 2 landed and 1 completed unit in period", got.Outcomes)
	}
	if gotTrend := statsOutcomeTrend(got.Outcomes.Trend); !reflect.DeepEqual(gotTrend, map[string]outcomeTrendPoint{
		"2026-02-09": {Date: "2026-02-09", UnitsLanded: 1},
		"2026-03-08": {Date: "2026-03-08", UnitsLanded: 1},
		"2026-03-10": {Date: "2026-03-10", UnitsCompleted: 1},
	}) {
		t.Errorf("outcome trend = %#v, want period start, DST day and today points", gotTrend)
	}

	santiago, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatalf("load America/Santiago: %v", err)
	}
	skipNow := time.Date(2026, 9, 5, 12, 0, 0, 0, santiago)
	skipStart, skipEnd := statsPeriod(skipNow, santiago, statsFullDays)
	wantStart := time.Date(2026, 8, 7, 0, 0, 0, 0, santiago)
	wantEnd := time.Date(2026, 9, 6, 1, 0, 0, 0, santiago)
	if !skipStart.Equal(wantStart) || !skipEnd.Equal(wantEnd) {
		t.Errorf("Santiago period = %s..%s, want %s..%s", skipStart, skipEnd, wantStart, wantEnd)
	}
	skipItems := []statsItemData{
		statsItem(1, ledger.KindUnit, ledger.EventLanded, skipEnd.Add(-time.Second), nil,
			[]ledger.Metric{{Item: 1, Name: "started..submitted", Value: 10, At: skipNow}},
		),
		statsItem(2, ledger.KindUnit, ledger.EventLanded, skipEnd, nil,
			[]ledger.Metric{{Item: 2, Name: "started..submitted", Value: 20, At: skipNow}},
		),
	}
	skipStats := buildStats("example/app", nil, nil, skipItems, reconcile.Quality{}, skipNow, santiago, statsFullDays)
	if len(skipStats.Phases) != 1 || skipStats.Phases[0].MedianSeconds != 10 || skipStats.Phases[0].Count != 1 {
		t.Errorf("Santiago skipped-midnight phases = %+v, want only unit ended before period end", skipStats.Phases)
	}
	if len(skipStats.Phases) == 1 {
		wantPoint := wireSlice[phaseTrendPoint]{{Date: "2026-09-05", MedianSeconds: 10, Count: 1}}
		if !reflect.DeepEqual(skipStats.Phases[0].Trend, wantPoint) {
			t.Errorf("Santiago trend = %#v, want %#v", skipStats.Phases[0].Trend, wantPoint)
		}
	}
}

// TestStatsCategoriesAndTrends checks all four statistics with values and daily trends.
func TestStatsCategoriesAndTrends(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	dec10 := time.Date(2026, 12, 10, 9, 0, 0, 0, loc)
	dec12 := time.Date(2026, 12, 12, 12, 0, 0, 0, loc)
	dec14 := time.Date(2026, 12, 14, 8, 0, 0, 0, loc)
	dec15 := time.Date(2026, 12, 15, 9, 0, 0, 0, loc)
	dec16a := time.Date(2026, 12, 16, 9, 0, 0, 0, loc)
	dec16b := time.Date(2026, 12, 16, 10, 0, 0, 0, loc)

	items := []statsItemData{
		statsItem(1, ledger.KindUnit, ledger.EventLanded, dec16a,
			[]ledger.EventRecord{
				{Item: 1, Event: ledger.EventSubmitted, At: dec16a, Metrics: map[string]float64{"started..submitted": 200}},
				{Item: 1, Event: ledger.EventReturned, At: dec16a, Backfilled: true},
				{Item: 1, Event: ledger.EventReturned, At: dec16b},
			},
			[]ledger.Metric{
				{Item: 1, Kind: ledger.KindUnit, Name: "started..submitted", Value: 100, At: dec16a},
				{Item: 1, Kind: ledger.KindUnit, Name: "deploys", Value: 99, At: dec16a},
			},
		),
		statsItem(2, ledger.KindUnit, ledger.EventLanded, dec12,
			[]ledger.EventRecord{{Item: 2, Event: ledger.EventReturned, At: dec10}},
			[]ledger.Metric{{Item: 2, Kind: ledger.KindUnit, Name: "started..submitted", Value: 50, At: dec10}},
		),
	}
	checks := []train.CheckDuration{
		statsCheck(600, dec15),
		statsCheck(900, dec15),
		statsCheck(300, dec14),
	}
	tokenDays := map[telemetry.Day]projectTokenDay{
		"2026-12-15": statsTokenDay(
			telemetry.Tokens{Input: 20, Output: 10, CacheRead: 15, CacheCreation: 5},
			telemetry.Tokens{}, telemetry.Tokens{},
		),
		"2026-12-16": statsTokenDay(
			telemetry.Tokens{Input: 100},
			telemetry.Tokens{Input: 50, Output: 60, CacheRead: 40},
			telemetry.Tokens{Output: 20, CacheRead: 30, CacheCreation: 50},
		),
	}

	got := buildStats("example/app", checks, tokenDays, items, reconcile.Quality{}, now, loc, statsFullDays)
	if got.Project != "example/app" {
		t.Errorf("project = %q, want %q", got.Project, "example/app")
	}

	wantPhases := wireSlice[phaseStats]{{
		Kind:          ledger.KindUnit,
		Name:          "started..submitted",
		From:          ledger.EventStarted,
		FromLabel:     "In progress",
		To:            ledger.EventSubmitted,
		ToLabel:       "Submitted",
		MedianSeconds: 175,
		Count:         3,
		Trend: wireSlice[phaseTrendPoint]{
			{Date: "2026-12-12", MedianSeconds: 50, Count: 1},
			{Date: "2026-12-16", MedianSeconds: 300, Count: 2},
		},
	}}
	if !reflect.DeepEqual(got.Phases, wantPhases) {
		t.Errorf("phases = %#v, want %#v", got.Phases, wantPhases)
	}

	if got.Returned.Count != 3 {
		t.Errorf("returned count = %d, want 3", got.Returned.Count)
	}
	statsAssertDailyDates(t, statsDatesOf(got.Returned.Trend, func(p returnedTrendPoint) string { return p.Date }),
		"2026-11-18", "2026-12-17", 30)
	if gotCounts, want := statsReturnedCounts(got.Returned.Trend), map[string]int{"2026-12-12": 1, "2026-12-16": 2}; !reflect.DeepEqual(gotCounts, want) {
		t.Errorf("returned trend counts = %v, want %v", gotCounts, want)
	}
	if total := statsReturnedTrendTotal(got.Returned.Trend); total != 3 {
		t.Errorf("returned trend total = %d, want 3", total)
	}

	if got.Outcomes.UnitsLanded != 2 || got.Outcomes.UnitsCompleted != 0 ||
		got.Outcomes.WorkItemsCompleted != 0 || got.Outcomes.TasksCompleted != 0 {
		t.Errorf("outcomes = %+v, want 2 landed units", got.Outcomes)
	}
	statsAssertDailyDates(t, statsDatesOf(got.Outcomes.Trend, func(p outcomeTrendPoint) string { return p.Date }),
		"2026-11-18", "2026-12-17", 30)
	wantOutcomeTrend := map[string]outcomeTrendPoint{
		"2026-12-12": {Date: "2026-12-12", UnitsLanded: 1},
		"2026-12-16": {Date: "2026-12-16", UnitsLanded: 1},
	}
	for _, point := range got.Outcomes.Trend {
		if want, ok := wantOutcomeTrend[point.Date]; ok {
			if point != want {
				t.Errorf("outcome trend point %s = %+v, want %+v", point.Date, point, want)
			}
		} else if point.UnitsLanded != 0 || point.UnitsCompleted != 0 ||
			point.WorkItemsCompleted != 0 || point.TasksCompleted != 0 {
			t.Errorf("outcome trend point %s = %+v, want zeros", point.Date, point)
		}
	}

	if got.CI.MedianSeconds == nil {
		t.Fatalf("ci median = nil, want 600")
	}
	if *got.CI.MedianSeconds != 600 {
		t.Errorf("ci median = %d, want 600", *got.CI.MedianSeconds)
	}
	if got.CI.Count != 3 {
		t.Errorf("ci count = %d, want 3", got.CI.Count)
	}
	wantCITrend := wireSlice[ciTrendPoint]{
		{Date: "2026-12-14", MedianSeconds: 300, Count: 1},
		{Date: "2026-12-15", MedianSeconds: 750, Count: 2},
	}
	if !reflect.DeepEqual(got.CI.Trend, wantCITrend) {
		t.Errorf("ci trend = %#v, want %#v", got.CI.Trend, wantCITrend)
	}

	if got.Tokens.Sum != 400 || got.Tokens.Input != 170 || got.Tokens.Output != 90 ||
		got.Tokens.CacheRead != 85 || got.Tokens.CacheCreation != 55 {
		t.Errorf("token totals = %+v, want sum 400 with categories 170/90/85/55", got.Tokens)
	}
	wantAttribution := tokenAttributionStats{Attributed: 150, MainSessions: 150, UnlinkedSubagents: 100}
	if got.Tokens.Attribution != wantAttribution {
		t.Errorf("token attribution = %+v, want %+v", got.Tokens.Attribution, wantAttribution)
	}
	if attributedTotal := got.Tokens.Attribution.Attributed + got.Tokens.Attribution.MainSessions +
		got.Tokens.Attribution.UnlinkedSubagents; attributedTotal != got.Tokens.Sum {
		t.Errorf("token attribution sum = %d, want token sum %d", attributedTotal, got.Tokens.Sum)
	}
	statsAssertDailyDates(t, statsDatesOf(got.Tokens.Trend, func(p tokenTrendPoint) string { return p.Date }),
		"2026-11-18", "2026-12-17", 30)
	if gotSums, want := statsTokenSums(got.Tokens.Trend), map[string]int64{"2026-12-15": 50, "2026-12-16": 350}; !reflect.DeepEqual(gotSums, want) {
		t.Errorf("token trend sums = %v, want %v", gotSums, want)
	}
	wantTokenPoints := map[string]tokenTrendPoint{
		"2026-12-15": {Date: "2026-12-15", Sum: 50, Input: 20, Output: 10, CacheRead: 15, CacheCreation: 5},
		"2026-12-16": {Date: "2026-12-16", Sum: 350, Input: 150, Output: 80, CacheRead: 70, CacheCreation: 50},
	}
	var trendTotal int64
	for _, point := range got.Tokens.Trend {
		trendTotal += point.Sum
		if want, ok := wantTokenPoints[point.Date]; ok {
			if point != want {
				t.Errorf("token trend point %s = %+v, want %+v", point.Date, point, want)
			}
		} else if point.Sum != 0 || point.Input != 0 || point.Output != 0 ||
			point.CacheRead != 0 || point.CacheCreation != 0 {
			t.Errorf("token trend point %s = %+v, want zeros", point.Date, point)
		}
		if point.Sum != point.Input+point.Output+point.CacheRead+point.CacheCreation {
			t.Errorf("token trend point %s sum %d != categories", point.Date, point.Sum)
		}
	}
	if trendTotal != 400 {
		t.Errorf("token trend total = %d, want 400", trendTotal)
	}
}

// TestStatsWindowDays checks that one set of records yields the one, seven
// and thirty local calendar day windows: today only, today and three days ago,
// and everything, with fixed date buckets of one, seven and thirty days.
func TestStatsWindowDays(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	today := time.Date(2026, 12, 17, 8, 0, 0, 0, loc)
	threeDaysAgo := time.Date(2026, 12, 14, 8, 0, 0, 0, loc)
	twentyDaysAgo := time.Date(2026, 11, 27, 8, 0, 0, 0, loc)

	landed := func(id ledger.ItemID, at time.Time, seconds float64) statsItemData {
		return statsItem(id, ledger.KindUnit, ledger.EventLanded, at,
			[]ledger.EventRecord{statsReturned(id, at)},
			[]ledger.Metric{{Kind: ledger.KindUnit, Name: "started..submitted", Value: seconds, At: at}},
		)
	}
	items := []statsItemData{
		landed(1, today, 10),
		landed(2, threeDaysAgo, 20),
		landed(3, twentyDaysAgo, 30),
	}
	checks := []train.CheckDuration{
		statsCheck(60, today),
		statsCheck(120, threeDaysAgo),
		statsCheck(180, twentyDaysAgo),
	}
	tokenDays := map[telemetry.Day]projectTokenDay{
		"2026-12-17": statsTokenDay(telemetry.Tokens{Input: 1}, telemetry.Tokens{}, telemetry.Tokens{}),
		"2026-12-14": statsTokenDay(telemetry.Tokens{}, telemetry.Tokens{Input: 10}, telemetry.Tokens{}),
		"2026-11-27": statsTokenDay(telemetry.Tokens{}, telemetry.Tokens{}, telemetry.Tokens{Input: 100}),
	}
	quality := reconcile.Quality{Required: 4, Missing: 1}

	cases := []struct {
		days            int
		wantFirst       string
		wantLanded      int
		wantCI          int
		wantTokens      int64
		wantAttribution tokenAttributionStats
		wantPhases      int
	}{
		{
			days: 1, wantFirst: "2026-12-17", wantLanded: 1, wantCI: 1, wantTokens: 1,
			wantAttribution: tokenAttributionStats{Attributed: 1}, wantPhases: 1,
		},
		{
			days: 7, wantFirst: "2026-12-11", wantLanded: 2, wantCI: 2, wantTokens: 11,
			wantAttribution: tokenAttributionStats{Attributed: 1, MainSessions: 10}, wantPhases: 2,
		},
		{
			days: 30, wantFirst: "2026-11-18", wantLanded: 3, wantCI: 3, wantTokens: 111,
			wantAttribution: tokenAttributionStats{Attributed: 1, MainSessions: 10, UnlinkedSubagents: 100}, wantPhases: 3,
		},
	}
	for _, tc := range cases {
		got := buildStats("example/app", checks, tokenDays, items, quality, now, loc, tc.days)
		statsAssertDailyDates(t, statsDatesOf(got.Returned.Trend, func(p returnedTrendPoint) string { return p.Date }),
			tc.wantFirst, "2026-12-17", tc.days)
		statsAssertDailyDates(t, statsDatesOf(got.Outcomes.Trend, func(p outcomeTrendPoint) string { return p.Date }),
			tc.wantFirst, "2026-12-17", tc.days)
		statsAssertDailyDates(t, statsDatesOf(got.Tokens.Trend, func(p tokenTrendPoint) string { return p.Date }),
			tc.wantFirst, "2026-12-17", tc.days)
		if got.Outcomes.UnitsLanded != tc.wantLanded {
			t.Errorf("days %d: units landed = %d, want %d", tc.days, got.Outcomes.UnitsLanded, tc.wantLanded)
		}
		if got.Returned.Count != tc.wantLanded {
			t.Errorf("days %d: returned count = %d, want %d", tc.days, got.Returned.Count, tc.wantLanded)
		}
		if got.CI.Count != tc.wantCI {
			t.Errorf("days %d: ci count = %d, want %d", tc.days, got.CI.Count, tc.wantCI)
		}
		if got.Tokens.Sum != tc.wantTokens {
			t.Errorf("days %d: tokens sum = %d, want %d", tc.days, got.Tokens.Sum, tc.wantTokens)
		}
		if got.Tokens.Attribution != tc.wantAttribution {
			t.Errorf("days %d: tokens attribution = %+v, want %+v", tc.days, got.Tokens.Attribution, tc.wantAttribution)
		}
		if len(got.Phases) != 1 || got.Phases[0].Count != tc.wantPhases {
			t.Errorf("days %d: phases = %+v, want one phase with count %d", tc.days, got.Phases, tc.wantPhases)
		}
		if got.ReportedContent.Required != 4 || got.ReportedContent.Missing != 1 {
			t.Errorf("days %d: reported content = %+v, want the given quality", tc.days, got.ReportedContent)
		}
	}
}

// TestStatsWindowBoundary checks phase, return, CI, token and outcome selection
// at the unified thirty-local-day window boundaries.
func TestStatsWindowBoundary(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	periodStart, periodEnd := statsPeriod(now, loc, statsFullDays)
	early := periodStart.Add(-time.Second)

	items := []statsItemData{
		statsItem(1, ledger.KindUnit, ledger.EventLanded, periodStart,
			[]ledger.EventRecord{statsReturned(1, periodStart)},
			[]ledger.Metric{{Item: 1, Name: "started..submitted", Value: 100, At: periodStart}},
		),
		statsItem(2, ledger.KindUnit, ledger.EventLanded, early,
			[]ledger.EventRecord{statsReturned(2, early)},
			[]ledger.Metric{{Item: 2, Name: "started..submitted", Value: 999, At: early}},
		),
		statsItem(3, ledger.KindUnit, ledger.EventLanded, now,
			[]ledger.EventRecord{statsReturned(3, now)},
			[]ledger.Metric{{Item: 3, Name: "started..submitted", Value: 200, At: now}},
		),
		statsItem(4, ledger.KindUnit, ledger.EventLanded, periodEnd,
			[]ledger.EventRecord{statsReturned(4, periodEnd)},
			[]ledger.Metric{{Item: 4, Name: "started..submitted", Value: 888, At: periodEnd}},
		),
		statsItem(5, ledger.KindUnit, ledger.EventLanded, periodEnd.Add(-time.Second),
			nil,
			[]ledger.Metric{{Item: 5, Name: "started..submitted", Value: 300, At: periodEnd.Add(-time.Second)}},
		),
	}
	checks := []train.CheckDuration{
		statsCheck(600, periodStart),
		statsCheck(999, early),
		statsCheck(400, now),
		statsCheck(888, now.Add(time.Second)),
	}
	tokenDays := map[telemetry.Day]projectTokenDay{
		"2026-11-18": statsTokenDay(telemetry.Tokens{Input: 30, Output: 20}, telemetry.Tokens{}, telemetry.Tokens{}),
		"2026-11-17": statsTokenDay(telemetry.Tokens{Input: 999}, telemetry.Tokens{}, telemetry.Tokens{}),
		"2026-12-17": statsTokenDay(telemetry.Tokens{CacheRead: 25}, telemetry.Tokens{}, telemetry.Tokens{}),
		"2026-12-18": statsTokenDay(telemetry.Tokens{Input: 888}, telemetry.Tokens{}, telemetry.Tokens{}),
	}

	got := buildStats("example/app", checks, tokenDays, items, reconcile.Quality{}, now, loc, statsFullDays)

	wantPhases := wireSlice[phaseStats]{{
		Kind:          ledger.KindUnit,
		Name:          "started..submitted",
		From:          ledger.EventStarted,
		FromLabel:     "In progress",
		To:            ledger.EventSubmitted,
		ToLabel:       "Submitted",
		MedianSeconds: 200,
		Count:         3,
		Trend: wireSlice[phaseTrendPoint]{
			{Date: "2026-11-18", MedianSeconds: 100, Count: 1},
			{Date: "2026-12-17", MedianSeconds: 250, Count: 2},
		},
	}}
	if !reflect.DeepEqual(got.Phases, wantPhases) {
		t.Errorf("phases = %#v, want %#v", got.Phases, wantPhases)
	}

	if got.Returned.Count != 2 {
		t.Errorf("returned count = %d, want 2", got.Returned.Count)
	}
	if gotCounts, want := statsReturnedCounts(got.Returned.Trend), map[string]int{"2026-11-18": 1, "2026-12-17": 1}; !reflect.DeepEqual(gotCounts, want) {
		t.Errorf("returned trend counts = %v, want %v", gotCounts, want)
	}
	if got.Outcomes.UnitsLanded != 3 || got.Outcomes.UnitsCompleted != 0 ||
		got.Outcomes.WorkItemsCompleted != 0 || got.Outcomes.TasksCompleted != 0 {
		t.Errorf("outcomes = %+v, want 3 landed units", got.Outcomes)
	}
	if gotCounts, want := statsOutcomeTrend(got.Outcomes.Trend), map[string]outcomeTrendPoint{
		"2026-11-18": {Date: "2026-11-18", UnitsLanded: 1},
		"2026-12-17": {Date: "2026-12-17", UnitsLanded: 2},
	}; !reflect.DeepEqual(gotCounts, want) {
		t.Errorf("outcome trend counts = %v, want %v", gotCounts, want)
	}

	if got.CI.MedianSeconds == nil || *got.CI.MedianSeconds != 500 {
		t.Errorf("ci median = %v, want 500", got.CI.MedianSeconds)
	}
	if got.CI.Count != 2 {
		t.Errorf("ci count = %d, want 2", got.CI.Count)
	}
	wantCITrend := wireSlice[ciTrendPoint]{
		{Date: "2026-11-18", MedianSeconds: 600, Count: 1},
		{Date: "2026-12-17", MedianSeconds: 400, Count: 1},
	}
	if !reflect.DeepEqual(got.CI.Trend, wantCITrend) {
		t.Errorf("ci trend = %#v, want %#v", got.CI.Trend, wantCITrend)
	}

	if got.Tokens.Sum != 75 || got.Tokens.Input != 30 || got.Tokens.Output != 20 || got.Tokens.CacheRead != 25 {
		t.Errorf("token totals = %+v, want sum 75 with 30/20/25", got.Tokens)
	}
	if gotSums, want := statsTokenSums(got.Tokens.Trend), map[string]int64{"2026-11-18": 50, "2026-12-17": 25}; !reflect.DeepEqual(gotSums, want) {
		t.Errorf("token trend sums = %v, want %v", gotSums, want)
	}
}

// TestStatsTransitionNames checks full transition names stay separate and all
// .. metric names on selected items are accepted like /api/v1/stats.
func TestStatsTransitionNames(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	ended := time.Date(2026, 12, 16, 12, 0, 0, 0, loc)
	item := statsItem(1, ledger.KindUnit, ledger.EventLanded, ended, nil, []ledger.Metric{
		{Item: 1, Name: "approved..boarded", Value: 3600, At: ended},
		{Item: 1, Name: "approved..started", Value: 6, At: ended},
		{Item: 1, Name: "replanned..started", Value: 12, At: ended},
		{Item: 1, Name: "started..bogus", Value: 13, At: ended},
		{Item: 1, Name: "started..submitted..approved", Value: 14, At: ended},
		{Item: 1, Name: "deploys", Value: 99, At: ended},
		{Item: 1, Name: "started.submitted", Value: 98, At: ended},
	})

	got := buildStats("example/app", nil, nil, []statsItemData{item}, reconcile.Quality{}, now, loc, statsFullDays)
	gotByMedian := make(map[int64]phaseStats, len(got.Phases))
	for _, phase := range got.Phases {
		gotByMedian[phase.MedianSeconds] = phase
	}
	want := map[int64]ledger.Event{
		3600: ledger.EventApproved,
		6:    ledger.EventApproved,
		12:   ledger.EventReplanned,
		13:   ledger.EventStarted,
		14:   ledger.EventStarted,
	}
	if len(got.Phases) != len(want) {
		t.Fatalf("phases = %+v, want %d groups", got.Phases, len(want))
	}
	for median, from := range want {
		phase, ok := gotByMedian[median]
		if !ok {
			t.Errorf("missing phase with median %d in %+v", median, got.Phases)
			continue
		}
		if phase.Kind != ledger.KindUnit || phase.From != from || phase.Count != 1 {
			t.Errorf("phase median %d = %+v, want kind unit from %q count 1", median, phase, from)
		}
	}
}

// TestStatsExclusionsAndKinds checks kind groups, withdrawn and open exclusion,
// and per-item medians for work items and tasks.
func TestStatsExclusionsAndKinds(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	ended := time.Date(2026, 12, 16, 12, 0, 0, 0, loc)
	outside := time.Date(2026, 11, 17, 23, 0, 0, 0, loc)

	items := []statsItemData{
		statsItem(1, ledger.KindUnit, ledger.EventLanded, ended, nil, []ledger.Metric{
			{Item: 1, Name: "started..submitted", Value: 10, At: ended},
			{Item: 1, Name: "started..withdrawn", Value: 7, At: ended},
			{Item: 1, Name: "deploys", Value: 99, At: ended},
			{Item: 1, Name: "started.submitted", Value: 98, At: ended},
		}),
		statsItem(2, ledger.KindUnit, ledger.EventCompleted, ended, nil,
			[]ledger.Metric{{Item: 2, Name: "started..submitted", Value: 20, At: ended}},
		),
		statsItem(3, ledger.KindUnit, ledger.EventWithdrawn, ended, nil,
			[]ledger.Metric{{Item: 3, Name: "started..submitted", Value: 30, At: ended}},
		),
		statsItem(4, ledger.KindUnit, ledger.EventStarted, time.Time{}, nil,
			[]ledger.Metric{{Item: 4, Name: "started..submitted", Value: 40, At: ended}},
		),
		statsItem(5, ledger.KindUnit, ledger.EventLanded, outside, nil,
			[]ledger.Metric{{Item: 5, Name: "started..submitted", Value: 50, At: ended}},
		),
		statsItem(10, ledger.KindWorkItem, ledger.EventCompleted, ended, []ledger.EventRecord{{
			Item: 10, Event: ledger.EventStarted, At: ended,
			Metrics: map[string]float64{"started..submitted": 50},
		}}, nil),
		statsItem(11, ledger.KindWorkItem, ledger.EventWithdrawn, ended, nil,
			[]ledger.Metric{{Item: 11, Name: "started..submitted", Value: 60, At: ended}},
		),
		statsItem(12, ledger.KindWorkItem, ledger.EventStarted, time.Time{}, nil,
			[]ledger.Metric{{Item: 12, Name: "started..submitted", Value: 70, At: ended}},
		),
		statsItem(20, ledger.KindTask, ledger.EventCompleted, ended, nil,
			[]ledger.Metric{{Item: 20, Name: "created..completed", Value: 80, At: ended}},
		),
		statsItem(21, ledger.KindTask, ledger.EventWithdrawn, ended, nil,
			[]ledger.Metric{{Item: 21, Name: "created..completed", Value: 90, At: ended}},
		),
		statsItem(22, ledger.KindTask, ledger.EventCreated, time.Time{}, nil,
			[]ledger.Metric{{Item: 22, Name: "created..completed", Value: 100, At: ended}},
		),
	}

	got := buildStats("example/app", nil, nil, items, reconcile.Quality{}, now, loc, statsFullDays)
	want := wireSlice[phaseStats]{
		{
			Kind: ledger.KindUnit, Name: "started..submitted",
			From: ledger.EventStarted, FromLabel: "In progress", To: ledger.EventSubmitted, ToLabel: "Submitted",
			MedianSeconds: 15, Count: 2,
			Trend: wireSlice[phaseTrendPoint]{{Date: "2026-12-16", MedianSeconds: 15, Count: 2}},
		},
		{
			Kind: ledger.KindUnit, Name: "started..withdrawn",
			From: ledger.EventStarted, FromLabel: "In progress", To: ledger.EventWithdrawn, ToLabel: "Withdrawn",
			MedianSeconds: 7, Count: 1,
			Trend: wireSlice[phaseTrendPoint]{{Date: "2026-12-16", MedianSeconds: 7, Count: 1}},
		},
		{
			Kind: ledger.KindWorkItem, Name: "started..submitted",
			From: ledger.EventStarted, FromLabel: "In progress", To: ledger.EventSubmitted, ToLabel: "Submitted",
			MedianSeconds: 50, Count: 1,
			Trend: wireSlice[phaseTrendPoint]{{Date: "2026-12-16", MedianSeconds: 50, Count: 1}},
		},
		{
			Kind: ledger.KindTask, Name: "created..completed",
			From: ledger.EventCreated, FromLabel: "Created", To: ledger.EventCompleted, ToLabel: "Completed",
			MedianSeconds: 80, Count: 1,
			Trend: wireSlice[phaseTrendPoint]{{Date: "2026-12-16", MedianSeconds: 80, Count: 1}},
		},
	}
	if !reflect.DeepEqual(got.Phases, want) {
		t.Errorf("phases = %#v, want %#v", got.Phases, want)
	}
	if got.Outcomes.UnitsLanded != 1 || got.Outcomes.UnitsCompleted != 1 ||
		got.Outcomes.WorkItemsCompleted != 1 || got.Outcomes.TasksCompleted != 1 {
		t.Errorf("outcomes = %+v, want one landed unit, one completed unit, one work item and one task", got.Outcomes)
	}
}

// TestStatsOutcomes checks the four outcome counts, their thirty-day trend,
// and the exclusion of withdrawn, open and out-of-window items.
func TestStatsOutcomes(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	periodStart, periodEnd := statsPeriod(now, loc, statsFullDays)
	at := func(day int, hour int) time.Time {
		return time.Date(2026, 12, day, hour, 0, 0, 0, loc)
	}

	items := []statsItemData{
		statsItem(1, ledger.KindUnit, ledger.EventLanded, at(1, 9), nil, nil),
		statsItem(2, ledger.KindUnit, ledger.EventLanded, at(2, 10), nil, nil),
		statsItem(3, ledger.KindUnit, ledger.EventCompleted, at(4, 11), nil, nil),
		statsItem(4, ledger.KindUnit, ledger.EventWithdrawn, at(5, 9), nil, nil),
		statsItem(5, ledger.KindUnit, ledger.EventStarted, time.Time{}, nil, nil),
		statsItem(6, ledger.KindWorkItem, ledger.EventCompleted, at(6, 9), nil, nil),
		statsItem(7, ledger.KindWorkItem, ledger.EventWithdrawn, at(7, 9), nil, nil),
		statsItem(8, ledger.KindTask, ledger.EventCompleted, at(8, 9), nil, nil),
		statsItem(9, ledger.KindTask, ledger.EventCompleted, at(9, 9), nil, nil),
		statsItem(10, ledger.KindUnit, ledger.EventLanded, periodStart.Add(-time.Second), nil, nil),
		statsItem(11, ledger.KindWorkItem, ledger.EventCompleted, periodEnd, nil, nil),
		statsItem(12, ledger.KindTask, ledger.EventCompleted, periodEnd.Add(time.Hour), nil, nil),
		statsItem(13, ledger.KindUnit, ledger.EventLanded, periodStart, nil, nil),
		statsItem(14, ledger.KindUnit, ledger.EventCompleted, periodEnd.Add(-time.Second), nil, nil),
	}

	got := buildStats("example/app", nil, nil, items, reconcile.Quality{}, now, loc, statsFullDays)
	if got.Outcomes.UnitsLanded != 3 || got.Outcomes.UnitsCompleted != 2 ||
		got.Outcomes.WorkItemsCompleted != 1 || got.Outcomes.TasksCompleted != 2 {
		t.Fatalf("outcomes = %+v, want 3 landed units, 2 completed units, 1 work item and 2 tasks", got.Outcomes)
	}
	statsAssertDailyDates(t, statsDatesOf(got.Outcomes.Trend, func(p outcomeTrendPoint) string { return p.Date }),
		"2026-11-18", "2026-12-17", 30)
	want := map[string]outcomeTrendPoint{
		"2026-11-18": {Date: "2026-11-18", UnitsLanded: 1},
		"2026-12-01": {Date: "2026-12-01", UnitsLanded: 1},
		"2026-12-02": {Date: "2026-12-02", UnitsLanded: 1},
		"2026-12-04": {Date: "2026-12-04", UnitsCompleted: 1},
		"2026-12-06": {Date: "2026-12-06", WorkItemsCompleted: 1},
		"2026-12-08": {Date: "2026-12-08", TasksCompleted: 1},
		"2026-12-09": {Date: "2026-12-09", TasksCompleted: 1},
		"2026-12-17": {Date: "2026-12-17", UnitsCompleted: 1},
	}
	if gotTrend := statsOutcomeTrend(got.Outcomes.Trend); !reflect.DeepEqual(gotTrend, want) {
		t.Errorf("outcome trend = %#v, want %#v", gotTrend, want)
	}
	var sums outcomeTrendPoint
	for _, point := range got.Outcomes.Trend {
		sums.UnitsLanded += point.UnitsLanded
		sums.UnitsCompleted += point.UnitsCompleted
		sums.WorkItemsCompleted += point.WorkItemsCompleted
		sums.TasksCompleted += point.TasksCompleted
	}
	if sums.UnitsLanded != got.Outcomes.UnitsLanded || sums.UnitsCompleted != got.Outcomes.UnitsCompleted ||
		sums.WorkItemsCompleted != got.Outcomes.WorkItemsCompleted || sums.TasksCompleted != got.Outcomes.TasksCompleted {
		t.Errorf("outcome trend sums = %+v, want totals from %+v", sums, got.Outcomes)
	}
}

// TestStatsPhaseGroupingOrder checks grouping by kind, source event and full
// transition name, their order, and the omission of empty groups.
func TestStatsPhaseGroupingOrder(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	ended := time.Date(2026, 12, 16, 12, 0, 0, 0, loc)

	items := []statsItemData{
		statsItem(1, ledger.KindUnit, ledger.EventLanded, ended, nil, []ledger.Metric{
			{Item: 1, Name: "created..dispatched", Value: 55, At: ended},
			{Item: 1, Name: "reopened..dispatched", Value: 44, At: ended},
			{Item: 1, Name: "dispatched..started", Value: 66, At: ended},
			{Item: 1, Name: "started..submitted", Value: 77, At: ended},
			{Item: 1, Name: "submitted..approved", Value: 88, At: ended},
			{Item: 1, Name: "returned..started", Value: 99, At: ended},
			{Item: 1, Name: "approved..boarded", Value: 111, At: ended},
			{Item: 1, Name: "approved..started", Value: 222, At: ended},
			{Item: 1, Name: "boarded..landed", Value: 122, At: ended},
			{Item: 1, Name: "unboarded..started", Value: 133, At: ended},
			{Item: 1, Name: "replanned..started", Value: 144, At: ended},
			{Item: 1, Name: "started..approved", Value: 177, At: ended},
		}),
		statsItem(2, ledger.KindWorkItem, ledger.EventCompleted, ended, nil, []ledger.Metric{
			{Item: 2, Name: "submitted..approved", Value: 22, At: ended},
			{Item: 2, Name: "started..submitted", Value: 33, At: ended},
		}),
		statsItem(3, ledger.KindTask, ledger.EventCompleted, ended, nil,
			[]ledger.Metric{{Item: 3, Name: "created..completed", Value: 11, At: ended}},
		),
	}

	got := buildStats("example/app", nil, nil, items, reconcile.Quality{}, now, loc, statsFullDays)
	want := []struct {
		kind   ledger.Kind
		from   ledger.Event
		label  string
		median int64
		count  int
	}{
		{ledger.KindUnit, ledger.EventCreated, "Created", 55, 1},
		{ledger.KindUnit, ledger.EventDispatched, "Dispatched", 66, 1},
		{ledger.KindUnit, ledger.EventReplanned, "Replanned", 144, 1},
		{ledger.KindUnit, ledger.EventStarted, "In progress", 177, 1},
		{ledger.KindUnit, ledger.EventStarted, "In progress", 77, 1},
		{ledger.KindUnit, ledger.EventSubmitted, "Submitted", 88, 1},
		{ledger.KindUnit, ledger.EventReturned, "Returned", 99, 1},
		{ledger.KindUnit, ledger.EventApproved, "Approved", 111, 1},
		{ledger.KindUnit, ledger.EventApproved, "Approved", 222, 1},
		{ledger.KindUnit, ledger.EventBoarded, "Boarded", 122, 1},
		{ledger.KindUnit, ledger.EventUnboarded, "Unboarded", 133, 1},
		{ledger.KindUnit, ledger.EventReopened, "Reopened", 44, 1},
		{ledger.KindWorkItem, ledger.EventStarted, "In progress", 33, 1},
		{ledger.KindWorkItem, ledger.EventSubmitted, "Submitted", 22, 1},
		{ledger.KindTask, ledger.EventCreated, "Created", 11, 1},
	}
	if len(got.Phases) != len(want) {
		t.Fatalf("got %d phase groups, want %d: %#v", len(got.Phases), len(want), got.Phases)
	}
	for i, expected := range want {
		phase := got.Phases[i]
		if phase.Kind != expected.kind || phase.From != expected.from || phase.FromLabel != expected.label {
			t.Errorf("phase %d = (%q, %q, %q), want (%q, %q, %q)",
				i, phase.Kind, phase.From, phase.FromLabel, expected.kind, expected.from, expected.label)
		}
		if phase.MedianSeconds != expected.median || phase.Count != expected.count {
			t.Errorf("phase %d median/count = %d/%d, want %d/%d",
				i, phase.MedianSeconds, phase.Count, expected.median, expected.count)
		}
		wantTrend := wireSlice[phaseTrendPoint]{{
			Date:          "2026-12-16",
			MedianSeconds: expected.median,
			Count:         expected.count,
		}}
		if !reflect.DeepEqual(phase.Trend, wantTrend) {
			t.Errorf("phase %d trend = %#v, want %#v", i, phase.Trend, wantTrend)
		}
	}
}

// TestStatsMedianRounding checks even and odd medians and rounding to whole seconds.
func TestStatsMedianRounding(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	ended := time.Date(2026, 12, 16, 12, 0, 0, 0, loc)

	var items []statsItemData
	var nextID ledger.ItemID
	add := func(name string, value float64) {
		nextID++
		items = append(items, statsItem(nextID, ledger.KindUnit, ledger.EventLanded, ended, nil, []ledger.Metric{
			{Item: nextID, Kind: ledger.KindUnit, Name: name, Value: value, At: ended},
		}))
	}
	add("created..dispatched", 1)
	add("created..dispatched", 2)
	add("dispatched..started", 1)
	add("dispatched..started", 2)
	add("dispatched..started", 3)
	add("dispatched..started", 4)
	add("started..submitted", 0.25)
	add("submitted..approved", 0.5)
	add("returned..started", 1.25)
	add("returned..started", 1.75)
	add("approved..boarded", 2.25)
	add("approved..boarded", 2.75)
	add("boarded..landed", 10)
	add("boarded..landed", 20)
	add("boarded..landed", 30)
	add("unboarded..started", 5)

	checks := []train.CheckDuration{
		statsCheck(3, ended),
		statsCheck(4, ended),
	}
	got := buildStats("example/app", checks, nil, items, reconcile.Quality{}, now, loc, statsFullDays)
	wantMedians := map[ledger.Event]int64{
		ledger.EventCreated:    2,
		ledger.EventDispatched: 3,
		ledger.EventStarted:    0,
		ledger.EventSubmitted:  1,
		ledger.EventReturned:   2,
		ledger.EventApproved:   3,
		ledger.EventBoarded:    20,
		ledger.EventUnboarded:  5,
	}
	if len(got.Phases) != len(wantMedians) {
		t.Fatalf("got %d phase groups, want %d: %#v", len(got.Phases), len(wantMedians), got.Phases)
	}
	for _, phase := range got.Phases {
		wantMedian, ok := wantMedians[phase.From]
		if !ok {
			t.Fatalf("unexpected phase from %q", phase.From)
		}
		if phase.MedianSeconds != wantMedian {
			t.Errorf("phase %q median = %d, want %d", phase.From, phase.MedianSeconds, wantMedian)
		}
		if len(phase.Trend) != 1 || phase.Trend[0].MedianSeconds != wantMedian || phase.Trend[0].Count != phase.Count {
			t.Errorf("phase %q trend = %#v, want one point with median %d and count %d",
				phase.From, phase.Trend, wantMedian, phase.Count)
		}
	}
	if got.CI.MedianSeconds == nil || *got.CI.MedianSeconds != 4 {
		t.Errorf("ci median = %v, want 4", got.CI.MedianSeconds)
	}
	if len(got.CI.Trend) != 1 || got.CI.Trend[0].MedianSeconds != 4 || got.CI.Trend[0].Count != 2 {
		t.Errorf("ci trend = %#v, want one point with median 4 and count 2", got.CI.Trend)
	}
}

// TestStatsReturnsAligned checks that returns count returned events on selected
// landed/completed units, including backfilled events, bucketed by EndedAt date.
func TestStatsReturnsAligned(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	dec10 := time.Date(2026, 12, 10, 12, 0, 0, 0, loc)
	dec12 := time.Date(2026, 12, 12, 12, 0, 0, 0, loc)
	dec15 := time.Date(2026, 12, 15, 12, 0, 0, 0, loc)

	items := []statsItemData{
		statsItem(1, ledger.KindUnit, ledger.EventLanded, dec10, []ledger.EventRecord{
			{Item: 1, Event: ledger.EventReturned, At: now.Add(-60 * 24 * time.Hour), Backfilled: true},
			{Item: 1, Event: ledger.EventReturned, At: dec10},
		}, nil),
		statsItem(2, ledger.KindUnit, ledger.EventCompleted, dec12, []ledger.EventRecord{
			{Item: 2, Event: ledger.EventReturned, At: dec12},
		}, nil),
		statsItem(3, ledger.KindUnit, ledger.EventWithdrawn, dec15, []ledger.EventRecord{
			{Item: 3, Event: ledger.EventReturned, At: dec15},
		}, nil),
		statsItem(4, ledger.KindUnit, ledger.EventStarted, time.Time{}, []ledger.EventRecord{
			{Item: 4, Event: ledger.EventReturned, At: dec15},
		}, nil),
		statsItem(5, ledger.KindWorkItem, ledger.EventCompleted, dec10, []ledger.EventRecord{
			{Item: 5, Event: ledger.EventReturned, At: dec10},
		}, nil),
		statsItem(6, ledger.KindUnit, ledger.EventLanded, dec15, nil, nil),
	}

	got := buildStats("example/app", nil, nil, items, reconcile.Quality{}, now, loc, statsFullDays)
	if got.Returned.Count != 3 {
		t.Errorf("returned count = %d, want 3", got.Returned.Count)
	}
	want := map[string]int{"2026-12-10": 2, "2026-12-12": 1}
	if gotCounts := statsReturnedCounts(got.Returned.Trend); !reflect.DeepEqual(gotCounts, want) {
		t.Errorf("returned trend counts = %v, want %v", gotCounts, want)
	}
	if total := statsReturnedTrendTotal(got.Returned.Trend); total != got.Returned.Count {
		t.Errorf("returned trend total = %d, want %d", total, got.Returned.Count)
	}
}

// TestStatsTimezones checks date assignment in different time zones and across daylight saving transitions.
func TestStatsTimezones(t *testing.T) {
	t.Parallel()

	t.Run("two zones place one record on different dates", func(t *testing.T) {
		now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
		at := time.Date(2026, 12, 16, 23, 30, 0, 0, time.UTC)
		items := []statsItemData{
			statsItem(1, ledger.KindUnit, ledger.EventLanded, at,
				[]ledger.EventRecord{statsReturned(1, at)},
				[]ledger.Metric{{Item: 1, Name: "started..submitted", Value: 30, At: at}},
			),
		}
		checks := []train.CheckDuration{statsCheck(60, at)}

		cases := []struct {
			name string
			loc  *time.Location
			date string
		}{
			{"east", time.FixedZone("UTC+8", 8*60*60), "2026-12-17"},
			{"west", time.FixedZone("UTC-5", -5*60*60), "2026-12-16"},
		}
		for _, tc := range cases {
			tokenDays := map[telemetry.Day]projectTokenDay{
				telemetry.Day(tc.date): statsTokenDay(telemetry.Tokens{Input: 40, Output: 30}, telemetry.Tokens{}, telemetry.Tokens{}),
			}
			got := buildStats("example/app", checks, tokenDays, items, reconcile.Quality{}, now, tc.loc, statsFullDays)
			if sums := statsTokenSums(got.Tokens.Trend); !reflect.DeepEqual(sums, map[string]int64{tc.date: 70}) {
				t.Errorf("%s token trend sums = %v, want {%s: 70}", tc.name, sums, tc.date)
			}
			if got.Tokens.Sum != 70 || got.Tokens.Input != 40 || got.Tokens.Output != 30 {
				t.Errorf("%s token totals = %+v, want sum 70 with 40/30", tc.name, got.Tokens)
			}
			if counts := statsReturnedCounts(got.Returned.Trend); !reflect.DeepEqual(counts, map[string]int{tc.date: 1}) {
				t.Errorf("%s returned trend counts = %v, want {%s: 1}", tc.name, counts, tc.date)
			}
			if got.Returned.Count != 1 {
				t.Errorf("%s returned count = %d, want 1", tc.name, got.Returned.Count)
			}
			wantPhaseTrend := wireSlice[phaseTrendPoint]{{Date: tc.date, MedianSeconds: 30, Count: 1}}
			if len(got.Phases) != 1 || !reflect.DeepEqual(got.Phases[0].Trend, wantPhaseTrend) {
				t.Errorf("%s phases = %#v, want one group with trend %#v", tc.name, got.Phases, wantPhaseTrend)
			}
			wantCITrend := wireSlice[ciTrendPoint]{{Date: tc.date, MedianSeconds: 60, Count: 1}}
			if !reflect.DeepEqual(got.CI.Trend, wantCITrend) {
				t.Errorf("%s ci trend = %#v, want %#v", tc.name, got.CI.Trend, wantCITrend)
			}
		}
	})

	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load America/New_York: %v", err)
	}
	dstCases := []struct {
		name      string
		now       time.Time
		records   []time.Time
		wantFirst string
		wantLast  string
	}{
		{
			name: "spring forward",
			now:  time.Date(2026, 3, 10, 12, 0, 0, 0, loc),
			records: []time.Time{
				time.Date(2026, 3, 8, 6, 30, 0, 0, time.UTC),
				time.Date(2026, 3, 8, 7, 30, 0, 0, time.UTC),
			},
			wantFirst: "2026-02-09",
			wantLast:  "2026-03-10",
		},
		{
			name: "fall back",
			now:  time.Date(2026, 11, 3, 12, 0, 0, 0, loc),
			records: []time.Time{
				time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC),
				time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC),
			},
			wantFirst: "2026-10-05",
			wantLast:  "2026-11-03",
		},
	}
	for _, tc := range dstCases {
		day := tc.records[0].In(loc).Format("2006-01-02")
		if other := tc.records[1].In(loc).Format("2006-01-02"); other != day {
			t.Fatalf("%s test records fall on different days %q and %q", tc.name, day, other)
		}
		tokenDays := map[telemetry.Day]projectTokenDay{
			telemetry.Day(day): statsTokenDay(telemetry.Tokens{Input: 10, Output: 20}, telemetry.Tokens{}, telemetry.Tokens{}),
		}
		items := []statsItemData{{
			Item: ledger.Item{ID: 1, Kind: ledger.KindUnit, Status: ledger.EventLanded, Ended: true, EndedAt: tc.records[0]},
			Events: []ledger.EventRecord{
				{Item: 1, Event: ledger.EventReturned, At: tc.records[0]},
				{Item: 1, Event: ledger.EventReturned, At: tc.records[1]},
			},
		}}
		got := buildStats("example/app", nil, tokenDays, items, reconcile.Quality{}, tc.now, loc, statsFullDays)

		tokenDates := statsDatesOf(got.Tokens.Trend, func(p tokenTrendPoint) string { return p.Date })
		statsAssertDailyDates(t, tokenDates, tc.wantFirst, tc.wantLast, 30)
		if sums := statsTokenSums(got.Tokens.Trend); !reflect.DeepEqual(sums, map[string]int64{day: 30}) {
			t.Errorf("%s token trend sums = %v, want {%s: 30}", tc.name, sums, day)
		}
		returnedDates := statsDatesOf(got.Returned.Trend, func(p returnedTrendPoint) string { return p.Date })
		statsAssertDailyDates(t, returnedDates, tc.wantFirst, tc.wantLast, 30)
		if counts := statsReturnedCounts(got.Returned.Trend); !reflect.DeepEqual(counts, map[string]int{day: 2}) {
			t.Errorf("%s returned trend counts = %v, want {%s: 2}", tc.name, counts, day)
		}
		if got.Returned.Count != 2 {
			t.Errorf("%s returned count = %d, want 2", tc.name, got.Returned.Count)
		}
	}
}

const statsDSTChildEnv = "DASHBOARD_STATS_DST_CHILD"

// TestStatsDstMidnightSwitch checks date sequences when daylight saving starts
// at local midnight, where local midnight does not exist on the switch day. It
// runs the cases in a child test process with a timeout and memory limit so a
// regression fails instead of growing the test process without bound.
func TestStatsDstMidnightSwitch(t *testing.T) {
	t.Parallel()

	if os.Getenv(statsDSTChildEnv) == "1" {
		statsAssertDstMidnightSwitch(t)
		return
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.v")
	cmd.Env = append(os.Environ(), statsDSTChildEnv+"=1", "GOMEMLIMIT=64MiB")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("DST midnight switch check failed: %v\n%s", err, out)
	}
}

func statsAssertDstMidnightSwitch(t *testing.T) {
	t.Helper()

	cases := []struct {
		name      string
		zone      string
		now       func(loc *time.Location) time.Time
		wantFirst string
		wantLast  string
		switchDay string
	}{
		{
			name:      "Santiago switch day noon",
			zone:      "America/Santiago",
			now:       func(loc *time.Location) time.Time { return time.Date(2026, 9, 6, 12, 0, 0, 0, loc) },
			wantFirst: "2026-08-08",
			wantLast:  "2026-09-06",
			switchDay: "2026-09-06",
		},
		{
			name:      "Santiago absolute now",
			zone:      "America/Santiago",
			now:       func(*time.Location) time.Time { return time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC) },
			wantFirst: "2026-08-12",
			wantLast:  "2026-09-10",
			switchDay: "2026-09-06",
		},
		{
			name:      "Havana switch day noon",
			zone:      "America/Havana",
			now:       func(loc *time.Location) time.Time { return time.Date(2026, 3, 8, 12, 0, 0, 0, loc) },
			wantFirst: "2026-02-07",
			wantLast:  "2026-03-08",
			switchDay: "2026-03-08",
		},
		{
			name:      "Azores switch day noon",
			zone:      "Atlantic/Azores",
			now:       func(loc *time.Location) time.Time { return time.Date(2026, 3, 29, 12, 0, 0, 0, loc) },
			wantFirst: "2026-02-28",
			wantLast:  "2026-03-29",
			switchDay: "2026-03-29",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatalf("load %s: %v", tc.zone, err)
			}
			now := tc.now(loc)
			switchDate, err := time.ParseInLocation("2006-01-02", tc.switchDay, loc)
			if err != nil {
				t.Fatalf("parse switch day %s: %v", tc.switchDay, err)
			}
			at := switchDate.Add(10*time.Hour + 30*time.Minute)
			if got := at.Format("2006-01-02"); got != tc.switchDay {
				t.Fatalf("test record lands on %s, want switch day %s", got, tc.switchDay)
			}

			tokenDays := map[telemetry.Day]projectTokenDay{
				telemetry.Day(tc.switchDay): statsTokenDay(telemetry.Tokens{Input: 123}, telemetry.Tokens{}, telemetry.Tokens{}),
			}
			items := []statsItemData{{
				Item:   ledger.Item{ID: 1, Kind: ledger.KindUnit, Status: ledger.EventLanded, Ended: true, EndedAt: at},
				Events: []ledger.EventRecord{statsReturned(1, at)},
			}}
			got := buildStats("example/app", nil, tokenDays, items, reconcile.Quality{}, now, loc, statsFullDays)

			tokenDates := statsDatesOf(got.Tokens.Trend, func(p tokenTrendPoint) string { return p.Date })
			statsAssertDailyDates(t, tokenDates, tc.wantFirst, tc.wantLast, 30)
			returnedDates := statsDatesOf(got.Returned.Trend, func(p returnedTrendPoint) string { return p.Date })
			statsAssertDailyDates(t, returnedDates, tc.wantFirst, tc.wantLast, 30)

			for _, dates := range [][]string{tokenDates, returnedDates} {
				count := 0
				for _, date := range dates {
					if date == tc.switchDay {
						count++
					}
				}
				if count != 1 {
					t.Errorf("switch day %s appears %d times, want 1: %v", tc.switchDay, count, dates)
				}
			}
			if sums := statsTokenSums(got.Tokens.Trend); !reflect.DeepEqual(sums, map[string]int64{tc.switchDay: 123}) {
				t.Errorf("token trend sums = %v, want {%s: 123}", sums, tc.switchDay)
			}
			if got.Tokens.Sum != 123 {
				t.Errorf("tokens sum = %d, want 123", got.Tokens.Sum)
			}
			if counts := statsReturnedCounts(got.Returned.Trend); !reflect.DeepEqual(counts, map[string]int{tc.switchDay: 1}) {
				t.Errorf("returned trend counts = %v, want {%s: 1}", counts, tc.switchDay)
			}
			if got.Returned.Count != 1 {
				t.Errorf("returned count = %d, want 1", got.Returned.Count)
			}

			week := buildStats("example/app", nil, tokenDays, items, reconcile.Quality{}, now, loc, 7)
			weekDates := statsDatesOf(week.Tokens.Trend, func(p tokenTrendPoint) string { return p.Date })
			if len(weekDates) != 7 || weekDates[len(weekDates)-1] != tc.wantLast {
				t.Fatalf("seven day token dates = %v, want 7 dates ending %s", weekDates, tc.wantLast)
			}
			weekSwitch := 0
			for _, date := range weekDates {
				if date == tc.switchDay {
					weekSwitch++
				}
			}
			if weekSwitch != 1 {
				t.Errorf("switch day %s appears %d times in the seven day window, want 1: %v", tc.switchDay, weekSwitch, weekDates)
			}
			if week.Tokens.Sum != 123 || week.Returned.Count != 1 {
				t.Errorf("seven day tokens sum %d, returned %d, want 123 and 1", week.Tokens.Sum, week.Returned.Count)
			}
		})
	}
}
