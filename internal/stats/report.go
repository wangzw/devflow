package stats

import (
	"math"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/telemetry"
)

const (
	reportPlanWorkItems     = "plan-work-items"
	reportPlanLongestChain  = "plan-longest-chain"
	reportPlanFirstBatch    = "plan-first-batch"
	reportPlanDeclaredItems = "plan-declared-items"
	reportPlanCodeLines     = "plan-code-lines"
	reportPlanReviewLines   = "plan-review-lines"
	reportPlanFiles         = "plan-files"
	reportReturnedItems     = "returned-items"
	reportHandledItems      = "handled-items"
)

func computeReport(tx *gorm.DB, deps readerDeps, project external.Project, rng dateRange) (Report, error) {
	ended := true
	items, err := deps.ledger.List(tx, ledger.Filter{
		Project:    project.ID,
		Kinds:      []ledger.Kind{ledger.KindUnit},
		Ended:      &ended,
		EndedSince: rng.Start,
		EndedUntil: rng.End,
	})
	if err != nil {
		return Report{}, err
	}
	units := make([]ledger.Item, 0, len(items))
	for _, item := range items {
		if !item.Ended || item.EndedAt.Before(rng.Start) || !item.EndedAt.Before(rng.End) {
			continue
		}
		units = append(units, item)
	}
	sort.SliceStable(units, func(i, j int) bool {
		if !units[i].EndedAt.Equal(units[j].EndedAt) {
			return units[i].EndedAt.Before(units[j].EndedAt)
		}
		return units[i].ID < units[j].ID
	})

	report := Report{
		Project:  project.Name,
		From:     rng.From,
		To:       rng.To,
		Units:    make([]UnitRow, 0, len(units)),
		Sessions: make([]SessionRow, 0),
	}
	names := map[external.ProjectID]string{project.ID: project.Name}
	var sessionIDs []session.SessionID
	seenSessions := make(map[session.SessionID]struct{}, len(units))
	for _, unit := range units {
		row, rowErr := reportUnitRow(tx, deps, names, unit)
		if rowErr != nil {
			return Report{}, rowErr
		}
		report.Units = append(report.Units, row)
		for _, id := range [2]session.SessionID{unit.Owner, unit.Assignee} {
			if id == 0 {
				continue
			}
			if _, ok := seenSessions[id]; ok {
				continue
			}
			seenSessions[id] = struct{}{}
			sessionIDs = append(sessionIDs, id)
		}
	}
	report.Summary = reportSummary(report.Units)
	sessions, err := reportSessions(tx, deps, project.ID, sessionIDs, rng)
	if err != nil {
		return Report{}, err
	}
	report.Sessions = sessions
	return report, nil
}

func reportUnitRow(tx *gorm.DB, deps readerDeps, names map[external.ProjectID]string, unit ledger.Item) (UnitRow, error) {
	events, err := deps.ledger.Events(tx, unit.ID)
	if err != nil {
		return UnitRow{}, err
	}
	events = reportOrderedEvents(events)
	workItems, err := deps.ledger.List(tx, ledger.Filter{
		Parent: unit.ID,
		Kinds:  []ledger.Kind{ledger.KindWorkItem},
	})
	if err != nil {
		return UnitRow{}, err
	}
	workItems = append([]ledger.Item(nil), workItems...)
	sort.SliceStable(workItems, func(i, j int) bool { return workItems[i].ID < workItems[j].ID })
	itemIDs := make([]ledger.ItemID, 0, len(workItems)+1)
	itemIDs = append(itemIDs, unit.ID)
	for _, workItem := range workItems {
		itemIDs = append(itemIDs, workItem.ID)
	}

	submittedEvent := reportLatestEvent(events, ledger.EventSubmitted)
	landedEvent := reportLatestEvent(events, ledger.EventLanded)
	sizeEventIDs := make([]ledger.EventID, 0, 2)
	if submittedEvent != nil {
		sizeEventIDs = append(sizeEventIDs, submittedEvent.ID)
	}
	if landedEvent != nil && (submittedEvent == nil || landedEvent.ID != submittedEvent.ID) {
		sizeEventIDs = append(sizeEventIDs, landedEvent.ID)
	}
	var sizes map[ledger.EventID]ledger.Size
	if len(sizeEventIDs) > 0 {
		sizes, err = deps.ledger.SizeOfMany(tx, sizeEventIDs)
		if err != nil {
			return UnitRow{}, err
		}
	}
	row := UnitRow{
		Item:      newItemView(unit, names),
		Ended:     string(unit.Status),
		EndedAt:   clock.Local(unit.EndedAt),
		Plan:      reportPlan(events),
		Submitted: reportSizeFrom(submittedEvent, sizes),
		Landed:    reportSizeFrom(landedEvent, sizes),
		Review:    reportReview(events),
	}
	row.Phases, err = reportUnitPhases(tx, deps.ledger, unit.ID, events)
	if err != nil {
		return UnitRow{}, err
	}
	row.Waits, err = reportWaits(tx, deps.ledger, itemIDs)
	if err != nil {
		return UnitRow{}, err
	}
	row.Blocked, err = reportBlocked(tx, deps.ledger, unit.ID, reportBlockSince(events), unit.EndedAt)
	if err != nil {
		return UnitRow{}, err
	}
	row.Tokens, err = reportTokens(tx, deps.ledger, deps.telemetry, itemIDs)
	if err != nil {
		return UnitRow{}, err
	}
	return row, nil
}

