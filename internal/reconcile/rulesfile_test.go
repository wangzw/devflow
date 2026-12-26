package reconcile

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

const rulesFilePath = "../../skills/devflow-workflow/rules.yaml"

type withinWant struct {
	after  string
	kinds  []ledger.Kind
	expect []string
	tell   []rules.Role
}

// withinTable holds the expectations of the REQ-workflow-033 table in docs/prd/features/prd-workflow.md.
var withinTable = []withinWant{
	{string(ledger.EventCreated), []ledger.Kind{ledger.KindUnit}, []string{string(ledger.EventDispatched)}, []rules.Role{rules.RoleOwner}},
	{string(ledger.EventReopened), []ledger.Kind{ledger.KindUnit}, []string{string(ledger.EventDispatched)}, []rules.Role{rules.RoleOwner}},
	{string(ledger.EventDispatched), []ledger.Kind{ledger.KindUnit}, []string{string(ledger.EventStarted)}, []rules.Role{rules.RoleOwner, rules.RoleAssignee}},
	{string(ledger.EventStarted), []ledger.Kind{ledger.KindUnit}, []string{string(ledger.EventSubmitted)}, []rules.Role{rules.RoleAssignee}},
	{string(ledger.EventStarted), []ledger.Kind{ledger.KindWorkItem}, []string{string(ledger.EventCompleted)}, []rules.Role{rules.RoleAssignee}},
	{string(ledger.EventSubmitted), []ledger.Kind{ledger.KindUnit}, []string{string(ledger.EventApproved), string(ledger.EventReturned)}, []rules.Role{rules.RoleOwner}},
	{string(ledger.EventReturned), []ledger.Kind{ledger.KindUnit}, []string{string(ledger.EventStarted)}, []rules.Role{rules.RoleAssignee}},
	{string(ledger.EventApproved), []ledger.Kind{ledger.KindUnit}, []string{string(ledger.EventBoarded), string(ledger.EventCompleted)}, []rules.Role{rules.RoleAssignee}},
	{string(ledger.EventBoarded), []ledger.Kind{ledger.KindUnit}, []string{string(ledger.EventLanded), string(ledger.EventUnboarded)}, []rules.Role{rules.RoleAssignee}},
	{string(ledger.EventUnboarded), []ledger.Kind{ledger.KindUnit}, []string{string(ledger.EventStarted), string(ledger.EventBoarded)}, []rules.Role{rules.RoleAssignee}},
	{rules.ChildrenEnded, []ledger.Kind{ledger.KindTask}, []string{string(ledger.EventCompleted)}, []rules.Role{rules.RoleOwner}},
	{rules.DependencyWaiting, []ledger.Kind{ledger.KindUnit}, []string{rules.DependenciesMet, rules.BoardDependenciesMet}, []rules.Role{rules.RoleOwner, rules.RoleAssignee}},
	{rules.TargetCIStarted, nil, []string{rules.TargetCIFinished}, []rules.Role{rules.RoleOwner}},
	{rules.TargetCIFailed, nil, []string{rules.TargetCIRecovered}, []rules.Role{rules.RoleOwner}},
}

// unfinishedUnitStates maps the unfinished unit states of docs/design/modules/design-ledger.md to the limits required by design-skill.md and REQ-workflow-033.
var unfinishedUnitStates = []struct {
	state  string
	after  string
	expect []string
}{
	{"created", string(ledger.EventCreated), []string{string(ledger.EventDispatched)}},
	{"dispatched", string(ledger.EventDispatched), []string{string(ledger.EventStarted)}},
	{"started", string(ledger.EventStarted), []string{string(ledger.EventSubmitted)}},
	{"submitted", string(ledger.EventSubmitted), []string{string(ledger.EventApproved), string(ledger.EventReturned)}},
	{"returned", string(ledger.EventReturned), []string{string(ledger.EventStarted)}},
	{"approved", string(ledger.EventApproved), []string{string(ledger.EventBoarded), string(ledger.EventCompleted)}},
	{"boarded", string(ledger.EventBoarded), []string{string(ledger.EventLanded), string(ledger.EventUnboarded)}},
	{"unboarded", string(ledger.EventUnboarded), []string{string(ledger.EventStarted), string(ledger.EventBoarded)}},
	{"reopened", string(ledger.EventReopened), []string{string(ledger.EventDispatched)}},
}

type previousWant struct {
	event      ledger.Event
	kinds      []ledger.Kind
	previous   []ledger.Event
	sameCommit bool
	sameChange ledger.Event
	tell       []rules.Role
}

// previousTable holds the expectations of the REQ-workflow-035 table in docs/prd/features/prd-workflow.md.
var previousTable = []previousWant{
	{ledger.EventStarted, []ledger.Kind{ledger.KindUnit}, []ledger.Event{ledger.EventDispatched, ledger.EventReturned, ledger.EventUnboarded, ledger.EventSubmitted, ledger.EventApproved}, false, "", []rules.Role{rules.RoleOwner, rules.RoleAssignee}},
	{ledger.EventSubmitted, []ledger.Kind{ledger.KindUnit}, []ledger.Event{ledger.EventStarted}, false, "", []rules.Role{rules.RoleOwner, rules.RoleAssignee}},
	{ledger.EventApproved, []ledger.Kind{ledger.KindUnit}, []ledger.Event{ledger.EventSubmitted}, true, "", []rules.Role{rules.RoleOwner, rules.RoleAssignee}},
	{ledger.EventReturned, []ledger.Kind{ledger.KindUnit}, []ledger.Event{ledger.EventSubmitted, ledger.EventApproved, ledger.EventUnboarded}, false, "", []rules.Role{rules.RoleOwner, rules.RoleAssignee}},
	{ledger.EventBoarded, []ledger.Kind{ledger.KindUnit}, []ledger.Event{ledger.EventApproved, ledger.EventUnboarded}, false, "", []rules.Role{rules.RoleOwner, rules.RoleAssignee}},
	{ledger.EventLanded, []ledger.Kind{ledger.KindUnit}, []ledger.Event{ledger.EventBoarded}, false, "", []rules.Role{rules.RoleOwner, rules.RoleAssignee}},
	{ledger.EventCompleted, []ledger.Kind{ledger.KindUnit}, []ledger.Event{ledger.EventApproved}, false, "", []rules.Role{rules.RoleOwner, rules.RoleAssignee}},
}

// requiredConditions holds the conditions of REQ-workflow-036 in docs/prd/features/prd-workflow.md.
var requiredConditions = []struct {
	event   ledger.Event
	kinds   []ledger.Kind
	require string
}{
	{ledger.EventStarted, []ledger.Kind{ledger.KindUnit}, rules.DependenciesMet},
	{ledger.EventBoarded, []ledger.Kind{ledger.KindUnit}, rules.BoardDependenciesMet},
	{ledger.EventCompleted, []ledger.Kind{ledger.KindTask}, rules.ChildrenEnded},
}

type issueStateWant struct {
	event  string
	kinds  []ledger.Kind
	states []string
	by     rules.Role
}

// issueStateTable holds the open issue states of REQ-workflow-015 and REQ-workflow-016 using the label mapping in skills/devflow-workflow/SKILL.md in the event and issue state section; REQ-workflow-037 requires the rules file to match them.
var issueStateTable = []issueStateWant{
	{string(ledger.EventCreated), []ledger.Kind{ledger.KindUnit}, []string{rules.StateNone}, rules.RoleOwner},
	{string(ledger.EventDispatched), []ledger.Kind{ledger.KindUnit}, []string{rules.StateNone}, rules.RoleOwner},
	{string(ledger.EventStarted), []ledger.Kind{ledger.KindUnit}, []string{"in-progress"}, rules.RoleAssignee},
	{string(ledger.EventSubmitted), []ledger.Kind{ledger.KindUnit}, []string{"needs-acceptance"}, rules.RoleAssignee},
	{string(ledger.EventReturned), []ledger.Kind{ledger.KindUnit}, []string{"in-progress"}, rules.RoleOwner},
	{string(ledger.EventApproved), []ledger.Kind{ledger.KindUnit}, []string{rules.StateNone}, rules.RoleOwner},
	{string(ledger.EventBoarded), []ledger.Kind{ledger.KindUnit}, []string{rules.StateNone}, rules.RoleOwner},
	{string(ledger.EventUnboarded), []ledger.Kind{ledger.KindUnit}, []string{rules.StateNone}, rules.RoleOwner},
	{string(ledger.EventReopened), []ledger.Kind{ledger.KindUnit}, []string{rules.StateNone}, rules.RoleOwner},
	{string(ledger.EventCreated), []ledger.Kind{ledger.KindTask}, []string{rules.StateNone}, rules.RoleOwner},
	{string(ledger.EventReopened), []ledger.Kind{ledger.KindTask}, []string{rules.StateNone}, rules.RoleOwner},
	{rules.UnitDispatched, []ledger.Kind{ledger.KindTask}, []string{"in-progress", "needs-acceptance"}, rules.RoleOwner},
}

type contentWant struct {
	event   ledger.Event
	kinds   []ledger.Kind
	require []string
	tell    []rules.Role
}

