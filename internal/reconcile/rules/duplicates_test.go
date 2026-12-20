package rules

import (
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
)

// TestDuplicates checks that duplicate within, previous, issue-state, content,
// waits and limits rules are reported on the later rule's line and name the
// earlier rule's line.
func TestDuplicates(t *testing.T) {
	t.Parallel()

	const (
		withinMessage     = "duplicate within rule: after, kind, expect and tell are all the same"
		previousMessage   = "duplicate previous rule: both rules apply to the same event for the same kind of item"
		issueStateMessage = "duplicate issue-state rule: both rules apply to the same event for the same kind of item"
		contentMessage    = "duplicate content rule: both rules apply to the same event for the same kind of item"
		waitsMessage      = "duplicate waits rule: both rules have the same wait kind"
		limitsMessage     = "duplicate limits rule: both rules have the same limit name"
	)

	tests := []struct {
		name  string
		rules *Rules
		lines ruleLines
		want  []duplicate
	}{
		{
			name: "within identical rules",
			rules: &Rules{Within: []Within{
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"started"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleAssignee}},
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"started"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleAssignee}},
			}},
			lines: ruleLines{Within: []int{11, 16}},
			want:  []duplicate{{Line: 16, Earlier: 11, Message: withinMessage}},
		},
		{
			name: "within three matching rules name the first",
			rules: &Rules{Within: []Within{
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"started"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleAssignee}},
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"started"}, Limit: Limit{Fixed: time.Hour}, Tell: []Role{RoleAssignee}},
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"started"}, Limit: Limit{Times: 2, AtLeast: time.Hour}, Tell: []Role{RoleAssignee}},
			}},
			lines: ruleLines{Within: []int{11, 16, 21}},
			want: []duplicate{
				{Line: 16, Earlier: 11, Message: withinMessage},
				{Line: 21, Earlier: 11, Message: withinMessage},
			},
		},
		{
			name: "within expect in a different order",
			rules: &Rules{Within: []Within{
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"started", "submitted"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleAssignee}},
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"submitted", "started"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleAssignee}},
			}},
			lines: ruleLines{Within: []int{11, 16}},
			want:  []duplicate{{Line: 16, Earlier: 11, Message: withinMessage}},
		},
		{
			name: "within tell in a different order",
			rules: &Rules{Within: []Within{
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"started"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleOwner, RoleAssignee}},
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"started"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleAssignee, RoleOwner}},
			}},
			lines: ruleLines{Within: []int{11, 16}},
			want:  []duplicate{{Line: 16, Earlier: 11, Message: withinMessage}},
		},
		{
			name: "within differing only in limit",
			rules: &Rules{Within: []Within{
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"started"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleAssignee}},
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"started"}, Limit: Limit{Times: 2, AtLeast: time.Hour}, Tell: []Role{RoleAssignee}},
			}},
			lines: ruleLines{Within: []int{11, 16}},
			want:  []duplicate{{Line: 16, Earlier: 11, Message: withinMessage}},
		},
		{
			name: "within differing only in tell",
			rules: &Rules{Within: []Within{
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"started"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleAssignee}},
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"started"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleOwner}},
			}},
			lines: ruleLines{Within: []int{11, 16}},
			want:  nil,
		},
		{
			name: "within differing only in written kind",
			rules: &Rules{Within: []Within{
				{After: "dispatched", Expect: []string{"started"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleAssignee}},
				{After: "dispatched", Kind: ledger.KindUnit, Expect: []string{"started"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleAssignee}},
			}},
			lines: ruleLines{Within: []int{11, 16}},
			want:  nil,
		},
		{
			name: "within differing in expect",
			rules: &Rules{Within: []Within{
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"started"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleAssignee}},
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"submitted"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleAssignee}},
			}},
			lines: ruleLines{Within: []int{11, 16}},
			want:  nil,
		},
		{
			name: "within differing in after",
			rules: &Rules{Within: []Within{
				{After: "returned", Kind: ledger.KindUnit, Expect: []string{"started"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleAssignee}},
				{After: "submitted", Kind: ledger.KindUnit, Expect: []string{"started"}, Limit: Limit{Fixed: 30 * time.Minute}, Tell: []Role{RoleAssignee}},
			}},
			lines: ruleLines{Within: []int{11, 16}},
			want:  nil,
		},
		{
			name: "previous duplicates after kind expansion",
			rules: &Rules{Previous: []Previous{
				{Event: ledger.EventStarted, Previous: []ledger.Event{ledger.EventDispatched}, Require: DependenciesMet, Tell: []Role{RoleOwner, RoleAssignee}},
				{Event: ledger.EventStarted, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventStarted}, Tell: []Role{RoleAssignee}},
			}},
			lines: ruleLines{Previous: []int{5, 9}},
			want:  []duplicate{{Line: 9, Earlier: 5, Message: previousMessage}},
		},
		{
			name: "previous with non-overlapping explicit kinds",
			rules: &Rules{Previous: []Previous{
				{Event: ledger.EventStarted, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventDispatched}, Tell: []Role{RoleAssignee}},
				{Event: ledger.EventStarted, Kind: ledger.KindWorkItem, Previous: []ledger.Event{ledger.EventDispatched}, Tell: []Role{RoleAssignee}},
			}},
			lines: ruleLines{Previous: []int{5, 9}},
			want:  nil,
		},
		{
			name: "previous with different events",
			rules: &Rules{Previous: []Previous{
				{Event: ledger.EventStarted, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventDispatched}, Tell: []Role{RoleAssignee}},
				{Event: ledger.EventSubmitted, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventStarted}, Tell: []Role{RoleAssignee}},
			}},
			lines: ruleLines{Previous: []int{5, 9}},
			want:  nil,
		},
		{
			name: "previous with the same same-change anchor",
			rules: &Rules{Previous: []Previous{
				{Event: ledger.EventBoarded, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventApproved}, SameChange: ledger.EventApproved, Tell: []Role{RoleOwner}},
				{Event: ledger.EventBoarded, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventApproved, ledger.EventUnboarded}, SameChange: ledger.EventApproved, Tell: []Role{RoleAssignee}},
			}},
			lines: ruleLines{Previous: []int{5, 9}},
			want:  []duplicate{{Line: 9, Earlier: 5, Message: previousMessage}},
		},
		{
			name: "previous with different same-change anchors",
			rules: &Rules{Previous: []Previous{
				{Event: ledger.EventBoarded, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventApproved, ledger.EventUnboarded}, SameChange: ledger.EventApproved, Tell: []Role{RoleOwner}},
				{Event: ledger.EventBoarded, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventApproved, ledger.EventUnboarded}, SameChange: ledger.EventUnboarded, Tell: []Role{RoleAssignee}},
			}},
			lines: ruleLines{Previous: []int{5, 9}},
			want:  []duplicate{{Line: 9, Earlier: 5, Message: previousMessage + ", but their same-change anchors conflict (approved and unboarded)"}},
		},
		{
			name: "previous with and without same-change anchor",
			rules: &Rules{Previous: []Previous{
				{Event: ledger.EventBoarded, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventApproved}, Tell: []Role{RoleOwner}},
				{Event: ledger.EventBoarded, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventApproved}, SameChange: ledger.EventApproved, Tell: []Role{RoleAssignee}},
			}},
			lines: ruleLines{Previous: []int{5, 9}},
			want:  []duplicate{{Line: 9, Earlier: 5, Message: previousMessage + ", but their same-change anchors conflict (none and approved)"}},
		},
		{
			name: "issue-state duplicates after kind expansion",
			rules: &Rules{IssueState: []IssueState{
				{Event: string(ledger.EventStarted), States: []string{"in-progress"}, By: RoleOwner},
				{Event: string(ledger.EventStarted), Kind: ledger.KindWorkItem, States: []string{"needs-info", StateNone}, By: RoleAssignee},
			}},
			lines: ruleLines{IssueState: []int{20, 24}},
			want:  []duplicate{{Line: 24, Earlier: 20, Message: issueStateMessage}},
		},
		{
			name: "issue-state unit-dispatched expands to task",
			rules: &Rules{IssueState: []IssueState{
				{Event: UnitDispatched, States: []string{"in-progress"}, By: RoleOwner},
				{Event: UnitDispatched, Kind: ledger.KindTask, States: []string{StateNone}, By: RoleAssignee},
			}},
			lines: ruleLines{IssueState: []int{20, 24}},
			want:  []duplicate{{Line: 24, Earlier: 20, Message: issueStateMessage}},
		},
		{
			name: "issue-state with non-overlapping explicit kinds",
			rules: &Rules{IssueState: []IssueState{
				{Event: string(ledger.EventStarted), Kind: ledger.KindUnit, States: []string{"in-progress"}, By: RoleOwner},
				{Event: string(ledger.EventStarted), Kind: ledger.KindWorkItem, States: []string{"in-progress"}, By: RoleOwner},
			}},
			lines: ruleLines{IssueState: []int{20, 24}},
			want:  nil,
		},
		{
			name: "issue-state with different events",
			rules: &Rules{IssueState: []IssueState{
				{Event: string(ledger.EventApproved), Kind: ledger.KindUnit, States: []string{"in-progress"}, By: RoleOwner},
				{Event: string(ledger.EventReturned), Kind: ledger.KindUnit, States: []string{"in-progress"}, By: RoleOwner},
			}},
			lines: ruleLines{IssueState: []int{20, 24}},
			want:  nil,
		},
		{
			name: "content identical event and kind",
			rules: &Rules{Content: []Content{
				{Event: ledger.EventSubmitted, Kind: ledger.KindUnit, Require: []string{"reason"}, Tell: []Role{RoleOwner}},
				{Event: ledger.EventSubmitted, Kind: ledger.KindUnit, Require: []string{"base"}, Tell: []Role{RoleAssignee}},
			}},
			lines: ruleLines{Content: []int{6, 10}},
			want:  []duplicate{{Line: 10, Earlier: 6, Message: contentMessage}},
		},
		{
			name: "content both omit kind",
			rules: &Rules{Content: []Content{
				{Event: ledger.EventSubmitted, Require: []string{"reason"}, Tell: []Role{RoleOwner}},
				{Event: ledger.EventSubmitted, Require: []string{"causes"}, Tell: []Role{RoleAssignee}},
			}},
			lines: ruleLines{Content: []int{6, 10}},
			want:  []duplicate{{Line: 10, Earlier: 6, Message: contentMessage}},
		},
		{
			name: "content three matching rules name the first",
			rules: &Rules{Content: []Content{
				{Event: ledger.EventStarted, Require: []string{"reason"}, Tell: []Role{RoleOwner}},
				{Event: ledger.EventStarted, Require: []string{"causes"}, Tell: []Role{RoleOwner}},
				{Event: ledger.EventStarted, Require: []string{"tokens"}, Tell: []Role{RoleOwner}},
			}},
			lines: ruleLines{Content: []int{6, 10, 14}},
			want: []duplicate{
				{Line: 10, Earlier: 6, Message: contentMessage},
				{Line: 14, Earlier: 6, Message: contentMessage},
			},
		},
		{
			name: "content with different kinds is not duplicate",
			rules: &Rules{Content: []Content{
				{Event: ledger.EventCreated, Kind: ledger.KindTask, Require: []string{"reason"}, Tell: []Role{RoleOwner}},
				{Event: ledger.EventCreated, Kind: ledger.KindUnit, Require: []string{"reason"}, Tell: []Role{RoleOwner}},
			}},
			lines: ruleLines{Content: []int{6, 10}},
			want:  nil,
		},
		{
			name: "content with one kind omitted is not duplicate",
			rules: &Rules{Content: []Content{
				{Event: ledger.EventSubmitted, Require: []string{"reason"}, Tell: []Role{RoleOwner}},
				{Event: ledger.EventSubmitted, Kind: ledger.KindUnit, Require: []string{"reason"}, Tell: []Role{RoleOwner}},
			}},
			lines: ruleLines{Content: []int{6, 10}},
			want:  nil,
		},
		{
			name: "content with different events is not duplicate",
			rules: &Rules{Content: []Content{
				{Event: ledger.EventSubmitted, Kind: ledger.KindUnit, Require: []string{"reason"}, Tell: []Role{RoleOwner}},
				{Event: ledger.EventReturned, Kind: ledger.KindUnit, Require: []string{"reason"}, Tell: []Role{RoleOwner}},
			}},
			lines: ruleLines{Content: []int{6, 10}},
			want:  nil,
		},
		{
			name: "waits same kind with different limits",
			rules: &Rules{Waits: []Wait{
				{Kind: ledger.WaitAnswer, Limit: 2 * time.Hour},
				{Kind: ledger.WaitAnswer, Limit: 6 * time.Hour},
			}},
			lines: ruleLines{Waits: []int{6, 10}},
			want:  []duplicate{{Line: 10, Earlier: 6, Message: waitsMessage}},
		},
		{
			name: "waits three matching rules name the first",
			rules: &Rules{Waits: []Wait{
				{Kind: ledger.WaitLoad, Limit: 2 * time.Hour},
				{Kind: ledger.WaitLoad, Limit: 6 * time.Hour},
				{Kind: ledger.WaitLoad, Limit: 24 * time.Hour},
			}},
			lines: ruleLines{Waits: []int{6, 10, 14}},
			want: []duplicate{
				{Line: 10, Earlier: 6, Message: waitsMessage},
				{Line: 14, Earlier: 6, Message: waitsMessage},
			},
		},
		{
			name: "waits with different kinds is not duplicate",
			rules: &Rules{Waits: []Wait{
				{Kind: ledger.WaitAnswer, Limit: 2 * time.Hour},
				{Kind: ledger.WaitConflict, Limit: 2 * time.Hour},
			}},
			lines: ruleLines{Waits: []int{6, 10}},
			want:  nil,
		},
		{
			name: "limits same name with different max",
			rules: &Rules{Limits: []SizeLimit{
				{Limit: LimitPlanWorkItems, Max: 7},
				{Limit: LimitPlanWorkItems, Max: 3000},
			}},
			lines: ruleLines{Limits: []int{6, 10}},
			want:  []duplicate{{Line: 10, Earlier: 6, Message: limitsMessage}},
		},
		{
			name: "limits three matching rules name the first",
			rules: &Rules{Limits: []SizeLimit{
				{Limit: LimitPlanCodeLines, Max: 1000},
				{Limit: LimitPlanCodeLines, Max: 2000},
				{Limit: LimitPlanCodeLines, Max: 3000},
			}},
			lines: ruleLines{Limits: []int{6, 10, 14}},
			want: []duplicate{
				{Line: 10, Earlier: 6, Message: limitsMessage},
				{Line: 14, Earlier: 6, Message: limitsMessage},
			},
		},
		{
			name: "limits with different names is not duplicate",
			rules: &Rules{Limits: []SizeLimit{
				{Limit: LimitPlanWorkItems, Max: 7},
				{Limit: LimitPlanCodeLines, Max: 7},
			}},
			lines: ruleLines{Limits: []int{6, 10}},
			want:  nil,
		},
		{
			name: "limits with misspelled names is not duplicate",
			rules: &Rules{Limits: []SizeLimit{
				{Limit: "plan-files", Max: 7},
				{Limit: "plan-files", Max: 8},
			}},
			lines: ruleLines{Limits: []int{6, 10}},
			want:  nil,
		},
		{
			name: "limits with missing names is not duplicate",
			rules: &Rules{Limits: []SizeLimit{
				{Max: 7},
				{Max: 8},
			}},
			lines: ruleLines{Limits: []int{6, 10}},
			want:  nil,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := findDuplicates(tc.rules, tc.lines)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("findDuplicates() = %+v, want %+v", got, tc.want)
			}
		})
	}
}
