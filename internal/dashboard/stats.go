package dashboard

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/train"
)

const (
	statsFullDays = 30
	statsWeekDays = 7
	statsDayDays  = 1
)

var statsKindRank = map[ledger.Kind]int{
	ledger.KindUnit:     0,
	ledger.KindWorkItem: 1,
	ledger.KindTask:     2,
}

var statsFromRank = map[ledger.Event]int{
	ledger.EventCreated:    0,
	ledger.EventDispatched: 1,
	ledger.EventReplanned:  2,
	ledger.EventStarted:    3,
	ledger.EventSubmitted:  4,
	ledger.EventReturned:   5,
	ledger.EventApproved:   6,
	ledger.EventBoarded:    7,
	ledger.EventUnboarded:  8,
	ledger.EventLanded:     9,
	ledger.EventCompleted:  10,
	ledger.EventWithdrawn:  11,
	ledger.EventReopened:   12,
}

type statsItemData struct {
	Item    ledger.Item
	Events  []ledger.EventRecord
	Metrics []ledger.Metric
}

type projectTokenDay struct {
	Attributed        telemetry.Tokens
	MainSessions      telemetry.Tokens
	UnlinkedSubagents telemetry.Tokens
}

func statsAddTokens(a, b telemetry.Tokens) telemetry.Tokens {
	return telemetry.Tokens{
		Input:         a.Input + b.Input,
		Output:        a.Output + b.Output,
		CacheRead:     a.CacheRead + b.CacheRead,
		CacheCreation: a.CacheCreation + b.CacheCreation,
	}
}

