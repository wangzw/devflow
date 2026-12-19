package dashboard

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/telemetry"
)

const statsWindow = 30 * 24 * time.Hour

var statsKindRank = map[ledger.Kind]int{
	ledger.KindUnit:     0,
	ledger.KindWorkItem: 1,
	ledger.KindTask:     2,
}

var statsFromRank = map[ledger.Event]int{
	ledger.EventCreated:    0,
	ledger.EventDispatched: 1,
	ledger.EventStarted:    2,
	ledger.EventSubmitted:  3,
	ledger.EventReturned:   4,
	ledger.EventApproved:   5,
	ledger.EventBoarded:    6,
	ledger.EventUnboarded:  7,
	ledger.EventReopened:   8,
}

var statsStatusEvents = map[ledger.Event]bool{
	ledger.EventCreated:    true,
	ledger.EventDispatched: true,
	ledger.EventStarted:    true,
	ledger.EventSubmitted:  true,
	ledger.EventReturned:   true,
	ledger.EventApproved:   true,
	ledger.EventBoarded:    true,
	ledger.EventUnboarded:  true,
	ledger.EventLanded:     true,
	ledger.EventCompleted:  true,
	ledger.EventWithdrawn:  true,
	ledger.EventReopened:   true,
}

func buildStats(project string, metrics []ledger.Metric, tokenDays map[telemetry.Day]telemetry.Tokens, returned []ledger.EventRecord, quality reconcile.Quality, now time.Time, loc *time.Location) projectStats {
	start := now.Add(-statsWindow)
	dates := statsTrendDates(start, now, loc)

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
	}
	for i, date := range dates {
		result.Returned.Trend[i] = returnedTrendPoint{Date: date}
	}

	phaseGroups := make(map[statsPhaseKey]*statsPhaseGroup)
	ciValues := []float64{}
	ciByDay := make(map[string][]float64)

	for _, m := range metrics {
		if !statsInWindow(m.At, start, now) {
			continue
		}
		day := statsDayKey(m.At, loc)
		switch m.Name {
		case "target-ci":
			ciValues = append(ciValues, m.Value)
			ciByDay[day] = append(ciByDay[day], m.Value)
		default:
			from, ok := statsPhaseFrom(m.Name, m.Kind)
			if !ok {
				continue
			}
			key := statsPhaseKey{kind: m.Kind, from: from}
			group := phaseGroups[key]
			if group == nil {
				group = &statsPhaseGroup{byDay: make(map[string][]float64)}
				phaseGroups[key] = group
			}
			group.values = append(group.values, m.Value)
			group.byDay[day] = append(group.byDay[day], m.Value)
		}
	}

	keys := make([]statsPhaseKey, 0, len(phaseGroups))
	for key := range phaseGroups {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if statsKindRank[keys[i].kind] != statsKindRank[keys[j].kind] {
			return statsKindRank[keys[i].kind] < statsKindRank[keys[j].kind]
		}
		return statsFromRank[keys[i].from] < statsFromRank[keys[j].from]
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
				Count:         len(values),
			})
		}
		result.Phases = append(result.Phases, phaseStats{
			Kind:          key.kind,
			From:          key.from,
			FromLabel:     key.from.Label(),
			MedianSeconds: statsMedianSeconds(group.values),
			Count:         len(group.values),
			Trend:         trend,
		})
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

	returnedByDay := make(map[string]int)
	for _, record := range returned {
		if !statsInWindow(record.At, start, now) {
			continue
		}
		returnedByDay[statsDayKey(record.At, loc)]++
	}
	for i := range result.Returned.Trend {
		count := returnedByDay[result.Returned.Trend[i].Date]
		result.Returned.Trend[i].Count = count
		result.Returned.Count += count
	}

	return result
}

func statsTokenUsage(tokenDays map[telemetry.Day]telemetry.Tokens, dates []string) tokenStats {
	result := tokenStats{
		Trend: make(wireSlice[tokenTrendPoint], 0, len(dates)),
	}
	for _, date := range dates {
		tokens := tokenDays[telemetry.Day(date)]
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
	}
	return result
}

type statsPhaseKey struct {
	kind ledger.Kind
	from ledger.Event
}

type statsPhaseGroup struct {
	values []float64
	byDay  map[string][]float64
}

func statsPhaseFrom(name string, kind ledger.Kind) (ledger.Event, bool) {
	if _, ok := statsKindRank[kind]; !ok {
		return "", false
	}
	prev, next, found := strings.Cut(name, "..")
	if !found || prev == "" || next == "" || strings.Contains(next, "..") {
		return "", false
	}
	from, to := ledger.Event(prev), ledger.Event(next)
	if !statsStatusEvents[from] || !statsStatusEvents[to] {
		return "", false
	}
	if statsEndedEvent(from) || to == ledger.EventWithdrawn {
		return "", false
	}
	return from, true
}

func statsEndedEvent(event ledger.Event) bool {
	return event == ledger.EventLanded || event == ledger.EventCompleted || event == ledger.EventWithdrawn
}

func statsInWindow(at, start, now time.Time) bool {
	return !at.Before(start) && !at.After(now)
}

func statsTrendDates(start, now time.Time, loc *time.Location) []string {
	startLocal := start.In(loc)
	nowLocal := now.In(loc)
	day := time.Date(startLocal.Year(), startLocal.Month(), startLocal.Day(), 0, 0, 0, 0, time.UTC)
	last := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, time.UTC)
	dates := make([]string, 0, 31)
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