// contentTable holds the expectations of the content rules in docs/design/modules/design-skill.md and REQ-workflow-051.
var contentTable = []contentWant{
	{ledger.EventCreated, []ledger.Kind{ledger.KindTask}, []string{"reason"}, []rules.Role{rules.RoleOwner}},
	{ledger.EventCreated, []ledger.Kind{ledger.KindUnit}, []string{"reason"}, []rules.Role{rules.RoleOwner}},
	{ledger.EventDispatched, []ledger.Kind{ledger.KindUnit}, []string{"plan-declared-items", "plan-code-lines", "plan-files", "plan-review-lines"}, []rules.Role{rules.RoleOwner}},
	{ledger.EventReplanned, []ledger.Kind{ledger.KindUnit}, []string{"reason", "plan-declared-items", "plan-code-lines", "plan-files", "plan-review-lines"}, []rules.Role{rules.RoleOwner}},
	{ledger.EventSubmitted, []ledger.Kind{ledger.KindUnit}, []string{"reason", "base"}, []rules.Role{rules.RoleAssignee}},
	{ledger.EventReturned, []ledger.Kind{ledger.KindUnit}, []string{"returned-items"}, []rules.Role{rules.RoleOwner}},
	{ledger.EventApproved, []ledger.Kind{ledger.KindUnit}, []string{"reason"}, []rules.Role{rules.RoleOwner}},
	{ledger.EventLanded, []ledger.Kind{ledger.KindUnit}, []string{"base"}, []rules.Role{rules.RoleOwner}},
}

type waitWant struct {
	kind       string
	limit      time.Duration
	idleLoad   float64
	idleMemory float64
}

// waitsTable holds the wait limits in docs/design/modules/design-skill.md and REQ-workflow-056.
var waitsTable = []waitWant{
	{ledger.WaitAnswer, 2 * time.Hour, 0, 0},
	{ledger.WaitLoad, 30 * time.Minute, 0.5, 0.25},
	{ledger.WaitConflict, 24 * time.Hour, 0, 0},
	{ledger.WaitExternal, 168 * time.Hour, 0, 0},
}

type limitWant struct {
	limit string
	max   int
}

// limitsTable holds the size limits in docs/design/modules/design-skill.md and REQ-workflow-058.
var limitsTable = []limitWant{
	{"plan-work-items", 7},
	{"plan-code-lines", 3000},
	{"submitted-code-lines", 3000},
}

// advisoriesTable holds the review advisory checks in docs/design/modules/design-skill.md and REQ-workflow-062.
var advisoriesTable = []rules.Advisory{
	{Check: rules.AdvisoryParallelism, MinReady: 4, MaxActive: 1, MinAge: time.Hour},
	{Check: rules.AdvisorySharedPrerequisite, MinWaiters: 3, MinAge: 30 * time.Minute},
	{Check: rules.AdvisoryTaskCloseout, MinWaiters: 2, MinAge: time.Hour},
	{Check: rules.AdvisoryDependencyChain, MaxUnits: 3},
	{Check: rules.AdvisorySizeDrift, Ratio: 2, MinCodeLines: 500, MinReviewLines: 1000, MinFiles: 10},
}

type rulesCheck struct {
	name string
	run  func(*rules.Rules) []string
}

var rulesFileChecks = []rulesCheck{
	{"within table", checkWithinTable},
	{"unfinished unit limits", checkUnfinishedUnitLimits},
	{"doubled unit limits", checkDoubledUnitLimits},
	{"previous table", checkPreviousTable},
	{"required conditions", checkRequiredConditions},
	{"issue state table", checkIssueStateTable},
	{"content table", checkContentTable},
	{"waits table", checkWaitsTable},
	{"limits table", checkLimitsTable},
	{"advisories table", checkAdvisoriesTable},
	{"unaccounted rules", checkNoUnaccountedRules},
}

// TestRulesFileContent checks that the shipped rules file matches REQ-workflow-033 through REQ-workflow-037, REQ-workflow-051, REQ-workflow-056, REQ-workflow-058 and REQ-workflow-062.
func TestRulesFileContent(t *testing.T) {
	t.Parallel()
	r := loadRulesFile(t)
	for _, problem := range checkRulesFile(r) {
		t.Error(problem)
	}
}

func checkRulesFile(r *rules.Rules) []string {
	var problems []string
	for _, check := range rulesFileChecks {
		for _, problem := range check.run(r) {
			problems = append(problems, fmt.Sprintf("%s: %s", check.name, problem))
		}
	}
	return problems
}

const customSameChangeRules = `status-labels: [in-progress, needs-info, needs-acceptance]
within: []
previous:
  - event: boarded
    previous: [approved, unboarded]
    same-change: approved
    tell: [owner, assignee]
issue-state: []
`

// TestShippedRulesBoardedHasNoSameChange checks that the shipped rules file does not require a same-change anchor on boarded.
func TestShippedRulesBoardedHasNoSameChange(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(rulesFilePath)
	if err != nil {
		t.Fatalf("read %s: %v", rulesFilePath, err)
	}
	if strings.Contains(string(data), "same-change") {
		t.Errorf("%s contains a same-change rule, want none", rulesFilePath)
	}
	r := loadRulesFile(t)
	found := false
	for _, p := range r.Previous {
		if p.Event == ledger.EventBoarded && (p.Kind == "" || p.Kind == ledger.KindUnit) {
			found = true
			if p.SameChange != "" {
				t.Errorf("boarded rule has same-change=%q, want none", p.SameChange)
			}
		}
	}
	if !found {
		t.Fatalf("%s has no boarded rule", rulesFilePath)
	}
}

