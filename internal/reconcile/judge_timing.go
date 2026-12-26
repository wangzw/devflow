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

const (
	timingMinUsualCount           = 5
	timingTargetUnavailableSuffix = "; target unavailable time excluded"
)

type timingSpan struct {
	from time.Time
	to   time.Time
}

func judgeTiming(in judgeInput, x *judgeIndex) judgement {
	if in.Rules == nil {
		return judgement{Frozen: []candidateKey{{Kind: KindOverdue}}}
	}

	var found []candidate
	frozen := make(map[candidateKey]struct{})
	for _, r := range in.Rules.Within {
		if timingIsProjectRule(r) {
			if !timingProjectActive(in, r.After) {
				continue
			}
			key := timingKey(r, 0)
			ck := candidateKey{Kind: KindOverdue, Key: key}
			sources := timingSources(r)
			if timingUnreadable(x, sources) {
				frozen[ck] = struct{}{}
				continue
			}
			start := timingProjectStart(in, r.After)
			if c, ok := timingCandidate(in, x, r, nil, ck, start, sources, ""); ok {
				found = append(found, c)
			}
			continue
		}

		for i := range in.Items {
			it := in.Items[i]
			if x.ended(it.ID) {
				continue
			}
			if !timingItemRuleActive(in, x, r, it) {
				continue
			}
			key := timingKey(r, it.ID)
			ck := candidateKey{Kind: KindOverdue, Key: key}
			sources := timingSources(r)
			if timingUnreadable(x, sources) {
				frozen[ck] = struct{}{}
				continue
			}
			start, ok := timingItemStart(in, x, r, it)
			if !ok {
				continue
			}
			if c, ok := timingCandidate(in, x, r, &it, ck, start, sources, it.Kind); ok {
				found = append(found, c)
			}
		}
	}

	sort.Slice(found, func(i, j int) bool {
		if found[i].Kind != found[j].Kind {
			return found[i].Kind < found[j].Kind
		}
		return found[i].Key < found[j].Key
	})
	var frozenList []candidateKey
	if len(frozen) > 0 {
		frozenList = make([]candidateKey, 0, len(frozen))
		for k := range frozen {
			frozenList = append(frozenList, k)
		}
		sort.Slice(frozenList, func(i, j int) bool {
			if frozenList[i].Kind != frozenList[j].Kind {
				return frozenList[i].Kind < frozenList[j].Kind
			}
			return frozenList[i].Key < frozenList[j].Key
		})
	}
	return judgement{Found: found, Frozen: frozenList}
}

func timingIsProjectRule(r rules.Within) bool {
	return r.After == rules.TargetCIStarted || r.After == rules.TargetCIFailed
}

func timingProjectActive(in judgeInput, after string) bool {
	switch after {
	case rules.TargetCIStarted:
		return in.Facts.CI != nil && in.Facts.CI.FinishedAt.IsZero() && !in.Facts.CI.StartedAt.IsZero()
	case rules.TargetCIFailed:
		return in.Facts.CIFailure != nil && !in.Facts.CIFailingSince.IsZero()
	default:
		return false
	}
}

func timingItemRuleActive(in judgeInput, x *judgeIndex, r rules.Within, it ledger.Item) bool {
	if r.Kind != "" && r.Kind != it.Kind {
		return false
	}
	switch r.After {
	case rules.DependencyWaiting:
		if it.Kind != ledger.KindUnit && it.Kind != ledger.KindWorkItem {
			return false
		}
		b := in.Blocking[it.ID]
		if b == nil {
			return false
		}
		switch b.Step {
		case ledger.StepStart:
			return timingContains(r.Expect, rules.DependenciesMet)
		case ledger.StepBoard:
			return timingContains(r.Expect, rules.BoardDependenciesMet)
		default:
			return false
		}
	case rules.ChildrenEnded:
		if it.Kind != ledger.KindTask {
			return false
		}
		_, ok := x.unitsEndedAt(it.ID)
		return ok
	default:
		if !timingIsEventName(r.After) {
			return false
		}
		ev := ledger.Event(r.After)
		return ev.AppliesTo(it.Kind) && it.Status == ev
	}
}

func timingIsEventName(name string) bool {
	switch ledger.Event(name) {
	case ledger.EventCreated, ledger.EventDispatched, ledger.EventReplanned,
		ledger.EventStarted, ledger.EventSubmitted, ledger.EventReturned,
		ledger.EventApproved, ledger.EventBoarded, ledger.EventUnboarded,
		ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn,
		ledger.EventReopened:
		return true
	default:
		return false
	}
}

func timingContains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func timingProjectStart(in judgeInput, after string) time.Time {
	switch after {
	case rules.TargetCIStarted:
		if in.Facts.CI != nil {
			return in.Facts.CI.StartedAt
		}
	case rules.TargetCIFailed:
		return in.Facts.CIFailingSince
	}
	return time.Time{}
}

