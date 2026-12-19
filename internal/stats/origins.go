package stats

import (
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
)

const (
	originsStatusAgree        = "agree"
	originsStatusRecordedOnly = "recorded-only"
	originsStatusTracedOnly   = "traced-only"
	originsStatusConflict     = "conflict"
	originsStatusNone         = "none"

	originsStateUnits      = "units"
	originsStateUnknown    = "unknown"
	originsStateUnrecorded = "unrecorded"

	originsIssueTypeBug = "Bug"

	originsDetailNotTraced  = "not traced yet"
	originsDetailFixUnknown = "fix commits not known yet"
)

type originsCandidate struct {
	landing ledger.EventRecord
	item    ledger.Item
	issue   external.Issue
}

type originsTraceChoice struct {
	trace ledger.OriginTrace
	found bool
}

func computeOrigins(tx *gorm.DB, deps readerDeps, project external.Project, rng dateRange) (OriginsReport, error) {
	report := OriginsReport{
		Project: project.Name,
		From:    rng.From,
		To:      rng.To,
		Units:   make([]OriginRow, 0),
	}

	records, err := deps.ledger.EventsSince(tx, project.ID, []ledger.Event{ledger.EventLanded}, rng.Start)
	if err != nil {
		return OriginsReport{}, err
	}
	originsFrom, err := deps.ledger.OriginsFrom(tx)
	if err != nil {
		return OriginsReport{}, err
	}

	latest := make(map[ledger.ItemID]ledger.EventRecord)
	for _, rec := range records {
		if rec.At.Before(rng.Start) || !rec.At.Before(rng.End) || rec.Item <= originsFrom {
			continue
		}
		prev, ok := latest[rec.Item]
		if !ok || rec.Position > prev.Position || (rec.Position == prev.Position && rec.ID > prev.ID) {
			latest[rec.Item] = rec
		}
	}
	if len(latest) == 0 {
		return report, nil
	}

	candidateIDs := make([]ledger.ItemID, 0, len(latest))
	for id := range latest {
		candidateIDs = append(candidateIDs, id)
	}
	sort.Slice(candidateIDs, func(i, j int) bool { return candidateIDs[i] < candidateIDs[j] })

	unitItems, err := deps.ledger.GetMany(tx, candidateIDs)
	if err != nil {
		return OriginsReport{}, err
	}
	facts, err := deps.external.Facts(tx, project.ID)
	if err != nil {
		return OriginsReport{}, err
	}
	issues := make(map[int]external.Issue, len(facts.Issues))
	for _, issue := range facts.Issues {
		if issue.Number > 0 {
			issues[issue.Number] = issue
		}
	}

	allItems := make(map[ledger.ItemID]ledger.Item, len(unitItems))
	for id, item := range unitItems {
		if item.Project == 0 {
			item.Project = project.ID
		}
		allItems[id] = item
	}
	candidates := make([]originsCandidate, 0, len(candidateIDs))
	for _, id := range candidateIDs {
		item, ok := allItems[id]
		if !ok {
			return OriginsReport{}, fmt.Errorf("stats: origin unit %d is missing", id)
		}
		issue, ok := issues[item.Issue]
		if !ok || issue.Type != originsIssueTypeBug {
			continue
		}
		candidates = append(candidates, originsCandidate{landing: latest[id], item: item, issue: issue})
	}
	if len(candidates) == 0 {
		return report, nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].landing.At.Equal(candidates[j].landing.At) {
			return candidates[i].landing.At.Before(candidates[j].landing.At)
		}
		return candidates[i].item.ID < candidates[j].item.ID
	})

	unitIDs := make([]ledger.ItemID, 0, len(candidates))
	selectedSet := make(map[ledger.ItemID]bool, len(candidates))
	for _, c := range candidates {
		unitIDs = append(unitIDs, c.item.ID)
		selectedSet[c.item.ID] = true
	}
	sort.Slice(unitIDs, func(i, j int) bool { return unitIDs[i] < unitIDs[j] })

	origins, err := deps.ledger.Origins(tx, unitIDs)
	if err != nil {
		return OriginsReport{}, err
	}
	tracesByUnit, err := deps.ledger.Traces(tx, unitIDs)
	if err != nil {
		return OriginsReport{}, err
	}

	selected := make(map[ledger.ItemID]originsTraceChoice, len(candidates))
	referenced := make(map[ledger.ItemID]bool)
	for _, c := range candidates {
		id := c.item.ID
		trace, found := originsFindTrace(tracesByUnit[id], c.landing.ID)
		selected[id] = originsTraceChoice{trace: trace, found: found}
		if origin, ok := origins[id]; ok && len(origin.Items) > 0 {
			for _, itemID := range origin.Items {
				referenced[itemID] = true
			}
		}
		if found && trace.State == ledger.TraceReady {
			for _, line := range trace.Lines {
				if line.Unit != 0 && line.Unit != id {
					referenced[line.Unit] = true
				}
			}
		}
	}

	missing := make([]ledger.ItemID, 0)
	for id := range referenced {
		if _, ok := allItems[id]; !ok {
			missing = append(missing, id)
		}
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i] < missing[j] })
	if len(missing) > 0 {
		extra, err := deps.ledger.GetMany(tx, missing)
		if err != nil {
			return OriginsReport{}, err
		}
		for _, id := range missing {
			item, ok := extra[id]
			if !ok {
				return OriginsReport{}, fmt.Errorf("stats: origin item %d is missing", id)
			}
			if item.Project == 0 {
				item.Project = project.ID
			}
			allItems[id] = item
		}
	}

	projectNames := map[external.ProjectID]string{project.ID: project.Name}
	requiredProjects := make(map[external.ProjectID]bool)
	for id := range selectedSet {
		requiredProjects[allItems[id].Project] = true
	}
	for id := range referenced {
		item, ok := allItems[id]
		if !ok {
			return OriginsReport{}, fmt.Errorf("stats: origin item %d is missing", id)
		}
		requiredProjects[item.Project] = true
	}
	projectIDs := make([]external.ProjectID, 0, len(requiredProjects))
	for id := range requiredProjects {
		if _, ok := projectNames[id]; !ok {
			projectIDs = append(projectIDs, id)
		}
	}
	sort.Slice(projectIDs, func(i, j int) bool { return projectIDs[i] < projectIDs[j] })
	for _, id := range projectIDs {
		p, err := deps.external.Get(tx, id)
		if err != nil {
			return OriginsReport{}, err
		}
		projectNames[id] = p.Name
	}

	rows := make([]OriginRow, 0, len(candidates))
	rowIndex := make(map[ledger.ItemID]int, len(candidates))
	currentConflicts := make([]ledger.ItemID, 0)
	conflictOrigins := make(map[ledger.ItemID]ledger.DefectOrigin)
	conflictTraces := make(map[ledger.ItemID]ledger.OriginTrace)
	for _, c := range candidates {
		id := c.item.ID
		origin, hasOrigin := origins[id]
		introducedBy, originUnits := originsIntroducedBy(origin, hasOrigin, allItems, projectNames)
		choice := selected[id]
		trace, traceUnits := originsTraceView(id, choice, allItems, projectNames)
		status, common := originsCompare(originUnits, traceUnits, allItems, projectNames)
		row := OriginRow{
			Item:         newItemView(c.item, projectNames),
			Issue:        IssueView{Number: c.issue.Number, Title: c.issue.Title, CreatedAt: clock.Local(c.issue.CreatedAt)},
			LandedAt:     clock.Local(c.landing.At),
			IntroducedBy: introducedBy,
			Trace:        trace,
			Status:       status,
			Common:       common,
		}
		if status == originsStatusConflict {
			row.Dismissal = &Dismissal{Dismissed: false}
			if choice.found && choice.trace.Current {
				currentConflicts = append(currentConflicts, id)
				conflictOrigins[id] = origin
				conflictTraces[id] = choice.trace
			}
		}
		rowIndex[id] = len(rows)
		rows = append(rows, row)
	}

	if len(currentConflicts) > 0 {
		sort.Slice(currentConflicts, func(i, j int) bool { return currentConflicts[i] < currentConflicts[j] })
		conflicts, err := deps.reconcile.OriginConflicts(tx, currentConflicts)
		if err != nil {
			return OriginsReport{}, err
		}
		for _, id := range currentConflicts {
			conflict, ok := conflicts[id]
			if !ok || conflict.DismissedAt.IsZero() {
				continue
			}
			origin := conflictOrigins[id]
			trace := conflictTraces[id]
			if reconcile.OriginBasis(origin, trace) != conflict.DismissedBasis {
				continue
			}
			reason := conflict.Reason
			at := clock.Local(conflict.DismissedAt)
			dismissal := rows[rowIndex[id]].Dismissal
			dismissal.Dismissed = true
			dismissal.Reason = &reason
			dismissal.At = &at
		}
	}

	report.Units = rows
	return report, nil
}

