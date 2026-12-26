package reconcile

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/hostload"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

const gatherChangePageSize = 500

type gatherRequest struct {
	Project         external.Project
	Now             time.Time
	Rules           *rules.Rules
	Scope           map[ledger.ItemID]bool
	NotBefore       time.Time
	SkipTarget      bool
	ContentBaseline *ledger.EventID
	LimitsBaseline  *ledger.EventID
}

func gatherFail(what string, err error) (judgeInput, int64, error) {
	return judgeInput{}, 0, fmt.Errorf("reconcile: gathering %s: %w", what, err)
}

func (s *service) gather(tx *gorm.DB, g gatherRequest) (in judgeInput, seq int64, err error) {
	in = judgeInput{
		Now:      g.Now,
		Project:  g.Project,
		Interval: s.interval,
		Rules:    g.Rules,
		Others:   make(map[ledger.ItemID]ledger.Item),
		Names:    make(map[external.ProjectID]string),
		Events:   make(map[ledger.ItemID][]ledger.EventRecord),
		Deps:     make(map[ledger.ItemID][]ledger.Dependency),
		Pendings: make(map[ledger.ItemID][]ledger.Span),
		Blocking: make(map[ledger.ItemID]*ledger.Blocking),
		Blocked:  make(map[ledger.ItemID]map[ledger.Step][]ledger.Span),
		Usual:    make(map[usualKey]usual),
		Sizes:    make(map[ledger.EventID]ledger.Size),
		Changes:  make(map[ledger.EventID]ledger.Change),
		Origins:  make(map[ledger.ItemID]ledger.DefectOrigin),
		Traces:   make(map[ledger.ItemID][]ledger.OriginTrace),
	}

	facts, err := s.external.Facts(tx, g.Project.ID)
	if err != nil {
		return gatherFail("facts", err)
	}
	if !g.NotBefore.IsZero() && facts.ReadAt != nil {
		kept := make(map[external.Source]time.Time, len(facts.ReadAt))
		for source, readAt := range facts.ReadAt {
			if !readAt.Before(g.NotBefore) {
				kept[source] = readAt
			}
		}
		facts.ReadAt = kept
	}
	in.Facts = facts

	if !g.SkipTarget {
		target, targetErr := s.external.TargetCommits(tx, g.Project.ID)
		if targetErr != nil {
			return gatherFail("target commits", targetErr)
		}
		in.Target = target
		in.UnitOf = make(map[string]ledger.ItemID, len(target))
		seen := make(map[string]bool, len(target))
		for _, commit := range target {
			if seen[commit.Commit] {
				continue
			}
			seen[commit.Commit] = true
			unit, ok, unitErr := s.ledger.UnitOf(tx, g.Project.ID, commit.Commit)
			if unitErr != nil {
				return gatherFail("target commit unit", unitErr)
			}
			if ok {
				in.UnitOf[commit.Commit] = unit
			}
		}
		if gatherErr := s.gatherTargetUnavailable(tx, &in); gatherErr != nil {
			return gatherFail("target unavailable", gatherErr)
		}
	}

	outages, err := s.external.Outages(tx, g.Project.ID, time.Time{})
	if err != nil {
		return gatherFail("outages", err)
	}
	in.Outages = outages

	branches, err := s.ledger.RegisteredBranches(tx, g.Project.ID)
	if err != nil {
		return gatherFail("registered branches", err)
	}
	in.Branches = branches

	agentLinks, err := s.ledger.AgentLinks(tx, ledger.LinkFilter{Project: g.Project.ID, Kind: ledger.LinkAgent, Active: true})
	if err != nil {
		return gatherFail("agent links", err)
	}
	in.AgentLinks = agentLinks

	items, err := s.ledger.List(tx, ledger.Filter{Project: g.Project.ID})
	if err != nil {
		return gatherFail("items", err)
	}
	in.Items = items

	projectEvents, err := s.ledger.EventsSince(tx, g.Project.ID, nil, time.Time{})
	if err != nil {
		return gatherFail("events", err)
	}
	for _, event := range projectEvents {
		in.Events[event.Item] = append(in.Events[event.Item], event)
	}

	if g.ContentBaseline != nil {
		in.ContentBaseline = *g.ContentBaseline
	} else {
		baseline, baselineErr := s.contentBaseline(tx, g.Project.ID, projectEvents, g.Rules)
		if baselineErr != nil {
			return gatherFail("content baseline", baselineErr)
		}
		in.ContentBaseline = baseline
	}

	if g.LimitsBaseline != nil {
		in.LimitsBaseline = *g.LimitsBaseline
	} else {
		baseline, baselineErr := s.limitsBaseline(tx, g.Project.ID, projectEvents, g.Rules)
		if baselineErr != nil {
			return gatherFail("limits baseline", baselineErr)
		}
		in.LimitsBaseline = baseline
	}

	if sizeErr := s.gatherLimitSizes(tx, &in); sizeErr != nil {
		return gatherFail("limit sizes", sizeErr)
	}

	dismissed, err := s.dismissedAt(tx, g.Project.ID)
	if err != nil {
		return gatherFail("dismissed anomalies", err)
	}
	in.Dismissed = dismissed

	gaps, err := gatherGaps(tx)
	if err != nil {
		return gatherFail("gaps", err)
	}
	in.Gaps = gaps

	usual, usualCI, err := s.gatherUsual(tx, g.Project.ID, g.Rules)
	if err != nil {
		return gatherFail("usual durations", err)
	}
	in.Usual = usual
	in.UsualCI = usualCI

	if len(g.Scope) > 0 {
		in.Recheck = g.Scope
	} else {
		recheck, maxSeq, err := s.gatherScheduledRecheck(tx, g.Project.ID, items)
		if err != nil {
			return gatherFail("recheck items", err)
		}
		in.Recheck = recheck
		seq = maxSeq
	}

	if err := s.gatherSameChangeChanges(tx, &in); err != nil {
		return gatherFail("change identities", err)
	}

	if in.Rules != nil && in.Rules.Content != nil {
		if err := s.gatherContentSizes(tx, &in); err != nil {
			return gatherFail("content sizes", err)
		}
	}

	if !g.SkipTarget {
		if err := s.gatherWaits(tx, g.Project.ID, &in); err != nil {
			return gatherFail("waits", err)
		}
	}

	if err := s.gatherDependencies(tx, &in); err != nil {
		return gatherFail("dependencies", err)
	}
	if err := s.gatherOrigins(tx, &in); err != nil {
		return gatherFail("defect origins", err)
	}
	if err := s.gatherOthers(tx, &in); err != nil {
		return gatherFail("other project items", err)
	}
	if err := s.gatherPerItem(tx, &in); err != nil {
		return gatherFail("per-item state", err)
	}
	if err := s.gatherUnitStartBlocked(tx, &in); err != nil {
		return gatherFail("unit start blocked spans", err)
	}
	return in, seq, nil
}