func timingItemStart(in judgeInput, x *judgeIndex, r rules.Within, it ledger.Item) (time.Time, bool) {
	switch r.After {
	case rules.DependencyWaiting:
		b := in.Blocking[it.ID]
		if b == nil {
			return time.Time{}, false
		}
		return b.Since, true
	case rules.ChildrenEnded:
		return x.unitsEndedAt(it.ID)
	default:
		return it.StepStartedAt, true
	}
}

func timingKey(r rules.Within, item ledger.ItemID) string {
	kind := string(r.Kind)
	if kind == "" {
		kind = "-"
	}
	expect := append([]string(nil), r.Expect...)
	sort.Strings(expect)
	tell := make([]string, len(r.Tell))
	for i, role := range r.Tell {
		tell[i] = string(role)
	}
	sort.Strings(tell)
	base := strings.Join([]string{r.After, kind, strings.Join(expect, ","), strings.Join(tell, ",")}, "/")
	if item == 0 {
		return base + "/project"
	}
	return fmt.Sprintf("%s/item/%d", base, item)
}

func timingSources(r rules.Within) []external.Source {
	needGitHub := strings.HasPrefix(r.After, "target-ci-")
	needRemote := false
	for _, e := range r.Expect {
		if strings.HasPrefix(e, "target-ci-") {
			needGitHub = true
		}
		if e == string(ledger.EventLanded) {
			needRemote = true
		}
	}
	var out []external.Source
	if needGitHub {
		out = append(out, external.SourceGitHub)
	}
	if needRemote {
		out = append(out, external.SourceRemote)
	}
	return out
}

func timingUnreadable(x *judgeIndex, sources []external.Source) bool {
	for _, s := range sources {
		if !x.readable(s) {
			return true
		}
	}
	return false
}

func timingCandidate(in judgeInput, x *judgeIndex, r rules.Within, it *ledger.Item, ck candidateKey, tableStart time.Time, sources []external.Source, limitKind ledger.Kind) (candidate, bool) {
	start := tableStart
	if d, ok := in.Dismissed[ck]; ok && d.After(start) {
		start = d
	}
	if !start.Before(in.Now) {
		return candidate{}, false
	}
	untimed, targetExcluded := timingCollectUntimed(in, r, it, start, in.Now, sources)
	elapsed := in.Now.Sub(start) - timingMergeSpans(untimed)
	if elapsed < 0 {
		elapsed = 0
	}
	limit := timingLimit(in, r, limitKind)
	if elapsed <= limit {
		return candidate{}, false
	}

	var itemID ledger.ItemID
	if it != nil {
		itemID = it.ID
	}
	return candidate{
		candidateKey: ck,
		Project:      in.Project.ID,
		Item:         itemID,
		Tell:         append([]rules.Role(nil), r.Tell...),
		Basis:        "from:" + start.UTC().Format(time.RFC3339Nano),
		Text:         timingText(in, x, r, it, elapsed, limit, targetExcluded),
		Sources:      append([]external.Source(nil), sources...),
		Grace:        false,
	}, true
}

func timingDeductsTargetUnavailable(r rules.Within) bool {
	if timingIsProjectRule(r) {
		return false
	}
	return r.After == string(ledger.EventApproved) || r.After == string(ledger.EventUnboarded)
}

func timingCollectUntimed(in judgeInput, r rules.Within, it *ledger.Item, start, now time.Time, sources []external.Source) ([]timingSpan, bool) {
	var spans []timingSpan
	add := func(from, to time.Time, extend bool) bool {
		end := to
		if extend {
			if end.IsZero() {
				end = now
			} else {
				end = end.Add(in.Interval)
			}
		} else if end.IsZero() {
			end = now
		}
		if from.Before(start) {
			from = start
		}
		if end.After(now) {
			end = now
		}
		if end.After(from) {
			spans = append(spans, timingSpan{from: from, to: end})
			return true
		}
		return false
	}

	if it != nil {
		for _, s := range in.Pendings[it.ID] {
			add(s.From, s.To, false)
		}
		if it.Kind == ledger.KindWorkItem && it.Parent != 0 {
			for _, s := range in.Pendings[it.Parent] {
				add(s.From, s.To, false)
			}
		}
		if timingIsEventName(r.After) {
			if step, ok := timingItemBlockedStep(r, *it); ok {
				for _, s := range in.Blocked[it.ID][step] {
					add(s.From, s.To, false)
				}
			}
			for _, s := range timingUnitStartBlocked(in, r, *it) {
				add(s.from, s.to, false)
			}
			for _, w := range in.ItemWaits[it.ID] {
				if timingWaitPauses(r, w.Kind) {
					add(w.StartedAt, w.EndedAt, false)
				}
			}
		}
	}

	if len(sources) > 0 {
		want := make(map[external.Source]bool, len(sources))
		for _, s := range sources {
			want[s] = true
		}
		for _, o := range in.Outages {
			if want[o.Source] {
				add(o.From, o.To, true)
			}
		}
	}
	for _, g := range in.Gaps {
		add(g.From, g.To, true)
	}
	targetExcluded := false
	if timingDeductsTargetUnavailable(r) {
		for _, s := range in.TargetUnavailable {
			if s.Start.IsZero() {
				continue
			}
			if add(s.Start, s.End, false) {
				targetExcluded = true
			}
		}
	}
	return spans, targetExcluded
}