// TestRulesFileRejectsInvalidSameChange checks that custom rules with same-change reject invalid anchors.
func TestRulesFileRejectsInvalidSameChange(t *testing.T) {
	t.Parallel()
	if _, err := rules.Parse([]byte(customSameChangeRules)); err != nil {
		t.Fatalf("custom rules fixture: %v", err)
	}
	cases := []struct {
		name string
		old  string
		new  string
		want []string
	}{
		{
			"unknown anchor",
			"same-change: approved",
			"same-change: bogus",
			[]string{"key 'same-change'", "'bogus' is unknown"},
		},
		{
			"anchor not in previous",
			"same-change: approved",
			"same-change: started",
			[]string{"key 'same-change'", "'started' is not in previous"},
		},
		{
			"same-change combined with same-commit",
			"same-change: approved",
			"same-change: approved\n    same-commit: true",
			[]string{"key 'same-change'", "cannot be combined with same-commit"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mutated := strings.Replace(customSameChangeRules, tc.old, tc.new, 1)
			if mutated == customSameChangeRules {
				t.Fatalf("custom rules fixture has no %q", tc.old)
			}
			_, err := rules.Parse([]byte(mutated))
			if err == nil {
				t.Fatal("Parse accepted invalid rules file")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

// TestRulesFileRejectsConflictingSameChangeAnchors checks that a second boarded rule with a different anchor is rejected.
func TestRulesFileRejectsConflictingSameChangeAnchors(t *testing.T) {
	t.Parallel()
	if !strings.Contains(customSameChangeRules, "issue-state: []\n") {
		t.Fatal("custom rules fixture has no issue-state section")
	}
	for _, tc := range []struct {
		name   string
		anchor string
		want   []string
	}{
		{"different anchor", "unboarded", []string{"duplicate previous rule", "same-change anchors conflict (approved and unboarded)"}},
		{"same anchor", "approved", []string{"duplicate previous rule"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			extra := fmt.Sprintf("  - event: boarded\n    previous: [approved, unboarded]\n    same-change: %s\n    tell: [owner, assignee]\n", tc.anchor)
			mutated := strings.Replace(customSameChangeRules, "issue-state: []\n", extra+"issue-state: []\n", 1)
			_, err := rules.Parse([]byte(mutated))
			if err == nil {
				t.Fatal("Parse accepted duplicate boarded rule")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

// TestRulesFileContentChecksLimits checks that checkRulesFile rejects a rules file missing a required size limit.
func TestRulesFileContentChecksLimits(t *testing.T) {
	t.Parallel()
	r := cloneRules(loadRulesFile(t))
	idx := mustFindLimit(t, r, rules.LimitPlanWorkItems)
	r.Limits = slices.Delete(r.Limits, idx, idx+1)
	if problems := checkRulesFile(r); len(problems) == 0 {
		t.Error("checkRulesFile accepted missing limits")
	}
}

// TestRulesFileContentChecksAdvisories checks that checkRulesFile rejects a rules file missing a required advisory check.
func TestRulesFileContentChecksAdvisories(t *testing.T) {
	t.Parallel()
	base := loadRulesFile(t)
	for _, want := range advisoriesTable {
		want := want
		t.Run(want.Check, func(t *testing.T) {
			t.Parallel()
			r := cloneRules(base)
			idx := mustFindAdvisory(t, r, want.Check)
			r.Advisories = slices.Delete(r.Advisories, idx, idx+1)
			if problems := checkRulesFile(r); len(problems) == 0 {
				t.Errorf("checkRulesFile accepted missing advisory %s", want.Check)
			}
		})
	}
}

// TestRulesFileContentDetectsChanges checks that each comparison rejects modified rules.
func TestRulesFileContentDetectsChanges(t *testing.T) {
	t.Parallel()
	base := loadRulesFile(t)
	cases := []struct {
		name   string
		mutate func(*testing.T, *rules.Rules)
		check  func(*rules.Rules) []string
	}{
		{
			"remove within rule",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindWithin(t, r, withinTable[2])
				r.Within = slices.Delete(r.Within, idx, idx+1)
			},
			checkWithinTable,
		},
		{
			"change within after",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindWithin(t, r, withinTable[1])
				r.Within[idx].After = string(ledger.EventWithdrawn)
			},
			checkWithinTable,
		},
		{
			"change within kind",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindWithin(t, r, withinTable[0])
				r.Within[idx].Kind = ledger.KindTask
			},
			checkWithinTable,
		},
		{
			"change within expect",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindWithin(t, r, withinTable[0])
				r.Within[idx].Expect = []string{string(ledger.EventStarted)}
			},
			checkWithinTable,
		},
		{
			"change within recipient",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindWithin(t, r, withinTable[6])
				r.Within[idx].Tell = []rules.Role{rules.RoleOwner}
			},
			checkWithinTable,
		},
		{
			"invalid within limit",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindWithin(t, r, withinTable[0])
				r.Within[idx].Limit = rules.Limit{Fixed: time.Hour, Times: 2}
			},
			checkWithinTable,
		},
		{
			"remove unfinished unit rule",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindWithin(t, r, withinTable[2])
				r.Within = slices.Delete(r.Within, idx, idx+1)
			},
			checkUnfinishedUnitLimits,
		},
		{
			"invalid unfinished unit limit",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindWithin(t, r, withinTable[2])
				r.Within[idx].Limit = rules.Limit{Fixed: time.Hour, Times: 2}
			},
			checkUnfinishedUnitLimits,
		},
		{
			"remove doubled rule",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindWithin(t, r, withinWant{string(ledger.EventCreated), []ledger.Kind{ledger.KindUnit}, []string{string(ledger.EventDispatched)}, []rules.Role{rules.RoleAssignee}})
				r.Within = slices.Delete(r.Within, idx, idx+1)
			},
			checkDoubledUnitLimits,
		},
		{
			"created doubled times wrong",
			func(t *testing.T, r *rules.Rules) {
				baseIdx := mustFindWithin(t, r, withinTable[0])
				idx := mustFindWithin(t, r, withinWant{string(ledger.EventCreated), []ledger.Kind{ledger.KindUnit}, []string{string(ledger.EventDispatched)}, []rules.Role{rules.RoleAssignee}})
				r.Within[idx].Limit.Times = r.Within[baseIdx].Limit.Times
			},
			checkDoubledUnitLimits,
		},
		{
			"doubled times wrong",
			func(t *testing.T, r *rules.Rules) {
				baseIdx := mustFindWithin(t, r, withinTable[3])
				idx := mustFindWithin(t, r, withinWant{string(ledger.EventStarted), []ledger.Kind{ledger.KindUnit}, []string{string(ledger.EventSubmitted)}, []rules.Role{rules.RoleOwner}})
				r.Within[idx].Limit.Times = r.Within[baseIdx].Limit.Times
			},
			checkDoubledUnitLimits,
		},
		{
			"doubled at-least wrong",
			func(t *testing.T, r *rules.Rules) {
				baseIdx := mustFindWithin(t, r, withinTable[3])
				idx := mustFindWithin(t, r, withinWant{string(ledger.EventStarted), []ledger.Kind{ledger.KindUnit}, []string{string(ledger.EventSubmitted)}, []rules.Role{rules.RoleOwner}})
				r.Within[idx].Limit.Times = 2 * r.Within[baseIdx].Limit.Times
				r.Within[idx].Limit.AtLeast = r.Within[baseIdx].Limit.AtLeast
			},
			checkDoubledUnitLimits,
		},
		{
			"remove previous rule",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindPrevious(t, r, ledger.EventCompleted, []ledger.Kind{ledger.KindUnit})
				r.Previous = slices.Delete(r.Previous, idx, idx+1)
			},
			checkPreviousTable,
		},
		{
			"change previous event",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindPrevious(t, r, ledger.EventSubmitted, []ledger.Kind{ledger.KindUnit})
				r.Previous[idx].Event = ledger.EventWithdrawn
			},
			checkPreviousTable,
		},
		{
			"change previous kind",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindPrevious(t, r, ledger.EventApproved, []ledger.Kind{ledger.KindUnit})
				r.Previous[idx].Kind = ledger.KindTask
			},
			checkPreviousTable,
		},
		{
			"change previous recipient",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindPrevious(t, r, ledger.EventApproved, []ledger.Kind{ledger.KindUnit})
				r.Previous[idx].Tell = []rules.Role{rules.RoleOwner}
			},
			checkPreviousTable,
		},
		{
			"previous has an extra value",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindPrevious(t, r, ledger.EventSubmitted, []ledger.Kind{ledger.KindUnit})
				r.Previous[idx].Previous = append(r.Previous[idx].Previous, ledger.EventWithdrawn)
			},
			checkPreviousTable,
		},
		{
			"same-commit added to another event",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindPrevious(t, r, ledger.EventReturned, []ledger.Kind{ledger.KindUnit})
				r.Previous[idx].SameCommit = true
			},
			checkPreviousTable,
		},
		{
			"same-change added to another event",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindPrevious(t, r, ledger.EventReturned, []ledger.Kind{ledger.KindUnit})
				r.Previous[idx].SameChange = ledger.EventApproved
			},
			checkPreviousTable,
		},
		{
			"same-change added to boarded",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindPrevious(t, r, ledger.EventBoarded, []ledger.Kind{ledger.KindUnit})
				r.Previous[idx].SameChange = ledger.EventApproved
			},
			checkPreviousTable,
		},
		{
			"same-change anchor changed on boarded",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindPrevious(t, r, ledger.EventBoarded, []ledger.Kind{ledger.KindUnit})
				r.Previous[idx].SameChange = ledger.EventUnboarded
			},
			checkPreviousTable,
		},
		{
			"required condition missing",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindPrevious(t, r, ledger.EventBoarded, []ledger.Kind{ledger.KindUnit})
				r.Previous[idx].Require = ""
			},
			checkRequiredConditions,
		},
		{
			"start require missing",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindPrevious(t, r, ledger.EventStarted, []ledger.Kind{ledger.KindUnit})
				r.Previous[idx].Require = ""
			},
			checkRequiredConditions,
		},
		{
			"task completion require missing",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindPrevious(t, r, ledger.EventCompleted, []ledger.Kind{ledger.KindTask})
				r.Previous[idx].Require = ""
			},
			checkRequiredConditions,
		},
		{
			"required condition elsewhere",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindPrevious(t, r, ledger.EventReturned, []ledger.Kind{ledger.KindUnit})
				r.Previous[idx].Require = rules.DependenciesMet
			},
			checkRequiredConditions,
		},
		{
			"required condition recipient changed",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindPrevious(t, r, ledger.EventStarted, []ledger.Kind{ledger.KindUnit})
				r.Previous[idx].Tell = []rules.Role{rules.RoleOwner}
			},
			checkRequiredConditions,
		},
		{
			"remove issue-state rule",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindIssueState(t, r, string(ledger.EventStarted), []ledger.Kind{ledger.KindUnit})
				r.IssueState = slices.Delete(r.IssueState, idx, idx+1)
			},
			checkIssueStateTable,
		},
		{
			"change issue-state event",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindIssueState(t, r, string(ledger.EventStarted), []ledger.Kind{ledger.KindUnit})
				r.IssueState[idx].Event = string(ledger.EventReplanned)
			},
			checkIssueStateTable,
		},
		{
			"change issue-state kind",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindIssueState(t, r, string(ledger.EventStarted), []ledger.Kind{ledger.KindUnit})
				r.IssueState[idx].Kind = ledger.KindWorkItem
			},
			checkIssueStateTable,
		},
		{
			"by changed to the other party",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindIssueState(t, r, string(ledger.EventReturned), []ledger.Kind{ledger.KindUnit})
				r.IssueState[idx].By = rules.RoleAssignee
			},
			checkIssueStateTable,
		},
		{
			"task states lose needs-acceptance",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindIssueState(t, r, rules.UnitDispatched, []ledger.Kind{ledger.KindTask})
				r.IssueState[idx].States = []string{"in-progress"}
			},
			checkIssueStateTable,
		},
		{
			"extra within rule",
			func(t *testing.T, r *rules.Rules) {
				r.Within = append(r.Within, rules.Within{
					After:  string(ledger.EventStarted),
					Kind:   ledger.KindUnit,
					Expect: []string{string(ledger.EventReturned)},
					Limit:  rules.Limit{Fixed: time.Hour},
					Tell:   []rules.Role{rules.RoleOwner},
				})
			},
			checkNoUnaccountedRules,
		},
		{
			"extra previous rule",
			func(t *testing.T, r *rules.Rules) {
				r.Previous = append(r.Previous, rules.Previous{
					Event:    ledger.EventWithdrawn,
					Previous: []ledger.Event{ledger.EventStarted},
					Tell:     []rules.Role{rules.RoleOwner, rules.RoleAssignee},
				})
			},
			checkNoUnaccountedRules,
		},
		{
			"extra issue-state rule",
			func(t *testing.T, r *rules.Rules) {
				r.IssueState = append(r.IssueState, rules.IssueState{
					Event:  string(ledger.EventReplanned),
					Kind:   ledger.KindUnit,
					States: []string{rules.StateNone},
					By:     rules.RoleOwner,
				})
			},
			checkNoUnaccountedRules,
		},
		{
			"remove content rule",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindContent(t, r, contentTable[5])
				r.Content = slices.Delete(r.Content, idx, idx+1)
			},
			checkContentTable,
		},
		{
			"change content event",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindContent(t, r, contentTable[6])
				r.Content[idx].Event = ledger.EventWithdrawn
			},
			checkContentTable,
		},
		{
			"change content kind",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindContent(t, r, contentTable[0])
				r.Content[idx].Kind = ""
			},
			checkContentTable,
		},
		{
			"change content require",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindContent(t, r, contentTable[1])
				r.Content[idx].Require = []string{"reason", "causes"}
			},
			checkContentTable,
		},
		{
			"change content recipient",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindContent(t, r, contentTable[7])
				r.Content[idx].Tell = []rules.Role{rules.RoleAssignee}
			},
			checkContentTable,
		},
		{
			"extra content rule",
			func(t *testing.T, r *rules.Rules) {
				r.Content = append(r.Content, rules.Content{
					Event:   ledger.EventStarted,
					Require: []string{"reason"},
					Tell:    []rules.Role{rules.RoleOwner},
				})
			},
			checkNoUnaccountedRules,
		},
		{
			"remove waits rule",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindWait(t, r, ledger.WaitAnswer)
				r.Waits = slices.Delete(r.Waits, idx, idx+1)
			},
			checkWaitsTable,
		},
		{
			"change waits limit",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindWait(t, r, ledger.WaitLoad)
				r.Waits[idx].Limit = 7 * time.Hour
			},
			checkWaitsTable,
		},
		{
			"duplicate waits kind",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindWait(t, r, ledger.WaitConflict)
				r.Waits[idx].Kind = ledger.WaitExternal
			},
			checkWaitsTable,
		},
		{
			"extra waits rule",
			func(t *testing.T, r *rules.Rules) {
				r.Waits = append(r.Waits, rules.Wait{Kind: "bogus", Limit: time.Hour})
			},
			checkNoUnaccountedRules,
		},
		{
			"remove limits rule",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindLimit(t, r, rules.LimitPlanCodeLines)
				r.Limits = slices.Delete(r.Limits, idx, idx+1)
			},
			checkLimitsTable,
		},
		{
			"change limits max",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindLimit(t, r, rules.LimitPlanWorkItems)
				r.Limits[idx].Max = 8
			},
			checkLimitsTable,
		},
		{
			"duplicate limits name",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindLimit(t, r, rules.LimitSubmittedCodeLines)
				r.Limits[idx].Limit = rules.LimitPlanCodeLines
			},
			checkLimitsTable,
		},
		{
			"extra limits rule",
			func(t *testing.T, r *rules.Rules) {
				r.Limits = append(r.Limits, rules.SizeLimit{Limit: "plan-files", Max: 1000})
			},
			checkNoUnaccountedRules,
		},
		{
			"extra limits rule with matching max",
			func(t *testing.T, r *rules.Rules) {
				r.Limits = append(r.Limits, rules.SizeLimit{Limit: "plan-files", Max: 3000})
			},
			checkNoUnaccountedRules,
		},
		{
			"extra limits rule with matching name",
			func(t *testing.T, r *rules.Rules) {
				r.Limits = append(r.Limits, rules.SizeLimit{Limit: rules.LimitPlanWorkItems, Max: 8})
			},
			checkNoUnaccountedRules,
		},
		{
			"remove advisories rule",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindAdvisory(t, r, rules.AdvisorySharedPrerequisite)
				r.Advisories = slices.Delete(r.Advisories, idx, idx+1)
			},
			checkAdvisoriesTable,
		},
		{
			"change advisory min-ready",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindAdvisory(t, r, rules.AdvisoryParallelism)
				r.Advisories[idx].MinReady = 5
			},
			checkAdvisoriesTable,
		},
		{
			"change advisory max-active",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindAdvisory(t, r, rules.AdvisoryParallelism)
				r.Advisories[idx].MaxActive = 2
			},
			checkAdvisoriesTable,
		},
		{
			"change advisory min-waiters",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindAdvisory(t, r, rules.AdvisorySharedPrerequisite)
				r.Advisories[idx].MinWaiters = 4
			},
			checkAdvisoriesTable,
		},
		{
			"change advisory min-age",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindAdvisory(t, r, rules.AdvisoryTaskCloseout)
				r.Advisories[idx].MinAge = 2 * time.Hour
			},
			checkAdvisoriesTable,
		},
		{
			"duplicate advisory check",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindAdvisory(t, r, rules.AdvisoryTaskCloseout)
				r.Advisories[idx].Check = rules.AdvisorySharedPrerequisite
			},
			checkAdvisoriesTable,
		},
		{
			"remove size-drift advisory",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindAdvisory(t, r, rules.AdvisorySizeDrift)
				r.Advisories = slices.Delete(r.Advisories, idx, idx+1)
			},
			checkAdvisoriesTable,
		},
		{
			"change size-drift ratio",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindAdvisory(t, r, rules.AdvisorySizeDrift)
				r.Advisories[idx].Ratio = 3
			},
			checkAdvisoriesTable,
		},
		{
			"change size-drift min-code-lines",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindAdvisory(t, r, rules.AdvisorySizeDrift)
				r.Advisories[idx].MinCodeLines = 501
			},
			checkAdvisoriesTable,
		},
		{
			"change size-drift min-review-lines",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindAdvisory(t, r, rules.AdvisorySizeDrift)
				r.Advisories[idx].MinReviewLines = 1001
			},
			checkAdvisoriesTable,
		},
		{
			"change size-drift min-files",
			func(t *testing.T, r *rules.Rules) {
				idx := mustFindAdvisory(t, r, rules.AdvisorySizeDrift)
				r.Advisories[idx].MinFiles = 11
			},
			checkAdvisoriesTable,
		},
		{
			"extra advisory rule",
			func(t *testing.T, r *rules.Rules) {
				r.Advisories = append(r.Advisories, rules.Advisory{Check: "bogus", MinWaiters: 1, MinAge: time.Minute})
			},
			checkNoUnaccountedRules,
		},
		{
			"extra advisory rule with matching thresholds",
			func(t *testing.T, r *rules.Rules) {
				r.Advisories = append(r.Advisories, advisoriesTable[0])
			},
			checkAdvisoriesTable,
		},
		{
			"extra size-drift advisory rule",
			func(t *testing.T, r *rules.Rules) {
				r.Advisories = append(r.Advisories, rules.Advisory{Check: rules.AdvisorySizeDrift, Ratio: 3, MinCodeLines: 500, MinReviewLines: 1000, MinFiles: 10})
			},
			checkNoUnaccountedRules,
		},
		{
			"extra size-drift advisory rule with matching thresholds",
			func(t *testing.T, r *rules.Rules) {
				r.Advisories = append(r.Advisories, advisoriesTable[4])
			},
			checkAdvisoriesTable,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := cloneRules(base)
			tc.mutate(t, r)
			if problems := tc.check(r); len(problems) == 0 {
				t.Errorf("check accepted modified rules")
			}
		})
	}
}