// gatherTargetUnavailable records the project target's unavailable intervals.
// It reads only when the target is read and some within rule times from
// Approved or Unboarded; intervals are kept unclipped for the timing judge.
func (s *service) gatherTargetUnavailable(tx *gorm.DB, in *judgeInput) error {
	if s.targetUnavailable == nil || !gatherNeedsTargetUnavailable(in.Rules) {
		return nil
	}
	intervals, err := s.targetUnavailable.TargetUnavailable(tx, in.Project.ID, in.Project.Target)
	if err != nil {
		return err
	}
	spans := make([]unavailableSpan, 0, len(intervals))
	for _, interval := range intervals {
		spans = append(spans, unavailableSpan{Start: interval.Start, End: interval.End})
	}
	in.TargetUnavailable = spans
	return nil
}

func gatherNeedsTargetUnavailable(r *rules.Rules) bool {
	if r == nil {
		return false
	}
	for _, within := range r.Within {
		if within.After == string(ledger.EventApproved) || within.After == string(ledger.EventUnboarded) {
			return true
		}
	}
	return false
}

func (s *service) gatherLimitSizes(tx *gorm.DB, in *judgeInput) error {
	if in.Rules == nil {
		return nil
	}
	wantSubmitted := false
	for _, limit := range in.Rules.Limits {
		if limit.Limit == rules.LimitSubmittedCodeLines {
			wantSubmitted = true
			break
		}
	}
	wantSizeDrift := false
	for _, advisory := range in.Rules.Advisories {
		if advisory.Check == rules.AdvisorySizeDrift {
			wantSizeDrift = true
			break
		}
	}
	if !wantSubmitted && !wantSizeDrift {
		return nil
	}
	seen := make(map[ledger.EventID]bool)
	var eventIDs []ledger.EventID
	add := func(id ledger.EventID) {
		if id == 0 || seen[id] {
			return
		}
		seen[id] = true
		eventIDs = append(eventIDs, id)
	}
	for _, item := range in.Items {
		if item.Kind != ledger.KindUnit || item.Ended {
			continue
		}
		events := in.Events[item.ID]
		if wantSubmitted {
			var latest ledger.EventID
			for _, event := range events {
				if event.Event == ledger.EventSubmitted && event.ID > in.LimitsBaseline {
					latest = event.ID
				}
			}
			add(latest)
		}
		if wantSizeDrift {
			start := 0
			for i, event := range events {
				if event.Event == ledger.EventReopened {
					start = i + 1
				}
			}
			var latest ledger.EventID
			for _, event := range events[start:] {
				if event.Event == ledger.EventSubmitted {
					latest = event.ID
				}
			}
			add(latest)
		}
	}
	if len(eventIDs) == 0 {
		return nil
	}
	sort.Slice(eventIDs, func(i, j int) bool { return eventIDs[i] < eventIDs[j] })
	sizes, err := s.ledger.SizeOfMany(tx, eventIDs)
	if err != nil {
		return err
	}
	for id, size := range sizes {
		in.Sizes[id] = size
	}
	return nil
}

