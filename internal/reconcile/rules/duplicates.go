package rules

import (
	"fmt"
	"slices"

	"github.com/wangzw/devflow/internal/ledger"
)

// ruleLines holds the file line of each rule in the corresponding Rules list.
type ruleLines struct {
	Within     []int
	Previous   []int
	IssueState []int
	Content    []int
	Waits      []int
	Limits     []int
	Advisories []int
}

type duplicate struct {
	Line    int    // line of the later rule
	Earlier int    // line of the earlier rule
	Message string // English description of the duplication, without line numbers
}

func findDuplicates(r *Rules, lines ruleLines) []duplicate {
	if r == nil {
		return nil
	}
	var duplicates []duplicate
	duplicates = append(duplicates, findWithinDuplicates(r.Within, lines.Within)...)
	duplicates = append(duplicates, findPreviousDuplicates(r.Previous, lines.Previous)...)
	duplicates = append(duplicates, findIssueStateDuplicates(r.IssueState, lines.IssueState)...)
	duplicates = append(duplicates, findContentDuplicates(r.Content, lines.Content)...)
	duplicates = append(duplicates, findWaitDuplicates(r.Waits, lines.Waits)...)
	duplicates = append(duplicates, findLimitDuplicates(r.Limits, lines.Limits)...)
	duplicates = append(duplicates, findAdvisoryDuplicates(r.Advisories, lines.Advisories)...)
	return duplicates
}

func findWithinDuplicates(rs []Within, lines []int) []duplicate {
	var duplicates []duplicate
	for i := range rs {
		for j := 0; j < i; j++ {
			if sameWithin(rs[i], rs[j]) {
				duplicates = append(duplicates, duplicate{
					Line:    lines[i],
					Earlier: lines[j],
					Message: "duplicate within rule: after, kind, expect and tell are all the same",
				})
				break
			}
		}
	}
	return duplicates
}

func sameWithin(a, b Within) bool {
	return a.After == b.After &&
		a.Kind == b.Kind &&
		sameUnordered(a.Expect, b.Expect) &&
		sameUnordered(a.Tell, b.Tell)
}

func sameUnordered[T ~string](a, b []T) bool {
	if len(a) != len(b) {
		return false
	}
	a = slices.Clone(a)
	b = slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func findPreviousDuplicates(rs []Previous, lines []int) []duplicate {
	kinds := make([][]ledger.Kind, len(rs))
	for i := range rs {
		kinds[i] = expandKind(rs[i].Kind, eventKinds(rs[i].Event))
	}
	var duplicates []duplicate
	for i := range rs {
		for j := 0; j < i; j++ {
			if rs[i].Event == rs[j].Event && kindsOverlap(kinds[i], kinds[j]) {
				message := "duplicate previous rule: both rules apply to the same event for the same kind of item"
				if rs[i].SameChange != rs[j].SameChange {
					message = fmt.Sprintf("%s, but their same-change anchors conflict (%s and %s)", message, sameChangeLabel(rs[j].SameChange), sameChangeLabel(rs[i].SameChange))
				}
				duplicates = append(duplicates, duplicate{
					Line:    lines[i],
					Earlier: lines[j],
					Message: message,
				})
				break
			}
		}
	}
	return duplicates
}

func sameChangeLabel(e ledger.Event) string {
	if e == "" {
		return "none"
	}
	return string(e)
}

func findIssueStateDuplicates(rs []IssueState, lines []int) []duplicate {
	kinds := make([][]ledger.Kind, len(rs))
	for i := range rs {
		kinds[i] = issueStateKinds(rs[i])
	}
	var duplicates []duplicate
	for i := range rs {
		for j := 0; j < i; j++ {
			if rs[i].Event == rs[j].Event && kindsOverlap(kinds[i], kinds[j]) {
				duplicates = append(duplicates, duplicate{
					Line:    lines[i],
					Earlier: lines[j],
					Message: "duplicate issue-state rule: both rules apply to the same event for the same kind of item",
				})
				break
			}
		}
	}
	return duplicates
}

func issueStateKinds(s IssueState) []ledger.Kind {
	return expandKind(s.Kind, kindsOfName(s.Event))
}

func expandKind(kind ledger.Kind, applicable []ledger.Kind) []ledger.Kind {
	if kind == "" {
		return applicable
	}
	if slices.Contains(applicable, kind) {
		return []ledger.Kind{kind}
	}
	return nil
}

func kindsOverlap(a, b []ledger.Kind) bool {
	for _, kind := range a {
		if slices.Contains(b, kind) {
			return true
		}
	}
	return false
}

func findContentDuplicates(rs []Content, lines []int) []duplicate {
	var duplicates []duplicate
	for i := range rs {
		for j := 0; j < i; j++ {
			if rs[i].Event == rs[j].Event && rs[i].Kind == rs[j].Kind {
				duplicates = append(duplicates, duplicate{
					Line:    lines[i],
					Earlier: lines[j],
					Message: "duplicate content rule: both rules apply to the same event for the same kind of item",
				})
				break
			}
		}
	}
	return duplicates
}

func findWaitDuplicates(rs []Wait, lines []int) []duplicate {
	var duplicates []duplicate
	for i := range rs {
		for j := 0; j < i; j++ {
			if rs[i].Kind == rs[j].Kind {
				duplicates = append(duplicates, duplicate{
					Line:    lines[i],
					Earlier: lines[j],
					Message: "duplicate waits rule: both rules have the same wait kind",
				})
				break
			}
		}
	}
	return duplicates
}

func findLimitDuplicates(rs []SizeLimit, lines []int) []duplicate {
	var duplicates []duplicate
	for i := range rs {
		if !isSizeLimitName(rs[i].Limit) {
			continue
		}
		for j := 0; j < i; j++ {
			if rs[j].Limit == rs[i].Limit {
				duplicates = append(duplicates, duplicate{
					Line:    lines[i],
					Earlier: lines[j],
					Message: "duplicate limits rule: both rules have the same limit name",
				})
				break
			}
		}
	}
	return duplicates
}

func findAdvisoryDuplicates(rs []Advisory, lines []int) []duplicate {
	var duplicates []duplicate
	for i := range rs {
		if !isAdvisoryCheckName(rs[i].Check) {
			continue
		}
		for j := 0; j < i; j++ {
			if rs[j].Check == rs[i].Check {
				duplicates = append(duplicates, duplicate{
					Line:    lines[i],
					Earlier: lines[j],
					Message: "duplicate advisories rule: both rules have the same check name",
				})
				break
			}
		}
	}
	return duplicates
}
