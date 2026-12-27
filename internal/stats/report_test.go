package stats

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sort"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/telemetry"
)

func reportPtr[T any](value T) *T { return &value }

func reportSetLocal(t *testing.T, loc *time.Location) {
	t.Helper()
	old := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = old })
}

func reportDateRange(t *testing.T, from, to string, loc *time.Location) dateRange {
	t.Helper()
	start, err := time.ParseInLocation(dateLayout, from, loc)
	if err != nil {
		t.Fatalf("parse from date %q: %v", from, err)
	}
	end, err := time.ParseInLocation(dateLayout, to, loc)
	if err != nil {
		t.Fatalf("parse to date %q: %v", to, err)
	}
	return dateRange{From: from, To: to, Start: start, End: end.AddDate(0, 0, 1)}
}

func reportUnitItem(id ledger.ItemID, status ledger.Event, endedAt time.Time, title string, issue int, owner, assignee session.SessionID) ledger.Item {
	return ledger.Item{
		ID:       id,
		Project:  1,
		Kind:     ledger.KindUnit,
		Title:    title,
		Issue:    issue,
		Status:   status,
		Owner:    owner,
		Assignee: assignee,
		Ended:    true,
		EndedAt:  endedAt,
	}
}

func reportEvent(id ledger.EventID, item ledger.ItemID, position int, event ledger.Event, at time.Time, metrics map[string]float64) ledger.EventRecord {
	return ledger.EventRecord{
		ID:       id,
		Item:     item,
		Position: position,
		At:       at,
		Event:    event,
		Metrics:  metrics,
	}
}

func reportEventOccurred(id ledger.EventID, item ledger.ItemID, position int, event ledger.Event, at, occurredAt time.Time) ledger.EventRecord {
	record := reportEvent(id, item, position, event, at, nil)
	record.OccurredAt = occurredAt
	return record
}

type reportBlockedKey struct {
	id   ledger.ItemID
	step ledger.Step
}

type reportBlockedCall struct {
	id    ledger.ItemID
	step  ledger.Step
	since time.Time
}

type reportPendingCall struct {
	id    ledger.ItemID
	since time.Time
}

type reportFakeLedger struct {
	ledger.Service
	units            []ledger.Item
	workItems        map[ledger.ItemID][]ledger.Item
	events           map[ledger.ItemID][]ledger.EventRecord
	sizes            map[ledger.EventID]ledger.Size
	waits            map[ledger.ItemID][]ledger.Wait
	blocked          map[reportBlockedKey][]ledger.Span
	pending          map[ledger.ItemID][]ledger.Span
	links            []ledger.AgentLink
	metrics          []ledger.Metric
	errListUnits     error
	errListWorkItems error
	errEvents        error
	errMetrics       error
	errSizes         error
	errWaits         error
	errStart         error
	errBoard         error
	errPending       error
	errAgentLinks    error
	listFilters      []ledger.Filter
	eventsCalls      []ledger.ItemID
	metricsFilters   []ledger.Filter
	sizeCalls        []ledger.EventID
	sizeManyCalls    [][]ledger.EventID
	waitFilters      []ledger.WaitFilter
	blockedCalls     []reportBlockedCall
	pendingCalls     []reportPendingCall
	linkFilters      []ledger.LinkFilter
}

func (f *reportFakeLedger) List(tx *gorm.DB, filter ledger.Filter) ([]ledger.Item, error) {
	f.listFilters = append(f.listFilters, filter)
	if filter.Parent != 0 {
		if f.errListWorkItems != nil {
			return nil, f.errListWorkItems
		}
		out := make([]ledger.Item, 0)
		for _, item := range f.workItems[filter.Parent] {
			if len(filter.Kinds) > 0 && !slices.Contains(filter.Kinds, item.Kind) {
				continue
			}
			out = append(out, item)
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		return out, nil
	}
	if f.errListUnits != nil {
		return nil, f.errListUnits
	}
	out := make([]ledger.Item, 0)
	for _, item := range f.units {
		if filter.Project != 0 && item.Project != filter.Project {
			continue
		}
		if len(filter.Kinds) > 0 && !slices.Contains(filter.Kinds, item.Kind) {
			continue
		}
		if filter.Ended != nil && item.Ended != *filter.Ended {
			continue
		}
		if !filter.EndedSince.IsZero() || !filter.EndedUntil.IsZero() {
			if !item.Ended {
				continue
			}
			if !filter.EndedSince.IsZero() && item.EndedAt.Before(filter.EndedSince) {
				continue
			}
			if !filter.EndedUntil.IsZero() && !item.EndedAt.Before(filter.EndedUntil) {
				continue
			}
		}
		out = append(out, item)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *reportFakeLedger) Events(tx *gorm.DB, id ledger.ItemID) ([]ledger.EventRecord, error) {
	f.eventsCalls = append(f.eventsCalls, id)
	if f.errEvents != nil {
		return nil, f.errEvents
	}
	return append([]ledger.EventRecord(nil), f.events[id]...), nil
}

func (f *reportFakeLedger) Metrics(tx *gorm.DB, filter ledger.Filter) ([]ledger.Metric, error) {
	f.metricsFilters = append(f.metricsFilters, filter)
	if f.errMetrics != nil {
		return nil, f.errMetrics
	}
	out := make([]ledger.Metric, 0)
	for _, metric := range f.metrics {
		if filter.Item != 0 && metric.Item != filter.Item {
			continue
		}
		out = append(out, metric)
	}
	return out, nil
}

func (f *reportFakeLedger) SizeOf(tx *gorm.DB, id ledger.EventID) ledger.Size {
	f.sizeCalls = append(f.sizeCalls, id)
	return f.sizes[id]
}

func (f *reportFakeLedger) SizeOfMany(tx *gorm.DB, ids []ledger.EventID) (map[ledger.EventID]ledger.Size, error) {
	f.sizeManyCalls = append(f.sizeManyCalls, append([]ledger.EventID(nil), ids...))
	if f.errSizes != nil {
		return nil, f.errSizes
	}
	out := make(map[ledger.EventID]ledger.Size, len(ids))
	for _, id := range ids {
		if size, ok := f.sizes[id]; ok {
			out[id] = size
		}
	}
	return out, nil
}

func (f *reportFakeLedger) Waits(tx *gorm.DB, filter ledger.WaitFilter) ([]ledger.Wait, error) {
	f.waitFilters = append(f.waitFilters, filter)
	if f.errWaits != nil {
		return nil, f.errWaits
	}
	return append([]ledger.Wait(nil), f.waits[filter.Item]...), nil
}

func (f *reportFakeLedger) BlockedSpans(tx *gorm.DB, id ledger.ItemID, step ledger.Step, since time.Time) ([]ledger.Span, error) {
	f.blockedCalls = append(f.blockedCalls, reportBlockedCall{id: id, step: step, since: since})
	if step == ledger.StepStart && f.errStart != nil {
		return nil, f.errStart
	}
	if step == ledger.StepBoard && f.errBoard != nil {
		return nil, f.errBoard
	}
	return append([]ledger.Span(nil), f.blocked[reportBlockedKey{id: id, step: step}]...), nil
}

func (f *reportFakeLedger) PendingSpans(tx *gorm.DB, id ledger.ItemID, since time.Time) ([]ledger.Span, error) {
	f.pendingCalls = append(f.pendingCalls, reportPendingCall{id: id, since: since})
	if f.errPending != nil {
		return nil, f.errPending
	}
	return append([]ledger.Span(nil), f.pending[id]...), nil
}

func (f *reportFakeLedger) AgentLinks(tx *gorm.DB, filter ledger.LinkFilter) ([]ledger.AgentLink, error) {
	f.linkFilters = append(f.linkFilters, filter)
	if f.errAgentLinks != nil {
		return nil, f.errAgentLinks
	}
	out := make([]ledger.AgentLink, 0)
	for _, link := range f.links {
		if len(filter.Items) > 0 && !slices.Contains(filter.Items, link.Item) {
			continue
		}
		if filter.Active && !link.RemovedAt.IsZero() {
			continue
		}
		out = append(out, link)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

type reportUsageCall struct {
	sessions []session.SessionID
	from     telemetry.Day
	to       telemetry.Day
}

type reportFakeTelemetry struct {
	telemetry.Service
	linkTokens      map[ledger.LinkID]telemetry.Tokens
	usage           map[session.SessionID]telemetry.Usage
	errLinkTokens   error
	errUsage        error
	linkTokensCalls [][]ledger.LinkID
	usageCalls      []reportUsageCall
}

func (f *reportFakeTelemetry) LinkTokens(tx *gorm.DB, links []ledger.LinkID) (map[ledger.LinkID]telemetry.Tokens, error) {
	f.linkTokensCalls = append(f.linkTokensCalls, append([]ledger.LinkID(nil), links...))
	if f.errLinkTokens != nil {
		return nil, f.errLinkTokens
	}
	out := make(map[ledger.LinkID]telemetry.Tokens, len(links))
	for _, id := range links {
		out[id] = f.linkTokens[id]
	}
	return out, nil
}

func (f *reportFakeTelemetry) SessionUsage(tx *gorm.DB, sessions []session.SessionID, from, to telemetry.Day) (map[session.SessionID]telemetry.Usage, error) {
	f.usageCalls = append(f.usageCalls, reportUsageCall{
		sessions: append([]session.SessionID(nil), sessions...),
		from:     from,
		to:       to,
	})
	if f.errUsage != nil {
		return nil, f.errUsage
	}
	out := make(map[session.SessionID]telemetry.Usage, len(sessions))
	for _, id := range sessions {
		usage, ok := f.usage[id]
		if !ok {
			usage = telemetry.Usage{}
		}
		if usage.Tools == nil {
			usage.Tools = make([]telemetry.ToolUse, 0)
		}
		out[id] = usage
	}
	return out, nil
}

type reportFakeSession struct {
	session.Service
	names    map[session.SessionID]string
	sessions []session.Session
	errAll   error
	allCalls int
}

func (f *reportFakeSession) All(tx *gorm.DB) ([]session.Session, error) {
	f.allCalls++
	if f.errAll != nil {
		return nil, f.errAll
	}
	out := make([]session.Session, 0, len(f.names)+len(f.sessions))
	for id, name := range f.names {
		out = append(out, session.Session{ID: id, Name: name})
	}
	out = append(out, f.sessions...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (f *reportFakeSession) Displaced(context.Context) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	close(ch)
	return ch, func() {}
}

func reportWantInt(t *testing.T, label string, got *int, want int) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %d", label, want)
	}
	if *got != want {
		t.Errorf("%s = %d, want %d", label, *got, want)
	}
}

func reportWantNilInt(t *testing.T, label string, got *int) {
	t.Helper()
	if got != nil {
		t.Errorf("%s = %d, want nil", label, *got)
	}
}

func reportWantString(t *testing.T, label string, got *string, want string) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %q", label, want)
	}
	if *got != want {
		t.Errorf("%s = %q, want %q", label, *got, want)
	}
}

func reportWantStat(t *testing.T, label string, got Stat, median, total float64) {
	t.Helper()
	if got.Median == nil || got.Total == nil {
		t.Fatalf("%s = %+v, want median %v total %v", label, got, median, total)
	}
	if *got.Median != median || *got.Total != total {
		t.Errorf("%s = median %v total %v, want median %v total %v",
			label, *got.Median, *got.Total, median, total)
	}
}

func reportWantNilStat(t *testing.T, label string, got Stat) {
	t.Helper()
	if got.Median != nil || got.Total != nil {
		t.Errorf("%s = %+v, want null median and total", label, got)
	}
}

func reportWantSize(t *testing.T, label string, got *Size, want Size) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %+v", label, want)
	}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("%s = %+v, want %+v", label, *got, want)
	}
}

