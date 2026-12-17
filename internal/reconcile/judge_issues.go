package reconcile

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

var issueJudgeKinds = []Kind{
	KindIssueUnrecorded,
	KindIssueClosedEarly,
	KindIssueLeftOpen,
	KindIssueStateMismatch,
	KindIssueReopened,
}

func judgeIssues(in judgeInput, x *judgeIndex) judgement {
	var j judgement
	if !x.readable(external.SourceGitHub) {
		for _, k := range issueJudgeKinds {
			j.Frozen = append(j.Frozen, candidateKey{Kind: k})
		}
		return j
	}

	issues := make(map[int]external.Issue, len(in.Facts.Issues))
	for _, issue := range in.Facts.Issues {
		if issue.Number > 0 {
			issues[issue.Number] = issue
		}
	}

	items := append([]ledger.Item(nil), in.Items...)
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	recorded := make(map[int]bool, len(items))
	for _, it := range items {
		if it.Issue > 0 {
			recorded[it.Issue] = true
		}
	}

	for _, it := range items {
		if it.Issue == 0 {
			continue
		}
		issue, ok := issues[it.Issue]
		if !ok {
			continue
		}
		j.Found = append(j.Found, issueJudgeItemCandidates(in, x, it, issue)...)
	}

	numbers := make([]int, 0, len(issues))
	for n := range issues {
		numbers = append(numbers, n)
	}
	sort.Ints(numbers)
	for _, n := range numbers {
		issue := issues[n]
		if !issue.Open || recorded[n] {
			continue
		}
		j.Found = append(j.Found, candidate{
			candidateKey: candidateKey{Kind: KindIssueUnrecorded, Key: fmt.Sprintf("issue/%d", n)},
			Project:      in.Project.ID,
			Tell:         []rules.Role{rules.RoleOwner},
			Basis:        "reopened:" + judgeBasisTime(issue.ReopenedAt),
			Text:         fmt.Sprintf("issue %s#%d (%s) is open and has no recorded item", in.Project.Name, n, issue.Title),
			Sources:      []external.Source{external.SourceGitHub},
			Grace:        true,
		})
	}

	if in.Rules == nil {
		j.Frozen = append(j.Frozen, candidateKey{Kind: KindIssueStateMismatch})
	}

	sortJudgement(&j)
	return j
}

func issueJudgeItemCandidates(in judgeInput, x *judgeIndex, it ledger.Item, issue external.Issue) []candidate {
	basis := issueJudgeItemBasis(x, it.ID, issue)
	describe := x.describe(it.ID)
	status := it.Status.Label()
	makeCandidate := func(kind Kind, key string, tell []rules.Role, text string) candidate {
		return candidate{
			candidateKey: candidateKey{Kind: kind, Key: key},
			Project:      in.Project.ID,
			Item:         it.ID,
			Tell:         tell,
			Basis:        basis,
			Text:         text,
			Sources:      []external.Source{external.SourceGitHub},
			Grace:        true,
		}
	}

	if !it.Ended {
		if !issue.Open {
			return []candidate{makeCandidate(
				KindIssueClosedEarly,
				fmt.Sprintf("item/%d", it.ID),
				[]rules.Role{rules.RoleOwner},
				fmt.Sprintf("%s has current status %s and its issue is closed", describe, status),
			)}
		}
		if in.Rules == nil {
			return nil
		}
		rule, ok := issueJudgeStateRule(in.Rules.IssueState, it, issueJudgeUnitDispatched(x, it.ID))
		if !ok {
			return nil
		}
		labels := issueJudgeStatusLabels(issue.StateLabels, in.Rules.StatusLabels)
		if issueJudgeStatesAllowed(labels, rule.States) {
			return nil
		}
		return []candidate{makeCandidate(
			KindIssueStateMismatch,
			fmt.Sprintf("item/%d/%s", it.ID, rule.Event),
			[]rules.Role{rule.By},
			fmt.Sprintf("%s has current status %s, %s; rules allow %s",
				describe, status, issueJudgeStatusText(labels), issueJudgeAllowedStatesText(rule.States)),
		)}
	}

	if !issue.Open {
		return nil
	}
	reference := issueJudgeReferenceTime(x, it)
	if !issue.ReopenedAt.IsZero() && issue.ReopenedAt.After(reference) {
		return []candidate{makeCandidate(
			KindIssueReopened,
			fmt.Sprintf("item/%d", it.ID),
			[]rules.Role{rules.RoleOwner},
			fmt.Sprintf("%s has current status %s; its issue was closed and reopened, most recently reopened at %s",
				describe, status, clock.Local(issue.ReopenedAt).Format(time.RFC3339)),
		)}
	}
	return []candidate{makeCandidate(
		KindIssueLeftOpen,
		fmt.Sprintf("item/%d", it.ID),
		issueJudgeLeftOpenTell(it),
		fmt.Sprintf("%s has current status %s and its issue is still open", describe, status),
	)}
}

func issueJudgeItemBasis(x *judgeIndex, id ledger.ItemID, issue external.Issue) string {
	return fmt.Sprintf("event:%d;reopened:%s", x.lastEvent(id), judgeBasisTime(issue.ReopenedAt))
}

