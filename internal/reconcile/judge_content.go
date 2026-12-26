package reconcile

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

const contentBasisSeparator = ";"

type contentFindingStatus int

const (
	contentSatisfied contentFindingStatus = iota
	contentMissing
	contentMismatched
)

type contentFinding struct {
	Item    ledger.ItemID
	Event   ledger.EventID
	EventAt time.Time
	Status  contentFindingStatus
	Basis   []string
	Tell    []rules.Role
	Text    string
}

type contentCheckInput struct {
	Items          []ledger.Item
	Events         map[ledger.ItemID][]ledger.EventRecord
	Sizes          map[ledger.EventID]ledger.Size
	Content        []rules.Content
	Baseline       ledger.EventID
	Scope          map[ledger.ItemID]bool
	Describe       func(ledger.ItemID) string
	WorkItemCounts map[ledger.ItemID]int // precomputed non-withdrawn counts by unit ID
}

func judgeContent(in judgeInput) judgement {
	if in.Rules == nil {
		return judgement{Frozen: []candidateKey{{Kind: KindContentIncorrect}}}
	}
	if in.Rules.Content == nil {
		return judgement{}
	}

	describe := contentDescriber(in)
	scope := make(map[ledger.ItemID]bool, len(in.Items))
	for _, it := range in.Items {
		if it.Ended && !in.Recheck[it.ID] {
			continue
		}
		scope[it.ID] = true
	}
	findings := judgeContentFindings(contentCheckInput{
		Items:    in.Items,
		Events:   in.Events,
		Sizes:    in.Sizes,
		Content:  in.Rules.Content,
		Baseline: in.ContentBaseline,
		Scope:    scope,
		Describe: describe,
	})
	return judgement{Found: contentCandidates(in, findings, describe)}
}

func contentDescriber(in judgeInput) func(ledger.ItemID) string {
	x := &judgeIndex{
		in:     in,
		items:  make(map[ledger.ItemID]ledger.Item, len(in.Items)),
		others: in.Others,
	}
	for _, it := range in.Items {
		x.items[it.ID] = it
	}
	return x.describe
}

func judgeContentFindings(in contentCheckInput) []contentFinding {
	if len(in.Items) == 0 {
		return nil
	}
	items := make(map[ledger.ItemID]ledger.Item, len(in.Items))
	workItems := in.WorkItemCounts
	if workItems == nil {
		workItems = make(map[ledger.ItemID]int)
		for _, it := range in.Items {
			if it.Kind == ledger.KindWorkItem && it.Parent != 0 && it.Status != ledger.EventWithdrawn {
				workItems[it.Parent]++
			}
		}
	}
	for _, it := range in.Items {
		items[it.ID] = it
	}
	check := func(item ledger.ItemID, event ledger.EventID) bool {
		if in.Scope != nil && !in.Scope[item] {
			return false
		}
		return event > in.Baseline
	}

	var out []contentFinding
	for _, it := range in.Items {
		if in.Scope != nil && !in.Scope[it.ID] {
			continue
		}
		evs := in.Events[it.ID]
		out = append(out, contentMissingFindings(it, evs, in.Content, check)...)
		out = append(out, contentReturnCountFindings(it, evs, check)...)
		out = append(out, contentWorkItemCountFindings(it, evs, workItems[it.ID], check)...)
		out = append(out, contentEarlyBaseFindings(it, evs, in.Sizes, items, in.Describe, check)...)
		out = append(out, contentLateBaseFindings(it, evs, in.Sizes, check)...)
		out = append(out, contentOccurredTimeFindings(it, evs, check)...)
	}
	return out
}

func contentMissingFindings(it ledger.Item, evs []ledger.EventRecord, contentRules []rules.Content, check func(ledger.ItemID, ledger.EventID) bool) []contentFinding {
	var out []contentFinding
	for idx, e := range evs {
		if e.By == 0 || !e.Event.AppliesTo(it.Kind) {
			continue
		}
		if !check(it.ID, e.ID) {
			continue
		}
		for _, req := range ContentRequirements(e.Event, it.Kind, contentRules) {
			if ContentRequirementExempt(e, evs, idx, req.Name) {
				continue
			}
			f := contentFinding{
				Item:    it.ID,
				Event:   e.ID,
				EventAt: e.At,
				Status:  contentSatisfied,
			}
			if !ContentRequirementMet(e, req.Name) {
				f.Status = contentMissing
				f.Basis = []string{"missing:" + req.Name}
				f.Tell = req.Tell
				f.Text = fmt.Sprintf("%s %d is missing %s", contentEventNoun(e.Event), e.ID, req.Name)
			}
			out = append(out, f)
		}
	}
	return out
}