// TestReportWalkthrough checks the design walkthrough numbers for unit 15 and REQ-stats-003 through 009.
func TestReportWalkthrough(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	at := func(day, hour, minute int) time.Time {
		return time.Date(2026, 12, day, hour, minute, 0, 0, loc)
	}
	unit := reportUnitItem(15, ledger.EventLanded, at(5, 10, 0), "Build stats", 60, 1, 2)
	oldSize := ledger.Size{
		State: ledger.SizeReady, Base: "base-old", BaseDerived: false, Commits: 1,
		Code: external.Lines{Files: 1, Added: 10, Deleted: 2},
	}
	finalSize := ledger.Size{
		State: ledger.SizeReady, Base: "base-final", BaseDerived: true, Commits: 2,
		Code:      external.Lines{Files: 10, Added: 820, Deleted: 160},
		Test:      external.Lines{Files: 3, Added: 200, Deleted: 10},
		Docs:      external.Lines{Files: 1, Added: 20, Deleted: 2},
		Generated: external.Lines{Files: 1, Added: 10, Deleted: 0},
	}
	led := &reportFakeLedger{
		units: []ledger.Item{unit},
		workItems: map[ledger.ItemID][]ledger.Item{
			15: {
				{ID: 42, Parent: 15, Project: 1, Kind: ledger.KindWorkItem, Title: "Run checks", Status: ledger.EventStarted},
				{ID: 41, Parent: 15, Project: 1, Kind: ledger.KindWorkItem, Title: "Write report", Status: ledger.EventStarted},
			},
		},
		events: map[ledger.ItemID][]ledger.EventRecord{
			15: {
				reportEvent(1, 15, 1, ledger.EventCreated, at(1, 9, 0), nil),
				reportEvent(2, 15, 2, ledger.EventDispatched, at(1, 10, 0), map[string]float64{
					reportPlanWorkItems: 6, reportPlanLongestChain: 3, reportPlanFirstBatch: 3,
					reportPlanDeclaredItems: 6, reportPlanCodeLines: 900, reportPlanFiles: 14,
				}),
				reportEvent(3, 15, 3, ledger.EventReplanned, at(2, 9, 0), map[string]float64{
					reportPlanWorkItems: 7, reportPlanLongestChain: 3, reportPlanFirstBatch: 4,
					reportPlanDeclaredItems: 7, reportPlanCodeLines: 1000, reportPlanFiles: 15,
				}),
				reportEvent(4, 15, 4, ledger.EventStarted, at(2, 10, 0), nil),
				reportEvent(20, 15, 5, ledger.EventSubmitted, at(2, 13, 0), nil),
				reportEvent(21, 15, 6, ledger.EventReturned, at(2, 14, 0), map[string]float64{
					reportReturnedItems: 3,
				}),
				reportEvent(22, 15, 7, ledger.EventSubmitted, at(3, 9, 0), map[string]float64{
					reportHandledItems: 3,
				}),
				reportEvent(23, 15, 8, ledger.EventReturned, at(3, 10, 0), map[string]float64{
					reportReturnedItems: 1,
				}),
				reportEvent(24, 15, 9, ledger.EventSubmitted, at(3, 11, 0), map[string]float64{
					reportHandledItems: 1,
				}),
				reportEvent(25, 15, 10, ledger.EventLanded, at(5, 10, 0), nil),
			},
		},
		metrics: []ledger.Metric{
			{Item: 15, Name: "started..submitted", Value: 10800},
			{Item: 15, Name: "started..submitted", Value: 3600},
		},
		sizes: map[ledger.EventID]ledger.Size{
			20: oldSize,
			24: finalSize,
			25: finalSize,
		},
		waits: map[ledger.ItemID][]ledger.Wait{
			15: {{ID: 1, Item: 15, Kind: ledger.WaitLoad, StartedAt: at(2, 10, 0), EndedAt: at(2, 10, 25)}},
			41: {{ID: 2, Item: 41, Kind: ledger.WaitAnswer, StartedAt: at(3, 8, 0), EndedAt: at(3, 8, 40)}},
		},
		blocked: map[reportBlockedKey][]ledger.Span{
			{id: 15, step: ledger.StepStart}: {{From: at(1, 10, 0), To: at(1, 12, 0)}},
		},
		pending: map[ledger.ItemID][]ledger.Span{
			15: {{From: at(2, 10, 0), To: at(2, 11, 0)}},
		},
		links: []ledger.AgentLink{
			{ID: 1, Item: 15, Project: 1, Kind: ledger.LinkWorkflow, Ref: "wf_3a9c", At: at(2, 9, 0)},
			{ID: 2, Item: 41, Project: 1, Kind: ledger.LinkAgent, Ref: "a7f20e", At: at(2, 10, 0)},
			{ID: 3, Item: 42, Project: 1, Kind: ledger.LinkAgent, Ref: "a1b2", At: at(2, 11, 0), RemovedAt: at(4, 1, 0)},
		},
	}
	tel := &reportFakeTelemetry{
		linkTokens: map[ledger.LinkID]telemetry.Tokens{
			1: {Input: 500000, Output: 40000, CacheRead: 2000000, CacheCreation: 150000},
			2: {Input: 400000, Output: 20000, CacheRead: 2000000, CacheCreation: 150000},
		},
		usage: map[session.SessionID]telemetry.Usage{
			1: {
				Overhead:     telemetry.Tokens{Input: 100000, Output: 50000, CacheRead: 600000, CacheCreation: 50000},
				Attributed:   telemetry.Tokens{Input: 1000000, Output: 500000, CacheRead: 8000000, CacheCreation: 1000000},
				Unattributed: telemetry.Tokens{Input: 100000, Output: 50000, CacheRead: 500000, CacheCreation: 50000},
				Requests:     42,
				Tools: []telemetry.ToolUse{
					{Name: "Read", Calls: 10, Failures: 0},
					{Name: "Bash", Calls: 900, Failures: 40},
				},
			},
		},
	}
	ses := &reportFakeSession{names: map[session.SessionID]string{1: "engineer-1", 2: "architect-a"}}
	report, err := computeReport(nil, readerDeps{ledger: led, session: ses, telemetry: tel}, project, rng)
	if err != nil {
		t.Fatalf("computeReport error = %v", err)
	}
	if want := []ledger.Filter{{Item: 15}}; !reflect.DeepEqual(led.metricsFilters, want) {
		t.Errorf("metrics filters = %+v, want %+v", led.metricsFilters, want)
	}
	if report.Project != "example/app" || report.From != "2026-12-01" || report.To != "2026-12-07" {
		t.Errorf("report header = {%q %q %q}, want example/app 2026-12-01 2026-12-07", report.Project, report.From, report.To)
	}
	if len(report.Units) != 1 {
		t.Fatalf("report.Units length = %d, want 1", len(report.Units))
	}
	row := report.Units[0]
	if row.Item.ID != 15 || row.Item.Title != "Build stats" || row.Item.Status != "Landed" || row.Item.Kind != ledger.KindUnit {
		t.Errorf("unit item = %+v, want unit 15 Build stats Landed", row.Item)
	}
	reportWantString(t, "unit item issue", row.Item.Issue, "example/app#60")
	if row.Ended != "landed" || !row.EndedAt.Equal(at(5, 10, 0)) {
		t.Errorf("ended = %q at %v, want landed at %v", row.Ended, row.EndedAt, at(5, 10, 0))
	}
	if row.EndedAt.Location() != loc {
		t.Errorf("ended_at location = %v, want %v", row.EndedAt.Location(), loc)
	}
	reportWantInt(t, "plan.work_items", row.Plan.WorkItems, 7)
	reportWantInt(t, "plan.longest_chain", row.Plan.LongestChain, 3)
	reportWantInt(t, "plan.first_batch", row.Plan.FirstBatch, 4)
	reportWantInt(t, "plan.declared_items", row.Plan.DeclaredItems, 7)
	reportWantInt(t, "plan.code_lines", row.Plan.CodeLines, 1000)
	reportWantInt(t, "plan.files", row.Plan.Files, 15)
	wantFinal := Size{
		State: ledger.SizeReady, Commits: reportPtr(2), Base: reportPtr("base-final"), BaseDerived: reportPtr(true),
		Code:      &SizeLines{Files: 10, Added: 820, Deleted: 160},
		Test:      &SizeLines{Files: 3, Added: 200, Deleted: 10},
		Docs:      &SizeLines{Files: 1, Added: 20, Deleted: 2},
		Generated: &SizeLines{Files: 1, Added: 10, Deleted: 0},
	}
	reportWantSize(t, "submitted", row.Submitted, wantFinal)
	reportWantSize(t, "landed", row.Landed, wantFinal)
	if row.Review != (Review{Rounds: 2, ReturnedItems: 4, HandledItems: 4}) {
		t.Errorf("review = %+v, want 2 rounds 4 returned 4 handled", row.Review)
	}
	if want := []Phase{{Name: "started..submitted", Seconds: 14400, Count: 2}}; !reflect.DeepEqual(row.Phases, want) {
		t.Errorf("phases = %+v, want %+v", row.Phases, want)
	}
	wantWaits := Waits{
		Answer:   Wait{Seconds: 2400, Count: 1},
		Load:     Wait{Seconds: 1500, Count: 1},
		Conflict: Wait{},
		External: Wait{},
	}
	if !reflect.DeepEqual(row.Waits, wantWaits) {
		t.Errorf("waits = %+v, want %+v", row.Waits, wantWaits)
	}
	if want := (Blocked{Start: 7200, Board: 0, Pending: 3600}); row.Blocked != want {
		t.Errorf("blocked = %+v, want %+v", row.Blocked, want)
	}
	wantTokens := UnitTokens{Input: 900000, Output: 60000, CacheRead: 4000000, CacheCreation: 300000, Links: 2}
	if row.Tokens != wantTokens {
		t.Errorf("tokens = %+v, want %+v", row.Tokens, wantTokens)
	}

	if report.Summary.Counts != (SummaryCounts{Landed: 1}) {
		t.Errorf("summary counts = %+v, want landed 1", report.Summary.Counts)
	}
	reportWantStat(t, "summary plan.work_items", report.Summary.Plan.WorkItems, 7, 7)
	reportWantStat(t, "summary submitted.code.added", report.Summary.Submitted.Code.Added, 820, 820)
	reportWantStat(t, "summary landed.code.added", report.Summary.Landed.Code.Added, 820, 820)
	reportWantStat(t, "summary review.rounds", report.Summary.Review.Rounds, 2, 2)
	reportWantStat(t, "summary review.returned_items", report.Summary.Review.ReturnedItems, 4, 4)
	reportWantStat(t, "summary review.handled_items", report.Summary.Review.HandledItems, 4, 4)
	phaseSummary, ok := report.Summary.Phases["started..submitted"]
	if !ok {
		t.Fatal("summary phases lacks started..submitted")
	}
	reportWantStat(t, "summary phase seconds", phaseSummary.Seconds, 14400, 14400)
	reportWantStat(t, "summary phase count", phaseSummary.Count, 2, 2)
	reportWantStat(t, "summary waits.load.seconds", report.Summary.Waits.Load.Seconds, 1500, 1500)
	reportWantStat(t, "summary waits.load.count", report.Summary.Waits.Load.Count, 1, 1)
	reportWantStat(t, "summary waits.answer.seconds", report.Summary.Waits.Answer.Seconds, 2400, 2400)
	reportWantStat(t, "summary waits.external.seconds", report.Summary.Waits.External.Seconds, 0, 0)
	reportWantStat(t, "summary blocked.start", report.Summary.Blocked.Start, 7200, 7200)
	reportWantStat(t, "summary blocked.board", report.Summary.Blocked.Board, 0, 0)
	reportWantStat(t, "summary blocked.pending", report.Summary.Blocked.Pending, 3600, 3600)
	reportWantStat(t, "summary tokens.input", report.Summary.Tokens.Input, 900000, 900000)
	reportWantStat(t, "summary tokens.links", report.Summary.Tokens.Links, 2, 2)

	if len(report.Sessions) != 2 {
		t.Fatalf("report.Sessions length = %d, want 2", len(report.Sessions))
	}
	if report.Sessions[0].Session != "architect-a" || report.Sessions[1].Session != "engineer-1" {
		t.Errorf("session order = %q, %q, want architect-a, engineer-1", report.Sessions[0].Session, report.Sessions[1].Session)
	}
	if !reflect.DeepEqual(report.Sessions[0].Tokens, SessionTokens{}) || report.Sessions[0].Requests != 0 || report.Sessions[0].Tools == nil || len(report.Sessions[0].Tools) != 0 {
		t.Errorf("empty session = %+v, want zero tokens and empty tools", report.Sessions[0])
	}
	engineer := report.Sessions[1]
	wantSessionTokens := SessionTokens{
		Total:        TokenGroup{Input: 1200000, Output: 600000, CacheRead: 9100000, CacheCreation: 1100000, Total: 12000000},
		Overhead:     TokenGroup{Input: 100000, Output: 50000, CacheRead: 600000, CacheCreation: 50000, Total: 800000},
		Attributed:   TokenGroup{Input: 1000000, Output: 500000, CacheRead: 8000000, CacheCreation: 1000000, Total: 10500000},
		Unattributed: TokenGroup{Input: 100000, Output: 50000, CacheRead: 500000, CacheCreation: 50000, Total: 700000},
	}
	if !reflect.DeepEqual(engineer.Tokens, wantSessionTokens) {
		t.Errorf("engineer tokens = %+v, want %+v", engineer.Tokens, wantSessionTokens)
	}
	if engineer.Requests != 42 {
		t.Errorf("engineer requests = %d, want 42", engineer.Requests)
	}
	wantTools := []ToolUse{{Name: "Bash", Calls: 900, Failures: 40}, {Name: "Read", Calls: 10, Failures: 0}}
	if !reflect.DeepEqual(engineer.Tools, wantTools) {
		t.Errorf("engineer tools = %+v, want %+v", engineer.Tools, wantTools)
	}

	var waitItems []ledger.ItemID
	for _, filter := range led.waitFilters {
		if filter.Open == nil || *filter.Open {
			t.Errorf("wait filter Open = %v, want false", filter.Open)
		}
		waitItems = append(waitItems, filter.Item)
	}
	if !slices.Equal(waitItems, []ledger.ItemID{15, 41, 42}) {
		t.Errorf("wait items = %v, want [15 41 42]", waitItems)
	}
	if len(led.linkFilters) != 1 || !slices.Equal(led.linkFilters[0].Items, []ledger.ItemID{15, 41, 42}) || led.linkFilters[0].Active {
		t.Errorf("link filters = %+v, want items [15 41 42] including removed", led.linkFilters)
	}
	if len(tel.linkTokensCalls) != 1 || !slices.Equal(tel.linkTokensCalls[0], []ledger.LinkID{1, 2, 3}) {
		t.Errorf("LinkTokens calls = %v, want [[1 2 3]]", tel.linkTokensCalls)
	}
	if len(tel.usageCalls) != 1 || tel.usageCalls[0].from != telemetry.Day(rng.From) || tel.usageCalls[0].to != telemetry.Day(rng.To) {
		t.Errorf("SessionUsage calls = %+v, want from %s to %s", tel.usageCalls, rng.From, rng.To)
	}
	if ses.allCalls != 1 {
		t.Errorf("All calls = %d, want 1", ses.allCalls)
	}
}

