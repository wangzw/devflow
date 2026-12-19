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
)

func statsMetric(name string, value float64, at time.Time) ledger.Metric {
	return ledger.Metric{Name: name, Value: value, At: at}
}

func statsPhaseMetric(kind ledger.Kind, name string, value float64, at time.Time) ledger.Metric {
	return ledger.Metric{Kind: kind, Name: name, Value: value, At: at}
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
		f.tel.linkTokensCalls[0].from != "2026-11-17" || f.tel.linkTokensCalls[0].to != today {
		t.Errorf("LinkTokensByDay calls = %+v, want links [10] from 2026-11-17 to %s", f.tel.linkTokensCalls, today)
	}

	metricsBefore := len(f.led.metricFilters)
	f.tel.linkTokens = append(f.tel.linkTokens, dataLinkTokenRow{
		link: 10, day: today, tokens: telemetry.Tokens{Input: 500},
	})
	second := f.readOK(t, app.Name)
	if len(second.Stats) != 1 || second.Stats[0].Tokens.Sum != 1000500 {
		t.Fatalf("stats after telemetry update = %+v, want token sum 1000500", second.Stats)
	}
	if len(f.led.metricFilters) != metricsBefore {
		t.Errorf("Metrics calls after telemetry update = %d, want %d from the stats cache", len(f.led.metricFilters), metricsBefore)
	}
	if len(f.tel.linkTokensCalls) != 2 {
		t.Errorf("LinkTokensByDay calls = %d, want 2 fresh reads", len(f.tel.linkTokensCalls))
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
			if call.from != "2026-11-17" || call.to != nowDay {
				t.Errorf("app LinkTokensByDay range = %s..%s, want 2026-11-17..%s", call.from, call.to, nowDay)
			}
		}
	}
	if !found {
		t.Errorf("LinkTokensByDay calls = %+v, want app links [20 21 22 23]", f.tel.linkTokensCalls)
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
	if len(resp.Stats) != 1 || resp.Stats[0].Tokens.Sum != 600 {
		t.Fatalf("stats = %+v, want 600 from local days 2026-11-16..2026-12-16", resp.Stats)
	}
	if len(f.tel.linkTokensCalls) != 1 ||
		f.tel.linkTokensCalls[0].from != "2026-11-16" || f.tel.linkTokensCalls[0].to != "2026-12-16" {
		t.Errorf("LinkTokensByDay calls = %+v, want range 2026-11-16..2026-12-16", f.tel.linkTokensCalls)
	}
	points := make(map[string]tokenTrendPoint, len(resp.Stats[0].Tokens.Trend))
	for _, point := range resp.Stats[0].Tokens.Trend {
		points[point.Date] = point
	}
	if points["2026-11-16"].Input != 100 || points["2026-11-17"].Input != 200 ||
		points["2026-12-16"].Output != 300 || points["2026-12-17"].Sum != 0 {
		t.Errorf("token trend = %+v, want local days at window ends only", resp.Stats[0].Tokens.Trend)
	}
}

// TestStatsEmpty checks the output for a project with no records.
func TestStatsEmpty(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)

	got := buildStats("example/app", nil, nil, nil, reconcile.Quality{}, now, loc)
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
		"2026-11-17", "2026-12-17", 31)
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
	statsAssertDailyDates(t, statsDatesOf(got.Tokens.Trend, func(p tokenTrendPoint) string { return p.Date }),
		"2026-11-17", "2026-12-17", 31)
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
}