func (s *service) gatherContentSizes(tx *gorm.DB, in *judgeInput) error {
	var eventIDs []ledger.EventID
	for _, item := range in.Items {
		if item.Ended && !in.Recheck[item.ID] {
			continue
		}
		for _, event := range in.Events[item.ID] {
			if event.Event != ledger.EventSubmitted && event.Event != ledger.EventLanded {
				continue
			}
			eventIDs = append(eventIDs, event.ID)
		}
	}
	if len(eventIDs) == 0 {
		return nil
	}
	slices.Sort(eventIDs)
	eventIDs = slices.Compact(eventIDs)
	sizes, err := s.ledger.SizeOfMany(tx, eventIDs)
	if err != nil {
		return err
	}
	for id, size := range sizes {
		in.Sizes[id] = size
	}
	return nil
}

func gatherGaps(tx *gorm.DB) ([]ledger.Span, error) {
	var rows []gapRow
	if err := tx.Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	spans := make([]ledger.Span, 0, len(rows))
	for _, row := range rows {
		spans = append(spans, row.span())
	}
	return spans, nil
}

func gatherPosition(tx *gorm.DB, project external.ProjectID) (int64, error) {
	var row positionRow
	err := tx.Where("name = ? AND project_id = ?", positionNameFlow, project).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return row.Seq, nil
}

func (s *service) gatherScheduledRecheck(tx *gorm.DB, project external.ProjectID, items []ledger.Item) (map[ledger.ItemID]bool, int64, error) {
	position, err := gatherPosition(tx, project)
	if err != nil {
		return nil, 0, err
	}
	recheck := make(map[ledger.ItemID]bool)
	seq := position
	if position == 0 {
		for _, item := range items {
			recheck[item.ID] = true
		}
		lastSeq, lastErr := s.ledger.LastSeq(tx)
		if lastErr != nil {
			return nil, 0, lastErr
		}
		seq = lastSeq
	} else {
		parents := make(map[ledger.ItemID]ledger.ItemID)
		for _, item := range items {
			if item.Kind == ledger.KindWorkItem && item.Parent != 0 {
				parents[item.ID] = item.Parent
			}
		}
		cursor := position
		for {
			batch, changesErr := s.ledger.Changes(tx, cursor, gatherChangePageSize)
			if changesErr != nil {
				return nil, 0, changesErr
			}
			if len(batch) == 0 {
				break
			}
			next := cursor
			for _, change := range batch {
				if change.Seq > next {
					next = change.Seq
				}
				if change.Seq > seq {
					seq = change.Seq
				}
				if change.Project == project && change.Item != 0 {
					recheck[change.Item] = true
					if parent := parents[change.Item]; parent != 0 {
						recheck[parent] = true
					}
				}
			}
			if next <= cursor {
				break
			}
			cursor = next
		}
	}

	flow, err := s.flowItems(tx, project)
	if err != nil {
		return nil, 0, err
	}
	for id, ok := range flow {
		if ok && id != 0 {
			recheck[id] = true
		}
	}
	return recheck, seq, nil
}