func reportOrderedEvents(events []ledger.EventRecord) []ledger.EventRecord {
	ordered := append([]ledger.EventRecord(nil), events...)
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].Position < ordered[j].Position
	})
	return ordered
}

func reportPlan(events []ledger.EventRecord) Plan {
	chosen := reportPlanEvent(events)
	if chosen == nil {
		return Plan{}
	}
	metrics := chosen.Metrics
	return Plan{
		WorkItems:     reportMetricPtr(metrics, reportPlanWorkItems),
		LongestChain:  reportMetricPtr(metrics, reportPlanLongestChain),
		FirstBatch:    reportMetricPtr(metrics, reportPlanFirstBatch),
		DeclaredItems: reportMetricPtr(metrics, reportPlanDeclaredItems),
		CodeLines:     reportMetricPtr(metrics, reportPlanCodeLines),
		Files:         reportMetricPtr(metrics, reportPlanFiles),
	}
}

func reportPlanEvent(events []ledger.EventRecord) *ledger.EventRecord {
	for i := len(events) - 1; i >= 0; i-- {
		switch events[i].Event {
		case ledger.EventCreated, ledger.EventReopened:
			return nil
		case ledger.EventDispatched, ledger.EventReplanned:
			for _, name := range []string{reportPlanDeclaredItems, reportPlanCodeLines, reportPlanReviewLines, reportPlanFiles} {
				if _, ok := events[i].Metrics[name]; ok {
					return &events[i]
				}
			}
		}
	}
	return nil
}

func reportMetricPtr(metrics map[string]float64, name string) *int {
	value, ok := metrics[name]
	if !ok {
		return nil
	}
	n := int(math.Round(value))
	return &n
}

func reportMetricInt(metrics map[string]float64, name string) int {
	value, ok := metrics[name]
	if !ok {
		return 0
	}
	return int(math.Round(value))
}

func reportLatestEvent(events []ledger.EventRecord, kind ledger.Event) *ledger.EventRecord {
	var chosen *ledger.EventRecord
	for i := range events {
		if events[i].Event == kind {
			chosen = &events[i]
		}
	}
	return chosen
}

func reportSizeFrom(chosen *ledger.EventRecord, sizes map[ledger.EventID]ledger.Size) *Size {
	if chosen == nil {
		return nil
	}
	size, ok := sizes[chosen.ID]
	if !ok || size.State == "" {
		return nil
	}
	out := &Size{State: size.State}
	if size.State != ledger.SizeReady {
		return out
	}
	commits := size.Commits
	base := size.Base
	derived := size.BaseDerived
	out.Commits = &commits
	out.Base = &base
	out.BaseDerived = &derived
	out.Code = reportSizeLines(size.Code)
	out.Test = reportSizeLines(size.Test)
	out.Docs = reportSizeLines(size.Docs)
	out.Generated = reportSizeLines(size.Generated)
	return out
}

func reportSizeLines(lines external.Lines) *SizeLines {
	return &SizeLines{Files: lines.Files, Added: lines.Added, Deleted: lines.Deleted}
}