// ContentRequirement names a required content field and the roles to tell when it is missing.
type ContentRequirement struct {
	Name string
	Tell []rules.Role
}

// ContentRequirements returns the content requirements for an event and item kind in rule order, merging roles for repeated requirement names.
func ContentRequirements(event ledger.Event, kind ledger.Kind, rs []rules.Content) []ContentRequirement {
	var out []ContentRequirement
	index := make(map[string]int)
	for _, r := range rs {
		if r.Event != event || (r.Kind != "" && r.Kind != kind) || !event.AppliesTo(kind) {
			continue
		}
		for _, name := range r.Require {
			if i, ok := index[name]; ok {
				out[i].Tell = contentAddRoles(out[i].Tell, r.Tell)
				continue
			}
			index[name] = len(out)
			out = append(out, ContentRequirement{Name: name, Tell: contentAddRoles(nil, r.Tell)})
		}
	}
	return out
}

// ContentRequirementExempt reports whether the event at events[idx] is exempt from reporting requirement name; events is the item's active events in order.
func ContentRequirementExempt(e ledger.EventRecord, evs []ledger.EventRecord, idx int, name string) bool {
	if name == "base" && e.Commit == "" {
		return true
	}
	if e.Event == ledger.EventDispatched && strings.HasPrefix(name, "plan-") {
		return contentPlanReported(evs, idx, name)
	}
	return false
}

func contentPlanReported(evs []ledger.EventRecord, idx int, name string) bool {
	for i := idx - 1; i >= 0; i-- {
		e := evs[i]
		if e.Event == ledger.EventCreated || e.Event == ledger.EventReopened {
			return false
		}
		if e.Event != ledger.EventDispatched && e.Event != ledger.EventReplanned {
			continue
		}
		if _, ok := e.Metrics[name]; ok {
			return true
		}
	}
	return false
}

// ContentRequirementMet reports whether an event reports requirement name.
func ContentRequirementMet(e ledger.EventRecord, name string) bool {
	switch name {
	case "reason":
		if e.Reason != "" {
			return true
		}
		switch e.Event {
		case ledger.EventReturned, ledger.EventUnboarded, ledger.EventWithdrawn, ledger.EventReopened:
			return e.Note != ""
		}
		return false
	case "causes":
		return len(e.Causes) > 0
	case "base":
		return e.Base != ""
	default:
		_, ok := e.Metrics[name]
		return ok
	}
}

func contentReturnCountFindings(it ledger.Item, evs []ledger.EventRecord, check func(ledger.ItemID, ledger.EventID) bool) []contentFinding {
	if it.Kind != ledger.KindUnit {
		return nil
	}
	var out []contentFinding
	for i, ret := range evs {
		if ret.Event != ledger.EventReturned {
			continue
		}
		returned, ok := ret.Metrics["returned-items"]
		if !ok {
			continue
		}
		limit := len(evs)
		for j := i + 1; j < len(evs); j++ {
			if evs[j].Event == ledger.EventReturned {
				limit = j
				break
			}
		}
		subIdx := -1
		for j := i + 1; j < limit; j++ {
			if evs[j].Event == ledger.EventSubmitted {
				subIdx = j
			}
		}
		if subIdx < 0 {
			continue
		}
		sub := evs[subIdx]
		if !check(it.ID, sub.ID) {
			continue
		}
		f := contentFinding{
			Item:    it.ID,
			Event:   sub.ID,
			EventAt: sub.At,
			Status:  contentSatisfied,
		}
		handled, reported := sub.Metrics["handled-items"]
		switch {
		case !reported:
			f.Status = contentMissing
			f.Basis = []string{fmt.Sprintf("return:%d:missing", ret.ID)}
			f.Tell = []rules.Role{rules.RoleOwner, rules.RoleAssignee}
			f.Text = fmt.Sprintf("submission %d reported no handled-items, return %d reported %s",
				sub.ID, ret.ID, contentNumber(returned))
		case handled != returned:
			f.Status = contentMismatched
			f.Basis = []string{fmt.Sprintf("return:%d:mismatch", ret.ID)}
			f.Tell = []rules.Role{rules.RoleOwner, rules.RoleAssignee}
			f.Text = fmt.Sprintf("submission %d handled %s, return %d reported %s",
				sub.ID, contentItems(handled), ret.ID, contentNumber(returned))
		}
		out = append(out, f)
	}
	return out
}