func originsFindTrace(traces []ledger.OriginTrace, event ledger.EventID) (ledger.OriginTrace, bool) {
	for _, trace := range traces {
		if trace.Event == event {
			return trace, true
		}
	}
	return ledger.OriginTrace{}, false
}

func originsIntroducedBy(origin ledger.DefectOrigin, hasOrigin bool, items map[ledger.ItemID]ledger.Item, names map[external.ProjectID]string) (IntroducedBy, map[ledger.ItemID]bool) {
	out := IntroducedBy{State: originsStateUnrecorded, Items: []ItemView{}}
	units := make(map[ledger.ItemID]bool)
	if !hasOrigin {
		return out, units
	}
	if len(origin.Items) > 0 {
		ids := originsUniqueSorted(origin.Items)
		views := make([]ItemView, 0, len(ids))
		for _, id := range ids {
			views = append(views, newItemView(items[id], names))
			units[id] = true
		}
		return IntroducedBy{State: originsStateUnits, Items: views}, units
	}
	if origin.Unknown != "" {
		reason := origin.Unknown
		return IntroducedBy{State: originsStateUnknown, Items: []ItemView{}, Unknown: &reason}, units
	}
	return out, units
}

func originsTraceView(unit ledger.ItemID, choice originsTraceChoice, items map[ledger.ItemID]ledger.Item, names map[external.ProjectID]string) (Trace, map[ledger.ItemID]bool) {
	units := make(map[ledger.ItemID]bool)
	if !choice.found {
		return Trace{
			State:     ledger.TracePending,
			Detail:    originsDetailNotTraced,
			Fixes:     []TraceFix{},
			Units:     []TraceUnit{},
			Unmatched: []TraceLine{},
		}, units
	}

	raw := choice.trace
	out := Trace{
		State:     raw.State,
		Detail:    raw.Detail,
		TracedAt:  originsTimePtr(raw.TracedAt),
		Fixes:     make([]TraceFix, 0, len(raw.Fixes)),
		Units:     []TraceUnit{},
		Unmatched: []TraceLine{},
	}
	if out.State == ledger.TracePending && out.Detail == "" {
		out.Detail = originsPendingDetail(raw.Fixes)
	}
	for _, fix := range raw.Fixes {
		out.Fixes = append(out.Fixes, TraceFix{
			Commit:   fix.Commit,
			State:    fix.State,
			Detail:   fix.Detail,
			TracedAt: originsTimePtr(fix.TracedAt),
		})
	}
	if raw.State != ledger.TraceReady {
		return out, units
	}

	grouped := make(map[ledger.ItemID][]TraceLine)
	unmatched := make([]TraceLine, 0)
	for _, line := range raw.Lines {
		if line.Unit == unit {
			continue
		}
		if line.Unit == 0 {
			unmatched = append(unmatched, TraceLine{Fix: line.Fix, Commit: line.Commit, Lines: line.Lines})
			continue
		}
		grouped[line.Unit] = append(grouped[line.Unit], TraceLine{Fix: line.Fix, Commit: line.Commit, Lines: line.Lines})
		units[line.Unit] = true
	}
	sort.Slice(unmatched, func(i, j int) bool {
		if unmatched[i].Fix != unmatched[j].Fix {
			return unmatched[i].Fix < unmatched[j].Fix
		}
		return unmatched[i].Commit < unmatched[j].Commit
	})
	unitIDs := make([]ledger.ItemID, 0, len(grouped))
	for id := range grouped {
		unitIDs = append(unitIDs, id)
	}
	sort.Slice(unitIDs, func(i, j int) bool { return unitIDs[i] < unitIDs[j] })
	for _, id := range unitIDs {
		commits := grouped[id]
		sort.SliceStable(commits, func(i, j int) bool {
			if commits[i].Fix != commits[j].Fix {
				return commits[i].Fix < commits[j].Fix
			}
			return commits[i].Commit < commits[j].Commit
		})
		total := 0
		for _, line := range commits {
			total += line.Lines
		}
		out.Units = append(out.Units, TraceUnit{
			Item:    newItemView(items[id], names),
			Lines:   total,
			Commits: commits,
		})
	}
	out.Unmatched = unmatched
	return out, units
}