// TestLimitsTableReportsDuplicateName checks that checkLimitsTable rejects a duplicated limit name even when every expected limit is present.
func TestLimitsTableReportsDuplicateName(t *testing.T) {
	t.Parallel()
	r := cloneRules(loadRulesFile(t))
	r.Limits = append(r.Limits, rules.SizeLimit{Limit: rules.LimitPlanWorkItems, Max: 7})
	problems := checkLimitsTable(r)
	if len(problems) == 0 {
		t.Fatal("checkLimitsTable accepted a duplicated limit name")
	}
	want := fmt.Sprintf("REQ-workflow-058 rule limit=%s appears 2 times, want 1", rules.LimitPlanWorkItems)
	if !slices.Contains(problems, want) {
		t.Errorf("problems = %v, want one %q", problems, want)
	}
}

// TestAdvisoriesTableReportsDuplicateCheck checks that checkAdvisoriesTable rejects a duplicated check name even when every expected check is present.
func TestAdvisoriesTableReportsDuplicateCheck(t *testing.T) {
	t.Parallel()
	r := cloneRules(loadRulesFile(t))
	r.Advisories = append(r.Advisories, advisoriesTable[0])
	problems := checkAdvisoriesTable(r)
	if len(problems) == 0 {
		t.Fatal("checkAdvisoriesTable accepted a duplicated check name")
	}
	want := fmt.Sprintf("REQ-workflow-062 advisory check=%s appears 2 times, want 1", rules.AdvisoryParallelism)
	if !slices.Contains(problems, want) {
		t.Errorf("problems = %v, want one %q", problems, want)
	}
}

// TestAdvisoriesRuleReportsUnaccountedFields checks that the unaccounted message names the size-drift thresholds.
func TestAdvisoriesRuleReportsUnaccountedFields(t *testing.T) {
	t.Parallel()
	r := cloneRules(loadRulesFile(t))
	idx := mustFindAdvisory(t, r, rules.AdvisorySizeDrift)
	r.Advisories[idx].Ratio = 3
	problems := checkNoUnaccountedRules(r)
	if len(problems) != 1 {
		t.Fatalf("checkNoUnaccountedRules returned %d problems, want 1: %v", len(problems), problems)
	}
	want := fmt.Sprintf("advisories rule check=%s min-ready=%d max-active=%d min-waiters=%d max-units=%d min-age=%s ratio=%g min-code-lines=%d min-review-lines=%d min-files=%d is not required", rules.AdvisorySizeDrift, 0, 0, 0, 0, time.Duration(0), 3.0, 500, 1000, 10)
	if problems[0] != want {
		t.Errorf("problem = %q, want %q", problems[0], want)
	}
}