func issueJudgeReferenceTime(x *judgeIndex, it ledger.Item) time.Time {
	switch it.Kind {
	case ledger.KindUnit:
		if it.Status == ledger.EventLanded || it.Status == ledger.EventCompleted {
			if at, ok := issueJudgePreviousStatusAt(x, it.ID); ok {
				return at
			}
		}
	case ledger.KindTask:
		if it.Status == ledger.EventCompleted {
			ref, ok := x.unitsEndedAt(it.ID)
			if !ok {
				ref, ok = issueJudgeLatestStartAt(x.in.Events[it.ID])
				if !ok {
					return it.EndedAt
				}
			}
			if !it.EndedAt.IsZero() && ref.After(it.EndedAt) {
				ref = it.EndedAt
			}
			return ref
		}
	}
	return it.EndedAt
}

func issueJudgePreviousStatusAt(x *judgeIndex, id ledger.ItemID) (time.Time, bool) {
	events := x.in.Events[id]
	ending := -1
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].ChangesStatus {
			ending = i
			break
		}
	}
	if ending < 0 {
		return time.Time{}, false
	}
	for i := ending - 1; i >= 0; i-- {
		if !events[i].ChangesStatus || events[i].Backfilled {
			continue
		}
		return events[i].At, true
	}
	return time.Time{}, false
}

func issueJudgeLatestStartAt(events []ledger.EventRecord) (time.Time, bool) {
	var at time.Time
	found := false
	for _, e := range events {
		if e.Event == ledger.EventCreated || e.Event == ledger.EventReopened {
			at = e.At
			found = true
		}
	}
	return at, found
}

func issueJudgeUnitDispatched(x *judgeIndex, taskID ledger.ItemID) bool {
	task, ok := x.item(taskID)
	if !ok || task.Kind != ledger.KindTask {
		return false
	}
	events := x.in.Events[taskID]
	anchor := -1
	for i, e := range events {
		if e.Event == ledger.EventCreated || e.Event == ledger.EventReopened {
			anchor = i
		}
	}
	if anchor < 0 {
		return false
	}
	boundary := events[anchor].ID
	for _, e := range events[anchor+1:] {
		if e.ID < boundary {
			boundary = e.ID
		}
	}
	for _, child := range x.children(taskID) {
		if child.Kind != ledger.KindUnit {
			continue
		}
		for _, e := range x.in.Events[child.ID] {
			if e.Event == ledger.EventDispatched && e.ID > boundary {
				return true
			}
		}
	}
	return false
}

func issueJudgeStateRule(rs []rules.IssueState, it ledger.Item, unitDispatched bool) (rules.IssueState, bool) {
	if it.Kind == ledger.KindTask && unitDispatched {
		for _, r := range rs {
			if r.Event == rules.UnitDispatched && issueJudgeRuleApplies(r, it.Kind) {
				return r, true
			}
		}
	}
	for _, r := range rs {
		if r.Event == string(it.Status) && issueJudgeRuleApplies(r, it.Kind) {
			return r, true
		}
	}
	return rules.IssueState{}, false
}

func issueJudgeRuleApplies(r rules.IssueState, kind ledger.Kind) bool {
	if r.Event == rules.UnitDispatched {
		if kind != ledger.KindTask {
			return false
		}
	} else if !ledger.Event(r.Event).AppliesTo(kind) {
		return false
	}
	return r.Kind == "" || r.Kind == kind
}

func issueJudgeLeftOpenTell(it ledger.Item) []rules.Role {
	if it.Kind == ledger.KindUnit && (it.Status == ledger.EventLanded || it.Status == ledger.EventCompleted) {
		return []rules.Role{rules.RoleAssignee}
	}
	return []rules.Role{rules.RoleOwner}
}

func issueJudgeStatusLabels(labels, statusLabels []string) []string {
	status := make(map[string]bool, len(statusLabels))
	for _, s := range statusLabels {
		status[strings.ToLower(s)] = true
	}
	seen := make(map[string]bool, len(labels))
	var out []string
	for _, l := range labels {
		low := strings.ToLower(l)
		if status[low] && !seen[low] {
			seen[low] = true
			out = append(out, l)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i]), strings.ToLower(out[j])
		if li != lj {
			return li < lj
		}
		return out[i] < out[j]
	})
	return out
}

func issueJudgeStatesAllowed(labels, states []string) bool {
	switch len(labels) {
	case 0:
		for _, s := range states {
			if strings.EqualFold(s, rules.StateNone) {
				return true
			}
		}
		return false
	case 1:
		for _, s := range states {
			if strings.EqualFold(s, labels[0]) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func issueJudgeStatusText(labels []string) string {
	if len(labels) == 0 {
		return "the issue has no state labels"
	}
	return "issue state labels are " + strings.Join(labels, ", ")
}

func issueJudgeAllowedStatesText(states []string) string {
	parts := make([]string, len(states))
	for i, s := range states {
		if strings.EqualFold(s, rules.StateNone) {
			parts[i] = "no state labels"
		} else {
			parts[i] = s
		}
	}
	return strings.Join(parts, ", ")
}