func originsPendingDetail(fixes []ledger.TraceFix) string {
	if len(fixes) == 0 {
		return originsDetailFixUnknown
	}
	for _, fix := range fixes {
		if fix.State == ledger.TracePending {
			return fix.Detail
		}
	}
	return originsDetailNotTraced
}

func originsCompare(originUnits, traceUnits map[ledger.ItemID]bool, items map[ledger.ItemID]ledger.Item, names map[external.ProjectID]string) (string, []ItemView) {
	commonIDs := make([]ledger.ItemID, 0)
	for id := range originUnits {
		if traceUnits[id] {
			commonIDs = append(commonIDs, id)
		}
	}
	sort.Slice(commonIDs, func(i, j int) bool { return commonIDs[i] < commonIDs[j] })
	common := make([]ItemView, 0, len(commonIDs))
	for _, id := range commonIDs {
		common = append(common, newItemView(items[id], names))
	}
	hasOrigin := len(originUnits) > 0
	hasTrace := len(traceUnits) > 0
	switch {
	case !hasOrigin && !hasTrace:
		return originsStatusNone, common
	case hasOrigin && !hasTrace:
		return originsStatusRecordedOnly, common
	case !hasOrigin && hasTrace:
		return originsStatusTracedOnly, common
	case len(common) > 0:
		return originsStatusAgree, common
	default:
		return originsStatusConflict, common
	}
}

func originsUniqueSorted(ids []ledger.ItemID) []ledger.ItemID {
	seen := make(map[ledger.ItemID]bool, len(ids))
	out := make([]ledger.ItemID, 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func originsTimePtr(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	local := clock.Local(value)
	return &local
}