func (s *service) gatherUsual(tx *gorm.DB, project external.ProjectID, r *rules.Rules) (map[usualKey]usual, usual, error) {
	out := make(map[usualKey]usual)
	var usualCI usual
	if r == nil {
		return out, usualCI, nil
	}
	needCI := false
	seen := make(map[usualKey]bool)
	for _, within := range r.Within {
		if within.Limit.Times == 0 {
			continue
		}
		if within.After == rules.TargetCIStarted || within.After == rules.TargetCIFailed {
			needCI = true
			continue
		}
		kinds := []ledger.Kind{within.Kind}
		if within.Kind == "" {
			kinds = gatherUsualKinds(within.After)
		}
		to := make([]ledger.Event, len(within.Expect))
		for i, name := range within.Expect {
			to[i] = ledger.Event(name)
		}
		toKey := strings.Join(within.Expect, ",")
		for _, kind := range kinds {
			key := usualKey{Kind: kind, From: ledger.Event(within.After), To: toKey}
			if seen[key] {
				continue
			}
			seen[key] = true
			median, count, err := s.ledger.Usual(tx, project, kind, ledger.Event(within.After), to)
			if err != nil {
				return nil, usual{}, err
			}
			out[key] = usual{Median: median, Count: count}
		}
	}
	if needCI {
		median, count, err := s.ledger.UsualCI(tx, project)
		if err != nil {
			return nil, usual{}, err
		}
		usualCI = usual{Median: median, Count: count}
	}
	return out, usualCI, nil
}