// TestStatsReportedContent checks that buildStats copies every reported-content
// quality figure into the project statistics without adding a trend.
func TestStatsReportedContent(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	quality := reconcile.Quality{Required: 40, Missing: 3, Mismatched: 1, Corrected: 5}

	got := buildStats("example/app", nil, nil, nil, quality, now, loc)
	want := reportedContentStats{Required: 40, Missing: 3, Mismatched: 1, Corrected: 5}
	if got.ReportedContent != want {
		t.Errorf("reported content = %+v, want %+v", got.ReportedContent, want)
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

	metrics := []ledger.Metric{
		statsPhaseMetric(ledger.KindUnit, "started..submitted", 100, dec16a),
		statsPhaseMetric(ledger.KindUnit, "started..submitted", 200, dec16b),
		statsPhaseMetric(ledger.KindUnit, "started..submitted", 50, dec10),
		statsMetric("target-ci", 600, dec15),
		statsMetric("target-ci", 900, dec15),
		statsMetric("target-ci", 300, dec14),
		statsMetric("tokens", 100, dec16a),
		statsMetric("tokens", 250, dec16b),
		statsMetric("tokens", 50, dec15),
		statsPhaseMetric(ledger.KindUnit, "deploys", 99, dec16a),
	}
	tokenDays := map[telemetry.Day]telemetry.Tokens{
		"2026-12-15": {Input: 20, Output: 10, CacheRead: 15, CacheCreation: 5},
		"2026-12-16": {Input: 150, Output: 80, CacheRead: 70, CacheCreation: 50},
	}
	returned := []ledger.EventRecord{
		{Event: ledger.EventReturned, At: dec16a, Backfilled: true},
		{Event: ledger.EventReturned, At: dec16b},
		{Event: ledger.EventReturned, At: dec12},
	}

	got := buildStats("example/app", metrics, tokenDays, returned, reconcile.Quality{}, now, loc)
	if got.Project != "example/app" {
		t.Errorf("project = %q, want %q", got.Project, "example/app")
	}

	wantPhases := wireSlice[phaseStats]{{
		Kind:          ledger.KindUnit,
		From:          ledger.EventStarted,
		FromLabel:     "In progress",
		MedianSeconds: 100,
		Count:         3,
		Trend: wireSlice[phaseTrendPoint]{
			{Date: "2026-12-10", MedianSeconds: 50, Count: 1},
			{Date: "2026-12-16", MedianSeconds: 150, Count: 2},
		},
	}}
	if !reflect.DeepEqual(got.Phases, wantPhases) {
		t.Errorf("phases = %#v, want %#v", got.Phases, wantPhases)
	}

	if got.Returned.Count != 3 {
		t.Errorf("returned count = %d, want 3", got.Returned.Count)
	}
	statsAssertDailyDates(t, statsDatesOf(got.Returned.Trend, func(p returnedTrendPoint) string { return p.Date }),
		"2026-11-17", "2026-12-17", 31)
	if gotCounts, want := statsReturnedCounts(got.Returned.Trend), map[string]int{"2026-12-12": 1, "2026-12-16": 2}; !reflect.DeepEqual(gotCounts, want) {
		t.Errorf("returned trend counts = %v, want %v", gotCounts, want)
	}
	if total := statsReturnedTrendTotal(got.Returned.Trend); total != 3 {
		t.Errorf("returned trend total = %d, want 3", total)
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
	statsAssertDailyDates(t, statsDatesOf(got.Tokens.Trend, func(p tokenTrendPoint) string { return p.Date }),
		"2026-11-17", "2026-12-17", 31)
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

// TestStatsWindowBoundary checks that the window includes the start and now instants and excludes one second outside.
func TestStatsWindowBoundary(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	start := now.Add(-30 * 24 * time.Hour)
	early := start.Add(-time.Second)
	after := now.Add(time.Second)

	metrics := []ledger.Metric{
		statsPhaseMetric(ledger.KindUnit, "started..submitted", 100, start),
		statsPhaseMetric(ledger.KindUnit, "started..submitted", 999, early),
		statsPhaseMetric(ledger.KindUnit, "started..submitted", 200, now),
		statsPhaseMetric(ledger.KindUnit, "started..submitted", 888, after),
		statsMetric("target-ci", 600, start),
		statsMetric("target-ci", 999, early),
		statsMetric("target-ci", 400, now),
		statsMetric("target-ci", 888, after),
		statsMetric("tokens", 50, start),
		statsMetric("tokens", 999, early),
		statsMetric("tokens", 25, now),
		statsMetric("tokens", 888, after),
	}
	tokenDays := map[telemetry.Day]telemetry.Tokens{
		"2026-11-17": {Input: 30, Output: 20},
		"2026-11-16": {Input: 999},
		"2026-12-17": {CacheRead: 25},
		"2026-12-18": {Input: 888},
	}
	returned := []ledger.EventRecord{
		{Event: ledger.EventReturned, At: start},
		{Event: ledger.EventReturned, At: early},
		{Event: ledger.EventReturned, At: now},
		{Event: ledger.EventReturned, At: after},
	}

	got := buildStats("example/app", metrics, tokenDays, returned, reconcile.Quality{}, now, loc)

	wantPhases := wireSlice[phaseStats]{{
		Kind:          ledger.KindUnit,
		From:          ledger.EventStarted,
		FromLabel:     "In progress",
		MedianSeconds: 150,
		Count:         2,
		Trend: wireSlice[phaseTrendPoint]{
			{Date: "2026-11-17", MedianSeconds: 100, Count: 1},
			{Date: "2026-12-17", MedianSeconds: 200, Count: 1},
		},
	}}
	if !reflect.DeepEqual(got.Phases, wantPhases) {
		t.Errorf("phases = %#v, want %#v", got.Phases, wantPhases)
	}

	if got.Returned.Count != 2 {
		t.Errorf("returned count = %d, want 2", got.Returned.Count)
	}
	if gotCounts, want := statsReturnedCounts(got.Returned.Trend), map[string]int{"2026-11-17": 1, "2026-12-17": 1}; !reflect.DeepEqual(gotCounts, want) {
		t.Errorf("returned trend counts = %v, want %v", gotCounts, want)
	}

	if got.CI.MedianSeconds == nil || *got.CI.MedianSeconds != 500 {
		t.Errorf("ci median = %v, want 500", got.CI.MedianSeconds)
	}
	if got.CI.Count != 2 {
		t.Errorf("ci count = %d, want 2", got.CI.Count)
	}
	wantCITrend := wireSlice[ciTrendPoint]{
		{Date: "2026-11-17", MedianSeconds: 600, Count: 1},
		{Date: "2026-12-17", MedianSeconds: 400, Count: 1},
	}
	if !reflect.DeepEqual(got.CI.Trend, wantCITrend) {
		t.Errorf("ci trend = %#v, want %#v", got.CI.Trend, wantCITrend)
	}

	if got.Tokens.Sum != 75 || got.Tokens.Input != 30 || got.Tokens.Output != 20 || got.Tokens.CacheRead != 25 {
		t.Errorf("token totals = %+v, want sum 75 with 30/20/25", got.Tokens)
	}
	if gotSums, want := statsTokenSums(got.Tokens.Trend), map[string]int64{"2026-11-17": 50, "2026-12-17": 25}; !reflect.DeepEqual(gotSums, want) {
		t.Errorf("token trend sums = %v, want %v", gotSums, want)
	}
}

// TestStatsExclusions checks that withdrawals, durations starting from ended states, and non-duration names are left out.
func TestStatsExclusions(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, loc)

	metrics := []ledger.Metric{
		statsPhaseMetric(ledger.KindUnit, "started..withdrawn", 100, at),
		statsPhaseMetric(ledger.KindUnit, "landed..reopened", 200, at),
		statsPhaseMetric(ledger.KindUnit, "completed..reopened", 300, at),
		statsPhaseMetric(ledger.KindUnit, "withdrawn..reopened", 400, at),
		statsPhaseMetric(ledger.KindUnit, "started..landed", 500, at),
		statsPhaseMetric(ledger.KindUnit, "boarded..landed", 600, at),
		statsPhaseMetric(ledger.KindUnit, "replanned..started", 700, at),
		statsPhaseMetric(ledger.KindUnit, "started..replanned", 800, at),
		statsPhaseMetric(ledger.KindUnit, "started..bogus", 900, at),
		statsPhaseMetric(ledger.KindUnit, "bogus..started", 1000, at),
		statsPhaseMetric(ledger.KindUnit, "started..submitted..approved", 1100, at),
		statsPhaseMetric(ledger.KindUnit, "started.submitted", 1200, at),
		statsPhaseMetric(ledger.KindWorkItem, "started..approved", 10, at),
		statsPhaseMetric(ledger.KindTask, "created..completed", 20, at),
	}

	got := buildStats("example/app", metrics, nil, nil, reconcile.Quality{}, now, loc)
	want := wireSlice[phaseStats]{
		{
			Kind: ledger.KindUnit, From: ledger.EventStarted, FromLabel: "In progress",
			MedianSeconds: 500, Count: 1,
			Trend: wireSlice[phaseTrendPoint]{{Date: "2026-12-16", MedianSeconds: 500, Count: 1}},
		},
		{
			Kind: ledger.KindUnit, From: ledger.EventBoarded, FromLabel: "Boarded",
			MedianSeconds: 600, Count: 1,
			Trend: wireSlice[phaseTrendPoint]{{Date: "2026-12-16", MedianSeconds: 600, Count: 1}},
		},
		{
			Kind: ledger.KindWorkItem, From: ledger.EventStarted, FromLabel: "In progress",
			MedianSeconds: 10, Count: 1,
			Trend: wireSlice[phaseTrendPoint]{{Date: "2026-12-16", MedianSeconds: 10, Count: 1}},
		},
		{
			Kind: ledger.KindTask, From: ledger.EventCreated, FromLabel: "Created",
			MedianSeconds: 20, Count: 1,
			Trend: wireSlice[phaseTrendPoint]{{Date: "2026-12-16", MedianSeconds: 20, Count: 1}},
		},
	}
	if !reflect.DeepEqual(got.Phases, want) {
		t.Errorf("phases = %#v, want %#v", got.Phases, want)
	}
}

// TestStatsPhaseGroupingOrder checks grouping by kind and from event, their order, and the omission of empty groups.
func TestStatsPhaseGroupingOrder(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, loc)

	metrics := []ledger.Metric{
		statsPhaseMetric(ledger.KindTask, "created..completed", 11, at),
		statsPhaseMetric(ledger.KindWorkItem, "submitted..approved", 22, at),
		statsPhaseMetric(ledger.KindWorkItem, "started..submitted", 33, at),
		statsPhaseMetric(ledger.KindUnit, "reopened..dispatched", 44, at),
		statsPhaseMetric(ledger.KindUnit, "created..dispatched", 55, at),
		statsPhaseMetric(ledger.KindUnit, "dispatched..started", 66, at),
		statsPhaseMetric(ledger.KindUnit, "started..submitted", 77, at),
		statsPhaseMetric(ledger.KindUnit, "submitted..approved", 88, at),
		statsPhaseMetric(ledger.KindUnit, "returned..started", 99, at),
		statsPhaseMetric(ledger.KindUnit, "approved..boarded", 111, at),
		statsPhaseMetric(ledger.KindUnit, "boarded..landed", 122, at),
		statsPhaseMetric(ledger.KindUnit, "unboarded..started", 133, at),
		statsPhaseMetric(ledger.KindUnit, "started..approved", 177, at),
	}

	got := buildStats("example/app", metrics, nil, nil, reconcile.Quality{}, now, loc)
	want := []struct {
		kind   ledger.Kind
		from   ledger.Event
		label  string
		median int64
		count  int
	}{
		{ledger.KindUnit, ledger.EventCreated, "Created", 55, 1},
		{ledger.KindUnit, ledger.EventDispatched, "Dispatched", 66, 1},
		{ledger.KindUnit, ledger.EventStarted, "In progress", 127, 2},
		{ledger.KindUnit, ledger.EventSubmitted, "Submitted", 88, 1},
		{ledger.KindUnit, ledger.EventReturned, "Returned", 99, 1},
		{ledger.KindUnit, ledger.EventApproved, "Approved", 111, 1},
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
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, loc)

	metrics := []ledger.Metric{
		statsPhaseMetric(ledger.KindUnit, "created..dispatched", 1, at),
		statsPhaseMetric(ledger.KindUnit, "created..dispatched", 2, at),
		statsPhaseMetric(ledger.KindUnit, "dispatched..started", 1, at),
		statsPhaseMetric(ledger.KindUnit, "dispatched..started", 2, at),
		statsPhaseMetric(ledger.KindUnit, "dispatched..started", 3, at),
		statsPhaseMetric(ledger.KindUnit, "dispatched..started", 4, at),
		statsPhaseMetric(ledger.KindUnit, "started..submitted", 0.25, at),
		statsPhaseMetric(ledger.KindUnit, "submitted..approved", 0.5, at),
		statsPhaseMetric(ledger.KindUnit, "returned..started", 1.25, at),
		statsPhaseMetric(ledger.KindUnit, "returned..started", 1.75, at),
		statsPhaseMetric(ledger.KindUnit, "approved..boarded", 2.25, at),
		statsPhaseMetric(ledger.KindUnit, "approved..boarded", 2.75, at),
		statsPhaseMetric(ledger.KindUnit, "boarded..landed", 10, at),
		statsPhaseMetric(ledger.KindUnit, "boarded..landed", 20, at),
		statsPhaseMetric(ledger.KindUnit, "boarded..landed", 30, at),
		statsPhaseMetric(ledger.KindUnit, "unboarded..started", 5, at),
		statsMetric("target-ci", 3, at),
		statsMetric("target-ci", 4, at),
	}

	got := buildStats("example/app", metrics, nil, nil, reconcile.Quality{}, now, loc)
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
			t.Fatalf("unexpected phase group %q", phase.From)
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

// TestStatsTimezones checks date assignment in different time zones and across daylight saving transitions.
func TestStatsTimezones(t *testing.T) {
	t.Parallel()

	t.Run("two zones place one record on different dates", func(t *testing.T) {
		now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
		at := time.Date(2026, 12, 16, 23, 30, 0, 0, time.UTC)
		metrics := []ledger.Metric{
			statsPhaseMetric(ledger.KindUnit, "started..submitted", 30, at),
			statsMetric("target-ci", 60, at),
			statsMetric("tokens", 70, at),
		}
		returned := []ledger.EventRecord{{Event: ledger.EventReturned, At: at}}

		cases := []struct {
			name string
			loc  *time.Location
			date string
		}{
			{"east", time.FixedZone("UTC+8", 8*60*60), "2026-12-17"},
			{"west", time.FixedZone("UTC-5", -5*60*60), "2026-12-16"},
		}
		for _, tc := range cases {
			tokenDays := map[telemetry.Day]telemetry.Tokens{
				telemetry.Day(tc.date): {Input: 40, Output: 30},
			}
			got := buildStats("example/app", metrics, tokenDays, returned, reconcile.Quality{}, now, tc.loc)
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
			wantFirst: "2026-02-08",
			wantLast:  "2026-03-10",
		},
		{
			name: "fall back",
			now:  time.Date(2026, 11, 3, 12, 0, 0, 0, loc),
			records: []time.Time{
				time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC),
				time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC),
			},
			wantFirst: "2026-10-04",
			wantLast:  "2026-11-03",
		},
	}
	for _, tc := range dstCases {
		day := tc.records[0].In(loc).Format("2006-01-02")
		if other := tc.records[1].In(loc).Format("2006-01-02"); other != day {
			t.Fatalf("%s test records fall on different days %q and %q", tc.name, day, other)
		}
		tokenDays := map[telemetry.Day]telemetry.Tokens{
			telemetry.Day(day): {Input: 10, Output: 20},
		}
		returned := []ledger.EventRecord{
			{Event: ledger.EventReturned, At: tc.records[0]},
			{Event: ledger.EventReturned, At: tc.records[1]},
		}
		got := buildStats("example/app", nil, tokenDays, returned, reconcile.Quality{}, tc.now, loc)

		tokenDates := statsDatesOf(got.Tokens.Trend, func(p tokenTrendPoint) string { return p.Date })
		statsAssertDailyDates(t, tokenDates, tc.wantFirst, tc.wantLast, 31)
		if sums := statsTokenSums(got.Tokens.Trend); !reflect.DeepEqual(sums, map[string]int64{day: 30}) {
			t.Errorf("%s token trend sums = %v, want {%s: 30}", tc.name, sums, day)
		}
		returnedDates := statsDatesOf(got.Returned.Trend, func(p returnedTrendPoint) string { return p.Date })
		statsAssertDailyDates(t, returnedDates, tc.wantFirst, tc.wantLast, 31)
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
			wantFirst: "2026-08-07",
			wantLast:  "2026-09-06",
			switchDay: "2026-09-06",
		},
		{
			name:      "Santiago absolute now",
			zone:      "America/Santiago",
			now:       func(*time.Location) time.Time { return time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC) },
			wantFirst: "2026-08-11",
			wantLast:  "2026-09-10",
			switchDay: "2026-09-06",
		},
		{
			name:      "Havana switch day noon",
			zone:      "America/Havana",
			now:       func(loc *time.Location) time.Time { return time.Date(2026, 3, 8, 12, 0, 0, 0, loc) },
			wantFirst: "2026-02-06",
			wantLast:  "2026-03-08",
			switchDay: "2026-03-08",
		},
		{
			name:      "Azores switch day noon",
			zone:      "Atlantic/Azores",
			now:       func(loc *time.Location) time.Time { return time.Date(2026, 3, 29, 12, 0, 0, 0, loc) },
			wantFirst: "2026-02-27",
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

			tokenDays := map[telemetry.Day]telemetry.Tokens{
				telemetry.Day(tc.switchDay): {Input: 123},
			}
			returned := []ledger.EventRecord{{Event: ledger.EventReturned, At: at}}
			got := buildStats("example/app", nil, tokenDays, returned, reconcile.Quality{}, now, loc)

			tokenDates := statsDatesOf(got.Tokens.Trend, func(p tokenTrendPoint) string { return p.Date })
			statsAssertDailyDates(t, tokenDates, tc.wantFirst, tc.wantLast, 31)
			returnedDates := statsDatesOf(got.Returned.Trend, func(p returnedTrendPoint) string { return p.Date })
			statsAssertDailyDates(t, returnedDates, tc.wantFirst, tc.wantLast, 31)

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
		})
	}
}