func buildStats(project string, checks []train.CheckDuration, tokenDays map[telemetry.Day]projectTokenDay, items []statsItemData, quality reconcile.Quality, now time.Time, loc *time.Location, days int) projectStats {
	periodStart, periodEnd := statsPeriod(now, loc, days)
	dates := statsTrendDates(periodStart, now, loc)

	result := projectStats{
		Project: project,
		Phases:  wireSlice[phaseStats]{},
		Returned: returnedStats{
			Trend: make(wireSlice[returnedTrendPoint], len(dates)),
		},
		CI: ciStats{
			Trend: wireSlice[ciTrendPoint]{},
		},
		Tokens: statsTokenUsage(tokenDays, dates),
		ReportedContent: reportedContentStats{
			Required:   quality.Required,
			Missing:    quality.Missing,
			Mismatched: quality.Mismatched,
			Corrected:  quality.Corrected,
		},
		Outcomes: outcomeStats{
			Trend: make(wireSlice[outcomeTrendPoint], len(dates)),
		},
	}
	dateIndex := make(map[string]int, len(dates))
	for i, date := range dates {
		result.Returned.Trend[i] = returnedTrendPoint{Date: date}
		result.Outcomes.Trend[i] = outcomeTrendPoint{Date: date}
		dateIndex[date] = i
	}

	phaseGroups := make(map[statsPhaseKey]*statsPhaseGroup)
	returnedByDay := make(map[string]int)
	for _, source := range items {
		if !statsSelectedItem(source.Item, periodStart, periodEnd) {
			continue
		}
		day := statsDayKey(source.Item.EndedAt, loc)
		if idx, ok := dateIndex[day]; ok {
			outcome := &result.Outcomes.Trend[idx]
			switch {
			case source.Item.Kind == ledger.KindUnit && source.Item.Status == ledger.EventLanded:
				result.Outcomes.UnitsLanded++
				outcome.UnitsLanded++
			case source.Item.Kind == ledger.KindUnit && source.Item.Status == ledger.EventCompleted:
				result.Outcomes.UnitsCompleted++
				outcome.UnitsCompleted++
			case source.Item.Kind == ledger.KindWorkItem && source.Item.Status == ledger.EventCompleted:
				result.Outcomes.WorkItemsCompleted++
				outcome.WorkItemsCompleted++
			case source.Item.Kind == ledger.KindTask && source.Item.Status == ledger.EventCompleted:
				result.Outcomes.TasksCompleted++
				outcome.TasksCompleted++
			}
		}
		sums, counts := statsItemPhases(source)
		for name, sum := range sums {
			key := statsPhaseKey{kind: source.Item.Kind, name: name}
			group := phaseGroups[key]
			if group == nil {
				group = &statsPhaseGroup{
					byDay:      make(map[string][]float64),
					byDayCount: make(map[string]int),
				}
				phaseGroups[key] = group
			}
			group.values = append(group.values, sum)
			group.byDay[day] = append(group.byDay[day], sum)
			group.count += counts[name]
			group.byDayCount[day] += counts[name]
		}
		if source.Item.Kind == ledger.KindUnit {
			for _, event := range source.Events {
				if event.Event == ledger.EventReturned {
					returnedByDay[day]++
				}
			}
		}
	}

	keys := make([]statsPhaseKey, 0, len(phaseGroups))
	for key := range phaseGroups {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if statsKindOrder(keys[i].kind) != statsKindOrder(keys[j].kind) {
			return statsKindOrder(keys[i].kind) < statsKindOrder(keys[j].kind)
		}
		fromI, fromJ := statsPhaseFromName(keys[i].name), statsPhaseFromName(keys[j].name)
		if statsFromOrder(fromI) != statsFromOrder(fromJ) {
			return statsFromOrder(fromI) < statsFromOrder(fromJ)
		}
		if fromI != fromJ {
			return fromI < fromJ
		}
		return keys[i].name < keys[j].name
	})
	for _, key := range keys {
		group := phaseGroups[key]
		trend := wireSlice[phaseTrendPoint]{}
		for _, date := range dates {
			values := group.byDay[date]
			if len(values) == 0 {
				continue
			}
			trend = append(trend, phaseTrendPoint{
				Date:          date,
				MedianSeconds: statsMedianSeconds(values),
				Count:         group.byDayCount[date],
			})
		}
		from := statsPhaseFromName(key.name)
		to := statsPhaseToName(key.name)
		result.Phases = append(result.Phases, phaseStats{
			Kind:          key.kind,
			Name:          key.name,
			From:          from,
			FromLabel:     from.Label(),
			To:            to,
			ToLabel:       to.Label(),
			MedianSeconds: statsMedianSeconds(group.values),
			Count:         group.count,
			Trend:         trend,
		})
	}

	ciValues := []float64{}
	ciByDay := make(map[string][]float64)
	for _, check := range checks {
		if !statsInWindow(check.Ended, periodStart, now) {
			continue
		}
		seconds := check.Ended.Sub(check.Started).Seconds()
		if seconds < 0 {
			seconds = 0
		}
		day := statsDayKey(check.Ended, loc)
		ciValues = append(ciValues, seconds)
		ciByDay[day] = append(ciByDay[day], seconds)
	}
	if len(ciValues) > 0 {
		median := statsMedianSeconds(ciValues)
		result.CI.MedianSeconds = &median
		result.CI.Count = len(ciValues)
		for _, date := range dates {
			values := ciByDay[date]
			if len(values) == 0 {
				continue
			}
			result.CI.Trend = append(result.CI.Trend, ciTrendPoint{
				Date:          date,
				MedianSeconds: statsMedianSeconds(values),
				Count:         len(values),
			})
		}
	}

	for i := range result.Returned.Trend {
		count := returnedByDay[result.Returned.Trend[i].Date]
		result.Returned.Trend[i].Count = count
	}
	for _, count := range returnedByDay {
		result.Returned.Count += count
	}

	return result
}