// TestRulesFileContentRejectsInvalidAdvisories checks that modified shipped advisories are rejected by Parse.
func TestRulesFileContentRejectsInvalidAdvisories(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(rulesFilePath)
	if err != nil {
		t.Fatalf("read %s: %v", rulesFilePath, err)
	}
	base := string(data)
	parallelLine := "  - {check: parallelism, min-ready: 4, max-active: 1, min-age: 1h}"
	sharedLine := "  - {check: shared-prerequisite, min-waiters: 3, min-age: 30m}"
	taskLine := "  - {check: task-closeout, min-waiters: 2, min-age: 1h}"
	dependencyChainLine := "  - {check: dependency-chain, max-units: 3}"
	sizeDriftLine := "  - {check: size-drift, ratio: 2, min-code-lines: 500, min-review-lines: 1000, min-files: 10}"
	for _, line := range []string{parallelLine, sharedLine, taskLine, dependencyChainLine, sizeDriftLine} {
		if !strings.Contains(base, line) {
			t.Fatalf("%s has unexpected advisory rule %q", rulesFilePath, line)
		}
	}
	cases := []struct {
		name string
		old  string
		new  string
		want []string
	}{
		{
			"missing min-ready",
			parallelLine,
			"  - {check: parallelism, max-active: 1, min-age: 1h}",
			[]string{"missing key 'min-ready'"},
		},
		{
			"zero min-ready",
			"min-ready: 4",
			"min-ready: 0",
			[]string{"key 'min-ready' value '0' must be greater than zero"},
		},
		{
			"negative max-active",
			"max-active: 1",
			"max-active: -1",
			[]string{"key 'max-active' value '-1' must be a non-negative decimal integer"},
		},
		{
			"invalid min-age",
			sharedLine,
			"  - {check: shared-prerequisite, min-waiters: 3, min-age: 0s}",
			[]string{"key 'min-age' value '0s' must be greater than zero"},
		},
		{
			"malformed min-age",
			parallelLine,
			"  - {check: parallelism, min-ready: 4, max-active: 1, min-age: soon}",
			[]string{"key 'min-age' value 'soon' is not a valid Go duration", "for example 1h"},
		},
		{
			"unknown check",
			"check: task-closeout",
			"check: task-close",
			[]string{"key 'check' value 'task-close' is unknown", "parallelism, shared-prerequisite, task-closeout, dependency-chain or size-drift"},
		},
		{
			"duplicate check",
			taskLine,
			"  - {check: shared-prerequisite, min-waiters: 2, min-age: 1h}",
			[]string{"duplicate advisories rule: both rules have the same check name"},
		},
		{
			"unknown key",
			sharedLine,
			"  - {check: shared-prerequisite, min-waiters: 3, min-age: 30m, tell: [owner]}",
			[]string{"unknown key 'tell'", "check, min-waiters, min-age"},
		},
		{
			"wrong type",
			"min-ready: 4",
			"min-ready: four",
			[]string{"key 'min-ready' must be a positive integer", "'four'"},
		},
		{
			"size-drift missing ratio",
			sizeDriftLine,
			"  - {check: size-drift, min-code-lines: 500, min-review-lines: 1000, min-files: 10}",
			[]string{"missing key 'ratio'"},
		},
		{
			"size-drift ratio one",
			"ratio: 2",
			"ratio: 1",
			[]string{"key 'ratio' value '1' must be greater than 1"},
		},
		{
			"size-drift ratio NaN",
			"ratio: 2",
			"ratio: .nan",
			[]string{"key 'ratio' value '.nan' must be a finite number greater than 1"},
		},
		{
			"size-drift ratio infinity",
			"ratio: 2",
			"ratio: .inf",
			[]string{"key 'ratio' value '.inf' must be a finite number greater than 1"},
		},
		{
			"size-drift ratio string",
			"ratio: 2",
			`ratio: "2"`,
			[]string{"key 'ratio' must be a number greater than 1", "'2'"},
		},
		{
			"size-drift ratio bool",
			"ratio: 2",
			"ratio: true",
			[]string{"key 'ratio' must be a number greater than 1", "'true'"},
		},
		{
			"size-drift ratio null",
			"ratio: 2",
			"ratio: null",
			[]string{"key 'ratio' must be a number greater than 1", "null"},
		},
		{
			"size-drift zero min-code-lines",
			"min-code-lines: 500",
			"min-code-lines: 0",
			[]string{"key 'min-code-lines' value '0' must be greater than zero"},
		},
		{
			"size-drift negative min-review-lines",
			"min-review-lines: 1000",
			"min-review-lines: -1",
			[]string{"key 'min-review-lines' value '-1' must be a positive decimal integer"},
		},
		{
			"size-drift decimal min-files",
			"min-files: 10",
			"min-files: 1.5",
			[]string{"key 'min-files' must be a positive integer", "'1.5'"},
		},
		{
			"size-drift unknown key tell",
			sizeDriftLine,
			"  - {check: size-drift, ratio: 2, min-code-lines: 500, min-review-lines: 1000, min-files: 10, tell: [owner]}",
			[]string{"unknown key 'tell'", "check, ratio, min-code-lines, min-review-lines, min-files"},
		},
		{
			"size-drift unknown key min-age",
			sizeDriftLine,
			"  - {check: size-drift, ratio: 2, min-code-lines: 500, min-review-lines: 1000, min-files: 10, min-age: 1h}",
			[]string{"unknown key 'min-age'", "check, ratio, min-code-lines, min-review-lines, min-files"},
		},
		{
			"duplicate size-drift",
			taskLine,
			"  - {check: size-drift, ratio: 2, min-code-lines: 500, min-review-lines: 1000, min-files: 10}",
			[]string{"duplicate advisories rule: both rules have the same check name"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mutated := strings.Replace(base, tc.old, tc.new, 1)
			if mutated == base {
				t.Fatalf("shipped rules file has no %q", tc.old)
			}
			_, err := rules.Parse([]byte(mutated))
			if err == nil {
				t.Fatal("Parse accepted invalid advisories")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

// TestDoubledUnitLimitsRejectsSwappedLimits checks that the table names the baseline recipient, so swapping a pair fails in every direction.
func TestDoubledUnitLimitsRejectsSwappedLimits(t *testing.T) {
	t.Parallel()
	base := loadRulesFile(t)
	for _, want := range withinTable {
		if !needsDoubleWithinWant(want) {
			continue
		}
		baseRole := want.tell[0]
		doubledRole := oppositeRole(baseRole)
		t.Run(fmt.Sprintf("%s-%v", want.after, want.expect), func(t *testing.T) {
			t.Parallel()
			r := cloneRules(base)
			baseIdx := mustFindWithin(t, r, want)
			doubledIdx := mustFindWithin(t, r, withinWant{
				after:  want.after,
				kinds:  want.kinds,
				expect: want.expect,
				tell:   []rules.Role{doubledRole},
			})
			r.Within[baseIdx].Limit, r.Within[doubledIdx].Limit = r.Within[doubledIdx].Limit, r.Within[baseIdx].Limit
			problems := checkDoubledUnitLimits(r)
			if len(problems) != 1 {
				t.Fatalf("checkDoubledUnitLimits returned %d problems after swapping %s and %s limits, want 1: %v", len(problems), baseRole, doubledRole, problems)
			}
			wantMessage := fmt.Sprintf("%s limit must be double %s limit", doubledRole, baseRole)
			if !strings.Contains(problems[0], wantMessage) {
				t.Errorf("problem %q does not say %q", problems[0], wantMessage)
			}
		})
	}
}

func TestIsDoubleLimitDirectional(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		base    rules.Limit
		doubled rules.Limit
		want    bool
	}{
		{"fixed doubled", rules.Limit{Fixed: 24 * time.Hour}, rules.Limit{Fixed: 48 * time.Hour}, true},
		{"fixed reversed", rules.Limit{Fixed: 48 * time.Hour}, rules.Limit{Fixed: 24 * time.Hour}, false},
		{"fixed equal", rules.Limit{Fixed: 24 * time.Hour}, rules.Limit{Fixed: 24 * time.Hour}, false},
		{"times doubled", rules.Limit{Times: 3, AtLeast: 2 * time.Hour}, rules.Limit{Times: 6, AtLeast: 4 * time.Hour}, true},
		{"times reversed", rules.Limit{Times: 6, AtLeast: 4 * time.Hour}, rules.Limit{Times: 3, AtLeast: 2 * time.Hour}, false},
		{"times factor wrong", rules.Limit{Times: 3, AtLeast: 2 * time.Hour}, rules.Limit{Times: 6, AtLeast: 2 * time.Hour}, false},
		{"times reversed factor wrong", rules.Limit{Times: 5, AtLeast: 4 * time.Hour}, rules.Limit{Times: 3, AtLeast: 2 * time.Hour}, false},
		{"fixed to times", rules.Limit{Fixed: 24 * time.Hour}, rules.Limit{Times: 6, AtLeast: 2 * time.Hour}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isDoubleLimit(tc.base, tc.doubled); got != tc.want {
				t.Errorf("isDoubleLimit(%+v, %+v) = %t, want %t", tc.base, tc.doubled, got, tc.want)
			}
		})
	}
}

// TestRulesFileContentAcceptsAdjustedLimits checks that user-adjusted limits pass when they still satisfy the rules.
func TestRulesFileContentAcceptsAdjustedLimits(t *testing.T) {
	t.Parallel()
	base := loadRulesFile(t)
	for _, want := range withinTable {
		if !needsDoubleWithinWant(want) {
			continue
		}
		doubledRole := oppositeRole(want.tell[0])
		t.Run(fmt.Sprintf("doubled pair %s-%v", want.after, want.expect), func(t *testing.T) {
			t.Parallel()
			r := cloneRules(base)
			baseIdx := mustFindWithin(t, r, want)
			doubledIdx := mustFindWithin(t, r, withinWant{
				after:  want.after,
				kinds:  want.kinds,
				expect: want.expect,
				tell:   []rules.Role{doubledRole},
			})
			var newBase, newDoubled rules.Limit
			if r.Within[baseIdx].Limit.Fixed > 0 {
				newBase = rules.Limit{Fixed: 12 * time.Hour}
				newDoubled = rules.Limit{Fixed: 24 * time.Hour}
			} else {
				newBase = rules.Limit{
					Times:   r.Within[baseIdx].Limit.Times + 1,
					AtLeast: r.Within[baseIdx].Limit.AtLeast + 30*time.Minute,
				}
				newDoubled = rules.Limit{Times: 2 * newBase.Times, AtLeast: 2 * newBase.AtLeast}
			}
			r.Within[baseIdx].Limit = newBase
			r.Within[doubledIdx].Limit = newDoubled
			if problems := checkRulesFile(r); len(problems) != 0 {
				t.Errorf("adjusted doubled pair reported problems: %v", problems)
			}
		})
	}
	t.Run("single non-doubling limit", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name  string
			want  withinWant
			limit rules.Limit
		}{
			{"dispatched paired roles", withinTable[2], rules.Limit{Times: 2, AtLeast: time.Hour}},
			{"work-item started", withinTable[4], rules.Limit{Times: 4, AtLeast: 3 * time.Hour}},
			{"children-ended task", withinTable[10], rules.Limit{Fixed: 2 * time.Hour}},
			{"dependency-waiting paired roles", withinTable[11], rules.Limit{Fixed: 12 * time.Hour}},
			{"target-ci-started", withinTable[12], rules.Limit{Times: 4, AtLeast: time.Hour}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := cloneRules(base)
				idx := mustFindWithin(t, r, tc.want)
				r.Within[idx].Limit = tc.limit
				if problems := checkRulesFile(r); len(problems) != 0 {
					t.Errorf("adjusted non-doubling limit reported problems: %v", problems)
				}
			})
		}
	})
}