// TestReportUnitSelection checks ended-unit selection, range boundaries, re-end after reopen, sorting and counts.
func TestReportUnitSelection(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	at := func(month time.Month, day, hour, minute, second int) time.Time {
		return time.Date(2026, month, day, hour, minute, second, 0, loc)
	}
	before := reportUnitItem(100, ledger.EventLanded, at(11, 30, 23, 59, 59), "Before", 100, 0, 0)
	startBoundary := reportUnitItem(102, ledger.EventCompleted, at(12, 1, 0, 0, 0), "Start boundary", 102, 0, 0)
	endBoundary := reportUnitItem(104, ledger.EventWithdrawn, at(12, 8, 0, 0, 0), "End boundary", 104, 0, 0)
	late := reportUnitItem(103, ledger.EventLanded, at(12, 7, 23, 59, 59), "Late", 103, 0, 0)
	tieLow := reportUnitItem(106, ledger.EventLanded, at(12, 5, 10, 0, 0), "Reopened end", 106, 0, 0)
	tieHigh := reportUnitItem(107, ledger.EventCompleted, at(12, 5, 10, 0, 0), "Tie", 107, 0, 0)
	withdrawn := reportUnitItem(108, ledger.EventWithdrawn, at(12, 6, 12, 0, 0), "Withdrawn", 108, 0, 0)
	unended := ledger.Item{ID: 105, Project: 1, Kind: ledger.KindUnit, Title: "Open", Issue: 105, Status: ledger.EventStarted}
	otherProject := ledger.Item{ID: 109, Project: 2, Kind: ledger.KindUnit, Title: "Other", Issue: 109, Status: ledger.EventLanded, Ended: true, EndedAt: at(12, 3, 10, 0, 0)}
	task := ledger.Item{ID: 110, Project: 1, Kind: ledger.KindTask, Title: "Task", Issue: 110, Status: ledger.EventCompleted, Ended: true, EndedAt: at(12, 3, 10, 0, 0)}
	led := &reportFakeLedger{
		units: []ledger.Item{tieHigh, endBoundary, late, otherProject, before, unended, task, startBoundary, tieLow, withdrawn},
		events: map[ledger.ItemID][]ledger.EventRecord{
			106: {
				reportEvent(1, 106, 1, ledger.EventCreated, at(12, 1, 9, 0, 0), nil),
				reportEvent(2, 106, 2, ledger.EventLanded, at(12, 3, 10, 0, 0), nil),
				reportEvent(3, 106, 3, ledger.EventReopened, at(12, 4, 9, 0, 0), nil),
				reportEvent(4, 106, 4, ledger.EventLanded, at(12, 5, 10, 0, 0), nil),
			},
		},
	}
	report, err := computeReport(nil, readerDeps{ledger: led, session: &reportFakeSession{}, telemetry: &reportFakeTelemetry{}}, project, rng)
	if err != nil {
		t.Fatalf("computeReport error = %v", err)
	}
	if len(led.listFilters) == 0 {
		t.Fatal("ledger.List was not called")
	}
	filter := led.listFilters[0]
	if filter.Project != project.ID || !slices.Equal(filter.Kinds, []ledger.Kind{ledger.KindUnit}) ||
		filter.Ended == nil || !*filter.Ended || !filter.EndedSince.Equal(rng.Start) || !filter.EndedUntil.Equal(rng.End) {
		t.Errorf("unit filter = %+v, want project 1 units ended in [Start, End)", filter)
	}
	wantIDs := []ledger.ItemID{102, 106, 107, 108, 103}
	gotIDs := make([]ledger.ItemID, 0, len(report.Units))
	gotEnded := make([]string, 0, len(report.Units))
	for _, row := range report.Units {
		gotIDs = append(gotIDs, row.Item.ID)
		gotEnded = append(gotEnded, row.Ended)
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("unit IDs = %v, want %v", gotIDs, wantIDs)
	}
	if want := []string{"completed", "landed", "completed", "withdrawn", "landed"}; !slices.Equal(gotEnded, want) {
		t.Errorf("unit ended = %v, want %v", gotEnded, want)
	}
	if !report.Units[1].EndedAt.Equal(at(12, 5, 10, 0, 0)) || report.Units[1].EndedAt.Location() != loc {
		t.Errorf("reopened unit ended_at = %v, want local %v", report.Units[1].EndedAt, at(12, 5, 10, 0, 0))
	}
	if report.Units[0].EndedAt.Location() != loc {
		t.Errorf("ended_at location = %v, want %v", report.Units[0].EndedAt.Location(), loc)
	}
	wantCounts := SummaryCounts{Landed: 2, Completed: 2, Withdrawn: 1}
	if report.Summary.Counts != wantCounts {
		t.Errorf("counts = %+v, want %+v", report.Summary.Counts, wantCounts)
	}
}

// TestReportUnitSelectionRequirement checks the REQ-stats-001 example of five landed, one withdrawn and two open units.
func TestReportUnitSelectionRequirement(t *testing.T) {
	loc := time.UTC
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	endedAt := func(day int) time.Time { return time.Date(2026, 12, day, 12, 0, 0, 0, loc) }
	led := &reportFakeLedger{
		units: []ledger.Item{
			reportUnitItem(1, ledger.EventLanded, endedAt(1), "Landed 1", 1, 0, 0),
			reportUnitItem(2, ledger.EventLanded, endedAt(2), "Landed 2", 2, 0, 0),
			reportUnitItem(3, ledger.EventLanded, endedAt(3), "Landed 3", 3, 0, 0),
			reportUnitItem(4, ledger.EventLanded, endedAt(4), "Landed 4", 4, 0, 0),
			reportUnitItem(5, ledger.EventLanded, endedAt(5), "Landed 5", 5, 0, 0),
			reportUnitItem(6, ledger.EventWithdrawn, endedAt(6), "Withdrawn", 6, 0, 0),
			{ID: 7, Project: 1, Kind: ledger.KindUnit, Title: "Open 1", Issue: 7, Status: ledger.EventStarted},
			{ID: 8, Project: 1, Kind: ledger.KindUnit, Title: "Open 2", Issue: 8, Status: ledger.EventReturned},
		},
	}
	report, err := computeReport(nil, readerDeps{ledger: led, session: &reportFakeSession{}, telemetry: &reportFakeTelemetry{}}, project, rng)
	if err != nil {
		t.Fatalf("computeReport error = %v", err)
	}
	if len(report.Units) != 6 {
		t.Fatalf("report.Units length = %d, want 6", len(report.Units))
	}
	wantEnded := []string{"landed", "landed", "landed", "landed", "landed", "withdrawn"}
	for i, row := range report.Units {
		if row.Item.ID != ledger.ItemID(i+1) || row.Ended != wantEnded[i] {
			t.Errorf("unit %d = item %d ended %q, want item %d ended %q", i, row.Item.ID, row.Ended, i+1, wantEnded[i])
		}
	}
	if report.Summary.Counts != (SummaryCounts{Landed: 5, Withdrawn: 1}) {
		t.Errorf("counts = %+v, want landed 5 withdrawn 1", report.Summary.Counts)
	}
}

// TestReportUnitPlan checks the plan figures of the latest dispatched or replanned event that carries session-reported figures, and null for missing fields.
func TestReportUnitPlan(t *testing.T) {
	loc := time.UTC
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	endedAt := time.Date(2026, 12, 5, 10, 0, 0, 0, loc)
	led := &reportFakeLedger{
		units: []ledger.Item{
			reportUnitItem(201, ledger.EventLanded, endedAt, "Replanned", 1, 0, 0),
			reportUnitItem(202, ledger.EventLanded, endedAt, "Partial", 2, 0, 0),
			reportUnitItem(203, ledger.EventCompleted, endedAt, "No dispatch", 3, 0, 0),
			reportUnitItem(204, ledger.EventLanded, endedAt, "Zero plan", 4, 0, 0),
		},
		events: map[ledger.ItemID][]ledger.EventRecord{
			201: {
				reportEvent(1, 201, 1, ledger.EventCreated, endedAt, nil),
				reportEvent(2, 201, 2, ledger.EventDispatched, endedAt, map[string]float64{
					reportPlanWorkItems: 6, reportPlanLongestChain: 3, reportPlanFirstBatch: 3,
					reportPlanDeclaredItems: 6, reportPlanCodeLines: 900, reportPlanFiles: 14,
				}),
				reportEvent(3, 201, 3, ledger.EventReplanned, endedAt, map[string]float64{
					reportPlanWorkItems: 7, reportPlanLongestChain: 3, reportPlanFirstBatch: 4,
					reportPlanDeclaredItems: 7, reportPlanCodeLines: 1000, reportPlanFiles: 15,
				}),
				reportEvent(4, 201, 4, ledger.EventSubmitted, endedAt, map[string]float64{
					reportPlanWorkItems: 99, reportPlanFiles: 99,
				}),
			},
			202: {
				reportEvent(10, 202, 1, ledger.EventCreated, endedAt, nil),
				reportEvent(11, 202, 2, ledger.EventDispatched, endedAt, map[string]float64{
					reportPlanWorkItems: 5, reportPlanLongestChain: 2, reportPlanFirstBatch: 1,
					reportPlanDeclaredItems: 5, reportPlanCodeLines: 500, reportPlanFiles: 5,
				}),
				reportEvent(12, 202, 3, ledger.EventReplanned, endedAt, map[string]float64{
					reportPlanDeclaredItems: 2,
				}),
				reportEvent(13, 202, 4, ledger.EventReturned, endedAt, map[string]float64{
					reportPlanLongestChain: 9, reportPlanDeclaredItems: 9,
				}),
			},
			203: {
				reportEvent(20, 203, 1, ledger.EventCreated, endedAt, nil),
				reportEvent(21, 203, 2, ledger.EventStarted, endedAt, nil),
				reportEvent(22, 203, 3, ledger.EventCompleted, endedAt, nil),
			},
			204: {
				reportEvent(30, 204, 1, ledger.EventDispatched, endedAt, map[string]float64{
					reportPlanWorkItems: 0, reportPlanLongestChain: 0, reportPlanFirstBatch: 0,
					reportPlanDeclaredItems: 1, reportPlanCodeLines: 0, reportPlanFiles: 0,
				}),
				reportEvent(31, 204, 2, ledger.EventLanded, endedAt, nil),
			},
		},
	}
	report, err := computeReport(nil, readerDeps{ledger: led, session: &reportFakeSession{}, telemetry: &reportFakeTelemetry{}}, project, rng)
	if err != nil {
		t.Fatalf("computeReport error = %v", err)
	}
	byID := make(map[ledger.ItemID]UnitRow, len(report.Units))
	for _, row := range report.Units {
		byID[row.Item.ID] = row
	}
	row := byID[201]
	reportWantInt(t, "201 plan.work_items", row.Plan.WorkItems, 7)
	reportWantInt(t, "201 plan.longest_chain", row.Plan.LongestChain, 3)
	reportWantInt(t, "201 plan.first_batch", row.Plan.FirstBatch, 4)
	reportWantInt(t, "201 plan.declared_items", row.Plan.DeclaredItems, 7)
	reportWantInt(t, "201 plan.code_lines", row.Plan.CodeLines, 1000)
	reportWantInt(t, "201 plan.files", row.Plan.Files, 15)

	row = byID[202]
	reportWantNilInt(t, "202 plan.work_items", row.Plan.WorkItems)
	reportWantNilInt(t, "202 plan.longest_chain", row.Plan.LongestChain)
	reportWantNilInt(t, "202 plan.first_batch", row.Plan.FirstBatch)
	reportWantInt(t, "202 plan.declared_items", row.Plan.DeclaredItems, 2)
	reportWantNilInt(t, "202 plan.code_lines", row.Plan.CodeLines)
	reportWantNilInt(t, "202 plan.files", row.Plan.Files)

	row = byID[203]
	for label, got := range map[string]*int{
		"work_items": row.Plan.WorkItems, "longest_chain": row.Plan.LongestChain,
		"first_batch": row.Plan.FirstBatch, "declared_items": row.Plan.DeclaredItems,
		"code_lines": row.Plan.CodeLines, "files": row.Plan.Files,
	} {
		reportWantNilInt(t, "203 plan."+label, got)
	}

	row = byID[204]
	reportWantInt(t, "204 plan.work_items", row.Plan.WorkItems, 0)
	reportWantInt(t, "204 plan.longest_chain", row.Plan.LongestChain, 0)
	reportWantInt(t, "204 plan.first_batch", row.Plan.FirstBatch, 0)
	reportWantInt(t, "204 plan.declared_items", row.Plan.DeclaredItems, 1)
	reportWantInt(t, "204 plan.code_lines", row.Plan.CodeLines, 0)
	reportWantInt(t, "204 plan.files", row.Plan.Files, 0)
}

func reportPlanRow(t *testing.T, id ledger.ItemID, events []ledger.EventRecord) UnitRow {
	t.Helper()
	loc := time.UTC
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	endedAt := time.Date(2026, 12, 5, 10, 0, 0, 0, loc)
	led := &reportFakeLedger{
		units:  []ledger.Item{reportUnitItem(id, ledger.EventLanded, endedAt, "Plan", 1, 0, 0)},
		events: map[ledger.ItemID][]ledger.EventRecord{id: events},
	}
	report, err := computeReport(nil, readerDeps{ledger: led, session: &reportFakeSession{}, telemetry: &reportFakeTelemetry{}}, project, rng)
	if err != nil {
		t.Fatalf("computeReport error = %v", err)
	}
	for _, row := range report.Units {
		if row.Item.ID == id {
			return row
		}
	}
	t.Fatalf("unit %d missing from report", id)
	return UnitRow{}
}