func reportReview(events []ledger.EventRecord) Review {
	var review Review
	for _, event := range events {
		switch event.Event {
		case ledger.EventReturned:
			review.Rounds++
			review.ReturnedItems += reportMetricInt(event.Metrics, reportReturnedItems)
		case ledger.EventSubmitted:
			review.HandledItems += reportMetricInt(event.Metrics, reportHandledItems)
		}
	}
	return review
}

func reportUnitPhases(tx *gorm.DB, led ledger.Service, unitID ledger.ItemID, events []ledger.EventRecord) ([]Phase, error) {
	metrics, err := led.Metrics(tx, ledger.Filter{Item: unitID})
	if err != nil {
		return nil, err
	}
	return reportMergePhases(reportPhases(events), reportMetricPhases(metrics)), nil
}

type reportPhaseAggregate struct {
	seconds float64
	count   int
}

func reportPhases(events []ledger.EventRecord) []Phase {
	byName := make(map[string]*reportPhaseAggregate)
	for _, event := range events {
		for name, value := range event.Metrics {
			if !strings.Contains(name, "..") {
				continue
			}
			reportAddPhase(byName, name, value)
		}
	}
	return reportPhaseList(byName)
}

func reportMetricPhases(metrics []ledger.Metric) []Phase {
	byName := make(map[string]*reportPhaseAggregate)
	for _, metric := range metrics {
		if metric.Event != 0 || !strings.Contains(metric.Name, "..") {
			continue
		}
		reportAddPhase(byName, metric.Name, metric.Value)
	}
	return reportPhaseList(byName)
}

func reportAddPhase(byName map[string]*reportPhaseAggregate, name string, seconds float64) {
	aggregate := byName[name]
	if aggregate == nil {
		aggregate = &reportPhaseAggregate{}
		byName[name] = aggregate
	}
	aggregate.seconds += seconds
	aggregate.count++
}

func reportMergePhases(groups ...[]Phase) []Phase {
	byName := make(map[string]*reportPhaseAggregate)
	for _, group := range groups {
		for _, phase := range group {
			aggregate := byName[phase.Name]
			if aggregate == nil {
				aggregate = &reportPhaseAggregate{}
				byName[phase.Name] = aggregate
			}
			aggregate.seconds += phase.Seconds
			aggregate.count += phase.Count
		}
	}
	return reportPhaseList(byName)
}

func reportPhaseList(byName map[string]*reportPhaseAggregate) []Phase {
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	phases := make([]Phase, 0, len(names))
	for _, name := range names {
		aggregate := byName[name]
		phases = append(phases, Phase{Name: name, Seconds: aggregate.seconds, Count: aggregate.count})
	}
	return phases
}

func reportBlockSince(events []ledger.EventRecord) time.Time {
	var since time.Time
	for _, event := range events {
		if event.Event == ledger.EventCreated || event.Event == ledger.EventReopened {
			since = event.At
		}
	}
	return since
}

func reportBlocked(tx *gorm.DB, led ledger.Service, unitID ledger.ItemID, since, endedAt time.Time) (Blocked, error) {
	start, err := led.BlockedSpans(tx, unitID, ledger.StepStart, since)
	if err != nil {
		return Blocked{}, err
	}
	board, err := led.BlockedSpans(tx, unitID, ledger.StepBoard, since)
	if err != nil {
		return Blocked{}, err
	}
	pending, err := led.PendingSpans(tx, unitID, since)
	if err != nil {
		return Blocked{}, err
	}
	return Blocked{
		Start:   reportSpanSeconds(start, endedAt),
		Board:   reportSpanSeconds(board, endedAt),
		Pending: reportSpanSeconds(pending, endedAt),
	}, nil
}

func reportSpanSeconds(spans []ledger.Span, endedAt time.Time) float64 {
	var total float64
	for _, span := range spans {
		to := span.To
		if to.IsZero() || to.After(endedAt) {
			to = endedAt
		}
		if !to.After(span.From) {
			continue
		}
		total += to.Sub(span.From).Seconds()
	}
	return total
}