func contentWorkItemCountFindings(it ledger.Item, evs []ledger.EventRecord, current int, check func(ledger.ItemID, ledger.EventID) bool) []contentFinding {
	if it.Kind != ledger.KindUnit || it.Ended {
		return nil
	}
	idx := -1
	for i, e := range evs {
		if _, ok := e.Metrics["plan-declared-items"]; ok {
			idx = i
		}
	}
	if idx < 0 {
		return nil
	}
	e := evs[idx]
	if !check(it.ID, e.ID) {
		return nil
	}
	declared := e.Metrics["plan-declared-items"]
	f := contentFinding{
		Item:    it.ID,
		Event:   e.ID,
		EventAt: e.At,
		Status:  contentSatisfied,
	}
	if declared != float64(current) {
		f.Status = contentMismatched
		f.Basis = []string{"work-items"}
		f.Tell = []rules.Role{rules.RoleOwner}
		f.Text = fmt.Sprintf("%s %d declared %s, the unit has %s",
			contentEventNoun(e.Event), e.ID, contentWorkItems(declared), contentWorkItems(float64(current)))
	}
	return []contentFinding{f}
}

func contentEarlyBaseFindings(it ledger.Item, evs []ledger.EventRecord, sizes map[ledger.EventID]ledger.Size, items map[ledger.ItemID]ledger.Item, describe func(ledger.ItemID) string, check func(ledger.ItemID, ledger.EventID) bool) []contentFinding {
	if it.Kind != ledger.KindUnit {
		return nil
	}
	var out []contentFinding
	for _, e := range evs {
		if e.Event != ledger.EventSubmitted {
			continue
		}
		size, ok := sizes[e.ID]
		if !ok || size.State != ledger.SizeReady {
			continue
		}
		if !check(it.ID, e.ID) {
			continue
		}
		f := contentFinding{
			Item:    it.ID,
			Event:   e.ID,
			EventAt: e.At,
			Status:  contentSatisfied,
		}
		if size.ForeignItem != 0 {
			f.Status = contentMismatched
			f.Basis = []string{fmt.Sprintf("base-early:%d", size.ForeignItem)}
			f.Tell = []rules.Role{rules.RoleAssignee}
			f.Text = fmt.Sprintf("submission %d base contains commits from %s",
				e.ID, contentItemDescription(items, describe, size.ForeignItem))
		}
		out = append(out, f)
	}
	return out
}

func contentLateBaseFindings(it ledger.Item, evs []ledger.EventRecord, sizes map[ledger.EventID]ledger.Size, check func(ledger.ItemID, ledger.EventID) bool) []contentFinding {
	landIdx, round := contentLandingRound(it, evs)
	if len(round) == 0 {
		return nil
	}
	sub, land := evs[round[len(round)-1]], evs[landIdx]
	landSize, landOK := sizes[land.ID]
	if !landOK || landSize.State != ledger.SizeReady {
		return nil
	}
	subLines, ready := 0, 0
	for _, idx := range round {
		if evs[idx].Commit == "" {
			continue
		}
		size, ok := sizes[evs[idx].ID]
		if !ok || size.State != ledger.SizeReady {
			return nil
		}
		subLines += size.Code.Added + size.Code.Deleted
		ready++
	}
	if ready == 0 {
		return nil
	}
	if !check(it.ID, sub.ID) {
		return nil
	}
	landLines := landSize.Code.Added + landSize.Code.Deleted
	f := contentFinding{
		Item:    it.ID,
		Event:   sub.ID,
		EventAt: sub.At,
		Status:  contentSatisfied,
	}
	if contentSizeDoubled(subLines, landLines) && (ready == 1 || landLines > subLines) {
		f.Status = contentMismatched
		f.Basis = []string{"base-late"}
		f.Tell = []rules.Role{rules.RoleAssignee}
		if len(round) == 1 {
			f.Text = fmt.Sprintf("submission %d changed %s, landing %d changed %s",
				sub.ID, contentCodeLines(subLines), land.ID, contentCodeLines(landLines))
		} else {
			ids := make([]string, 0, len(round))
			for _, idx := range round {
				ids = append(ids, strconv.FormatInt(int64(evs[idx].ID), 10))
			}
			f.Text = fmt.Sprintf("submissions %s changed %s in total, landing %d changed %s",
				strings.Join(ids, ", "), contentCodeLines(subLines), land.ID, contentCodeLines(landLines))
		}
	}
	return []contentFinding{f}
}