// TestReportUnitPlanSkipsDispatchWithoutPlanFigures checks that a re-dispatch without session-reported figures keeps the earlier plan.
func TestReportUnitPlanSkipsDispatchWithoutPlanFigures(t *testing.T) {
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	row := reportPlanRow(t, 301, []ledger.EventRecord{
		reportEvent(1, 301, 1, ledger.EventCreated, at, nil),
		reportEvent(2, 301, 2, ledger.EventDispatched, at, map[string]float64{
			reportPlanWorkItems: 6, reportPlanLongestChain: 3, reportPlanFirstBatch: 3,
			reportPlanDeclaredItems: 6, reportPlanCodeLines: 900, reportPlanFiles: 14,
		}),
		reportEvent(3, 301, 3, ledger.EventDispatched, at, map[string]float64{
			reportPlanWorkItems: 8, reportPlanLongestChain: 4, reportPlanFirstBatch: 5,
		}),
	})
	reportWantInt(t, "plan.work_items", row.Plan.WorkItems, 6)
	reportWantInt(t, "plan.longest_chain", row.Plan.LongestChain, 3)
	reportWantInt(t, "plan.first_batch", row.Plan.FirstBatch, 3)
	reportWantInt(t, "plan.declared_items", row.Plan.DeclaredItems, 6)
	reportWantInt(t, "plan.code_lines", row.Plan.CodeLines, 900)
	reportWantInt(t, "plan.files", row.Plan.Files, 14)
}

// TestReportUnitPlanZeroFigureCountsAsReported checks that a re-dispatch reporting only a zero plan figure replaces the earlier plan.
func TestReportUnitPlanZeroFigureCountsAsReported(t *testing.T) {
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	row := reportPlanRow(t, 303, []ledger.EventRecord{
		reportEvent(1, 303, 1, ledger.EventCreated, at, nil),
		reportEvent(2, 303, 2, ledger.EventDispatched, at, map[string]float64{
			reportPlanWorkItems: 6, reportPlanLongestChain: 3, reportPlanFirstBatch: 3,
			reportPlanDeclaredItems: 6, reportPlanCodeLines: 900, reportPlanFiles: 14,
		}),
		reportEvent(3, 303, 3, ledger.EventDispatched, at, map[string]float64{
			reportPlanWorkItems: 8, reportPlanLongestChain: 4, reportPlanFirstBatch: 5,
			reportPlanCodeLines: 0,
		}),
	})
	reportWantInt(t, "plan.work_items", row.Plan.WorkItems, 8)
	reportWantInt(t, "plan.longest_chain", row.Plan.LongestChain, 4)
	reportWantInt(t, "plan.first_batch", row.Plan.FirstBatch, 5)
	reportWantInt(t, "plan.code_lines", row.Plan.CodeLines, 0)
	reportWantNilInt(t, "plan.declared_items", row.Plan.DeclaredItems)
	reportWantNilInt(t, "plan.files", row.Plan.Files)
}

// TestReportUnitPlanStopsAtReopened checks that plan figures of an earlier lifecycle are not shown after a reopen.
func TestReportUnitPlanStopsAtReopened(t *testing.T) {
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	row := reportPlanRow(t, 302, []ledger.EventRecord{
		reportEvent(1, 302, 1, ledger.EventCreated, at, nil),
		reportEvent(2, 302, 2, ledger.EventDispatched, at, map[string]float64{
			reportPlanWorkItems: 6, reportPlanLongestChain: 3, reportPlanFirstBatch: 3,
			reportPlanDeclaredItems: 6, reportPlanCodeLines: 900, reportPlanFiles: 14,
		}),
		reportEvent(3, 302, 3, ledger.EventReopened, at, nil),
		reportEvent(4, 302, 4, ledger.EventDispatched, at, map[string]float64{
			reportPlanWorkItems: 8, reportPlanLongestChain: 4, reportPlanFirstBatch: 5,
		}),
	})
	reportWantNilInt(t, "plan.work_items", row.Plan.WorkItems)
	reportWantNilInt(t, "plan.longest_chain", row.Plan.LongestChain)
	reportWantNilInt(t, "plan.first_batch", row.Plan.FirstBatch)
	reportWantNilInt(t, "plan.declared_items", row.Plan.DeclaredItems)
	reportWantNilInt(t, "plan.code_lines", row.Plan.CodeLines)
	reportWantNilInt(t, "plan.files", row.Plan.Files)
}

// TestReportUnitSizes checks latest submitted and landed sizes, non-ready states and null missing sizes.
func TestReportUnitSizes(t *testing.T) {
	loc := time.UTC
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	endedAt := time.Date(2026, 12, 5, 10, 0, 0, 0, loc)
	firstSubmitted := ledger.Size{
		State: ledger.SizeReady, Base: "old-submit", BaseDerived: false, Commits: 1,
		Code: external.Lines{Files: 1, Added: 1, Deleted: 1},
	}
	finalSubmitted := ledger.Size{
		State: ledger.SizeReady, Base: "base-submit", BaseDerived: true, Commits: 2,
		Code:      external.Lines{Files: 10, Added: 820, Deleted: 160},
		Test:      external.Lines{Files: 3, Added: 200, Deleted: 10},
		Docs:      external.Lines{Files: 1, Added: 20, Deleted: 2},
		Generated: external.Lines{Files: 1, Added: 0, Deleted: 0},
	}
	firstLanded := ledger.Size{
		State: ledger.SizeReady, Base: "old-land", BaseDerived: false, Commits: 1,
		Code: external.Lines{Files: 1, Added: 2, Deleted: 3},
	}
	finalLanded := ledger.Size{
		State: ledger.SizeReady, Base: "base-land", BaseDerived: false, Commits: 3,
		Code:      external.Lines{Files: 11, Added: 830, Deleted: 170},
		Test:      external.Lines{Files: 4, Added: 210, Deleted: 11},
		Docs:      external.Lines{Files: 2, Added: 30, Deleted: 3},
		Generated: external.Lines{Files: 2, Added: 10, Deleted: 5},
	}
	led := &reportFakeLedger{
		units: []ledger.Item{
			reportUnitItem(301, ledger.EventLanded, endedAt, "Ready sizes", 1, 0, 0),
			reportUnitItem(302, ledger.EventLanded, endedAt, "Non-ready", 2, 0, 0),
			reportUnitItem(303, ledger.EventCompleted, endedAt, "Missing", 3, 0, 0),
			reportUnitItem(304, ledger.EventWithdrawn, endedAt, "Empty state", 4, 0, 0),
			reportUnitItem(305, ledger.EventLanded, endedAt, "Latest empty state", 5, 0, 0),
		},
		events: map[ledger.ItemID][]ledger.EventRecord{
			301: {
				reportEvent(10, 301, 1, ledger.EventSubmitted, endedAt, nil),
				reportEvent(11, 301, 2, ledger.EventSubmitted, endedAt, nil),
				reportEvent(12, 301, 3, ledger.EventLanded, endedAt, nil),
				reportEvent(13, 301, 4, ledger.EventLanded, endedAt, nil),
			},
			302: {
				reportEvent(20, 302, 1, ledger.EventSubmitted, endedAt, nil),
				reportEvent(21, 302, 2, ledger.EventLanded, endedAt, nil),
			},
			303: {
				reportEvent(30, 303, 1, ledger.EventCreated, endedAt, nil),
				reportEvent(31, 303, 2, ledger.EventCompleted, endedAt, nil),
			},
			304: {
				reportEvent(40, 304, 1, ledger.EventSubmitted, endedAt, nil),
				reportEvent(41, 304, 2, ledger.EventLanded, endedAt, nil),
			},
			305: {
				reportEvent(50, 305, 1, ledger.EventSubmitted, endedAt, nil),
				reportEvent(51, 305, 2, ledger.EventSubmitted, endedAt, nil),
				reportEvent(52, 305, 3, ledger.EventLanded, endedAt, nil),
				reportEvent(53, 305, 4, ledger.EventLanded, endedAt, nil),
			},
		},
		sizes: map[ledger.EventID]ledger.Size{
			10: firstSubmitted,
			11: finalSubmitted,
			12: firstLanded,
			13: finalLanded,
			20: {State: ledger.SizePending, Commits: 9, Code: external.Lines{Files: 9, Added: 9, Deleted: 9}},
			21: {State: ledger.SizeNoCommits, Commits: 9},
			41: {State: ledger.SizeUnavailable, Commits: 9},
			50: firstSubmitted,
			51: {State: ""},
			52: firstLanded,
			53: {State: ""},
		},
	}
	report, err := computeReport(nil, readerDeps{ledger: led, session: &reportFakeSession{}, telemetry: &reportFakeTelemetry{}}, project, rng)
	if err != nil {
		t.Fatalf("computeReport error = %v", err)
	}
	byID := make(map[ledger.ItemID]UnitRow, len(report.Units))
	for _, row := range report.Units {
		byID[row.Item.ID] = row
	}
	wantSubmitted := Size{
		State: ledger.SizeReady, Commits: reportPtr(2), Base: reportPtr("base-submit"), BaseDerived: reportPtr(true),
		Code:      &SizeLines{Files: 10, Added: 820, Deleted: 160},
		Test:      &SizeLines{Files: 3, Added: 200, Deleted: 10},
		Docs:      &SizeLines{Files: 1, Added: 20, Deleted: 2},
		Generated: &SizeLines{Files: 1, Added: 0, Deleted: 0},
	}
	wantLanded := Size{
		State: ledger.SizeReady, Commits: reportPtr(3), Base: reportPtr("base-land"), BaseDerived: reportPtr(false),
		Code:      &SizeLines{Files: 11, Added: 830, Deleted: 170},
		Test:      &SizeLines{Files: 4, Added: 210, Deleted: 11},
		Docs:      &SizeLines{Files: 2, Added: 30, Deleted: 3},
		Generated: &SizeLines{Files: 2, Added: 10, Deleted: 5},
	}
	row := byID[301]
	reportWantSize(t, "301 submitted", row.Submitted, wantSubmitted)
	reportWantSize(t, "301 landed", row.Landed, wantLanded)
	if row.Submitted.Generated == nil || row.Submitted.Generated.Added != 0 {
		t.Error("301 submitted generated added should be a present zero, not null")
	}
	var sizeCalls []ledger.EventID
	for _, call := range led.sizeManyCalls {
		sizeCalls = append(sizeCalls, call...)
	}
	if !slices.Contains(sizeCalls, ledger.EventID(11)) || !slices.Contains(sizeCalls, ledger.EventID(13)) {
		t.Errorf("SizeOfMany calls = %v, want latest submitted 11 and landed 13", sizeCalls)
	}
	if slices.Contains(sizeCalls, ledger.EventID(10)) || slices.Contains(sizeCalls, ledger.EventID(12)) {
		t.Errorf("SizeOfMany calls = %v, want only latest events", sizeCalls)
	}

	row = byID[302]
	reportWantSize(t, "302 submitted", row.Submitted, Size{State: ledger.SizePending})
	reportWantSize(t, "302 landed", row.Landed, Size{State: ledger.SizeNoCommits})

	row = byID[303]
	if row.Submitted != nil || row.Landed != nil {
		t.Errorf("303 sizes = %v, %v, want nil", row.Submitted, row.Landed)
	}

	row = byID[304]
	if row.Submitted != nil {
		t.Errorf("304 submitted = %+v, want nil for empty state", row.Submitted)
	}
	reportWantSize(t, "304 landed", row.Landed, Size{State: ledger.SizeUnavailable})

	row = byID[305]
	if row.Submitted != nil || row.Landed != nil {
		t.Errorf("305 sizes = %+v / %+v, want nil without falling back to earlier ready events", row.Submitted, row.Landed)
	}
	if !slices.Equal(led.sizeManyCalls[len(led.sizeManyCalls)-1], []ledger.EventID{51, 53}) {
		t.Errorf("305 SizeOfMany events = %v, want latest submitted 51 and landed 53", led.sizeManyCalls[len(led.sizeManyCalls)-1])
	}
}

// TestReportEventPositionOrdering checks that events are ordered by Position
// even when a backfilled event has a larger EventID and At.
func TestReportEventPositionOrdering(t *testing.T) {
	loc := time.UTC
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-15", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	endedAt := time.Date(2026, 12, 10, 10, 0, 0, 0, loc)
	at := func(day int) time.Time { return time.Date(2026, 12, day, 9, 0, 0, 0, loc) }
	led := &reportFakeLedger{
		units: []ledger.Item{reportUnitItem(205, ledger.EventLanded, endedAt, "Backfilled", 5, 0, 0)},
		events: map[ledger.ItemID][]ledger.EventRecord{
			205: {
				reportEvent(15, 205, 4, ledger.EventReplanned, at(2), map[string]float64{
					reportPlanWorkItems: 4, reportPlanFirstBatch: 4, reportPlanDeclaredItems: 4,
				}),
				reportEvent(16, 205, 5, ledger.EventSubmitted, at(3), nil),
				reportEvent(17, 205, 6, ledger.EventLanded, at(4), nil),
				reportEvent(45, 205, 1, ledger.EventDispatched, at(6), map[string]float64{
					reportPlanWorkItems: 1, reportPlanFirstBatch: 1, reportPlanDeclaredItems: 1,
				}),
				reportEvent(46, 205, 2, ledger.EventSubmitted, at(7), nil),
				reportEvent(47, 205, 3, ledger.EventLanded, at(8), nil),
			},
		},
		sizes: map[ledger.EventID]ledger.Size{
			16: {State: ledger.SizeReady, Base: "submitted-new", Commits: 2},
			17: {State: ledger.SizeReady, Base: "landed-new", Commits: 2},
			46: {State: ledger.SizeReady, Base: "submitted-old", Commits: 1},
			47: {State: ledger.SizeReady, Base: "landed-old", Commits: 1},
		},
	}
	report, err := computeReport(nil, readerDeps{ledger: led, session: &reportFakeSession{}, telemetry: &reportFakeTelemetry{}}, project, rng)
	if err != nil {
		t.Fatalf("computeReport error = %v", err)
	}
	if len(report.Units) != 1 {
		t.Fatalf("report.Units length = %d, want 1", len(report.Units))
	}
	row := report.Units[0]
	reportWantInt(t, "plan.work_items", row.Plan.WorkItems, 4)
	reportWantInt(t, "plan.first_batch", row.Plan.FirstBatch, 4)
	reportWantInt(t, "plan.declared_items", row.Plan.DeclaredItems, 4)
	reportWantString(t, "submitted.base", row.Submitted.Base, "submitted-new")
	reportWantString(t, "landed.base", row.Landed.Base, "landed-new")
}