func reportWaits(tx *gorm.DB, led ledger.Service, itemIDs []ledger.ItemID) (Waits, error) {
	closed := false
	var waits Waits
	for _, id := range itemIDs {
		records, err := led.Waits(tx, ledger.WaitFilter{Item: id, Open: &closed})
		if err != nil {
			return Waits{}, err
		}
		for _, record := range records {
			if record.EndedAt.IsZero() {
				continue
			}
			seconds := record.EndedAt.Sub(record.StartedAt).Seconds()
			switch record.Kind {
			case ledger.WaitAnswer:
				waits.Answer.Seconds += seconds
				waits.Answer.Count++
			case ledger.WaitLoad:
				waits.Load.Seconds += seconds
				waits.Load.Count++
			case ledger.WaitConflict:
				waits.Conflict.Seconds += seconds
				waits.Conflict.Count++
			case ledger.WaitExternal:
				waits.External.Seconds += seconds
				waits.External.Count++
			}
		}
	}
	return waits, nil
}

func reportTokens(tx *gorm.DB, led ledger.Service, tel telemetry.Service, itemIDs []ledger.ItemID) (UnitTokens, error) {
	links, err := led.AgentLinks(tx, ledger.LinkFilter{Items: itemIDs})
	if err != nil {
		return UnitTokens{}, err
	}
	var tokens UnitTokens
	linkIDs := make([]ledger.LinkID, 0, len(links))
	for _, link := range links {
		linkIDs = append(linkIDs, link.ID)
		if link.RemovedAt.IsZero() {
			tokens.Links++
		}
	}
	tokensByLink, err := tel.LinkTokens(tx, linkIDs)
	if err != nil {
		return UnitTokens{}, err
	}
	for _, id := range linkIDs {
		value := tokensByLink[id]
		tokens.Input += value.Input
		tokens.Output += value.Output
		tokens.CacheRead += value.CacheRead
		tokens.CacheCreation += value.CacheCreation
	}
	return tokens, nil
}

type reportSizeSummary struct {
	commits []float64
	lines   [4][3][]float64
}

type reportPhaseSummary struct {
	seconds []float64
	count   []float64
}

type reportSummaryAcc struct {
	plan      [6][]float64
	submitted reportSizeSummary
	landed    reportSizeSummary
	review    [3][]float64
	waits     [4][2][]float64
	blocked   [3][]float64
	tokens    [5][]float64
	phases    map[string]*reportPhaseSummary
}

func reportSummary(units []UnitRow) Summary {
	summary := Summary{Phases: make(map[string]PhaseSummary)}
	acc := reportSummaryAcc{phases: make(map[string]*reportPhaseSummary)}
	for _, unit := range units {
		switch unit.Ended {
		case string(ledger.EventLanded):
			summary.Counts.Landed++
		case string(ledger.EventCompleted):
			summary.Counts.Completed++
		case string(ledger.EventWithdrawn):
			summary.Counts.Withdrawn++
		}
		if unit.Ended != string(ledger.EventLanded) && unit.Ended != string(ledger.EventCompleted) {
			continue
		}
		acc.addPlan(unit.Plan)
		acc.addSize(&acc.submitted, unit.Submitted)
		acc.addSize(&acc.landed, unit.Landed)
		acc.review[0] = append(acc.review[0], float64(unit.Review.Rounds))
		acc.review[1] = append(acc.review[1], float64(unit.Review.ReturnedItems))
		acc.review[2] = append(acc.review[2], float64(unit.Review.HandledItems))
		waits := [4]Wait{unit.Waits.Answer, unit.Waits.Load, unit.Waits.Conflict, unit.Waits.External}
		for i, wait := range waits {
			acc.waits[i][0] = append(acc.waits[i][0], wait.Seconds)
			acc.waits[i][1] = append(acc.waits[i][1], float64(wait.Count))
		}
		acc.blocked[0] = append(acc.blocked[0], unit.Blocked.Start)
		acc.blocked[1] = append(acc.blocked[1], unit.Blocked.Board)
		acc.blocked[2] = append(acc.blocked[2], unit.Blocked.Pending)
		acc.tokens[0] = append(acc.tokens[0], float64(unit.Tokens.Input))
		acc.tokens[1] = append(acc.tokens[1], float64(unit.Tokens.Output))
		acc.tokens[2] = append(acc.tokens[2], float64(unit.Tokens.CacheRead))
		acc.tokens[3] = append(acc.tokens[3], float64(unit.Tokens.CacheCreation))
		acc.tokens[4] = append(acc.tokens[4], float64(unit.Tokens.Links))
		for _, phase := range unit.Phases {
			entry := acc.phases[phase.Name]
			if entry == nil {
				entry = &reportPhaseSummary{}
				acc.phases[phase.Name] = entry
			}
			entry.seconds = append(entry.seconds, phase.Seconds)
			entry.count = append(entry.count, float64(phase.Count))
		}
	}

	summary.Plan = SummaryPlan{
		WorkItems:     reportStat(acc.plan[0]),
		LongestChain:  reportStat(acc.plan[1]),
		FirstBatch:    reportStat(acc.plan[2]),
		DeclaredItems: reportStat(acc.plan[3]),
		CodeLines:     reportStat(acc.plan[4]),
		Files:         reportStat(acc.plan[5]),
	}
	summary.Submitted = reportSizeSummaryOf(acc.submitted)
	summary.Landed = reportSizeSummaryOf(acc.landed)
	summary.Review = SummaryReview{
		Rounds:        reportStat(acc.review[0]),
		ReturnedItems: reportStat(acc.review[1]),
		HandledItems:  reportStat(acc.review[2]),
	}
	for name, phase := range acc.phases {
		summary.Phases[name] = PhaseSummary{
			Seconds: reportStat(phase.seconds),
			Count:   reportStat(phase.count),
		}
	}
	summary.Waits = SummaryWaits{
		Answer:   reportWaitSummaryOf(acc.waits[0]),
		Load:     reportWaitSummaryOf(acc.waits[1]),
		Conflict: reportWaitSummaryOf(acc.waits[2]),
		External: reportWaitSummaryOf(acc.waits[3]),
	}
	summary.Blocked = SummaryBlocked{
		Start:   reportStat(acc.blocked[0]),
		Board:   reportStat(acc.blocked[1]),
		Pending: reportStat(acc.blocked[2]),
	}
	summary.Tokens = SummaryTokens{
		Input:         reportStat(acc.tokens[0]),
		Output:        reportStat(acc.tokens[1]),
		CacheRead:     reportStat(acc.tokens[2]),
		CacheCreation: reportStat(acc.tokens[3]),
		Links:         reportStat(acc.tokens[4]),
	}
	return summary
}