func timingWaitPauses(r rules.Within, kind string) bool {
	switch kind {
	case ledger.WaitLoad, ledger.WaitConflict, ledger.WaitExternal:
		return timingContains(r.Expect, string(ledger.EventStarted))
	case ledger.WaitAnswer:
		return true
	default:
		return false
	}
}

func timingUnitStartBlocked(in judgeInput, r rules.Within, it ledger.Item) []timingSpan {
	if it.Kind != ledger.KindUnit {
		return nil
	}
	var allowed func(ledger.Event) bool
	switch it.Status {
	case ledger.EventDispatched, ledger.EventReturned:
		if !timingContains(r.Expect, string(ledger.EventStarted)) {
			return nil
		}
		allowed = func(status ledger.Event) bool {
			return status == ledger.EventDispatched || status == ledger.EventReturned
		}
	case ledger.EventStarted:
		if !timingContains(r.Expect, string(ledger.EventSubmitted)) {
			return nil
		}
		allowed = func(status ledger.Event) bool {
			return status == ledger.EventStarted
		}
	default:
		return nil
	}
	var spans []timingSpan
	for _, iv := range unitStartTimeline(in, it.ID) {
		if !iv.Blocked || !allowed(iv.UnitStatus) {
			continue
		}
		spans = append(spans, timingSpan{from: iv.From, to: iv.To})
	}
	return spans
}

// timingItemBlockedStep selects the dependency step whose historical blocked
// spans pause the item's current timing rule. Unit dispatch rules also pause
// on the unit's own start dependency blocks; work items and other kinds keep
// the rule-status selection only.
func timingItemBlockedStep(r rules.Within, it ledger.Item) (ledger.Step, bool) {
	if step, ok := timingBlockedStep(r, it.Status); ok {
		return step, true
	}
	if it.Kind == ledger.KindUnit &&
		(it.Status == ledger.EventCreated || it.Status == ledger.EventReopened) &&
		timingContains(r.Expect, string(ledger.EventDispatched)) {
		return ledger.StepStart, true
	}
	return "", false
}

func timingBlockedStep(r rules.Within, status ledger.Event) (ledger.Step, bool) {
	switch status {
	case ledger.EventApproved, ledger.EventUnboarded:
		return ledger.StepBoard, true
	case ledger.EventCreated, ledger.EventDispatched, ledger.EventReturned, ledger.EventReopened:
		switch {
		case timingContains(r.Expect, string(ledger.EventStarted)):
			return ledger.StepStart, true
		case timingContains(r.Expect, string(ledger.EventBoarded)):
			return ledger.StepBoard, true
		default:
			return "", false
		}
	default:
		return "", false
	}
}

func timingMergeSpans(spans []timingSpan) time.Duration {
	if len(spans) == 0 {
		return 0
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].from.Equal(spans[j].from) {
			return spans[i].to.Before(spans[j].to)
		}
		return spans[i].from.Before(spans[j].from)
	})
	var total time.Duration
	cur := spans[0]
	for _, s := range spans[1:] {
		if !s.from.After(cur.to) {
			if s.to.After(cur.to) {
				cur.to = s.to
			}
			continue
		}
		total += cur.to.Sub(cur.from)
		cur = s
	}
	total += cur.to.Sub(cur.from)
	return total
}

func timingLimit(in judgeInput, r rules.Within, kind ledger.Kind) time.Duration {
	if r.Limit.Times == 0 {
		return r.Limit.Fixed
	}
	var u usual
	if timingIsProjectRule(r) {
		u = in.UsualCI
	} else {
		key := usualKey{
			Kind: kind,
			From: ledger.Event(r.After),
			To:   strings.Join(r.Expect, ","),
		}
		u = in.Usual[key]
	}
	if u.Count < timingMinUsualCount {
		return r.Limit.AtLeast
	}
	limit := time.Duration(float64(u.Median) * r.Limit.Times)
	if limit < r.Limit.AtLeast {
		return r.Limit.AtLeast
	}
	return limit
}