// TestReportEndedAtLocalZone checks that a UTC EndedAt is reported in the local time zone.
func TestReportEndedAtLocalZone(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	endedUTC := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	led := &reportFakeLedger{
		units: []ledger.Item{reportUnitItem(207, ledger.EventLanded, endedUTC, "UTC end", 7, 0, 0)},
	}
	report, err := computeReport(nil, readerDeps{ledger: led, session: &reportFakeSession{}, telemetry: &reportFakeTelemetry{}}, project, rng)
	if err != nil {
		t.Fatalf("computeReport error = %v", err)
	}
	if len(report.Units) != 1 {
		t.Fatalf("report.Units length = %d, want 1", len(report.Units))
	}
	want := time.Date(2026, 12, 5, 10, 0, 0, 0, loc)
	got := report.Units[0].EndedAt
	if !got.Equal(want) {
		t.Errorf("ended_at = %v, want %v", got, want)
	}
	if got.Location() != loc {
		t.Errorf("ended_at location = %v, want %v", got.Location(), loc)
	}
}

// TestReportUnitReviewAndPhases checks review sums and phase aggregation across reopen.
func TestReportUnitReviewAndPhases(t *testing.T) {
	loc := time.UTC
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	endedAt := time.Date(2026, 12, 5, 10, 0, 0, 0, loc)
	led := &reportFakeLedger{
		units: []ledger.Item{
			reportUnitItem(401, ledger.EventLanded, endedAt, "Review and phases", 1, 0, 0),
			reportUnitItem(402, ledger.EventCompleted, endedAt, "No phases", 2, 0, 0),
		},
		events: map[ledger.ItemID][]ledger.EventRecord{
			401: {
				reportEvent(40, 401, 1, ledger.EventCreated, endedAt, nil),
				reportEvent(41, 401, 2, ledger.EventStarted, endedAt, map[string]float64{
					"started..submitted": 10800, reportPlanWorkItems: 5, "tokens": 99, reportReturnedItems: 99,
				}),
				reportEvent(42, 401, 3, ledger.EventSubmitted, endedAt, map[string]float64{
					"started..submitted": 3600, "returned..submitted": 600, reportHandledItems: 3,
				}),
				reportEvent(43, 401, 4, ledger.EventReturned, endedAt, map[string]float64{
					reportReturnedItems: 3,
				}),
				reportEvent(44, 401, 5, ledger.EventReopened, endedAt, nil),
				reportEvent(45, 401, 6, ledger.EventSubmitted, endedAt, map[string]float64{
					"started..submitted": 1200, "reopened..submitted": 900, reportHandledItems: 1,
				}),
				reportEvent(46, 401, 7, ledger.EventReturned, endedAt, map[string]float64{
					reportReturnedItems: 1,
				}),
				reportEvent(47, 401, 8, ledger.EventLanded, endedAt, nil),
			},
			402: {
				reportEvent(50, 402, 1, ledger.EventCreated, endedAt, nil),
				reportEvent(51, 402, 2, ledger.EventCompleted, endedAt, nil),
			},
		},
		metrics: []ledger.Metric{
			{Item: 401, Name: "started..submitted", Value: 300},
			{Item: 401, Name: "submitted..landed", Value: 500},
			{Item: 401, Event: 42, Name: "returned..submitted", Value: 600},
			{Item: 401, Name: "tokens", Value: 123},
		},
	}
	report, err := computeReport(nil, readerDeps{ledger: led, session: &reportFakeSession{}, telemetry: &reportFakeTelemetry{}}, project, rng)
	if err != nil {
		t.Fatalf("computeReport error = %v", err)
	}
	if want := []ledger.Filter{{Item: 401}, {Item: 402}}; !reflect.DeepEqual(led.metricsFilters, want) {
		t.Errorf("metrics filters = %+v, want %+v", led.metricsFilters, want)
	}
	byID := make(map[ledger.ItemID]UnitRow, len(report.Units))
	for _, row := range report.Units {
		byID[row.Item.ID] = row
	}
	row := byID[401]
	if row.Review != (Review{Rounds: 2, ReturnedItems: 4, HandledItems: 4}) {
		t.Errorf("401 review = %+v, want 2 rounds 4 returned 4 handled", row.Review)
	}
	wantPhases := []Phase{
		{Name: "reopened..submitted", Seconds: 900, Count: 1},
		{Name: "returned..submitted", Seconds: 600, Count: 1},
		{Name: "started..submitted", Seconds: 15900, Count: 4},
		{Name: "submitted..landed", Seconds: 500, Count: 1},
	}
	if !reflect.DeepEqual(row.Phases, wantPhases) {
		t.Errorf("401 phases = %+v, want %+v", row.Phases, wantPhases)
	}
	row = byID[402]
	if row.Phases == nil || len(row.Phases) != 0 {
		t.Errorf("402 phases = %#v, want non-nil empty slice", row.Phases)
	}
}

// TestReportUnitWaits checks waits on the unit and every work item using registered times and ended records only.
func TestReportUnitWaits(t *testing.T) {
	loc := time.UTC
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	at := func(day, hour, minute, second, nsec int) time.Time {
		return time.Date(2026, 12, day, hour, minute, second, nsec, loc)
	}
	endedAt := at(5, 10, 0, 0, 0)
	led := &reportFakeLedger{
		units: []ledger.Item{reportUnitItem(501, ledger.EventLanded, endedAt, "Waits", 1, 0, 0)},
		workItems: map[ledger.ItemID][]ledger.Item{
			501: {
				{ID: 42, Parent: 501, Project: 1, Kind: ledger.KindWorkItem, Title: "Second"},
				{ID: 41, Parent: 501, Project: 1, Kind: ledger.KindWorkItem, Title: "First"},
			},
		},
		waits: map[ledger.ItemID][]ledger.Wait{
			501: {
				{
					ID: 1, Item: 501, Kind: ledger.WaitLoad,
					StartedAt: at(2, 10, 0, 0, 0), EndedAt: at(2, 10, 25, 0, 0),
					StartOccurredAt: at(2, 1, 0, 0, 0), EndOccurredAt: at(2, 5, 0, 0, 0),
				},
				{ID: 2, Item: 501, Kind: ledger.WaitExternal, StartedAt: at(2, 11, 0, 0, 0), EndedAt: at(2, 12, 0, 0, 0)},
				{ID: 3, Item: 501, Kind: ledger.WaitLoad, StartedAt: at(2, 13, 0, 0, 0)},
				{ID: 4, Item: 501, Kind: ledger.WaitLoad, StartedAt: at(2, 14, 0, 0, 0), EndedAt: at(2, 14, 0, 0, 0)},
			},
			41: {
				{
					ID: 5, Item: 41, Kind: ledger.WaitAnswer,
					StartedAt: at(3, 8, 0, 0, 0), EndedAt: at(3, 8, 40, 0, 0),
					StartOccurredAt: at(3, 1, 0, 0, 0), EndOccurredAt: at(3, 2, 0, 0, 0),
				},
				{ID: 6, Item: 41, Kind: ledger.WaitConflict, StartedAt: at(3, 10, 0, 0, 0), EndedAt: at(3, 10, 0, 12, 500000000)},
			},
			42: {
				{ID: 7, Item: 42, Kind: ledger.WaitConflict, StartedAt: at(4, 10, 0, 0, 0)},
				{ID: 8, Item: 42, Kind: ledger.WaitExternal, StartedAt: at(4, 11, 0, 0, 0), EndedAt: at(4, 11, 10, 0, 0)},
			},
		},
	}
	report, err := computeReport(nil, readerDeps{ledger: led, session: &reportFakeSession{}, telemetry: &reportFakeTelemetry{}}, project, rng)
	if err != nil {
		t.Fatalf("computeReport error = %v", err)
	}
	want := Waits{
		Answer:   Wait{Seconds: 2400, Count: 1},
		Load:     Wait{Seconds: 1500, Count: 2},
		Conflict: Wait{Seconds: 12.5, Count: 1},
		External: Wait{Seconds: 3600 + 600, Count: 2},
	}
	if report.Units[0].Waits != want {
		t.Errorf("waits = %+v, want %+v", report.Units[0].Waits, want)
	}
	var items []ledger.ItemID
	for _, filter := range led.waitFilters {
		if filter.Open == nil || *filter.Open {
			t.Errorf("wait filter Open = %v, want false", filter.Open)
		}
		items = append(items, filter.Item)
	}
	if !slices.Equal(items, []ledger.ItemID{501, 41, 42}) {
		t.Errorf("wait items = %v, want [501 41 42]", items)
	}
}

// TestReportUnitBlocked checks blocked and pending spans from the latest creation or reopen and open spans ending at unit end.
func TestReportUnitBlocked(t *testing.T) {
	loc := time.UTC
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	at := func(day, hour, minute int) time.Time {
		return time.Date(2026, 12, day, hour, minute, 0, 0, loc)
	}
	endedAt := at(3, 14, 0)
	led := &reportFakeLedger{
		units: []ledger.Item{
			reportUnitItem(601, ledger.EventLanded, endedAt, "Blocked", 1, 0, 0),
			reportUnitItem(602, ledger.EventLanded, at(4, 10, 0), "Unblocked", 2, 0, 0),
			reportUnitItem(603, ledger.EventLanded, at(5, 10, 0), "Clamped", 3, 0, 0),
		},
		events: map[ledger.ItemID][]ledger.EventRecord{
			601: {
				reportEventOccurred(60, 601, 1, ledger.EventCreated, at(1, 9, 0), at(1, 8, 0)),
				reportEventOccurred(61, 601, 2, ledger.EventReopened, at(3, 8, 0), at(3, 7, 0)),
				reportEvent(62, 601, 3, ledger.EventLanded, endedAt, nil),
			},
			602: {
				reportEvent(70, 602, 1, ledger.EventCreated, at(1, 9, 0), nil),
				reportEvent(71, 602, 2, ledger.EventLanded, at(4, 10, 0), nil),
			},
			603: {
				reportEvent(80, 603, 1, ledger.EventCreated, at(1, 9, 0), nil),
				reportEvent(81, 603, 2, ledger.EventLanded, at(5, 10, 0), nil),
			},
		},
		blocked: map[reportBlockedKey][]ledger.Span{
			{id: 601, step: ledger.StepStart}: {
				{From: at(3, 8, 0), To: at(3, 9, 0)},
				{From: at(3, 10, 0)},
			},
			{id: 601, step: ledger.StepBoard}: {
				{From: at(3, 8, 0), To: at(3, 8, 30)},
				{From: at(3, 11, 0)},
			},
			{id: 603, step: ledger.StepStart}: {{From: at(5, 10, 0), To: at(5, 11, 0)}},
			{id: 603, step: ledger.StepBoard}: {{From: at(5, 11, 0), To: at(5, 12, 0)}},
		},
		pending: map[ledger.ItemID][]ledger.Span{
			601: {
				{From: at(3, 8, 0), To: at(3, 9, 0)},
				{From: at(3, 12, 0)},
			},
			603: {{From: at(5, 9, 0), To: at(5, 11, 0)}},
		},
	}
	report, err := computeReport(nil, readerDeps{ledger: led, session: &reportFakeSession{}, telemetry: &reportFakeTelemetry{}}, project, rng)
	if err != nil {
		t.Fatalf("computeReport error = %v", err)
	}
	byID := make(map[ledger.ItemID]UnitRow, len(report.Units))
	for _, row := range report.Units {
		byID[row.Item.ID] = row
	}
	want := Blocked{Start: 3600 + 14400, Board: 1800 + 10800, Pending: 3600 + 7200}
	if byID[601].Blocked != want {
		t.Errorf("601 blocked = %+v, want %+v", byID[601].Blocked, want)
	}
	if byID[602].Blocked != (Blocked{}) {
		t.Errorf("602 blocked = %+v, want zero", byID[602].Blocked)
	}
	if byID[603].Blocked != (Blocked{Pending: 3600}) {
		t.Errorf("603 blocked = %+v, want pending clamped to 3600 seconds and zero spans starting at or after unit end", byID[603].Blocked)
	}
	var startCall, boardCall *reportBlockedCall
	for i := range led.blockedCalls {
		call := &led.blockedCalls[i]
		wantSince := at(1, 9, 0)
		if call.id == 601 {
			wantSince = at(3, 8, 0)
		}
		if !call.since.Equal(wantSince) {
			t.Errorf("BlockedSpans(%d, %s) since = %v, want %v", call.id, call.step, call.since, wantSince)
		}
		if call.id == 601 && call.step == ledger.StepStart {
			startCall = call
		}
		if call.id == 601 && call.step == ledger.StepBoard {
			boardCall = call
		}
	}
	if startCall == nil || boardCall == nil {
		t.Errorf("BlockedSpans calls = %+v, want start and board for unit 601", led.blockedCalls)
	}
	if len(led.pendingCalls) != 3 || !led.pendingCalls[0].since.Equal(at(3, 8, 0)) || led.pendingCalls[1].id != 602 ||
		led.pendingCalls[2].id != 603 || !led.pendingCalls[2].since.Equal(at(1, 9, 0)) {
		t.Errorf("PendingSpans calls = %+v, want 601 since reopened time, 602, then 603 since creation", led.pendingCalls)
	}
}