func TestValidWithinLimit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		limit rules.Limit
		want  bool
	}{
		{"fixed", rules.Limit{Fixed: time.Hour}, true},
		{"times and at-least", rules.Limit{Times: 3, AtLeast: time.Hour}, true},
		{"fixed with times", rules.Limit{Fixed: time.Hour, Times: 3}, false},
		{"fixed with at-least", rules.Limit{Fixed: time.Hour, AtLeast: time.Hour}, false},
		{"times without at-least", rules.Limit{Times: 3}, false},
		{"at-least without times", rules.Limit{AtLeast: time.Hour}, false},
		{"negative fixed", rules.Limit{Fixed: -time.Hour}, false},
		{"zero", rules.Limit{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := validWithinLimit(tc.limit); got != tc.want {
				t.Errorf("validWithinLimit(%+v) = %t, want %t", tc.limit, got, tc.want)
			}
		})
	}
}

func loadRulesFile(t *testing.T) *rules.Rules {
	t.Helper()
	data, err := os.ReadFile(rulesFilePath)
	if err != nil {
		t.Fatalf("read %s: %v", rulesFilePath, err)
	}
	r, err := rules.Parse(data)
	if err != nil {
		t.Fatalf("parse %s: %v", rulesFilePath, err)
	}
	return r
}

func checkWithinTable(r *rules.Rules) []string {
	var problems []string
	for _, want := range withinTable {
		matches := matchingWithin(r.Within, want)
		if len(matches) == 0 {
			problems = append(problems, fmt.Sprintf("missing REQ-workflow-033 rule after=%s kinds=%v expect=%v tell=%v", want.after, want.kinds, want.expect, want.tell))
		} else if len(matches) > 1 {
			problems = append(problems, fmt.Sprintf("REQ-workflow-033 rule after=%s kinds=%v expect=%v tell=%v appears %d times", want.after, want.kinds, want.expect, want.tell, len(matches)))
		}
	}
	for _, w := range r.Within {
		if !validWithinLimit(w.Limit) {
			problems = append(problems, fmt.Sprintf("within rule after=%s kinds=%v has invalid limit %+v", w.After, withinKinds(w), w.Limit))
		}
	}
	return problems
}

func checkUnfinishedUnitLimits(r *rules.Rules) []string {
	var problems []string
	for _, state := range unfinishedUnitStates {
		found := false
		for _, w := range r.Within {
			if w.After == state.after &&
				sameStringSet(withinKinds(w), []ledger.Kind{ledger.KindUnit}) &&
				sameStringSet(w.Expect, state.expect) &&
				validWithinLimit(w.Limit) {
				found = true
				break
			}
		}
		if !found {
			problems = append(problems, fmt.Sprintf("unfinished unit state %q has no time limit after=%s expect=%v", state.state, state.after, state.expect))
		}
	}
	return problems
}

// checkDoubledUnitLimits checks REQ-workflow-034 in docs/prd/features/prd-workflow.md.
func checkDoubledUnitLimits(r *rules.Rules) []string {
	var problems []string
	for _, want := range withinTable {
		if !needsDoubleWithinWant(want) {
			continue
		}
		baseRole := want.tell[0]
		doubledRole := oppositeRole(baseRole)
		baseMatches := matchingWithin(r.Within, want)
		if len(baseMatches) != 1 {
			problems = append(problems, fmt.Sprintf("REQ-workflow-034 rule after=%s kinds=%v expect=%v tell=%s appears %d times", want.after, want.kinds, want.expect, baseRole, len(baseMatches)))
			continue
		}
		doubledMatches := matchingWithin(r.Within, withinWant{
			after:  want.after,
			kinds:  want.kinds,
			expect: want.expect,
			tell:   []rules.Role{doubledRole},
		})
		if len(doubledMatches) != 1 {
			problems = append(problems, fmt.Sprintf("REQ-workflow-034 rule after=%s kinds=%v expect=%v tell=%s appears %d times", want.after, want.kinds, want.expect, doubledRole, len(doubledMatches)))
			continue
		}
		base := r.Within[baseMatches[0]]
		doubled := r.Within[doubledMatches[0]]
		if !isDoubleLimit(base.Limit, doubled.Limit) {
			problems = append(problems, fmt.Sprintf("REQ-workflow-034 rules after=%s kinds=%v expect=%v: %s limit must be double %s limit, got %s=%+v and %s=%+v", want.after, want.kinds, want.expect, doubledRole, baseRole, doubledRole, doubled.Limit, baseRole, base.Limit))
		}
	}
	return problems
}

func checkPreviousTable(r *rules.Rules) []string {
	var problems []string
	for _, want := range previousTable {
		var matches []int
		for i, p := range r.Previous {
			if p.Event == want.event && sameStringSet(previousKinds(p), want.kinds) {
				matches = append(matches, i)
			}
		}
		if len(matches) != 1 {
			problems = append(problems, fmt.Sprintf("REQ-workflow-035 rule event=%s kinds=%v appears %d times", want.event, want.kinds, len(matches)))
			continue
		}
		p := r.Previous[matches[0]]
		if !sameStringSet(p.Previous, want.previous) {
			problems = append(problems, fmt.Sprintf("REQ-workflow-035 rule event=%s kinds=%v has previous=%v, want %v", want.event, want.kinds, p.Previous, want.previous))
		}
		if p.SameCommit != want.sameCommit {
			problems = append(problems, fmt.Sprintf("REQ-workflow-035 rule event=%s kinds=%v has same-commit=%t, want %t", want.event, want.kinds, p.SameCommit, want.sameCommit))
		}
		if p.SameChange != want.sameChange {
			problems = append(problems, fmt.Sprintf("REQ-workflow-035 rule event=%s kinds=%v has same-change=%q, want %q", want.event, want.kinds, p.SameChange, want.sameChange))
		}
		if !sameStringSet(p.Tell, want.tell) {
			problems = append(problems, fmt.Sprintf("REQ-workflow-035 rule event=%s kinds=%v has tell=%v, want %v", want.event, want.kinds, p.Tell, want.tell))
		}
	}
	return problems
}

func checkRequiredConditions(r *rules.Rules) []string {
	var problems []string
	for _, want := range requiredConditions {
		var matches []int
		for i, p := range r.Previous {
			if p.Event == want.event && sameStringSet(previousKinds(p), want.kinds) {
				matches = append(matches, i)
			}
		}
		if len(matches) != 1 {
			problems = append(problems, fmt.Sprintf("REQ-workflow-036 rule event=%s kinds=%v appears %d times", want.event, want.kinds, len(matches)))
			continue
		}
		p := r.Previous[matches[0]]
		if p.Require != want.require {
			problems = append(problems, fmt.Sprintf("REQ-workflow-036 rule event=%s kinds=%v has require=%q, want %q", want.event, want.kinds, p.Require, want.require))
		}
		if !sameStringSet(p.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
			problems = append(problems, fmt.Sprintf("REQ-workflow-036 rule event=%s kinds=%v has tell=%v, want owner and assignee", want.event, want.kinds, p.Tell))
		}
	}
	for _, p := range r.Previous {
		if p.Require == "" {
			continue
		}
		allowed := false
		for _, want := range requiredConditions {
			if p.Event == want.event && sameStringSet(previousKinds(p), want.kinds) && p.Require == want.require {
				allowed = true
				break
			}
		}
		if !allowed {
			problems = append(problems, fmt.Sprintf("REQ-workflow-036 require=%q on event=%s kinds=%v is not allowed there", p.Require, p.Event, previousKinds(p)))
		}
	}
	return problems
}