func contentLandingRound(it ledger.Item, evs []ledger.EventRecord) (int, []int) {
	if it.Kind != ledger.KindUnit || it.Status != ledger.EventLanded {
		return -1, nil
	}
	landIdx := -1
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Event == ledger.EventLanded {
			landIdx = i
			break
		}
	}
	start := landIdx - 1
	for start >= 0 && evs[start].Event != ledger.EventReopened {
		start--
	}
	var round []int
	for i := start + 1; i < landIdx; i++ {
		if evs[i].Event == ledger.EventSubmitted {
			round = append(round, i)
		}
	}
	return landIdx, round
}

func contentSizeDoubled(a, b int) bool {
	hi, lo := int64(a), int64(b)
	if lo > hi {
		hi, lo = lo, hi
	}
	if lo < 0 || hi < 0 {
		return false
	}
	doubled := lo == 0 || hi/lo >= 2
	return doubled && hi-lo > 100
}

func contentOccurredTimeFindings(it ledger.Item, evs []ledger.EventRecord, check func(ledger.ItemID, ledger.EventID) bool) []contentFinding {
	var out []contentFinding
	for i, e := range evs {
		if e.OccurredAt.IsZero() {
			continue
		}
		prevIdx := contentAdjacent(evs, i, -1)
		nextIdx := contentAdjacent(evs, i, 1)
		hasCommit := !e.CommitAt.IsZero()
		if prevIdx < 0 && nextIdx < 0 && !hasCommit {
			continue
		}
		if !check(it.ID, e.ID) {
			continue
		}
		f := contentFinding{
			Item:    it.ID,
			Event:   e.ID,
			EventAt: e.At,
			Status:  contentSatisfied,
		}
		var basis, clauses []string
		if prevIdx >= 0 {
			prev := evs[prevIdx]
			prevAt := contentEffectiveTime(prev)
			if e.OccurredAt.Before(prevAt) {
				basis = append(basis, fmt.Sprintf("occurred-before-event:%d", prev.ID))
				clauses = append(clauses, fmt.Sprintf("%s %d occurred at %s, earlier than previous %s %d at %s",
					contentEventNoun(e.Event), e.ID, contentTimeText(e.OccurredAt),
					contentEventNoun(prev.Event), prev.ID, contentTimeText(prevAt)))
			}
		}
		if nextIdx >= 0 {
			next := evs[nextIdx]
			nextAt := contentEffectiveTime(next)
			if e.OccurredAt.After(nextAt) {
				basis = append(basis, fmt.Sprintf("occurred-after-event:%d", next.ID))
				clauses = append(clauses, fmt.Sprintf("%s %d occurred at %s, later than next %s %d at %s",
					contentEventNoun(e.Event), e.ID, contentTimeText(e.OccurredAt),
					contentEventNoun(next.Event), next.ID, contentTimeText(nextAt)))
			}
		}
		if hasCommit && e.OccurredAt.Before(e.CommitAt) {
			basis = append(basis, "occurred-before-commit")
			clauses = append(clauses, contentCommitTimeClause(e))
		}
		if len(basis) > 0 {
			f.Status = contentMismatched
			f.Basis = basis
			f.Tell = []rules.Role{rules.RoleOwner, rules.RoleAssignee}
			f.Text = strings.Join(clauses, "; ")
		}
		out = append(out, f)
	}
	return out
}

func contentAdjacent(evs []ledger.EventRecord, idx, step int) int {
	for j := idx + step; j >= 0 && j < len(evs); j += step {
		e := evs[j]
		if e.Backfilled && e.OccurredAt.IsZero() {
			continue
		}
		return j
	}
	return -1
}

func contentEffectiveTime(e ledger.EventRecord) time.Time {
	if !e.OccurredAt.IsZero() {
		return e.OccurredAt
	}
	return e.At
}