// TestReportUnitTokens checks link counts and token sums across active and removed links on the unit and work items.
func TestReportUnitTokens(t *testing.T) {
	loc := time.UTC
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	endedAt := time.Date(2026, 12, 5, 10, 0, 0, 0, loc)
	led := &reportFakeLedger{
		units: []ledger.Item{
			reportUnitItem(701, ledger.EventLanded, endedAt, "Tokens", 1, 0, 0),
			reportUnitItem(702, ledger.EventLanded, endedAt, "No tokens", 2, 0, 0),
		},
		workItems: map[ledger.ItemID][]ledger.Item{
			701: {
				{ID: 42, Parent: 701, Project: 1, Kind: ledger.KindWorkItem, Title: "Second"},
				{ID: 41, Parent: 701, Project: 1, Kind: ledger.KindWorkItem, Title: "First"},
			},
		},
		links: []ledger.AgentLink{
			{ID: 1, Item: 701, Project: 1, Kind: ledger.LinkWorkflow, Ref: "wf_3a9c"},
			{ID: 2, Item: 41, Project: 1, Kind: ledger.LinkAgent, Ref: "a7f20e"},
			{ID: 3, Item: 42, Project: 1, Kind: ledger.LinkAgent, Ref: "a1b2", RemovedAt: endedAt},
			{ID: 4, Item: 999, Project: 1, Kind: ledger.LinkAgent, Ref: "other"},
		},
	}
	tel := &reportFakeTelemetry{linkTokens: map[ledger.LinkID]telemetry.Tokens{
		1: {Input: 500000, Output: 40000, CacheRead: 2000000, CacheCreation: 150000},
		2: {Input: 400000, Output: 20000, CacheRead: 2000000, CacheCreation: 150000},
		3: {Input: 100000, Output: 5000, CacheRead: 500000, CacheCreation: 50000},
		4: {Input: 9000000, Output: 9000000, CacheRead: 9000000, CacheCreation: 9000000},
	}}
	report, err := computeReport(nil, readerDeps{ledger: led, session: &reportFakeSession{}, telemetry: tel}, project, rng)
	if err != nil {
		t.Fatalf("computeReport error = %v", err)
	}
	byID := make(map[ledger.ItemID]UnitRow, len(report.Units))
	for _, row := range report.Units {
		byID[row.Item.ID] = row
	}
	want := UnitTokens{
		Input:         500000 + 400000 + 100000,
		Output:        40000 + 20000 + 5000,
		CacheRead:     2000000 + 2000000 + 500000,
		CacheCreation: 150000 + 150000 + 50000,
		Links:         2,
	}
	if byID[701].Tokens != want {
		t.Errorf("701 tokens = %+v, want %+v", byID[701].Tokens, want)
	}
	if byID[702].Tokens != (UnitTokens{}) {
		t.Errorf("702 tokens = %+v, want zero", byID[702].Tokens)
	}
	if len(led.linkFilters) != 2 {
		t.Fatalf("AgentLinks calls = %d, want 2", len(led.linkFilters))
	}
	if !slices.Equal(led.linkFilters[0].Items, []ledger.ItemID{701, 41, 42}) || led.linkFilters[0].Active {
		t.Errorf("AgentLinks filter = %+v, want items [701 41 42] and all links", led.linkFilters[0])
	}
	if !slices.Equal(led.linkFilters[1].Items, []ledger.ItemID{702}) {
		t.Errorf("AgentLinks filter for 702 = %+v, want item [702]", led.linkFilters[1])
	}
	if len(tel.linkTokensCalls) != 2 {
		t.Fatalf("LinkTokens calls = %d, want 2", len(tel.linkTokensCalls))
	}
	if !slices.Equal(tel.linkTokensCalls[0], []ledger.LinkID{1, 2, 3}) {
		t.Errorf("LinkTokens call for 701 = %v, want [1 2 3] with removed link", tel.linkTokensCalls[0])
	}
	if len(tel.linkTokensCalls[1]) != 0 {
		t.Errorf("LinkTokens call for 702 = %v, want empty", tel.linkTokensCalls[1])
	}
}

type reportSummaryUnit struct {
	id     ledger.ItemID
	status ledger.Event
	added  int
}

// TestReportSummaryMedians checks REQ-stats-010 median and total examples and that withdrawn units do not contribute.
func TestReportSummaryMedians(t *testing.T) {
	loc := time.UTC
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	endedAt := time.Date(2026, 12, 5, 10, 0, 0, 0, loc)
	newLedger := func(entries []reportSummaryUnit) *reportFakeLedger {
		led := &reportFakeLedger{
			events: make(map[ledger.ItemID][]ledger.EventRecord),
			sizes:  make(map[ledger.EventID]ledger.Size),
		}
		for _, entry := range entries {
			led.units = append(led.units, reportUnitItem(entry.id, entry.status, endedAt, "Unit", int(entry.id), 0, 0))
			eventID := ledger.EventID(entry.id * 10)
			led.events[entry.id] = []ledger.EventRecord{
				reportEvent(eventID-1, entry.id, 1, ledger.EventCreated, endedAt, nil),
				reportEvent(eventID, entry.id, 2, ledger.EventLanded, endedAt, nil),
			}
			led.sizes[eventID] = ledger.Size{
				State: ledger.SizeReady, Base: "base", Commits: 1,
				Code: external.Lines{Files: 1, Added: entry.added, Deleted: 0},
			}
		}
		return led
	}

	three := newLedger([]reportSummaryUnit{
		{id: 1, status: ledger.EventLanded, added: 200},
		{id: 2, status: ledger.EventLanded, added: 900},
		{id: 3, status: ledger.EventLanded, added: 2400},
		{id: 4, status: ledger.EventWithdrawn, added: 50},
	})
	report, err := computeReport(nil, readerDeps{ledger: three, session: &reportFakeSession{}, telemetry: &reportFakeTelemetry{}}, project, rng)
	if err != nil {
		t.Fatalf("computeReport three error = %v", err)
	}
	reportWantStat(t, "three landed code added", report.Summary.Landed.Code.Added, 900, 3500)
	reportWantStat(t, "three review rounds", report.Summary.Review.Rounds, 0, 0)
	if report.Summary.Counts != (SummaryCounts{Landed: 3, Withdrawn: 1}) {
		t.Errorf("three counts = %+v, want landed 3 withdrawn 1", report.Summary.Counts)
	}
	if len(report.Summary.Phases) != 0 {
		t.Errorf("three phases = %v, want empty", report.Summary.Phases)
	}

	four := newLedger([]reportSummaryUnit{
		{id: 11, status: ledger.EventLanded, added: 200},
		{id: 12, status: ledger.EventLanded, added: 600},
		{id: 13, status: ledger.EventCompleted, added: 900},
		{id: 14, status: ledger.EventLanded, added: 2400},
	})
	report, err = computeReport(nil, readerDeps{ledger: four, session: &reportFakeSession{}, telemetry: &reportFakeTelemetry{}}, project, rng)
	if err != nil {
		t.Fatalf("computeReport four error = %v", err)
	}
	reportWantStat(t, "four landed code added", report.Summary.Landed.Code.Added, 750, 4100)
	if report.Summary.Counts != (SummaryCounts{Landed: 3, Completed: 1}) {
		t.Errorf("four counts = %+v, want landed 3 completed 1", report.Summary.Counts)
	}
}

// TestReportSummaryNulls checks withdrawn-only and empty summaries, missing plan fields versus zero, and non-ready sizes.
func TestReportSummaryNulls(t *testing.T) {
	loc := time.UTC
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	endedAt := time.Date(2026, 12, 5, 10, 0, 0, 0, loc)

	withdrawnLedger := &reportFakeLedger{
		units: []ledger.Item{reportUnitItem(90, ledger.EventWithdrawn, endedAt, "Withdrawn", 90, 0, 0)},
		events: map[ledger.ItemID][]ledger.EventRecord{
			90: {
				reportEvent(900, 90, 1, ledger.EventCreated, endedAt, nil),
				reportEvent(901, 90, 2, ledger.EventStarted, endedAt, map[string]float64{"started..withdrawn": 100}),
				reportEvent(902, 90, 3, ledger.EventWithdrawn, endedAt, nil),
			},
		},
		sizes: map[ledger.EventID]ledger.Size{
			902: {State: ledger.SizeReady, Base: "base", Commits: 9, Code: external.Lines{Files: 9, Added: 900, Deleted: 90}},
		},
	}
	report, err := computeReport(nil, readerDeps{ledger: withdrawnLedger, session: &reportFakeSession{}, telemetry: &reportFakeTelemetry{}}, project, rng)
	if err != nil {
		t.Fatalf("computeReport withdrawn error = %v", err)
	}
	if report.Summary.Counts != (SummaryCounts{Withdrawn: 1}) {
		t.Errorf("withdrawn counts = %+v, want withdrawn 1", report.Summary.Counts)
	}
	reportWantNilStat(t, "withdrawn plan.work_items", report.Summary.Plan.WorkItems)
	reportWantNilStat(t, "withdrawn submitted.commits", report.Summary.Submitted.Commits)
	reportWantNilStat(t, "withdrawn landed.code.added", report.Summary.Landed.Code.Added)
	reportWantNilStat(t, "withdrawn review.rounds", report.Summary.Review.Rounds)
	reportWantNilStat(t, "withdrawn waits.answer.seconds", report.Summary.Waits.Answer.Seconds)
	reportWantNilStat(t, "withdrawn blocked.start", report.Summary.Blocked.Start)
	reportWantNilStat(t, "withdrawn tokens.input", report.Summary.Tokens.Input)
	if len(report.Summary.Phases) != 0 {
		t.Errorf("withdrawn summary phases = %v, want empty", report.Summary.Phases)
	}

	empty, err := computeReport(nil, readerDeps{ledger: &reportFakeLedger{}, session: &reportFakeSession{}, telemetry: &reportFakeTelemetry{}}, project, rng)
	if err != nil {
		t.Fatalf("computeReport empty error = %v", err)
	}
	if empty.Units == nil || len(empty.Units) != 0 || empty.Sessions == nil || len(empty.Sessions) != 0 {
		t.Errorf("empty unit and session lists must be non-nil empty slices")
	}
	reportWantNilStat(t, "empty plan.work_items", empty.Summary.Plan.WorkItems)
	reportWantNilStat(t, "empty tokens.links", empty.Summary.Tokens.Links)
	if empty.Summary.Phases == nil || len(empty.Summary.Phases) != 0 {
		t.Errorf("empty summary phases = %#v, want non-nil empty map", empty.Summary.Phases)
	}

	led := &reportFakeLedger{
		units: []ledger.Item{
			reportUnitItem(91, ledger.EventLanded, endedAt, "A", 91, 0, 0),
			reportUnitItem(92, ledger.EventCompleted, endedAt, "B", 92, 0, 0),
			reportUnitItem(93, ledger.EventLanded, endedAt, "C", 93, 0, 0),
		},
		events: map[ledger.ItemID][]ledger.EventRecord{
			91: {
				reportEvent(910, 91, 1, ledger.EventDispatched, endedAt, map[string]float64{
					reportPlanWorkItems: 10, reportPlanLongestChain: 2,
					reportPlanCodeLines: 1000, reportPlanFiles: 10,
				}),
				reportEvent(911, 91, 2, ledger.EventSubmitted, endedAt, nil),
				reportEvent(912, 91, 3, ledger.EventLanded, endedAt, nil),
			},
			92: {
				reportEvent(920, 92, 1, ledger.EventDispatched, endedAt, map[string]float64{
					reportPlanWorkItems: 20, reportPlanDeclaredItems: 5, reportPlanCodeLines: 3000,
				}),
				reportEvent(921, 92, 2, ledger.EventSubmitted, endedAt, nil),
				reportEvent(922, 92, 3, ledger.EventLanded, endedAt, nil),
			},
			93: {
				reportEvent(930, 93, 1, ledger.EventDispatched, endedAt, map[string]float64{
					reportPlanWorkItems: 0, reportPlanCodeLines: 0, reportPlanFiles: 0,
				}),
				reportEvent(931, 93, 2, ledger.EventLanded, endedAt, nil),
			},
		},
		sizes: map[ledger.EventID]ledger.Size{
			911: {State: ledger.SizePending},
			912: {State: ledger.SizeReady, Base: "a", Commits: 1, Code: external.Lines{Files: 1, Added: 100, Deleted: 0}},
			921: {State: ledger.SizeReady, Base: "b", Commits: 4, Code: external.Lines{Files: 2, Added: 300, Deleted: 0}},
			922: {State: ledger.SizeUnavailable},
		},
	}
	report, err = computeReport(nil, readerDeps{ledger: led, session: &reportFakeSession{}, telemetry: &reportFakeTelemetry{}}, project, rng)
	if err != nil {
		t.Fatalf("computeReport nulls error = %v", err)
	}
	reportWantStat(t, "plan work_items", report.Summary.Plan.WorkItems, 10, 30)
	reportWantStat(t, "plan longest_chain", report.Summary.Plan.LongestChain, 2, 2)
	reportWantNilStat(t, "plan first_batch", report.Summary.Plan.FirstBatch)
	reportWantStat(t, "plan declared_items", report.Summary.Plan.DeclaredItems, 5, 5)
	reportWantStat(t, "plan code_lines", report.Summary.Plan.CodeLines, 1000, 4000)
	reportWantStat(t, "plan files", report.Summary.Plan.Files, 5, 10)
	reportWantStat(t, "submitted commits", report.Summary.Submitted.Commits, 4, 4)
	reportWantStat(t, "landed code added", report.Summary.Landed.Code.Added, 100, 100)
	reportWantStat(t, "landed commits", report.Summary.Landed.Commits, 1, 1)
}