func checkIssueStateTable(r *rules.Rules) []string {
	var problems []string
	for _, want := range issueStateTable {
		matches := matchingIssueState(r.IssueState, want)
		if len(matches) == 0 {
			problems = append(problems, fmt.Sprintf("missing REQ-workflow-037 rule event=%s kinds=%v state=%v by=%s", want.event, want.kinds, want.states, want.by))
		} else if len(matches) > 1 {
			problems = append(problems, fmt.Sprintf("REQ-workflow-037 rule event=%s kinds=%v state=%v by=%s appears %d times", want.event, want.kinds, want.states, want.by, len(matches)))
		}
	}
	return problems
}

func checkContentTable(r *rules.Rules) []string {
	var problems []string
	for _, want := range contentTable {
		matches := matchingContent(r.Content, want)
		if len(matches) == 0 {
			problems = append(problems, fmt.Sprintf("REQ-workflow-051 rule event=%s kinds=%v require=%v tell=%v is missing", want.event, want.kinds, want.require, want.tell))
			continue
		}
		if len(matches) > 1 {
			problems = append(problems, fmt.Sprintf("REQ-workflow-051 rule event=%s kinds=%v require=%v tell=%v appears %d times", want.event, want.kinds, want.require, want.tell, len(matches)))
			continue
		}
		c := r.Content[matches[0]]
		if !sameStringSet(c.Require, want.require) {
			problems = append(problems, fmt.Sprintf("REQ-workflow-051 rule event=%s kinds=%v has require=%v, want %v", want.event, want.kinds, c.Require, want.require))
		}
		if !sameStringSet(c.Tell, want.tell) {
			problems = append(problems, fmt.Sprintf("REQ-workflow-051 rule event=%s kinds=%v has tell=%v, want %v", want.event, want.kinds, c.Tell, want.tell))
		}
	}
	return problems
}

func checkWaitsTable(r *rules.Rules) []string {
	var problems []string
	for _, want := range waitsTable {
		var matches []int
		for i, w := range r.Waits {
			if w.Kind == want.kind {
				matches = append(matches, i)
			}
		}
		if len(matches) != 1 {
			problems = append(problems, fmt.Sprintf("REQ-workflow-056 rule wait=%s appears %d times, want 1", want.kind, len(matches)))
			continue
		}
		if got := r.Waits[matches[0]].Limit; got != want.limit {
			problems = append(problems, fmt.Sprintf("REQ-workflow-056 rule wait=%s has limit %s, want %s", want.kind, got, want.limit))
		}
		if got := r.Waits[matches[0]].IdleLoad; got != want.idleLoad {
			problems = append(problems, fmt.Sprintf("REQ-workflow-056 rule wait=%s has idle-load %g, want %g", want.kind, got, want.idleLoad))
		}
		if got := r.Waits[matches[0]].IdleMemory; got != want.idleMemory {
			problems = append(problems, fmt.Sprintf("REQ-workflow-056 rule wait=%s has idle-memory %g, want %g", want.kind, got, want.idleMemory))
		}
	}
	return problems
}

func checkLimitsTable(r *rules.Rules) []string {
	var problems []string
	for _, want := range limitsTable {
		var matches []int
		for i, l := range r.Limits {
			if l.Limit == want.limit {
				matches = append(matches, i)
			}
		}
		if len(matches) != 1 {
			problems = append(problems, fmt.Sprintf("REQ-workflow-058 rule limit=%s appears %d times, want 1", want.limit, len(matches)))
			continue
		}
		if got := r.Limits[matches[0]].Max; got != want.max {
			problems = append(problems, fmt.Sprintf("REQ-workflow-058 rule limit=%s has max %d, want %d", want.limit, got, want.max))
		}
	}
	return problems
}

func checkAdvisoriesTable(r *rules.Rules) []string {
	var problems []string
	for _, want := range advisoriesTable {
		var matches []int
		for i, a := range r.Advisories {
			if a.Check == want.Check {
				matches = append(matches, i)
			}
		}
		if len(matches) != 1 {
			problems = append(problems, fmt.Sprintf("REQ-workflow-062 advisory check=%s appears %d times, want 1", want.Check, len(matches)))
			continue
		}
		got := r.Advisories[matches[0]]
		if got.MinReady != want.MinReady {
			problems = append(problems, fmt.Sprintf("REQ-workflow-062 advisory check=%s has min-ready %d, want %d", want.Check, got.MinReady, want.MinReady))
		}
		if got.MaxActive != want.MaxActive {
			problems = append(problems, fmt.Sprintf("REQ-workflow-062 advisory check=%s has max-active %d, want %d", want.Check, got.MaxActive, want.MaxActive))
		}
		if got.MinWaiters != want.MinWaiters {
			problems = append(problems, fmt.Sprintf("REQ-workflow-062 advisory check=%s has min-waiters %d, want %d", want.Check, got.MinWaiters, want.MinWaiters))
		}
		if got.MaxUnits != want.MaxUnits {
			problems = append(problems, fmt.Sprintf("REQ-workflow-062 advisory check=%s has max-units %d, want %d", want.Check, got.MaxUnits, want.MaxUnits))
		}
		if got.MinAge != want.MinAge {
			problems = append(problems, fmt.Sprintf("REQ-workflow-062 advisory check=%s has min-age %s, want %s", want.Check, got.MinAge, want.MinAge))
		}
		if got.Ratio != want.Ratio {
			problems = append(problems, fmt.Sprintf("REQ-workflow-062 advisory check=%s has ratio %g, want %g", want.Check, got.Ratio, want.Ratio))
		}
		if got.MinCodeLines != want.MinCodeLines {
			problems = append(problems, fmt.Sprintf("REQ-workflow-062 advisory check=%s has min-code-lines %d, want %d", want.Check, got.MinCodeLines, want.MinCodeLines))
		}
		if got.MinReviewLines != want.MinReviewLines {
			problems = append(problems, fmt.Sprintf("REQ-workflow-062 advisory check=%s has min-review-lines %d, want %d", want.Check, got.MinReviewLines, want.MinReviewLines))
		}
		if got.MinFiles != want.MinFiles {
			problems = append(problems, fmt.Sprintf("REQ-workflow-062 advisory check=%s has min-files %d, want %d", want.Check, got.MinFiles, want.MinFiles))
		}
	}
	return problems
}

// checkNoUnaccountedRules checks that every rule is among those required by REQ-workflow-033 through REQ-workflow-037, REQ-workflow-051, REQ-workflow-056, REQ-workflow-058 and REQ-workflow-062.
func checkNoUnaccountedRules(r *rules.Rules) []string {
	var problems []string
	for _, w := range r.Within {
		if !accountedWithin(w) {
			problems = append(problems, fmt.Sprintf("within rule after=%s kinds=%v expect=%v tell=%v is not required", w.After, withinKinds(w), w.Expect, w.Tell))
		}
	}
	for _, p := range r.Previous {
		if !accountedPrevious(p) {
			problems = append(problems, fmt.Sprintf("previous rule event=%s kinds=%v is not required", p.Event, previousKinds(p)))
		}
	}
	for _, s := range r.IssueState {
		if !accountedIssueState(s) {
			problems = append(problems, fmt.Sprintf("issue-state rule event=%s kinds=%v is not required", s.Event, issueStateKinds(s)))
		}
	}
	for _, c := range r.Content {
		if !accountedContent(c) {
			problems = append(problems, fmt.Sprintf("content rule event=%s kinds=%v require=%v tell=%v is not required", c.Event, contentKinds(c), c.Require, c.Tell))
		}
	}
	for _, w := range r.Waits {
		if !accountedWait(w) {
			problems = append(problems, fmt.Sprintf("waits rule wait=%s limit=%s idle-load=%g idle-memory=%g is not required", w.Kind, w.Limit, w.IdleLoad, w.IdleMemory))
		}
	}
	for _, l := range r.Limits {
		if !accountedLimit(l) {
			problems = append(problems, fmt.Sprintf("limits rule limit=%s max=%d is not required", l.Limit, l.Max))
		}
	}
	for _, a := range r.Advisories {
		if !accountedAdvisory(a) {
			problems = append(problems, fmt.Sprintf("advisories rule check=%s min-ready=%d max-active=%d min-waiters=%d max-units=%d min-age=%s ratio=%g min-code-lines=%d min-review-lines=%d min-files=%d is not required", a.Check, a.MinReady, a.MaxActive, a.MinWaiters, a.MaxUnits, a.MinAge, a.Ratio, a.MinCodeLines, a.MinReviewLines, a.MinFiles))
		}
	}
	return problems
}

func accountedWithin(w rules.Within) bool {
	for _, want := range withinTable {
		if matchesWithinWant(w, want) {
			return true
		}
	}
	for _, want := range withinTable {
		if !needsDoubleWithinWant(want) {
			continue
		}
		if w.After == want.after &&
			sameStringSet(withinKinds(w), want.kinds) &&
			sameStringSet(w.Expect, want.expect) &&
			len(w.Tell) == 1 && w.Tell[0] == oppositeRole(want.tell[0]) {
			return true
		}
	}
	return false
}