func buildProjectStats(project string, checks []train.CheckDuration, tokenDays map[telemetry.Day]projectTokenDay, items []statsItemData, qualities map[int]reconcile.Quality, now time.Time, loc *time.Location) projectStats {
	result := buildStats(project, checks, tokenDays, items, qualities[statsFullDays], now, loc, statsFullDays)
	day := buildStats(project, checks, tokenDays, items, qualities[statsDayDays], now, loc, statsDayDays)
	week := buildStats(project, checks, tokenDays, items, qualities[statsWeekDays], now, loc, statsWeekDays)
	result.Windows = statsWindows{Day: statsWindowOf(day), Week: statsWindowOf(week)}
	return result
}

func statsWindowOf(stats projectStats) statsWindow {
	return statsWindow{
		Phases:          stats.Phases,
		Returned:        stats.Returned,
		CI:              stats.CI,
		Tokens:          stats.Tokens,
		ReportedContent: stats.ReportedContent,
		Outcomes:        stats.Outcomes,
	}
}

func statsWindowDates(days int, now time.Time, loc *time.Location) []string {
	start, _ := statsPeriod(now, loc, days)
	return statsTrendDates(start, now, loc)
}

func statsRefreshTokens(stats *projectStats, tokenDays map[telemetry.Day]projectTokenDay, now time.Time, loc *time.Location) {
	stats.Tokens = statsTokenUsage(tokenDays, statsWindowDates(statsFullDays, now, loc))
	stats.Windows.Day.Tokens = statsTokenUsage(tokenDays, statsWindowDates(statsDayDays, now, loc))
	stats.Windows.Week.Tokens = statsTokenUsage(tokenDays, statsWindowDates(statsWeekDays, now, loc))
}

func statsSelectedItem(item ledger.Item, start, end time.Time) bool {
	if !item.Ended || item.EndedAt.IsZero() || item.EndedAt.Before(start) || !item.EndedAt.Before(end) {
		return false
	}
	switch item.Kind {
	case ledger.KindUnit:
		return item.Status == ledger.EventLanded || item.Status == ledger.EventCompleted
	case ledger.KindWorkItem, ledger.KindTask:
		return item.Status == ledger.EventCompleted
	default:
		return false
	}
}

func statsItemPhases(source statsItemData) (map[string]float64, map[string]int) {
	sums := make(map[string]float64)
	counts := make(map[string]int)
	add := func(name string, value float64) {
		if !strings.Contains(name, "..") {
			return
		}
		sums[name] += value
		counts[name]++
	}
	for _, event := range source.Events {
		for name, value := range event.Metrics {
			add(name, value)
		}
	}
	for _, metric := range source.Metrics {
		if metric.Event != 0 {
			continue
		}
		add(metric.Name, metric.Value)
	}
	return sums, counts
}

func statsTokenUsage(tokenDays map[telemetry.Day]projectTokenDay, dates []string) tokenStats {
	result := tokenStats{
		Trend: make(wireSlice[tokenTrendPoint], 0, len(dates)),
	}
	for _, date := range dates {
		day := tokenDays[telemetry.Day(date)]
		tokens := statsAddTokens(statsAddTokens(day.Attributed, day.MainSessions), day.UnlinkedSubagents)
		attributed := day.Attributed.Input + day.Attributed.Output + day.Attributed.CacheRead + day.Attributed.CacheCreation
		mainSessions := day.MainSessions.Input + day.MainSessions.Output + day.MainSessions.CacheRead + day.MainSessions.CacheCreation
		unlinkedSubagents := day.UnlinkedSubagents.Input + day.UnlinkedSubagents.Output + day.UnlinkedSubagents.CacheRead + day.UnlinkedSubagents.CacheCreation
		sum := tokens.Input + tokens.Output + tokens.CacheRead + tokens.CacheCreation
		result.Trend = append(result.Trend, tokenTrendPoint{
			Date:          date,
			Sum:           sum,
			Input:         tokens.Input,
			Output:        tokens.Output,
			CacheRead:     tokens.CacheRead,
			CacheCreation: tokens.CacheCreation,
		})
		result.Sum += sum
		result.Input += tokens.Input
		result.Output += tokens.Output
		result.CacheRead += tokens.CacheRead
		result.CacheCreation += tokens.CacheCreation
		result.Attribution.Attributed += attributed
		result.Attribution.MainSessions += mainSessions
		result.Attribution.UnlinkedSubagents += unlinkedSubagents
	}
	return result
}

