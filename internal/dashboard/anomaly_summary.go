package dashboard

import (
	"sort"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/mdtext"
	"github.com/wangzw/devflow/internal/reconcile"
)

const (
	anomalyWindowDay   = 24 * time.Hour
	anomalyWindowShort = 7 * 24 * time.Hour
	anomalyWindowLong  = 30 * 24 * time.Hour
	anomalyTopReasons  = 5
	anomalySignalMin   = 2
)

type anomalyHistoryRecord struct {
	project external.ProjectID
	record  reconcile.AnomalyRecord
}

type anomalyGroupKey struct {
	project external.ProjectID
	kind    reconcile.Kind
	hasItem bool
	item    ledger.ItemID
}

type anomalyWindowBounds struct {
	start time.Time
	end   time.Time
}

type anomalyReasonAggregate struct {
	reason    string
	dismissed int
	kinds     map[reconcile.Kind]bool
	lastAt    time.Time
}

func newAnomalyWindow() anomalyWindow {
	return anomalyWindow{
		ByKind:            make(wireSlice[anomalyKindSummary], 0),
		TopDismissReasons: make(wireSlice[anomalyReasonSummary], 0),
	}
}

func (d *dataRead) buildAnomalySummary() anomalySummary {
	summary := anomalySummary{
		Active: len(d.anomalies),
		Windows: anomalyWindows{
			Days1:  newAnomalyWindow(),
			Days7:  newAnomalyWindow(),
			Days30: newAnomalyWindow(),
		},
		ImprovementSignals: make(wireSlice[anomalyImprovementSignal], 0),
		ActiveDetails:      make(wireSlice[anomalyActiveDetail], 0),
	}
	end := d.now.Add(time.Nanosecond)
	day := anomalyWindowBounds{start: d.now.Add(-anomalyWindowDay), end: end}
	short := anomalyWindowBounds{start: d.now.Add(-anomalyWindowShort), end: end}
	long := anomalyWindowBounds{start: d.now.Add(-anomalyWindowLong), end: end}
	earlier := d.anomalyHasEarlier()
	dayWindow, _ := d.anomalyWindowSummary(day, earlier)
	shortWindow, _ := d.anomalyWindowSummary(short, earlier)
	longWindow, signals := d.anomalyWindowSummary(long, earlier)
	summary.Windows.Days1 = dayWindow
	summary.Windows.Days7 = shortWindow
	summary.Windows.Days30 = longWindow
	summary.ImprovementSignals = signals
	summary.ActiveDetails = d.buildAnomalyActiveDetails(signals, long)
	return summary
}

func (d *dataRead) anomalyWindowSummary(bounds anomalyWindowBounds, earlier []bool) (anomalyWindow, wireSlice[anomalyImprovementSignal]) {
	window := newAnomalyWindow()
	kinds := make(map[reconcile.Kind]*anomalyKindSummary)
	reasons := make(map[string]*anomalyReasonAggregate)
	for i, entry := range d.anomalyHistory {
		record := entry.record
		raised := anomalyInWindow(record.RaisedAt, bounds)
		dismissed := anomalyInWindow(record.DismissedAt, bounds)
		cleared := anomalyInWindow(record.ClearedAt, bounds) && !dismissed
		recurring := raised && earlier[i]
		if raised {
			window.Raised++
		}
		if cleared {
			window.Cleared++
		}
		if dismissed {
			window.Dismissed++
		}
		if recurring {
			window.Recurring++
		}
		if raised || cleared || dismissed || recurring {
			kind := kinds[record.Kind]
			if kind == nil {
				kind = &anomalyKindSummary{Kind: record.Kind}
				kinds[record.Kind] = kind
			}
			if raised {
				kind.Raised++
			}
			if cleared {
				kind.Cleared++
			}
			if dismissed {
				kind.Dismissed++
			}
			if recurring {
				kind.Recurring++
			}
		}
		if dismissed && record.DismissReason != "" {
			aggregate := reasons[record.DismissReason]
			if aggregate == nil {
				aggregate = &anomalyReasonAggregate{
					reason: record.DismissReason,
					kinds:  make(map[reconcile.Kind]bool),
				}
				reasons[record.DismissReason] = aggregate
			}
			aggregate.dismissed++
			aggregate.kinds[record.Kind] = true
			if record.DismissedAt.After(aggregate.lastAt) {
				aggregate.lastAt = record.DismissedAt
			}
		}
	}

	byKind := make([]anomalyKindSummary, 0, len(kinds))
	for _, kind := range kinds {
		byKind = append(byKind, *kind)
	}
	sort.Slice(byKind, func(i, j int) bool { return byKind[i].Kind < byKind[j].Kind })
	window.ByKind = make(wireSlice[anomalyKindSummary], len(byKind))
	copy(window.ByKind, byKind)

	ranked := make([]*anomalyReasonAggregate, 0, len(reasons))
	for _, aggregate := range reasons {
		ranked = append(ranked, aggregate)
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].dismissed != ranked[j].dismissed {
			return ranked[i].dismissed > ranked[j].dismissed
		}
		return ranked[i].reason < ranked[j].reason
	})

	limit := len(ranked)
	if limit > anomalyTopReasons {
		limit = anomalyTopReasons
	}
	for _, aggregate := range ranked[:limit] {
		window.TopDismissReasons = append(window.TopDismissReasons, anomalyReasonSummary{
			Reason:     aggregate.reason,
			ReasonHTML: mdtext.RenderInline(aggregate.reason),
			Dismissed:  aggregate.dismissed,
			Kinds:      sortedAnomalyKinds(aggregate.kinds),
		})
	}

	signals := make(wireSlice[anomalyImprovementSignal], 0, len(ranked))
	for _, aggregate := range ranked {
		if aggregate.dismissed < anomalySignalMin {
			continue
		}
		signals = append(signals, anomalyImprovementSignal{
			Reason:     aggregate.reason,
			ReasonHTML: mdtext.RenderInline(aggregate.reason),
			Dismissed:  aggregate.dismissed,
			Kinds:      sortedAnomalyKinds(aggregate.kinds),
			LastAt:     clock.Local(aggregate.lastAt),
		})
	}
	return window, signals
}