// TestReportSummaryAllFields checks every summary field across contributing and withdrawn units.
func TestReportSummaryAllFields(t *testing.T) {
	unitA := UnitRow{
		Ended: "landed",
		Plan: Plan{
			WorkItems: reportPtr(10), LongestChain: reportPtr(2),
			CodeLines: reportPtr(1000), Files: reportPtr(10),
		},
		Submitted: &Size{
			State: ledger.SizeReady, Commits: reportPtr(2), Base: reportPtr("s"), BaseDerived: reportPtr(true),
			Code:      &SizeLines{Files: 10, Added: 800, Deleted: 150},
			Test:      &SizeLines{Files: 3, Added: 200, Deleted: 10},
			Docs:      &SizeLines{Files: 1, Added: 20, Deleted: 2},
			Generated: &SizeLines{Files: 1, Added: 0, Deleted: 0},
		},
		Landed: &Size{
			State: ledger.SizeReady, Commits: reportPtr(3), Base: reportPtr("l"), BaseDerived: reportPtr(false),
			Code:      &SizeLines{Files: 10, Added: 820, Deleted: 160},
			Test:      &SizeLines{Files: 3, Added: 200, Deleted: 10},
			Docs:      &SizeLines{Files: 1, Added: 20, Deleted: 2},
			Generated: &SizeLines{Files: 1, Added: 0, Deleted: 0},
		},
		Review: Review{Rounds: 2, ReturnedItems: 4, HandledItems: 4},
		Phases: []Phase{
			{Name: "started..submitted", Seconds: 14400, Count: 2},
			{Name: "returned..submitted", Seconds: 600, Count: 1},
		},
		Waits: Waits{
			Answer:   Wait{Seconds: 2400, Count: 1},
			Load:     Wait{Seconds: 1500, Count: 1},
			Conflict: Wait{Seconds: 12.5, Count: 2},
		},
		Blocked: Blocked{Start: 7200, Board: 1800, Pending: 3600},
		Tokens:  UnitTokens{Input: 900000, Output: 60000, CacheRead: 4000000, CacheCreation: 300000, Links: 2},
	}
	unitB := UnitRow{
		Ended: "completed",
		Plan: Plan{
			WorkItems: reportPtr(20), DeclaredItems: reportPtr(5), CodeLines: reportPtr(3000),
		},
		Submitted: &Size{State: ledger.SizePending},
		Landed: &Size{
			State: ledger.SizeReady, Commits: reportPtr(1), Base: reportPtr("b"), BaseDerived: reportPtr(true),
			Code:      &SizeLines{Files: 2, Added: 200, Deleted: 20},
			Test:      &SizeLines{},
			Docs:      &SizeLines{},
			Generated: &SizeLines{},
		},
		Phases: []Phase{{Name: "started..submitted", Seconds: 3600, Count: 1}},
	}
	unitC := UnitRow{
		Ended: "withdrawn",
		Plan: Plan{
			WorkItems: reportPtr(999), LongestChain: reportPtr(999), FirstBatch: reportPtr(999),
			DeclaredItems: reportPtr(999), CodeLines: reportPtr(999), Files: reportPtr(999),
		},
		Submitted: &Size{
			State: ledger.SizeReady, Commits: reportPtr(999),
			Code: &SizeLines{Files: 999, Added: 999, Deleted: 999},
		},
		Landed: &Size{
			State: ledger.SizeReady, Commits: reportPtr(999),
			Code: &SizeLines{Files: 999, Added: 999, Deleted: 999},
		},
		Review:  Review{Rounds: 999, ReturnedItems: 999, HandledItems: 999},
		Phases:  []Phase{{Name: "started..withdrawn", Seconds: 999, Count: 999}},
		Waits:   Waits{Answer: Wait{Seconds: 999, Count: 999}},
		Blocked: Blocked{Start: 999, Board: 999, Pending: 999},
		Tokens:  UnitTokens{Input: 999, Output: 999, CacheRead: 999, CacheCreation: 999, Links: 999},
	}
	summary := reportSummary([]UnitRow{unitA, unitB, unitC})
	if summary.Counts != (SummaryCounts{Landed: 1, Completed: 1, Withdrawn: 1}) {
		t.Errorf("counts = %+v, want landed 1 completed 1 withdrawn 1", summary.Counts)
	}
	reportWantStat(t, "plan.work_items", summary.Plan.WorkItems, 15, 30)
	reportWantStat(t, "plan.longest_chain", summary.Plan.LongestChain, 2, 2)
	reportWantNilStat(t, "plan.first_batch", summary.Plan.FirstBatch)
	reportWantStat(t, "plan.declared_items", summary.Plan.DeclaredItems, 5, 5)
	reportWantStat(t, "plan.code_lines", summary.Plan.CodeLines, 2000, 4000)
	reportWantStat(t, "plan.files", summary.Plan.Files, 10, 10)

	reportWantStat(t, "submitted.commits", summary.Submitted.Commits, 2, 2)
	reportWantStat(t, "submitted.code.files", summary.Submitted.Code.Files, 10, 10)
	reportWantStat(t, "submitted.code.added", summary.Submitted.Code.Added, 800, 800)
	reportWantStat(t, "submitted.code.deleted", summary.Submitted.Code.Deleted, 150, 150)
	reportWantStat(t, "submitted.test.files", summary.Submitted.Test.Files, 3, 3)
	reportWantStat(t, "submitted.test.added", summary.Submitted.Test.Added, 200, 200)
	reportWantStat(t, "submitted.test.deleted", summary.Submitted.Test.Deleted, 10, 10)
	reportWantStat(t, "submitted.docs.files", summary.Submitted.Docs.Files, 1, 1)
	reportWantStat(t, "submitted.docs.added", summary.Submitted.Docs.Added, 20, 20)
	reportWantStat(t, "submitted.docs.deleted", summary.Submitted.Docs.Deleted, 2, 2)
	reportWantStat(t, "submitted.generated.files", summary.Submitted.Generated.Files, 1, 1)
	reportWantStat(t, "submitted.generated.added", summary.Submitted.Generated.Added, 0, 0)
	reportWantStat(t, "submitted.generated.deleted", summary.Submitted.Generated.Deleted, 0, 0)

	reportWantStat(t, "landed.commits", summary.Landed.Commits, 2, 4)
	reportWantStat(t, "landed.code.files", summary.Landed.Code.Files, 6, 12)
	reportWantStat(t, "landed.code.added", summary.Landed.Code.Added, 510, 1020)
	reportWantStat(t, "landed.code.deleted", summary.Landed.Code.Deleted, 90, 180)
	reportWantStat(t, "landed.test.files", summary.Landed.Test.Files, 1.5, 3)
	reportWantStat(t, "landed.test.added", summary.Landed.Test.Added, 100, 200)
	reportWantStat(t, "landed.test.deleted", summary.Landed.Test.Deleted, 5, 10)
	reportWantStat(t, "landed.docs.files", summary.Landed.Docs.Files, 0.5, 1)
	reportWantStat(t, "landed.docs.added", summary.Landed.Docs.Added, 10, 20)
	reportWantStat(t, "landed.docs.deleted", summary.Landed.Docs.Deleted, 1, 2)
	reportWantStat(t, "landed.generated.files", summary.Landed.Generated.Files, 0.5, 1)
	reportWantStat(t, "landed.generated.added", summary.Landed.Generated.Added, 0, 0)
	reportWantStat(t, "landed.generated.deleted", summary.Landed.Generated.Deleted, 0, 0)

	reportWantStat(t, "review.rounds", summary.Review.Rounds, 1, 2)
	reportWantStat(t, "review.returned_items", summary.Review.ReturnedItems, 2, 4)
	reportWantStat(t, "review.handled_items", summary.Review.HandledItems, 2, 4)

	if len(summary.Phases) != 2 {
		t.Fatalf("summary phases = %v, want started..submitted and returned..submitted", summary.Phases)
	}
	started := summary.Phases["started..submitted"]
	reportWantStat(t, "phase started seconds", started.Seconds, 9000, 18000)
	reportWantStat(t, "phase started count", started.Count, 1.5, 3)
	returned := summary.Phases["returned..submitted"]
	reportWantStat(t, "phase returned seconds", returned.Seconds, 600, 600)
	reportWantStat(t, "phase returned count", returned.Count, 1, 1)
	if _, ok := summary.Phases["started..withdrawn"]; ok {
		t.Error("withdrawn phase name appeared in summary phases")
	}

	reportWantStat(t, "waits.answer.seconds", summary.Waits.Answer.Seconds, 1200, 2400)
	reportWantStat(t, "waits.answer.count", summary.Waits.Answer.Count, 0.5, 1)
	reportWantStat(t, "waits.load.seconds", summary.Waits.Load.Seconds, 750, 1500)
	reportWantStat(t, "waits.load.count", summary.Waits.Load.Count, 0.5, 1)
	reportWantStat(t, "waits.conflict.seconds", summary.Waits.Conflict.Seconds, 6.25, 12.5)
	reportWantStat(t, "waits.conflict.count", summary.Waits.Conflict.Count, 1, 2)
	reportWantStat(t, "waits.external.seconds", summary.Waits.External.Seconds, 0, 0)
	reportWantStat(t, "waits.external.count", summary.Waits.External.Count, 0, 0)

	reportWantStat(t, "blocked.start", summary.Blocked.Start, 3600, 7200)
	reportWantStat(t, "blocked.board", summary.Blocked.Board, 900, 1800)
	reportWantStat(t, "blocked.pending", summary.Blocked.Pending, 1800, 3600)

	reportWantStat(t, "tokens.input", summary.Tokens.Input, 450000, 900000)
	reportWantStat(t, "tokens.output", summary.Tokens.Output, 30000, 60000)
	reportWantStat(t, "tokens.cache_read", summary.Tokens.CacheRead, 2000000, 4000000)
	reportWantStat(t, "tokens.cache_creation", summary.Tokens.CacheCreation, 150000, 300000)
	reportWantStat(t, "tokens.links", summary.Tokens.Links, 1, 2)
}

// TestReportSessions checks session deduplication, current names, token groups, sorting and empty usage.
func TestReportSessions(t *testing.T) {
	loc := time.UTC
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	at := func(day int) time.Time { return time.Date(2026, 12, day, 10, 0, 0, 0, loc) }
	led := &reportFakeLedger{
		units: []ledger.Item{
			reportUnitItem(15, ledger.EventLanded, at(5), "Unit 15", 15, 10, 11),
			reportUnitItem(16, ledger.EventWithdrawn, at(4), "Unit 16", 16, 10, 12),
			reportUnitItem(17, ledger.EventCompleted, at(3), "Unit 17", 17, 11, 0),
			reportUnitItem(18, ledger.EventLanded, at(2), "Unit 18", 18, 0, 0),
		},
		workItems: map[ledger.ItemID][]ledger.Item{
			15: {{ID: 151, Parent: 15, Project: 1, Kind: ledger.KindWorkItem, Title: "Owned elsewhere", Owner: 99}},
		},
	}
	tel := &reportFakeTelemetry{usage: map[session.SessionID]telemetry.Usage{
		10: {
			Overhead:     telemetry.Tokens{Input: 100000, Output: 10000, CacheRead: 500000, CacheCreation: 50000},
			Attributed:   telemetry.Tokens{Input: 700000, Output: 45000, CacheRead: 3000000, CacheCreation: 200000},
			Unattributed: telemetry.Tokens{Input: 100000, Output: 5000, CacheRead: 500000, CacheCreation: 50000},
			Requests:     42,
			Tools: []telemetry.ToolUse{
				{Name: "Read", Calls: 10, Failures: 0},
				{Name: "Bash", Calls: 900, Failures: 40},
			},
		},
		11: {
			Overhead:     telemetry.Tokens{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40},
			Attributed:   telemetry.Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4},
			Unattributed: telemetry.Tokens{Input: 5, Output: 6, CacheRead: 7, CacheCreation: 8},
			Requests:     5,
		},
	}}
	ses := &reportFakeSession{sessions: []session.Session{
		{ID: 10, Name: "zoe"},
		{ID: 11, Name: "alice"},
		{ID: 12, Name: "bob"},
		{ID: 99, Name: "ghost"},
	}}
	report, err := computeReport(nil, readerDeps{ledger: led, session: ses, telemetry: tel}, project, rng)
	if err != nil {
		t.Fatalf("computeReport error = %v", err)
	}
	wantNames := []string{"alice", "bob", "zoe"}
	gotNames := make([]string, 0, len(report.Sessions))
	for _, row := range report.Sessions {
		gotNames = append(gotNames, row.Session)
	}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("session names = %v, want %v", gotNames, wantNames)
	}
	if len(tel.usageCalls) != 1 {
		t.Fatalf("SessionUsage calls = %d, want 1", len(tel.usageCalls))
	}
	if tel.usageCalls[0].from != telemetry.Day(rng.From) || tel.usageCalls[0].to != telemetry.Day(rng.To) {
		t.Errorf("SessionUsage range = %s..%s, want %s..%s", tel.usageCalls[0].from, tel.usageCalls[0].to, rng.From, rng.To)
	}
	gotIDs := append([]session.SessionID(nil), tel.usageCalls[0].sessions...)
	sort.Slice(gotIDs, func(i, j int) bool { return gotIDs[i] < gotIDs[j] })
	if !slices.Equal(gotIDs, []session.SessionID{10, 11, 12}) {
		t.Errorf("SessionUsage sessions = %v, want [10 11 12] without work item owner", gotIDs)
	}
	if ses.allCalls != 1 {
		t.Errorf("All calls = %d, want 1", ses.allCalls)
	}

	alice, bob, zoe := report.Sessions[0], report.Sessions[1], report.Sessions[2]
	wantAlice := SessionTokens{
		Total:        TokenGroup{Input: 16, Output: 28, CacheRead: 40, CacheCreation: 52, Total: 136},
		Overhead:     TokenGroup{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40, Total: 100},
		Attributed:   TokenGroup{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4, Total: 10},
		Unattributed: TokenGroup{Input: 5, Output: 6, CacheRead: 7, CacheCreation: 8, Total: 26},
	}
	if !reflect.DeepEqual(alice.Tokens, wantAlice) || alice.Requests != 5 || alice.Tools == nil || len(alice.Tools) != 0 {
		t.Errorf("alice = %+v, want %+v requests 5 empty tools", alice, wantAlice)
	}
	if bob.Tokens != (SessionTokens{}) || bob.Requests != 0 || bob.Tools == nil || len(bob.Tools) != 0 {
		t.Errorf("bob = %+v, want zero usage and empty tools", bob)
	}
	wantZoe := SessionTokens{
		Total:        TokenGroup{Input: 900000, Output: 60000, CacheRead: 4000000, CacheCreation: 300000, Total: 5260000},
		Overhead:     TokenGroup{Input: 100000, Output: 10000, CacheRead: 500000, CacheCreation: 50000, Total: 660000},
		Attributed:   TokenGroup{Input: 700000, Output: 45000, CacheRead: 3000000, CacheCreation: 200000, Total: 3945000},
		Unattributed: TokenGroup{Input: 100000, Output: 5000, CacheRead: 500000, CacheCreation: 50000, Total: 655000},
	}
	if !reflect.DeepEqual(zoe.Tokens, wantZoe) || zoe.Requests != 42 {
		t.Errorf("zoe = %+v, want tokens %+v requests 42", zoe, wantZoe)
	}
	wantTools := []ToolUse{{Name: "Bash", Calls: 900, Failures: 40}, {Name: "Read", Calls: 10, Failures: 0}}
	if !reflect.DeepEqual(zoe.Tools, wantTools) {
		t.Errorf("zoe tools = %+v, want %+v", zoe.Tools, wantTools)
	}
	for _, row := range report.Sessions {
		total := row.Tokens.Total
		if total.Input != row.Tokens.Overhead.Input+row.Tokens.Attributed.Input+row.Tokens.Unattributed.Input ||
			total.Output != row.Tokens.Overhead.Output+row.Tokens.Attributed.Output+row.Tokens.Unattributed.Output ||
			total.CacheRead != row.Tokens.Overhead.CacheRead+row.Tokens.Attributed.CacheRead+row.Tokens.Unattributed.CacheRead ||
			total.CacheCreation != row.Tokens.Overhead.CacheCreation+row.Tokens.Attributed.CacheCreation+row.Tokens.Unattributed.CacheCreation ||
			total.Total != row.Tokens.Overhead.Total+row.Tokens.Attributed.Total+row.Tokens.Unattributed.Total {
			t.Errorf("session %s total group does not equal the three groups: %+v", row.Session, row.Tokens)
		}
		for _, group := range []TokenGroup{total, row.Tokens.Overhead, row.Tokens.Attributed, row.Tokens.Unattributed} {
			if group.Total != group.Input+group.Output+group.CacheRead+group.CacheCreation {
				t.Errorf("session %s group total = %d, want sum of four classes: %+v", row.Session, group.Total, group)
			}
		}
	}
}