func timingText(in judgeInput, x *judgeIndex, r rules.Within, it *ledger.Item, elapsed, limit time.Duration, targetExcluded bool) string {
	elapsedText := timingFormatDuration(elapsed)
	limitText := timingFormatDuration(limit)
	expectText := timingExpectText(r.Expect)

	if timingIsProjectRule(r) {
		project := "project"
		if in.Project.Name != "" {
			project = "project " + in.Project.Name
		}
		return fmt.Sprintf("%s: %s passed since %s without %s; limit %s",
			project, elapsedText, timingAfterLabel(r.After), expectText, limitText)
	}

	desc := x.describe(it.ID)
	var text string
	if r.After == rules.DependencyWaiting {
		wait := timingWaitTargets(x, in.Blocking[it.ID])
		expectText = timingWaitCondition(in.Blocking[it.ID], expectText)
		text = fmt.Sprintf("%s is waiting for %s; %s passed without %s; limit %s",
			desc, wait, elapsedText, expectText, limitText)
	} else {
		text = fmt.Sprintf("%s: %s passed since %s without %s; limit %s",
			desc, elapsedText, timingAfterLabel(r.After), expectText, limitText)
	}
	if targetExcluded {
		text += timingTargetUnavailableSuffix
	}
	return text
}

func timingWaitCondition(b *ledger.Blocking, fallback string) string {
	if b == nil {
		return fallback
	}
	switch b.Step {
	case ledger.StepStart:
		return timingExpectLabel(rules.DependenciesMet)
	case ledger.StepBoard:
		return timingExpectLabel(rules.BoardDependenciesMet)
	default:
		return fallback
	}
}

func timingAfterLabel(name string) string {
	switch name {
	case rules.DependencyWaiting:
		return "the current step became blocked by dependencies"
	case rules.ChildrenEnded:
		return "all units ended"
	case rules.TargetCIStarted:
		return "the latest CI run on the target branch started"
	case rules.TargetCIFailed:
		return "CI on the target branch failed"
	default:
		return judgeEventMoment(ledger.Event(name))
	}
}

func timingExpectLabel(name string) string {
	switch name {
	case rules.DependenciesMet:
		return "all dependencies blocking start being satisfied"
	case rules.BoardDependenciesMet:
		return "all dependencies blocking boarding being satisfied"
	case rules.ChildrenEnded:
		return "all units of the task having ended"
	case rules.UnitDispatched:
		return "a unit having been dispatched"
	case rules.TargetCIStarted:
		return "the latest CI run on the target branch starting"
	case rules.TargetCIFinished:
		return "the latest CI run on the target branch finishing"
	case rules.TargetCIFailed:
		return "CI on the target branch failing"
	case rules.TargetCIRecovered:
		return "CI on the target branch recovering"
	default:
		return judgeEventMoment(ledger.Event(name))
	}
}

func timingExpectText(names []string) string {
	text := timingNameList(names, timingExpectLabel)
	for _, name := range names {
		switch name {
		case rules.DependenciesMet, rules.BoardDependenciesMet, rules.ChildrenEnded, rules.UnitDispatched,
			rules.TargetCIStarted, rules.TargetCIFinished, rules.TargetCIFailed, rules.TargetCIRecovered:
			return text
		}
	}
	return "reaching " + text
}

func judgeEventMoment(e ledger.Event) string {
	if e == ledger.EventStarted {
		return "start"
	}
	return e.Label()
}

func timingNameList(names []string, label func(string) string) string {
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = label(name)
	}
	return strings.Join(parts, " or ")
}

func timingWaitTargets(x *judgeIndex, b *ledger.Blocking) string {
	if b == nil || len(b.Dependencies) == 0 {
		return "dependencies"
	}
	parts := make([]string, len(b.Dependencies))
	for i, d := range b.Dependencies {
		desc := x.describe(d.On)
		if desc == "" {
			desc = fmt.Sprintf("item %d", d.On)
		}
		parts[i] = fmt.Sprintf("%s to become %s", desc, judgeEventMoment(d.Until))
	}
	return strings.Join(parts, ", ")
}

func timingUnit(count int64, unit string) string {
	if count == 1 {
		return unit
	}
	return unit + "s"
}

func timingFormatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	minutes := int64(d / time.Minute)
	hours := minutes / 60
	rest := minutes % 60
	if hours == 0 {
		return fmt.Sprintf("%d %s", rest, timingUnit(rest, "minute"))
	}
	if rest == 0 {
		return fmt.Sprintf("%d %s", hours, timingUnit(hours, "hour"))
	}
	return fmt.Sprintf("%d %s %d %s", hours, timingUnit(hours, "hour"), rest, timingUnit(rest, "minute"))
}