type statsPhaseKey struct {
	kind ledger.Kind
	name string
}

type statsPhaseGroup struct {
	values     []float64
	byDay      map[string][]float64
	count      int
	byDayCount map[string]int
}

func statsPhaseFromName(name string) ledger.Event {
	from, _, _ := strings.Cut(name, "..")
	return ledger.Event(from)
}

func statsPhaseToName(name string) ledger.Event {
	_, to, _ := strings.Cut(name, "..")
	return ledger.Event(to)
}

func statsKindOrder(kind ledger.Kind) int {
	if rank, ok := statsKindRank[kind]; ok {
		return rank
	}
	return len(statsKindRank)
}

func statsFromOrder(event ledger.Event) int {
	if rank, ok := statsFromRank[event]; ok {
		return rank
	}
	return len(statsFromRank)
}

func statsInWindow(at, start, now time.Time) bool {
	return !at.Before(start) && !at.After(now)
}

func statsPeriod(now time.Time, loc *time.Location, days int) (time.Time, time.Time) {
	local := now.In(loc)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	return statsLocalDateStart(today.AddDate(0, 0, 1-days), loc),
		statsLocalDateStart(today.AddDate(0, 0, 1), loc)
}

func statsLocalDateStart(day time.Time, loc *time.Location) time.Time {
	year, month, date := day.Date()
	naive := time.Date(year, month, date, 0, 0, 0, 0, loc)
	order := statsLocalDateOrder(naive, loc, year, month, date)
	if order >= 0 {
		return naive
	}
	lo := naive
	hi := naive.Add(24 * time.Hour)
	for i := 0; i < 2 && statsLocalDateOrder(hi, loc, year, month, date) < 0; i++ {
		hi = hi.Add(24 * time.Hour)
	}
	if statsLocalDateOrder(hi, loc, year, month, date) < 0 {
		return hi
	}
	for hi.Sub(lo) > time.Nanosecond {
		mid := lo.Add(hi.Sub(lo) / 2)
		if statsLocalDateOrder(mid, loc, year, month, date) < 0 {
			lo = mid
		} else {
			hi = mid
		}
	}
	return hi
}

func statsLocalDateOrder(at time.Time, loc *time.Location, year int, month time.Month, day int) int {
	gotYear, gotMonth, gotDay := at.In(loc).Date()
	switch {
	case gotYear != year:
		if gotYear < year {
			return -1
		}
		return 1
	case gotMonth != month:
		if gotMonth < month {
			return -1
		}
		return 1
	case gotDay != day:
		if gotDay < day {
			return -1
		}
		return 1
	default:
		return 0
	}
}

func statsTrendDates(start, now time.Time, loc *time.Location) []string {
	startLocal := start.In(loc)
	nowLocal := now.In(loc)
	day := time.Date(startLocal.Year(), startLocal.Month(), startLocal.Day(), 0, 0, 0, 0, time.UTC)
	last := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, time.UTC)
	dates := make([]string, 0, 30)
	for !day.After(last) {
		dates = append(dates, day.Format("2006-01-02"))
		day = day.AddDate(0, 0, 1)
	}
	return dates
}

func statsDayKey(at time.Time, loc *time.Location) string {
	return at.In(loc).Format("2006-01-02")
}

func statsMedianSeconds(values []float64) int64 {
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return statsRound(sorted[mid])
	}
	return statsRound((sorted[mid-1] + sorted[mid]) / 2)
}

func statsRound(value float64) int64 {
	return int64(math.Round(value))
}