func gatherUsualKinds(after string) []ledger.Kind {
	switch after {
	case rules.DependencyWaiting, rules.DependenciesMet:
		return []ledger.Kind{ledger.KindUnit, ledger.KindWorkItem}
	case rules.BoardDependenciesMet:
		return []ledger.Kind{ledger.KindUnit}
	case rules.ChildrenEnded, rules.UnitDispatched:
		return []ledger.Kind{ledger.KindTask}
	case rules.TargetCIStarted, rules.TargetCIFinished, rules.TargetCIFailed, rules.TargetCIRecovered:
		return nil
	}
	event := ledger.Event(after)
	var kinds []ledger.Kind
	for _, kind := range []ledger.Kind{ledger.KindTask, ledger.KindUnit, ledger.KindWorkItem} {
		if event.AppliesTo(kind) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

func (s *service) gatherDependencies(tx *gorm.DB, in *judgeInput) error {
	scope := make(map[ledger.ItemID]bool)
	known := make(map[ledger.ItemID]bool, len(in.Items))
	for _, item := range in.Items {
		known[item.ID] = true
		if !item.Ended || (in.Recheck[item.ID] && gatherDependencyFlags(in.Events[item.ID])) {
			scope[item.ID] = true
		}
	}
	for id, ok := range in.Recheck {
		if ok && id != 0 && !known[id] {
			scope[id] = true
		}
	}
	ids := make([]ledger.ItemID, 0, len(scope))
	for id := range scope {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		deps, err := s.ledger.Dependencies(tx, id)
		if err != nil {
			return err
		}
		in.Deps[id] = deps
	}
	return nil
}

func gatherDependencyFlags(events []ledger.EventRecord) bool {
	for _, event := range events {
		if (event.StartMet != nil && !*event.StartMet) || (event.BoardMet != nil && !*event.BoardMet) {
			return true
		}
	}
	return false
}

func (s *service) gatherOthers(tx *gorm.DB, in *judgeInput) error {
	known := make(map[ledger.ItemID]bool, len(in.Items))
	for _, item := range in.Items {
		known[item.ID] = true
	}
	named := make(map[external.ProjectID]bool)
	ensureName := func(id external.ProjectID) error {
		if named[id] {
			return nil
		}
		project, err := s.external.Get(tx, id)
		if err != nil {
			return err
		}
		in.Names[id] = project.Name
		named[id] = true
		return nil
	}
	addOther := func(id ledger.ItemID) error {
		if id == 0 || known[id] {
			return nil
		}
		item, err := s.ledger.Get(tx, id)
		if err != nil {
			return err
		}
		known[id] = true
		if item.Project == in.Project.ID {
			return nil
		}
		in.Others[id] = item
		if nameErr := ensureName(item.Project); nameErr != nil {
			return nameErr
		}
		if item.Kind != ledger.KindWorkItem || item.Parent == 0 || known[item.Parent] {
			return nil
		}
		parent, err := s.ledger.Get(tx, item.Parent)
		if err != nil {
			return err
		}
		known[item.Parent] = true
		if parent.Project == in.Project.ID {
			return nil
		}
		in.Others[item.Parent] = parent
		return ensureName(parent.Project)
	}

	waitItems := make([]ledger.ItemID, 0, len(in.Waits))
	seenWaitItems := make(map[ledger.ItemID]bool, len(in.Waits))
	for _, wait := range in.Waits {
		if wait.WaitedItem == 0 || seenWaitItems[wait.WaitedItem] {
			continue
		}
		seenWaitItems[wait.WaitedItem] = true
		waitItems = append(waitItems, wait.WaitedItem)
	}
	sort.Slice(waitItems, func(i, j int) bool { return waitItems[i] < waitItems[j] })
	for _, id := range waitItems {
		if err := addOther(id); err != nil {
			return err
		}
	}

	depIDs := make([]ledger.ItemID, 0, len(in.Deps))
	for id := range in.Deps {
		depIDs = append(depIDs, id)
	}
	sort.Slice(depIDs, func(i, j int) bool { return depIDs[i] < depIDs[j] })
	for _, id := range depIDs {
		for _, dep := range in.Deps[id] {
			if dep.On == 0 || known[dep.On] {
				continue
			}
			if err := addOther(dep.On); err != nil {
				return err
			}
		}
	}

	if err := s.gatherOtherChildren(tx, in, depIDs, known, ensureName); err != nil {
		return err
	}

	var originRefs []ledger.ItemID
	for _, origin := range in.Origins {
		for _, id := range origin.Items {
			if id != 0 {
				originRefs = append(originRefs, id)
			}
		}
	}
	for _, traces := range in.Traces {
		for _, trace := range traces {
			for _, line := range trace.Lines {
				if line.Unit != 0 {
					originRefs = append(originRefs, line.Unit)
				}
			}
		}
	}
	slices.Sort(originRefs)
	for _, id := range originRefs {
		if err := addOther(id); err != nil {
			return err
		}
	}

	otherIDs := make([]ledger.ItemID, 0, len(in.Others))
	for id := range in.Others {
		otherIDs = append(otherIDs, id)
	}
	sort.Slice(otherIDs, func(i, j int) bool { return otherIDs[i] < otherIDs[j] })
	for _, id := range otherIDs {
		events, err := s.ledger.Events(tx, id)
		if err != nil {
			return err
		}
		in.Events[id] = events
	}
	return nil
}

// gatherOtherChildren loads direct children of unfinished task and unit targets
// referenced by dependencies in other projects. The same project's items are
// already loaded in full.
func (s *service) gatherOtherChildren(tx *gorm.DB, in *judgeInput, depIDs []ledger.ItemID, known map[ledger.ItemID]bool, ensureName func(external.ProjectID) error) error {
	targets := make(map[ledger.ItemID]bool)
	for _, id := range depIDs {
		for _, dep := range in.Deps[id] {
			if dep.On != 0 {
				targets[dep.On] = true
			}
		}
	}
	ids := make([]ledger.ItemID, 0, len(targets))
	for id := range targets {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		item, ok := in.Others[id]
		if !ok || item.Project == in.Project.ID || item.Ended {
			continue
		}
		if item.Kind != ledger.KindTask && item.Kind != ledger.KindUnit {
			continue
		}
		if err := ensureName(item.Project); err != nil {
			return err
		}
		children, err := s.ledger.List(tx, ledger.Filter{Project: item.Project, Parent: item.ID})
		if err != nil {
			return err
		}
		for _, child := range children {
			if child.ID == 0 || known[child.ID] {
				continue
			}
			known[child.ID] = true
			if child.Project == in.Project.ID {
				continue
			}
			in.Others[child.ID] = child
			if nameErr := ensureName(child.Project); nameErr != nil {
				return nameErr
			}
		}
	}
	return nil
}

func (s *service) gatherWaits(tx *gorm.DB, project external.ProjectID, in *judgeInput) error {
	waits, err := s.ledger.Waits(tx, ledger.WaitFilter{Project: project})
	if err != nil {
		return err
	}
	open := make([]ledger.Wait, 0, len(waits))
	needProgress := false
	for _, wait := range waits {
		if wait.Item != 0 {
			if in.ItemWaits == nil {
				in.ItemWaits = make(map[ledger.ItemID][]ledger.Wait)
			}
			in.ItemWaits[wait.Item] = append(in.ItemWaits[wait.Item], wait)
		}
		if !wait.EndedAt.IsZero() {
			continue
		}
		open = append(open, wait)
		if wait.Kind == ledger.WaitLoad {
			needProgress = true
		}
	}
	in.Waits = open
	if !needProgress {
		return nil
	}
	progress, err := s.ledger.InProgress(tx)
	if err != nil {
		return err
	}
	in.InProgress = progress
	if progress {
		if _, _, ok := waitLoadThresholds(in.Rules); ok {
			in.HostLoad = s.sampleHostLoad()
		}
	}
	return nil
}

func (s *service) sampleHostLoad() hostLoadReading {
	if s.hostLoad == nil {
		return hostLoadReading{}
	}
	sample, err := s.hostLoad.Sample()
	if err != nil {
		if errors.Is(err, hostload.ErrUnsupported) {
			return hostLoadReading{}
		}
		return hostLoadReading{State: hostLoadFailed}
	}
	return hostLoadReading{State: hostLoadRead, Sample: sample}
}

func (s *service) gatherPerItem(tx *gorm.DB, in *judgeInput) error {
	open := make([]ledger.ItemID, 0, len(in.Items))
	for _, item := range in.Items {
		if !item.Ended {
			open = append(open, item.ID)
		}
	}
	if len(open) == 0 {
		return nil
	}
	blocking, err := s.ledger.BlockedMany(tx, open)
	if err != nil {
		return err
	}
	for _, item := range in.Items {
		if item.Ended {
			continue
		}
		pending, err := s.ledger.PendingSpans(tx, item.ID, time.Time{})
		if err != nil {
			return err
		}
		if len(pending) > 0 {
			in.Pendings[item.ID] = pending
		}
		if blocked := blocking[item.ID]; blocked != nil {
			in.Blocking[item.ID] = blocked
		}
		if step, ok := gatherBlockedStep(item.Status); ok {
			spans, err := s.ledger.BlockedSpans(tx, item.ID, step, item.StepStartedAt)
			if err != nil {
				return err
			}
			if len(spans) > 0 {
				in.Blocked[item.ID] = map[ledger.Step][]ledger.Span{step: spans}
			}
		}
	}
	return nil
}

func gatherBlockedStep(status ledger.Event) (ledger.Step, bool) {
	switch status {
	case ledger.EventCreated, ledger.EventDispatched, ledger.EventReturned, ledger.EventReopened:
		return ledger.StepStart, true
	case ledger.EventApproved, ledger.EventUnboarded:
		return ledger.StepBoard, true
	default:
		return "", false
	}
}

func (s *service) gatherUnitStartBlocked(tx *gorm.DB, in *judgeInput) error {
	since := make(map[ledger.ItemID]time.Time)
	for _, unit := range in.Items {
		if unit.Project != in.Project.ID || unit.Kind != ledger.KindUnit || unit.Ended {
			continue
		}
		switch unit.Status {
		case ledger.EventDispatched, ledger.EventReturned, ledger.EventStarted:
		default:
			continue
		}
		_, unitStart, ok := unitStartLifecycleIndex(in.Events[unit.ID])
		if !ok {
			continue
		}
		for _, child := range in.Items {
			if child.Project != unit.Project || child.Kind != ledger.KindWorkItem || child.Parent != unit.ID {
				continue
			}
			_, childStart, ok := unitStartLifecycleIndex(in.Events[child.ID])
			if !ok || unitStartEventBefore(childStart, unitStart) {
				continue
			}
			since[child.ID] = childStart.At
		}
	}
	if len(since) == 0 {
		return nil
	}
	ids := make([]ledger.ItemID, 0, len(since))
	for id := range since {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		spans, err := s.ledger.BlockedSpans(tx, id, ledger.StepStart, since[id])
		if err != nil {
			return err
		}
		if len(spans) == 0 {
			continue
		}
		mergeBlockedSpans(in, id, ledger.StepStart, spans)
	}
	return nil
}

func mergeBlockedSpans(in *judgeInput, id ledger.ItemID, step ledger.Step, spans []ledger.Span) {
	blocked := in.Blocked[id]
	if blocked == nil {
		blocked = make(map[ledger.Step][]ledger.Span)
		in.Blocked[id] = blocked
	}
	existing := blocked[step]
	for _, span := range spans {
		found := false
		for _, have := range existing {
			if have.From.Equal(span.From) && have.To.Equal(span.To) {
				found = true
				break
			}
		}
		if !found {
			existing = append(existing, span)
		}
	}
	blocked[step] = existing
}

func (s *service) gatherSameChangeChanges(tx *gorm.DB, in *judgeInput) error {
	ids := judgeSameChangeNeededEvents(*in)
	if len(ids) == 0 {
		return nil
	}
	changes, err := s.ledger.ChangeOfMany(tx, ids)
	if err != nil {
		return err
	}
	for id, change := range changes {
		in.Changes[id] = change
	}
	return nil
}