func (d *dataRead) anomalyHasEarlier() []bool {
	first := make(map[anomalyGroupKey]reconcile.AnomalyRecord, len(d.anomalyHistory))
	for _, entry := range d.anomalyHistory {
		key := anomalyGroupKeyOf(entry)
		if current, ok := first[key]; !ok || anomalyRecordBefore(entry.record, current) {
			first[key] = entry.record
		}
	}
	earlier := make([]bool, len(d.anomalyHistory))
	for i, entry := range d.anomalyHistory {
		earlier[i] = anomalyRecordBefore(first[anomalyGroupKeyOf(entry)], entry.record)
	}
	return earlier
}

func anomalyGroupKeyOf(entry anomalyHistoryRecord) anomalyGroupKey {
	key := anomalyGroupKey{project: entry.project, kind: entry.record.Kind}
	if entry.record.Item != nil {
		key.hasItem = true
		key.item = *entry.record.Item
	}
	return key
}

func (d *dataRead) buildAnomalyActiveDetails(signals wireSlice[anomalyImprovementSignal], bounds anomalyWindowBounds) wireSlice[anomalyActiveDetail] {
	details := make(wireSlice[anomalyActiveDetail], 0, len(d.anomalies))
	for _, anomaly := range d.anomalies {
		detail := anomalyActiveDetail{ID: anomaly.ID}
		var activeRecord reconcile.AnomalyRecord
		activeFound := false
		for _, entry := range d.anomalyHistory {
			if entry.project == anomaly.Project && entry.record.ID == anomaly.ID {
				activeRecord = entry.record
				activeFound = true
				break
			}
		}
		if activeFound {
			for _, entry := range d.anomalyHistory {
				if entry.project != anomaly.Project || entry.record.Kind != activeRecord.Kind ||
					!anomalySameItem(entry.record.Item, activeRecord.Item) {
					continue
				}
				if anomalyRecordBefore(entry.record, activeRecord) {
					detail.Recurrence++
				}
			}
		}

		var latestDismissed time.Time
		var latestID reconcile.AnomalyID
		for _, entry := range d.anomalyHistory {
			record := entry.record
			if entry.project != anomaly.Project || record.Kind != anomaly.Kind ||
				!anomalySameItem(record.Item, anomaly.Item) {
				continue
			}
			if !anomalyInWindow(record.DismissedAt, bounds) || record.DismissReason == "" {
				continue
			}
			detail.RelatedDismissCount++
			if detail.RelatedDismissCount == 1 || record.DismissedAt.After(latestDismissed) ||
				(record.DismissedAt.Equal(latestDismissed) && record.ID > latestID) {
				latestDismissed = record.DismissedAt
				latestID = record.ID
				detail.RelatedDismissReason = record.DismissReason
				detail.RelatedDismissReasonHTML = mdtext.RenderInline(record.DismissReason)
			}
		}

		for _, signal := range signals {
			if anomalyKindsContain(signal.Kinds, anomaly.Kind) {
				detail.ImprovementReason = signal.Reason
				detail.ImprovementReasonHTML = signal.ReasonHTML
				detail.ImprovementDismissed = signal.Dismissed
				break
			}
		}
		details = append(details, detail)
	}
	sort.SliceStable(details, func(i, j int) bool { return details[i].ID < details[j].ID })
	return details
}

func anomalyInWindow(at time.Time, bounds anomalyWindowBounds) bool {
	if at.IsZero() {
		return false
	}
	return !at.Before(bounds.start) && at.Before(bounds.end)
}

func anomalyRecordBefore(a, b reconcile.AnomalyRecord) bool {
	if a.RaisedAt.Equal(b.RaisedAt) {
		return a.ID < b.ID
	}
	return a.RaisedAt.Before(b.RaisedAt)
}

func anomalySameItem(a, b *ledger.ItemID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sortedAnomalyKinds(kinds map[reconcile.Kind]bool) wireSlice[reconcile.Kind] {
	out := make(wireSlice[reconcile.Kind], 0, len(kinds))
	for kind := range kinds {
		out = append(out, kind)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func anomalyKindsContain(kinds wireSlice[reconcile.Kind], kind reconcile.Kind) bool {
	for _, candidate := range kinds {
		if candidate == kind {
			return true
		}
	}
	return false
}
