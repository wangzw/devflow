package ledger

import (
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"
)

type ledgerTraceFix struct {
	Commit   string     `json:"commit" description:"Fix commit"`
	State    string     `json:"state" description:"Fix commit state: untried, ready, pending or unavailable"`
	Detail   string     `json:"detail" description:"Explanation when the fix commit was not traced; empty when untried or ready"`
	TracedAt *time.Time `json:"traced_at" nullable:"true" description:"Latest attempt time; null when never attempted"`
}

type ledgerTraceLine struct {
	Fix    string `json:"fix" description:"Fix commit whose trace produced the line"`
	Commit string `json:"commit" description:"Commit that wrote the changed or deleted lines"`
	Lines  int    `json:"lines" description:"Number of changed or deleted lines"`
}

type ledgerTraceUnit struct {
	Item    ledgerItem        `json:"item" description:"Unit that wrote the lines"`
	Lines   int               `json:"lines" description:"Total lines written by the unit across its commits"`
	Commits []ledgerTraceLine `json:"commits" description:"Write commits for the unit in ascending fix commit and commit order"`
}

type ledgerOriginTrace struct {
	Event     int64             `json:"event" description:"Event ID of the landing"`
	Current   bool              `json:"current" description:"Whether this is the unit's latest landing in order, derived when read"`
	State     string            `json:"state" description:"Trace state: ready, pending or unavailable"`
	Detail    string            `json:"detail" description:"Explanation of the state; empty when ready"`
	TracedAt  *time.Time        `json:"traced_at" nullable:"true" description:"Time the result was obtained, or the latest attempt time while pending; null when never attempted"`
	Fixes     []ledgerTraceFix  `json:"fixes" description:"Fix commits in ascending commit order; empty array when not determined yet"`
	Units     []ledgerTraceUnit `json:"units" description:"Write commits grouped by unit, ordered by unit ID; empty array unless ready"`
	Unmatched []ledgerTraceLine `json:"unmatched" description:"Write commits that did not match a unit, ordered by fix commit and commit; empty array unless ready"`
}

func (s *service) showOriginTraces(tx *gorm.DB, item Item) ([]ledgerOriginTrace, error) {
	out := make([]ledgerOriginTrace, 0)
	if item.Kind != KindUnit {
		return out, nil
	}
	originsFrom, err := s.OriginsFrom(tx)
	if err != nil {
		return nil, err
	}
	if item.ID <= originsFrom || item.Issue <= 0 {
		return out, nil
	}
	facts, err := s.external.Facts(tx, item.Project)
	if err != nil {
		return nil, fmt.Errorf("ledger: loading facts for project %d: %w", item.Project, err)
	}
	isBug := false
	for _, issue := range facts.Issues {
		if issue.Number == item.Issue && issue.Type == traceIssueTypeBug {
			isBug = true
			break
		}
	}
	if !isBug {
		return out, nil
	}
	tracesByItem, err := s.Traces(tx, []ItemID{item.ID})
	if err != nil {
		return nil, err
	}
	return s.wireOriginTraces(tx, tracesByItem[item.ID])
}

func (s *service) wireOriginTraces(tx *gorm.DB, traces []OriginTrace) ([]ledgerOriginTrace, error) {
	out := make([]ledgerOriginTrace, 0, len(traces))
	if len(traces) == 0 {
		return out, nil
	}
	unitSet := make(map[ItemID]bool)
	for _, trace := range traces {
		if trace.State != TraceReady {
			continue
		}
		for _, line := range trace.Lines {
			if line.Unit != 0 {
				unitSet[line.Unit] = true
			}
		}
	}
	unitIDs := make([]ItemID, 0, len(unitSet))
	for id := range unitSet {
		unitIDs = append(unitIDs, id)
	}
	sort.Slice(unitIDs, func(i, j int) bool { return unitIDs[i] < unitIDs[j] })
	unitsByID := make(map[ItemID]ledgerItem, len(unitIDs))
	if len(unitIDs) > 0 {
		items, err := s.loadItemsStatus(tx, unitIDs)
		if err != nil {
			return nil, err
		}
		wired, err := s.wireItems(tx, items)
		if err != nil {
			return nil, err
		}
		for _, item := range wired {
			unitsByID[ItemID(item.ID)] = item
		}
	}

	for _, trace := range traces {
		shown := ledgerOriginTrace{
			Event:     int64(trace.Event),
			Current:   trace.Current,
			State:     trace.State,
			Detail:    trace.Detail,
			TracedAt:  traceShowTimePtr(trace.TracedAt),
			Fixes:     make([]ledgerTraceFix, 0, len(trace.Fixes)),
			Units:     make([]ledgerTraceUnit, 0),
			Unmatched: make([]ledgerTraceLine, 0),
		}
		for _, fix := range trace.Fixes {
			shown.Fixes = append(shown.Fixes, ledgerTraceFix{
				Commit:   fix.Commit,
				State:    fix.State,
				Detail:   fix.Detail,
				TracedAt: traceShowTimePtr(fix.TracedAt),
			})
		}
		if trace.State == TraceReady {
			units, unmatched, err := traceShowLines(trace.Lines, unitsByID)
			if err != nil {
				return nil, err
			}
			shown.Units = units
			shown.Unmatched = unmatched
		}
		out = append(out, shown)
	}
	return out, nil
}

func traceShowLines(lines []TraceLine, unitsByID map[ItemID]ledgerItem) ([]ledgerTraceUnit, []ledgerTraceLine, error) {
	grouped := make(map[ItemID][]TraceLine)
	unmatched := make([]ledgerTraceLine, 0)
	for _, line := range lines {
		if line.Unit == 0 {
			unmatched = append(unmatched, ledgerTraceLine{Fix: line.Fix, Commit: line.Commit, Lines: line.Lines})
			continue
		}
		grouped[line.Unit] = append(grouped[line.Unit], line)
	}
	unitIDs := make([]ItemID, 0, len(grouped))
	for id := range grouped {
		unitIDs = append(unitIDs, id)
	}
	sort.Slice(unitIDs, func(i, j int) bool { return unitIDs[i] < unitIDs[j] })
	units := make([]ledgerTraceUnit, 0, len(unitIDs))
	for _, id := range unitIDs {
		item, ok := unitsByID[id]
		if !ok {
			return nil, nil, fmt.Errorf("ledger: origin trace unit %d is missing", id)
		}
		rows := grouped[id]
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].Fix != rows[j].Fix {
				return rows[i].Fix < rows[j].Fix
			}
			return rows[i].Commit < rows[j].Commit
		})
		shown := ledgerTraceUnit{
			Item:    item,
			Commits: make([]ledgerTraceLine, 0, len(rows)),
		}
		for _, row := range rows {
			shown.Lines += row.Lines
			shown.Commits = append(shown.Commits, ledgerTraceLine{
				Fix: row.Fix, Commit: row.Commit, Lines: row.Lines,
			})
		}
		units = append(units, shown)
	}
	sort.Slice(unmatched, func(i, j int) bool {
		if unmatched[i].Fix != unmatched[j].Fix {
			return unmatched[i].Fix < unmatched[j].Fix
		}
		return unmatched[i].Commit < unmatched[j].Commit
	})
	return units, unmatched, nil
}

func traceShowTimePtr(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	return showLocalTimePtr(&value)
}