func (acc *reportSummaryAcc) addPlan(plan Plan) {
	reportAddIntPtr(&acc.plan[0], plan.WorkItems)
	reportAddIntPtr(&acc.plan[1], plan.LongestChain)
	reportAddIntPtr(&acc.plan[2], plan.FirstBatch)
	reportAddIntPtr(&acc.plan[3], plan.DeclaredItems)
	reportAddIntPtr(&acc.plan[4], plan.CodeLines)
	reportAddIntPtr(&acc.plan[5], plan.Files)
}

func reportAddIntPtr(dst *[]float64, value *int) {
	if value != nil {
		*dst = append(*dst, float64(*value))
	}
}

func (acc *reportSummaryAcc) addSize(dst *reportSizeSummary, size *Size) {
	if size == nil || size.State != ledger.SizeReady {
		return
	}
	reportAddIntPtr(&dst.commits, size.Commits)
	categories := [4]*SizeLines{size.Code, size.Test, size.Docs, size.Generated}
	for i, category := range categories {
		if category == nil {
			continue
		}
		dst.lines[i][0] = append(dst.lines[i][0], float64(category.Files))
		dst.lines[i][1] = append(dst.lines[i][1], float64(category.Added))
		dst.lines[i][2] = append(dst.lines[i][2], float64(category.Deleted))
	}
}

func reportSizeSummaryOf(acc reportSizeSummary) SizeSummary {
	return SizeSummary{
		Commits:   reportStat(acc.commits),
		Code:      reportFileSummary(acc.lines[0]),
		Test:      reportFileSummary(acc.lines[1]),
		Docs:      reportFileSummary(acc.lines[2]),
		Generated: reportFileSummary(acc.lines[3]),
	}
}

func reportFileSummary(lines [3][]float64) FileSummary {
	return FileSummary{
		Files:   reportStat(lines[0]),
		Added:   reportStat(lines[1]),
		Deleted: reportStat(lines[2]),
	}
}

func reportWaitSummaryOf(values [2][]float64) WaitSummary {
	return WaitSummary{
		Seconds: reportStat(values[0]),
		Count:   reportStat(values[1]),
	}
}

