package reconcile

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

var originJudgeKinds = []Kind{
	KindOriginConflict,
	KindOriginUnknown,
	KindOriginUnrecorded,
}

// OriginBasis returns the fixed basis of an origin-conflict from the recorded
// origin and current code trace. Times are written in UTC RFC3339Nano, with
// the zero time as "-".
func OriginBasis(o ledger.DefectOrigin, t ledger.OriginTrace) string {
	return fmt.Sprintf("origin-at=%s;trace-event=%d;traced-at=%s",
		judgeBasisTime(o.At), t.Event, judgeBasisTime(t.TracedAt))
}

func judgeOrigins(in judgeInput, x *judgeIndex) judgement {
	var j judgement
	if !x.readable(external.SourceGitHub) {
		for _, kind := range originJudgeKinds {
			j.Frozen = append(j.Frozen, candidateKey{Kind: kind})
		}
		sortJudgement(&j)
		return j
	}

	for _, it := range originCandidateUnits(in.Items, in.Facts, in.OriginsFrom) {
		origin, hasOrigin := in.Origins[it.ID]
		if cand, ok := originConflictCandidate(in, x, it, origin, hasOrigin, in.Traces[it.ID]); ok {
			j.Found = append(j.Found, cand)
		}
		if it.Status == ledger.EventWithdrawn {
			continue
		}
		if !hasOrigin {
			j.Found = append(j.Found, originUnrecordedCandidate(in, x, it))
			continue
		}
		if origin.Unknown != "" {
			if graceFrom, ok := originUnknownSubmittedAt(in.Events[it.ID]); ok {
				j.Found = append(j.Found, originUnknownCandidate(in, x, it, origin, graceFrom))
			}
		}
	}
	sortJudgement(&j)
	return j
}

func originCandidateUnits(items []ledger.Item, facts external.Facts, originsFrom ledger.ItemID) []ledger.Item {
	issues := make(map[int]external.Issue, len(facts.Issues))
	for _, issue := range facts.Issues {
		if issue.Number > 0 {
			issues[issue.Number] = issue
		}
	}
	var out []ledger.Item
	for _, it := range items {
		if it.Kind != ledger.KindUnit || it.ID <= originsFrom || it.Issue <= 0 {
			continue
		}
		issue, ok := issues[it.Issue]
		if !ok || issue.Type != "Bug" {
			continue
		}
		out = append(out, it)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].ID < out[k].ID })
	return out
}

func originConflictCandidate(in judgeInput, x *judgeIndex, it ledger.Item, origin ledger.DefectOrigin, hasOrigin bool, traces []ledger.OriginTrace) (candidate, bool) {
	if !hasOrigin || len(origin.Items) == 0 {
		return candidate{}, false
	}
	trace, ok := originCurrentTrace(traces)
	if !ok || trace.State != ledger.TraceReady {
		return candidate{}, false
	}
	originUnits := make(map[ledger.ItemID]bool, len(origin.Items))
	for _, id := range origin.Items {
		originUnits[id] = true
	}
	matched := false
	for _, line := range trace.Lines {
		if line.Unit == 0 {
			continue
		}
		matched = true
		if originUnits[line.Unit] {
			return candidate{}, false
		}
	}
	if !matched {
		return candidate{}, false
	}
	return candidate{
		candidateKey: candidateKey{Kind: KindOriginConflict, Key: fmt.Sprintf("item/%d", it.ID)},
		Project:      in.Project.ID,
		Item:         it.ID,
		Tell:         []rules.Role{rules.RoleOwner},
		Basis:        OriginBasis(origin, trace),
		Text:         originConflictText(x, it.ID, origin, trace),
		Sources:      []external.Source{external.SourceGitHub},
		Grace:        false,
	}, true
}

func originCurrentTrace(traces []ledger.OriginTrace) (ledger.OriginTrace, bool) {
	var current ledger.OriginTrace
	found := false
	for _, trace := range traces {
		if trace.Current {
			current = trace
			found = true
		}
	}
	return current, found
}