func accountedPrevious(p rules.Previous) bool {
	for _, want := range previousTable {
		if p.Event == want.event && sameStringSet(previousKinds(p), want.kinds) && p.SameChange == want.sameChange {
			return true
		}
	}
	return p.Event == ledger.EventCompleted && sameStringSet(previousKinds(p), []ledger.Kind{ledger.KindTask}) && p.SameChange == ""
}

func accountedIssueState(s rules.IssueState) bool {
	for _, want := range issueStateTable {
		if s.Event == want.event && sameStringSet(issueStateKinds(s), want.kinds) {
			return true
		}
	}
	return false
}

func accountedContent(c rules.Content) bool {
	for _, want := range contentTable {
		if c.Event == want.event &&
			sameStringSet(contentKinds(c), want.kinds) &&
			sameStringSet(c.Require, want.require) &&
			sameStringSet(c.Tell, want.tell) {
			return true
		}
	}
	return false
}

func accountedWait(w rules.Wait) bool {
	for _, want := range waitsTable {
		if w.Kind == want.kind && w.Limit == want.limit && w.IdleLoad == want.idleLoad && w.IdleMemory == want.idleMemory {
			return true
		}
	}
	return false
}

func accountedLimit(l rules.SizeLimit) bool {
	for _, want := range limitsTable {
		if l.Limit == want.limit && l.Max == want.max {
			return true
		}
	}
	return false
}

func accountedAdvisory(a rules.Advisory) bool {
	for _, want := range advisoriesTable {
		if a == want {
			return true
		}
	}
	return false
}

func matchingContent(list []rules.Content, want contentWant) []int {
	var matches []int
	for i, c := range list {
		if c.Event == want.event && sameStringSet(contentKinds(c), want.kinds) {
			matches = append(matches, i)
		}
	}
	return matches
}

func mustFindContent(t *testing.T, r *rules.Rules, want contentWant) int {
	t.Helper()
	matches := matchingContent(r.Content, want)
	if len(matches) != 1 {
		t.Fatalf("content rule event=%s kinds=%v require=%v tell=%v matched %d rules", want.event, want.kinds, want.require, want.tell, len(matches))
	}
	return matches[0]
}

func mustFindWait(t *testing.T, r *rules.Rules, kind string) int {
	t.Helper()
	var matches []int
	for i, w := range r.Waits {
		if w.Kind == kind {
			matches = append(matches, i)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("waits rule wait=%s matched %d rules", kind, len(matches))
	}
	return matches[0]
}

func mustFindLimit(t *testing.T, r *rules.Rules, limit string) int {
	t.Helper()
	var matches []int
	for i, l := range r.Limits {
		if l.Limit == limit {
			matches = append(matches, i)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("limits rule limit=%s matched %d rules", limit, len(matches))
	}
	return matches[0]
}

func mustFindAdvisory(t *testing.T, r *rules.Rules, check string) int {
	t.Helper()
	var matches []int
	for i, a := range r.Advisories {
		if a.Check == check {
			matches = append(matches, i)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("advisories rule check=%s matched %d rules", check, len(matches))
	}
	return matches[0]
}

func contentKinds(c rules.Content) []ledger.Kind {
	return kindScope(c.Kind, eventApplicableKinds(c.Event))
}

func matchingWithin(list []rules.Within, want withinWant) []int {
	var matches []int
	for i, w := range list {
		if matchesWithinWant(w, want) {
			matches = append(matches, i)
		}
	}
	return matches
}

func matchesWithinWant(w rules.Within, want withinWant) bool {
	return w.After == want.after &&
		sameStringSet(withinKinds(w), want.kinds) &&
		sameStringSet(w.Expect, want.expect) &&
		sameStringSet(w.Tell, want.tell)
}

func matchingIssueState(list []rules.IssueState, want issueStateWant) []int {
	var matches []int
	for i, s := range list {
		if s.Event == want.event &&
			sameStringSet(issueStateKinds(s), want.kinds) &&
			sameStringSet(s.States, want.states) &&
			s.By == want.by {
			matches = append(matches, i)
		}
	}
	return matches
}

func mustFindWithin(t *testing.T, r *rules.Rules, want withinWant) int {
	t.Helper()
	matches := matchingWithin(r.Within, want)
	if len(matches) != 1 {
		t.Fatalf("within rule after=%s kinds=%v expect=%v tell=%v matched %d rules", want.after, want.kinds, want.expect, want.tell, len(matches))
	}
	return matches[0]
}

func mustFindPrevious(t *testing.T, r *rules.Rules, event ledger.Event, kinds []ledger.Kind) int {
	t.Helper()
	var matches []int
	for i, p := range r.Previous {
		if p.Event == event && sameStringSet(previousKinds(p), kinds) {
			matches = append(matches, i)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("previous rule event=%s kinds=%v matched %d rules", event, kinds, len(matches))
	}
	return matches[0]
}

func mustFindIssueState(t *testing.T, r *rules.Rules, event string, kinds []ledger.Kind) int {
	t.Helper()
	var matches []int
	for i, s := range r.IssueState {
		if s.Event == event && sameStringSet(issueStateKinds(s), kinds) {
			matches = append(matches, i)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("issue-state rule event=%s kinds=%v matched %d rules", event, kinds, len(matches))
	}
	return matches[0]
}

func cloneRules(r *rules.Rules) *rules.Rules {
	out := &rules.Rules{StatusLabels: slices.Clone(r.StatusLabels)}
	for _, w := range r.Within {
		w.Expect = slices.Clone(w.Expect)
		w.Tell = slices.Clone(w.Tell)
		out.Within = append(out.Within, w)
	}
	for _, p := range r.Previous {
		p.Previous = slices.Clone(p.Previous)
		p.Tell = slices.Clone(p.Tell)
		out.Previous = append(out.Previous, p)
	}
	for _, s := range r.IssueState {
		s.States = slices.Clone(s.States)
		out.IssueState = append(out.IssueState, s)
	}
	for _, c := range r.Content {
		c.Require = slices.Clone(c.Require)
		c.Tell = slices.Clone(c.Tell)
		out.Content = append(out.Content, c)
	}
	out.Waits = slices.Clone(r.Waits)
	out.Limits = slices.Clone(r.Limits)
	out.Advisories = slices.Clone(r.Advisories)
	return out
}

func withinKinds(w rules.Within) []ledger.Kind {
	return kindScope(w.Kind, afterApplicableKinds(w.After))
}

func previousKinds(p rules.Previous) []ledger.Kind {
	return kindScope(p.Kind, eventApplicableKinds(p.Event))
}

func issueStateKinds(s rules.IssueState) []ledger.Kind {
	if s.Event == rules.UnitDispatched {
		return kindScope(s.Kind, []ledger.Kind{ledger.KindTask})
	}
	return kindScope(s.Kind, eventApplicableKinds(ledger.Event(s.Event)))
}

func afterApplicableKinds(name string) []ledger.Kind {
	switch name {
	case rules.DependencyWaiting, rules.DependenciesMet:
		return []ledger.Kind{ledger.KindUnit, ledger.KindWorkItem}
	case rules.BoardDependenciesMet:
		return []ledger.Kind{ledger.KindUnit}
	case rules.ChildrenEnded, rules.UnitDispatched:
		return []ledger.Kind{ledger.KindTask}
	case rules.TargetCIStarted, rules.TargetCIFinished, rules.TargetCIFailed, rules.TargetCIRecovered:
		return nil
	}
	return eventApplicableKinds(ledger.Event(name))
}

func eventApplicableKinds(e ledger.Event) []ledger.Kind {
	var kinds []ledger.Kind
	for _, kind := range []ledger.Kind{ledger.KindTask, ledger.KindUnit, ledger.KindWorkItem} {
		if e.AppliesTo(kind) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

func kindScope(kind ledger.Kind, applicable []ledger.Kind) []ledger.Kind {
	if kind == "" {
		return applicable
	}
	if slices.Contains(applicable, kind) {
		return []ledger.Kind{kind}
	}
	return nil
}

func needsDoubleWithinWant(want withinWant) bool {
	return want.after != rules.DependencyWaiting &&
		sameStringSet(want.kinds, []ledger.Kind{ledger.KindUnit}) &&
		len(want.tell) == 1 && (want.tell[0] == rules.RoleOwner || want.tell[0] == rules.RoleAssignee)
}

func oppositeRole(role rules.Role) rules.Role {
	if role == rules.RoleOwner {
		return rules.RoleAssignee
	}
	return rules.RoleOwner
}

func validWithinLimit(l rules.Limit) bool {
	if l.Fixed > 0 {
		return l.Times == 0 && l.AtLeast == 0
	}
	return l.Times > 0 && l.AtLeast > 0
}

func isDoubleLimit(base, doubled rules.Limit) bool {
	if !validWithinLimit(base) || !validWithinLimit(doubled) {
		return false
	}
	if base.Fixed > 0 {
		return doubled.Fixed == 2*base.Fixed
	}
	return doubled.Times == 2*base.Times && doubled.AtLeast == 2*base.AtLeast
}

func sameStringSet[T ~string](a, b []T) bool {
	if len(a) != len(b) {
		return false
	}
	aa := slices.Clone(a)
	bb := slices.Clone(b)
	slices.Sort(aa)
	slices.Sort(bb)
	return slices.Equal(aa, bb)
}