func reportStat(values []float64) Stat {
	if len(values) == 0 {
		return Stat{}
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	var total float64
	for _, value := range sorted {
		total += value
	}
	var median float64
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		median = sorted[mid]
	} else {
		median = (sorted[mid-1] + sorted[mid]) / 2
	}
	return Stat{Median: &median, Total: &total}
}

func reportSessions(tx *gorm.DB, deps readerDeps, projectID external.ProjectID, ids []session.SessionID, rng dateRange) ([]SessionRow, error) {
	all, err := deps.session.All(tx)
	if err != nil {
		return nil, err
	}
	byID := make(map[session.SessionID]session.Session, len(all))
	for _, info := range all {
		if _, ok := byID[info.ID]; !ok {
			byID[info.ID] = info
		}
	}
	required := make(map[session.SessionID]bool, len(ids))
	candidates := make([]session.SessionID, 0, len(ids)+len(all))
	seen := make(map[session.SessionID]struct{}, len(ids)+len(all))
	for _, id := range ids {
		required[id] = true
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		candidates = append(candidates, id)
	}
	for _, info := range all {
		if info.ID == 0 || info.Project != projectID {
			continue
		}
		if _, ok := seen[info.ID]; ok {
			continue
		}
		seen[info.ID] = struct{}{}
		candidates = append(candidates, info.ID)
	}
	usageByID, err := deps.telemetry.SessionUsage(tx, candidates, telemetry.Day(rng.From), telemetry.Day(rng.To))
	if err != nil {
		return nil, err
	}
	type reportSessionEntry struct {
		id   session.SessionID
		name string
		row  SessionRow
	}
	entries := make([]reportSessionEntry, 0, len(candidates))
	for _, id := range candidates {
		usage := usageByID[id]
		info, found := byID[id]
		if !required[id] && !reportHasUsage(usage) {
			continue
		}
		name := ""
		if found {
			name = info.Name
		}
		entries = append(entries, reportSessionEntry{
			id:   id,
			name: name,
			row: SessionRow{
				Session:  name,
				Retired:  found && !info.RetiredAt.IsZero(),
				Tokens:   reportSessionTokens(usage),
				Requests: usage.Requests,
				Tools:    reportTools(usage.Tools),
			},
		})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].name != entries[j].name {
			return entries[i].name < entries[j].name
		}
		return entries[i].id < entries[j].id
	})
	out := make([]SessionRow, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.row)
	}
	return out, nil
}

func reportHasUsage(usage telemetry.Usage) bool {
	if usage.Requests != 0 {
		return true
	}
	for _, tokens := range [3]telemetry.Tokens{usage.Overhead, usage.Attributed, usage.Unattributed} {
		if tokens.Input != 0 || tokens.Output != 0 || tokens.CacheRead != 0 || tokens.CacheCreation != 0 {
			return true
		}
	}
	for _, tool := range usage.Tools {
		if tool.Calls != 0 || tool.Failures != 0 {
			return true
		}
	}
	return false
}

func reportSessionTokens(usage telemetry.Usage) SessionTokens {
	total := reportAddTelemetryTokens(usage.Overhead, usage.Attributed)
	total = reportAddTelemetryTokens(total, usage.Unattributed)
	return SessionTokens{
		Total:        reportTokenGroup(total),
		Overhead:     reportTokenGroup(usage.Overhead),
		Attributed:   reportTokenGroup(usage.Attributed),
		Unattributed: reportTokenGroup(usage.Unattributed),
	}
}

func reportAddTelemetryTokens(a, b telemetry.Tokens) telemetry.Tokens {
	return telemetry.Tokens{
		Input:         a.Input + b.Input,
		Output:        a.Output + b.Output,
		CacheRead:     a.CacheRead + b.CacheRead,
		CacheCreation: a.CacheCreation + b.CacheCreation,
	}
}

func reportTokenGroup(tokens telemetry.Tokens) TokenGroup {
	return TokenGroup{
		Input:         tokens.Input,
		Output:        tokens.Output,
		CacheRead:     tokens.CacheRead,
		CacheCreation: tokens.CacheCreation,
		Total:         tokens.Input + tokens.Output + tokens.CacheRead + tokens.CacheCreation,
	}
}

func reportTools(tools []telemetry.ToolUse) []ToolUse {
	out := make([]ToolUse, 0, len(tools))
	for _, tool := range tools {
		out = append(out, ToolUse{Name: tool.Name, Calls: tool.Calls, Failures: tool.Failures})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