func contentCommitTimeClause(e ledger.EventRecord) string {
	commit := judgeOrderShortCommit(e.Commit)
	if commit != "" {
		return fmt.Sprintf("%s %d occurred at %s, earlier than commit %s at %s",
			contentEventNoun(e.Event), e.ID, contentTimeText(e.OccurredAt), commit, contentTimeText(e.CommitAt))
	}
	return fmt.Sprintf("%s %d occurred at %s, earlier than commit time at %s",
		contentEventNoun(e.Event), e.ID, contentTimeText(e.OccurredAt), contentTimeText(e.CommitAt))
}

func contentCandidates(in judgeInput, findings []contentFinding, describe func(ledger.ItemID) string) []candidate {
	type group struct {
		item  ledger.ItemID
		basis []string
		tell  []rules.Role
		text  []string
	}
	groups := make(map[ledger.EventID]*group)
	var ids []ledger.EventID
	for _, f := range findings {
		if f.Status == contentSatisfied {
			continue
		}
		g, ok := groups[f.Event]
		if !ok {
			g = &group{item: f.Item}
			groups[f.Event] = g
			ids = append(ids, f.Event)
		}
		g.basis = append(g.basis, f.Basis...)
		g.tell = contentAddRoles(g.tell, f.Tell)
		if f.Text != "" {
			g.text = append(g.text, f.Text)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]candidate, 0, len(ids))
	for _, id := range ids {
		g := groups[id]
		desc := describe(g.item)
		if desc == "" {
			desc = fmt.Sprintf("item %d", g.item)
		}
		text := desc
		if len(g.text) > 0 {
			text += ": " + strings.Join(g.text, "; ")
		}
		out = append(out, candidate{
			candidateKey: candidateKey{
				Kind: KindContentIncorrect,
				Key:  fmt.Sprintf("event/%d", id),
			},
			Project: in.Project.ID,
			Item:    g.item,
			Tell:    g.tell,
			Basis:   contentBasisString(g.basis),
			Text:    text,
			Grace:   true,
		})
	}
	return out
}

func contentBasisString(ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	sorted := append([]string(nil), ids...)
	sort.Strings(sorted)
	out := sorted[:1]
	for _, id := range sorted[1:] {
		if id != out[len(out)-1] {
			out = append(out, id)
		}
	}
	return strings.Join(out, contentBasisSeparator)
}

func contentAddRoles(dst []rules.Role, src []rules.Role) []rules.Role {
	for _, role := range src {
		seen := false
		for _, existing := range dst {
			if existing == role {
				seen = true
				break
			}
		}
		if !seen {
			dst = append(dst, role)
		}
	}
	return dst
}

func contentItemDescription(items map[ledger.ItemID]ledger.Item, describe func(ledger.ItemID) string, id ledger.ItemID) string {
	if describe != nil {
		if text := describe(id); text != "" {
			return text
		}
	}
	if it, ok := items[id]; ok {
		if it.Issue != 0 {
			return itemIssueDescription(it.Kind.Label(), fmt.Sprintf("#%d", it.Issue), it.Title)
		}
		return fmt.Sprintf("%s %d (%s)", it.Kind.Label(), it.ID, it.Title)
	}
	return fmt.Sprintf("unit %d", id)
}

func contentEventNoun(e ledger.Event) string {
	switch e {
	case ledger.EventCreated:
		return "creation"
	case ledger.EventDispatched:
		return "dispatch"
	case ledger.EventReplanned:
		return "replan"
	case ledger.EventStarted:
		return "start"
	case ledger.EventSubmitted:
		return "submission"
	case ledger.EventReturned:
		return "return"
	case ledger.EventApproved:
		return "approval"
	case ledger.EventBoarded:
		return "boarding"
	case ledger.EventUnboarded:
		return "unboarding"
	case ledger.EventLanded:
		return "landing"
	case ledger.EventCompleted:
		return "completion"
	case ledger.EventWithdrawn:
		return "withdrawal"
	case ledger.EventReopened:
		return "reopening"
	default:
		return string(e)
	}
}

func contentNumber(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

func contentItems(value float64) string {
	if value == 1 {
		return "1 item"
	}
	return contentNumber(value) + " items"
}

func contentWorkItems(value float64) string {
	if value == 1 {
		return "1 work item"
	}
	return contentNumber(value) + " work items"
}

func contentCodeLines(lines int) string {
	if lines == 1 {
		return "1 code line"
	}
	return fmt.Sprintf("%d code lines", lines)
}

func contentTimeText(t time.Time) string {
	return clock.Local(t).Format(time.RFC3339)
}