func originConflictText(x *judgeIndex, item ledger.ItemID, origin ledger.DefectOrigin, trace ledger.OriginTrace) string {
	ids := append([]ledger.ItemID(nil), origin.Items...)
	sort.Slice(ids, func(i, k int) bool { return ids[i] < ids[k] })
	units := make([]string, 0, len(ids))
	for i, id := range ids {
		if i > 0 && id == ids[i-1] {
			continue
		}
		units = append(units, originUnitText(x, id))
	}
	return fmt.Sprintf("%s: introduced by %s; %s",
		x.describe(item), strings.Join(units, ", "), originTraceText(x, trace))
}

type originFixLines struct {
	fix   string
	lines []ledger.TraceLine
}

func originTraceText(x *judgeIndex, trace ledger.OriginTrace) string {
	var groups []originFixLines
	byFix := make(map[string]int)
	total := 0
	for _, line := range trace.Lines {
		if line.Unit == 0 {
			continue
		}
		idx, ok := byFix[line.Fix]
		if !ok {
			idx = len(groups)
			byFix[line.Fix] = idx
			groups = append(groups, originFixLines{fix: line.Fix})
		}
		groups[idx].lines = append(groups[idx].lines, line)
		total++
	}

	const limit = 10
	listed := 0
	var segments []string
	for _, group := range groups {
		if listed >= limit {
			break
		}
		parts := make([]string, 0, len(group.lines))
		for _, line := range group.lines {
			if listed >= limit {
				break
			}
			parts = append(parts, fmt.Sprintf("%d lines from %s of %s",
				line.Lines, commitShort(line.Commit), originUnitText(x, line.Unit)))
			listed++
		}
		if len(parts) > 0 {
			segments = append(segments, fmt.Sprintf("code trace of fix %s: %s",
				commitShort(group.fix), strings.Join(parts, ", ")))
		}
	}
	text := strings.Join(segments, "; ")
	if remaining := total - listed; remaining > 0 {
		noun := "writer commits"
		if remaining == 1 {
			noun = "writer commit"
		}
		text += fmt.Sprintf("; %d more %s", remaining, noun)
	}
	return text
}

func originUnitText(x *judgeIndex, id ledger.ItemID) string {
	if desc := x.describe(id); desc != "" {
		return desc
	}
	return fmt.Sprintf("item %d", id)
}

func originUnrecordedCandidate(in judgeInput, x *judgeIndex, it ledger.Item) candidate {
	return candidate{
		candidateKey: candidateKey{Kind: KindOriginUnrecorded, Key: fmt.Sprintf("item/%d", it.ID)},
		Project:      in.Project.ID,
		Item:         it.ID,
		Tell:         []rules.Role{rules.RoleOwner},
		Basis:        "",
		Text:         fmt.Sprintf("%s: bug-fix unit has no introduced-by record", x.describe(it.ID)),
		Sources:      []external.Source{external.SourceGitHub},
		Grace:        true,
	}
}

func originUnknownSubmittedAt(events []ledger.EventRecord) (time.Time, bool) {
	start := 0
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Event == ledger.EventCreated || events[i].Event == ledger.EventReopened {
			start = i + 1
			break
		}
	}
	var at time.Time
	found := false
	for _, e := range events[start:] {
		if e.Event != ledger.EventSubmitted {
			continue
		}
		at = e.OccurredAt
		if at.IsZero() {
			at = e.At
		}
		found = true
	}
	return at, found
}

func originUnknownCandidate(in judgeInput, x *judgeIndex, it ledger.Item, origin ledger.DefectOrigin, graceFrom time.Time) candidate {
	return candidate{
		candidateKey: candidateKey{Kind: KindOriginUnknown, Key: fmt.Sprintf("item/%d", it.ID)},
		Project:      in.Project.ID,
		Item:         it.ID,
		Tell:         []rules.Role{rules.RoleOwner},
		Basis:        "unknown:" + origin.Unknown,
		Text:         fmt.Sprintf("%s: submitted while introduced-by is unknown: %s", x.describe(it.ID), origin.Unknown),
		Sources:      []external.Source{external.SourceGitHub},
		Grace:        true,
		GraceFrom:    graceFrom,
	}
}