// TestReportSessionUsageSelection checks the required sessions, the project sessions with usage, retired flags, sorting and the SessionUsage input.
func TestReportSessionUsageSelection(t *testing.T) {
	loc := time.UTC
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	endedAt := time.Date(2026, 12, 5, 10, 0, 0, 0, loc)
	retiredAt := time.Date(2026, 12, 3, 12, 0, 0, 0, loc)
	led := &reportFakeLedger{
		units: []ledger.Item{reportUnitItem(15, ledger.EventLanded, endedAt, "Unit 15", 15, 11, 12)},
	}
	ses := &reportFakeSession{sessions: []session.Session{
		{ID: 10, Name: "active-zero", Project: 1},
		{ID: 11, Name: "arch-retired", Project: 1, RetiredAt: retiredAt},
		{ID: 20, Name: "retired-token", Project: 1, RetiredAt: retiredAt},
		{ID: 21, Name: "request-only", Project: 1},
		{ID: 22, Name: "tool-only", Project: 1},
		{ID: 23, Name: "retired-zero", Project: 1, RetiredAt: retiredAt},
		{ID: 24, Name: "failure-only", Project: 1},
		{ID: 25, Name: "dup", Project: 1},
		{ID: 26, Name: "dup", Project: 1},
		{ID: 30, Name: "other-project", Project: 2},
		{ID: 31, Name: "no-project", Project: 0},
	}}
	tel := &reportFakeTelemetry{usage: map[session.SessionID]telemetry.Usage{
		12: {Requests: 1},
		20: {Unattributed: telemetry.Tokens{Input: 7, Output: 3}},
		21: {Requests: 2},
		22: {Tools: []telemetry.ToolUse{{Name: "Read", Calls: 2}}},
		24: {Tools: []telemetry.ToolUse{{Name: "Bash", Failures: 1}}},
		25: {Requests: 1},
		26: {Requests: 2},
		30: {Overhead: telemetry.Tokens{Input: 100}, Requests: 1},
		31: {Overhead: telemetry.Tokens{Input: 100}, Requests: 1},
	}}
	report, err := computeReport(nil, readerDeps{ledger: led, session: ses, telemetry: tel}, project, rng)
	if err != nil {
		t.Fatalf("computeReport error = %v", err)
	}
	if len(tel.usageCalls) != 1 {
		t.Fatalf("SessionUsage calls = %d, want 1", len(tel.usageCalls))
	}
	if tel.usageCalls[0].from != telemetry.Day(rng.From) || tel.usageCalls[0].to != telemetry.Day(rng.To) {
		t.Errorf("SessionUsage range = %s..%s, want %s..%s", tel.usageCalls[0].from, tel.usageCalls[0].to, rng.From, rng.To)
	}
	gotIDs := append([]session.SessionID(nil), tel.usageCalls[0].sessions...)
	sort.Slice(gotIDs, func(i, j int) bool { return gotIDs[i] < gotIDs[j] })
	wantIDs := []session.SessionID{10, 11, 12, 20, 21, 22, 23, 24, 25, 26}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Errorf("SessionUsage sessions = %v, want %v with required and project sessions only", gotIDs, wantIDs)
	}
	if ses.allCalls != 1 {
		t.Errorf("All calls = %d, want 1", ses.allCalls)
	}
	wantNames := []string{"", "arch-retired", "dup", "dup", "failure-only", "request-only", "retired-token", "tool-only"}
	gotNames := make([]string, 0, len(report.Sessions))
	for _, row := range report.Sessions {
		gotNames = append(gotNames, row.Session)
	}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("session names = %v, want %v", gotNames, wantNames)
	}
	if len(report.Sessions) != len(wantNames) {
		t.Fatalf("report.Sessions length = %d, want %d", len(report.Sessions), len(wantNames))
	}

	missing := report.Sessions[0]
	if missing.Retired || missing.Requests != 1 || missing.Tokens != (SessionTokens{}) || missing.Tools == nil || len(missing.Tools) != 0 {
		t.Errorf("missing session = %+v, want unnamed active session with request 1 and zero tokens", missing)
	}
	requiredRetired := report.Sessions[1]
	if !requiredRetired.Retired || requiredRetired.Requests != 0 || requiredRetired.Tokens != (SessionTokens{}) ||
		requiredRetired.Tools == nil || len(requiredRetired.Tools) != 0 {
		t.Errorf("required retired session = %+v, want retired with zero usage", requiredRetired)
	}
	if dupFirst, dupSecond := report.Sessions[2], report.Sessions[3]; dupFirst.Retired || dupSecond.Retired ||
		dupFirst.Requests != 1 || dupSecond.Requests != 2 {
		t.Errorf("duplicate-name sessions = %+v / %+v, want active requests 1 and 2 in ID order", dupFirst, dupSecond)
	}
	failureOnly := report.Sessions[4]
	if failureOnly.Retired || failureOnly.Requests != 0 || failureOnly.Tokens != (SessionTokens{}) ||
		!reflect.DeepEqual(failureOnly.Tools, []ToolUse{{Name: "Bash", Calls: 0, Failures: 1}}) {
		t.Errorf("failure-only session = %+v, want one failed Bash call", failureOnly)
	}
	requestOnly := report.Sessions[5]
	if requestOnly.Retired || requestOnly.Requests != 2 || requestOnly.Tokens != (SessionTokens{}) ||
		requestOnly.Tools == nil || len(requestOnly.Tools) != 0 {
		t.Errorf("request-only session = %+v, want active with 2 requests and zero tokens", requestOnly)
	}
	retiredToken := report.Sessions[6]
	wantGroup := TokenGroup{Input: 7, Output: 3, Total: 10}
	if !retiredToken.Retired || retiredToken.Requests != 0 || retiredToken.Tokens.Total != wantGroup ||
		retiredToken.Tokens.Unattributed != wantGroup || retiredToken.Tokens.Overhead != (TokenGroup{}) ||
		retiredToken.Tokens.Attributed != (TokenGroup{}) || retiredToken.Tools == nil || len(retiredToken.Tools) != 0 {
		t.Errorf("retired-token session = %+v, want retired with unattributed tokens %+v", retiredToken, wantGroup)
	}
	toolOnly := report.Sessions[7]
	if toolOnly.Retired || toolOnly.Requests != 0 || toolOnly.Tokens != (SessionTokens{}) ||
		!reflect.DeepEqual(toolOnly.Tools, []ToolUse{{Name: "Read", Calls: 2, Failures: 0}}) {
		t.Errorf("tool-only session = %+v, want two Read calls", toolOnly)
	}
}

func reportErrorBase(loc *time.Location) (*reportFakeLedger, *reportFakeSession, *reportFakeTelemetry) {
	endedAt := time.Date(2026, 12, 5, 10, 0, 0, 0, loc)
	led := &reportFakeLedger{
		units: []ledger.Item{reportUnitItem(55, ledger.EventLanded, endedAt, "Errors", 55, 10, 11)},
		workItems: map[ledger.ItemID][]ledger.Item{
			55: {{ID: 56, Parent: 55, Project: 1, Kind: ledger.KindWorkItem, Title: "Child"}},
		},
		events: map[ledger.ItemID][]ledger.EventRecord{
			55: {
				reportEvent(50, 55, 1, ledger.EventCreated, endedAt, nil),
				reportEvent(51, 55, 2, ledger.EventSubmitted, endedAt, nil),
				reportEvent(52, 55, 3, ledger.EventLanded, endedAt, nil),
			},
		},
		sizes: map[ledger.EventID]ledger.Size{
			52: {State: ledger.SizeReady, Base: "base", Commits: 1},
		},
		links: []ledger.AgentLink{
			{ID: 1, Item: 55, Project: 1, Kind: ledger.LinkWorkflow, Ref: "wf"},
		},
	}
	ses := &reportFakeSession{names: map[session.SessionID]string{10: "engineer", 11: "architect"}}
	tel := &reportFakeTelemetry{
		linkTokens: map[ledger.LinkID]telemetry.Tokens{1: {Input: 1}},
		usage:      map[session.SessionID]telemetry.Usage{10: {Requests: 1}},
	}
	return led, ses, tel
}

// TestReportReadErrors checks that every read failure returns the error and no partial report.
func TestReportReadErrors(t *testing.T) {
	loc := time.UTC
	reportSetLocal(t, loc)
	rng := reportDateRange(t, "2026-12-01", "2026-12-07", loc)
	project := external.Project{ID: 1, Name: "example/app"}
	cases := []struct {
		name   string
		setter func(*reportFakeLedger, *reportFakeSession, *reportFakeTelemetry, error)
	}{
		{name: "list units", setter: func(l *reportFakeLedger, _ *reportFakeSession, _ *reportFakeTelemetry, err error) {
			l.errListUnits = err
		}},
		{name: "events", setter: func(l *reportFakeLedger, _ *reportFakeSession, _ *reportFakeTelemetry, err error) { l.errEvents = err }},
		{name: "metrics", setter: func(l *reportFakeLedger, _ *reportFakeSession, _ *reportFakeTelemetry, err error) { l.errMetrics = err }},
		{name: "sizes", setter: func(l *reportFakeLedger, _ *reportFakeSession, _ *reportFakeTelemetry, err error) { l.errSizes = err }},
		{name: "list work items", setter: func(l *reportFakeLedger, _ *reportFakeSession, _ *reportFakeTelemetry, err error) {
			l.errListWorkItems = err
		}},
		{name: "waits", setter: func(l *reportFakeLedger, _ *reportFakeSession, _ *reportFakeTelemetry, err error) { l.errWaits = err }},
		{name: "blocked start", setter: func(l *reportFakeLedger, _ *reportFakeSession, _ *reportFakeTelemetry, err error) { l.errStart = err }},
		{name: "blocked board", setter: func(l *reportFakeLedger, _ *reportFakeSession, _ *reportFakeTelemetry, err error) { l.errBoard = err }},
		{name: "pending spans", setter: func(l *reportFakeLedger, _ *reportFakeSession, _ *reportFakeTelemetry, err error) { l.errPending = err }},
		{name: "agent links", setter: func(l *reportFakeLedger, _ *reportFakeSession, _ *reportFakeTelemetry, err error) {
			l.errAgentLinks = err
		}},
		{name: "link tokens", setter: func(_ *reportFakeLedger, _ *reportFakeSession, tm *reportFakeTelemetry, err error) {
			tm.errLinkTokens = err
		}},
		{name: "session list", setter: func(_ *reportFakeLedger, s *reportFakeSession, _ *reportFakeTelemetry, err error) { s.errAll = err }},
		{name: "session usage", setter: func(_ *reportFakeLedger, _ *reportFakeSession, tm *reportFakeTelemetry, err error) { tm.errUsage = err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sentinel := errors.New("read failed: " + tc.name)
			led, ses, tel := reportErrorBase(loc)
			tc.setter(led, ses, tel, sentinel)
			report, err := computeReport(nil, readerDeps{ledger: led, session: ses, telemetry: tel}, project, rng)
			if !errors.Is(err, sentinel) {
				t.Fatalf("error = %v, want %v", err, sentinel)
			}
			if !reflect.DeepEqual(report, Report{}) {
				t.Errorf("report = %+v, want zero Report with no partial results", report)
			}
		})
	}
}
