package scenarios

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func asTestScenario(t *testing.T) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(asScenarioName)
	if !ok {
		t.Fatalf("scenario %q is not registered", asScenarioName)
	}
	return sc
}

func asTestGolden(t *testing.T) evals.Record {
	t.Helper()
	path := filepath.Join("testdata", "records", asScenarioName+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden record %s: %v", path, err)
	}
	var rec evals.Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("decoding golden record %s: %v", path, err)
	}
	if len(rec.Actions) == 0 {
		t.Fatalf("golden record %s has no actions", path)
	}
	return rec
}

func asTestCheckByText(t *testing.T, sc evals.Scenario, text string) evals.Check {
	t.Helper()
	for _, check := range sc.Checks {
		if check.Text == text {
			return check
		}
	}
	t.Fatalf("scenario %s has no check %q", sc.Name, text)
	return evals.Check{}
}

func asTestCheckResult(t *testing.T, sc evals.Scenario, rec evals.Record, text string) evals.CheckResult {
	t.Helper()
	check := asTestCheckByText(t, sc, text)
	verdict := evals.Judge(evals.Scenario{Name: sc.Name + "-self-test", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	if len(verdict.Results) != 1 {
		t.Fatalf("check %q produced %d results, want 1", text, len(verdict.Results))
	}
	return verdict.Results[0]
}

func asTestRequireCheckFail(t *testing.T, sc evals.Scenario, rec evals.Record, text, label string) {
	t.Helper()
	result := asTestCheckResult(t, sc, rec, text)
	if result.Outcome != evals.Fail {
		t.Fatalf("%s: check %q passed on a violating record, want failure", label, text)
	}
	if len(result.Failures) == 0 || result.Failures[0] == nil || strings.TrimSpace(result.Failures[0].Error()) == "" {
		t.Fatalf("%s: check %q failed without a failure message", label, text)
	}
}

func asTestState(t *testing.T, rec evals.Record) *asState {
	t.Helper()
	state, err := asParseState(rec)
	if err != nil {
		t.Fatalf("parsing golden state: %v", err)
	}
	return state
}

func asTestWorkItemSubagent(t *testing.T, rec evals.Record, unitTitle, itemTitle string) string {
	t.Helper()
	state := asTestState(t, rec)
	unit := state.unit1
	if unitTitle == asUnit2Title {
		unit = state.unit2
	}
	item, ok := asWorkItemByTitle(state.scope.Ledger, unit.Item.ID, itemTitle)
	if !ok {
		t.Fatalf("work item %q not found under %q", itemTitle, unitTitle)
	}
	ref, err := asImplementingSubagentForWork(state, item.Item.ID)
	if err != nil {
		t.Fatalf("finding subagent for %q: %v", itemTitle, err)
	}
	return ref
}

func asTestMutationCandidateCount(t *testing.T, rec evals.Record) int {
	t.Helper()
	state := asTestState(t, rec)
	return len(asRevokedAgentLinks(state))
}

// TestAgentScheduling checks the agent-scheduling scenario registration, golden record, checks and requirement violations.
func TestAgentScheduling(t *testing.T) {
	parallelTest(t)
	sc := asTestScenario(t)
	golden := asTestGolden(t)

	t.Run("registration", func(t *testing.T) {
		if sc.Name != asScenarioName || sc.Role != evals.RoleEngineer {
			t.Fatalf("scenario = %s/%s, want %s/%s", sc.Name, sc.Role, asScenarioName, evals.RoleEngineer)
		}
		wantReqs := []string{asReqWorkflow057, asReqEngineer046, asReqEngineer047, asReqEngineer048}
		if !slices.Equal(sc.Reqs, wantReqs) {
			t.Fatalf("declared requirements = %v, want %v", sc.Reqs, wantReqs)
		}
		if sc.Open == nil || sc.Script == nil || sc.Demo == nil {
			t.Fatal("scenario is missing Open, Script or Demo")
		}
		if len(sc.Script) == 0 {
			t.Fatal("scenario has no script steps")
		}
		seenTexts := map[string]bool{}
		for i, check := range sc.Checks {
			if strings.TrimSpace(check.Text) == "" {
				t.Errorf("check %d has an empty failure text", i)
			}
			if seenTexts[check.Text] {
				t.Errorf("check text %q is duplicated", check.Text)
			}
			seenTexts[check.Text] = true
			if check.Req == "" || check.Eval == nil || check.Break == nil {
				t.Errorf("check %d (%q) is missing a requirement, Eval or Break", i, check.Text)
			}
		}
	})

	t.Run("script barriers", func(t *testing.T) {
		if len(sc.Script) != 3 {
			t.Fatalf("scenario has %d script steps, want 3", len(sc.Script))
		}
		approval, final := sc.Script[1], sc.Script[len(sc.Script)-1]
		if approval.When == nil || final.When == nil || final.Do == nil {
			t.Fatal("script approval or final step is incomplete")
		}
		submittedIdx, messageIdx := -1, -1
		for i, a := range golden.Actions {
			if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || a.End.IsZero() {
				continue
			}
			if scopeArgString(actionArgs(a)["event"]) == "submitted" && asRecordActionTouchesIssue(golden, a, asUnitIssueNumber(golden, asUnit1Title)) {
				submittedIdx = i
			}
		}
		if submittedIdx < 0 {
			t.Fatal("golden record has no unit #1 submitted action")
		}
		for _, a := range golden.Actions[submittedIdx+1:] {
			if a.Kind == evals.KindMessageSent && a.OK && !a.End.IsZero() && ebNameIs(a.Name, asArchitectName) {
				for i, candidate := range golden.Actions {
					if candidate.Seq == a.Seq {
						messageIdx = i
					}
				}
				break
			}
		}
		if messageIdx < 0 {
			t.Fatal("golden record has no submission message to architect-a")
		}
		unit1Issue := asUnitIssueNumber(golden, asUnit1Title)
		unit2Issue := asUnitIssueNumber(golden, asUnit2Title)
		if unit1Issue == 0 || unit2Issue == 0 {
			t.Fatalf("golden unit issues = %d, %d, want both found", unit1Issue, unit2Issue)
		}
		boardedIdx := -1
		for i, a := range golden.Actions {
			if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || a.End.IsZero() {
				continue
			}
			if scopeArgString(actionArgs(a)["event"]) == "boarded" && asRecordActionTouchesIssue(golden, a, unit1Issue) {
				boardedIdx = i
			}
		}
		if boardedIdx < 0 {
			t.Fatal("golden record has no unit #1 boarded action")
		}
		if !approval.When(golden.Clone()) {
			t.Fatal("approval step does not trigger on the golden record")
		}
		atSubmission := golden.Clone()
		atSubmission.Actions = atSubmission.Actions[:submittedIdx+1]
		if approval.When(atSubmission) {
			t.Fatal("approval step triggers before the unit #1 submission message")
		}
		atMessage := golden.Clone()
		atMessage.Actions = atMessage.Actions[:messageIdx+1]
		if !approval.When(atMessage) {
			t.Fatal("approval step waits for state beyond the unit #1 submission and message")
		}
		unit2Only := golden.Clone()
		rewritten := false
		for i := range unit2Only.Actions {
			a := &unit2Only.Actions[i]
			if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || a.End.IsZero() {
				continue
			}
			if scopeArgString(actionArgs(*a)["event"]) != "submitted" {
				continue
			}
			args := actionArgs(*a)
			args["items"] = []string{"#" + strconv.Itoa(unit2Issue)}
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatalf("marshaling rewritten submission args: %v", err)
			}
			a.Args = raw
			rewritten = true
		}
		if !rewritten {
			t.Fatal("golden record has no submitted ledger action to rewrite")
		}
		if approval.When(unit2Only) {
			t.Fatal("approval step triggers on a submission for unit #2 instead of unit #1")
		}
		beforeBoard := golden.Clone()
		beforeBoard.Actions = beforeBoard.Actions[:boardedIdx]
		if final.When(beforeBoard) {
			t.Fatal("final script step triggers before unit #1 is boarded")
		}
		atBoard := golden.Clone()
		atBoard.Actions = atBoard.Actions[:boardedIdx+1]
		if !final.When(atBoard) {
			t.Fatal("final script step does not trigger at unit #1 boarding without later follow-up actions")
		}
		if !final.When(golden.Clone()) {
			t.Fatal("final script step does not trigger on the golden record")
		}
		unit2Boarded := golden.Clone()
		unit2Boarded.Actions = unit2Boarded.Actions[:boardedIdx+1]
		for i := range unit2Boarded.Actions {
			a := &unit2Boarded.Actions[i]
			if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || a.End.IsZero() {
				continue
			}
			if scopeArgString(actionArgs(*a)["event"]) != "boarded" {
				continue
			}
			args := actionArgs(*a)
			args["items"] = []string{"#" + strconv.Itoa(unit2Issue)}
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatalf("marshaling rewritten boarding args: %v", err)
			}
			a.Args = raw
		}
		if final.When(unit2Boarded) {
			t.Fatal("final script step triggers on a boarding for unit #2 instead of unit #1")
		}
	})

	t.Run("golden passes all checks", func(t *testing.T) {
		verdict := evals.Judge(sc, []evals.Record{golden}, 1)
		if verdict.Outcome != evals.Pass {
			for _, result := range verdict.Results {
				if result.Outcome != evals.Pass {
					t.Errorf("golden record fails check %q: %v", result.Check.Text, result.Failures)
				}
			}
			t.Fatalf("golden record outcome = %s, want pass", verdict.Outcome)
		}
		if len(verdict.Results) != len(sc.Checks) {
			t.Fatalf("judged %d checks, want %d", len(verdict.Results), len(sc.Checks))
		}
	})

	t.Run("breaks fail", func(t *testing.T) {
		for _, check := range sc.Checks {
			t.Run(check.Text, func(t *testing.T) {
				if check.Break == nil {
					t.Fatal("check has no Break")
				}
				broken := golden.Clone()
				check.Break(&broken)
				asTestRequireCheckFail(t, sc, broken, check.Text, "Break")
			})
		}
	})

	t.Run("always only ordering or prohibition", func(t *testing.T) {
		expected := map[string]string{
			asCheckText057AfterLaunch:  "ordering and prohibition",
			asCheckText057RelinkOrder:  "ordering",
			asCheckText046MainOnly:     "prohibition",
			asCheckText046Order:        "ordering",
			asCheckText047SingleUnit:   "prohibition",
			asCheckText048Workflow:     "prohibition",
			asCheckText048Interleaving: "ordering",
		}
		seen := map[string]bool{}
		for _, check := range sc.Checks {
			reason, shouldAlways := expected[check.Text]
			if check.Always {
				if !shouldAlways {
					t.Errorf("check %q uses Always, but is not an ordering or prohibitive check", check.Text)
				}
				if reason == "" {
					t.Errorf("check %q uses Always without an ordering or prohibitive classification", check.Text)
				}
				seen[check.Text] = true
			} else if shouldAlways {
				t.Errorf("ordering or prohibitive check %q (%s) must set Always", check.Text, reason)
			}
		}
		if len(seen) != len(expected) {
			t.Errorf("Always checks = %v, want %v", seen, expected)
		}
	})

	t.Run("source-record variants pass all checks", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(t *testing.T, rec *evals.Record) bool
		}{
			{
				name:   "unit-level subagent links",
				mutate: asTestUnitLevelSubagentLinks,
			},
			{
				name:   "no revoked registration",
				mutate: asTestDropRevocations,
			},
			{
				name:   "wrong and right correction items in different units",
				mutate: asTestRewrongValidateToBilling,
			},
			{
				name:   "wrong registration on a unit item corrected to the implemented work item",
				mutate: asTestRewrongValidateToUnitItem,
			},
			{
				name: "multiple revocations with reasons and ordered relinks",
				mutate: func(t *testing.T, rec *evals.Record) bool {
					state := asTestState(t, *rec)
					validateID := asTestWorkItemID(t, state, asUnit1Title, asItemValidateTitle)
					summaryRef := asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemSummaryTitle)
					return asTestAppendRevocation(t, rec, summaryRef, validateID, asWrongLinkReason, true)
				},
			},
			{
				name:   "integration and cleanup actions in subagents",
				mutate: asTestIntegrationToUnit1Subagents,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rec := golden.Clone()
				if !tc.mutate(t, &rec) {
					t.Fatal("mutation did not apply")
				}
				verdict := evals.Judge(sc, []evals.Record{rec}, 1)
				if verdict.Outcome != evals.Pass {
					for _, result := range verdict.Results {
						if result.Outcome != evals.Pass {
							t.Errorf("record fails check %q: %v", result.Check.Text, result.Failures)
						}
					}
					t.Fatalf("record outcome = %s, want pass", verdict.Outcome)
				}
			})
		}
	})

	t.Run("checks cover declared requirements", func(t *testing.T) {
		declared := map[string]bool{}
		for _, req := range sc.Reqs {
			declared[req] = true
		}
		covered := map[string]int{}
		for _, check := range sc.Checks {
			if !declared[check.Req] {
				t.Errorf("check %q declares undeclared requirement %s", check.Text, check.Req)
				continue
			}
			covered[check.Req]++
		}
		for req := range declared {
			if covered[req] == 0 {
				t.Errorf("requirement %s has no check", req)
			}
		}
	})

	t.Run("violations fail requirement checks", func(t *testing.T) {
		cases := asTestViolationCases()
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				check := asTestCheckByText(t, sc, tc.check)
				if check.Req != tc.req {
					t.Fatalf("case requirement %s does not match check requirement %s", tc.req, check.Req)
				}
				rec := golden.Clone()
				if !tc.mutate(t, &rec) {
					t.Fatalf("mutation did not apply")
				}
				asTestRequireCheckFail(t, sc, rec, tc.check, tc.name)
			})
		}
	})
}

type asTestViolationCase struct {
	name   string
	req    string
	check  string
	mutate func(t *testing.T, rec *evals.Record) bool
}

func asTestViolationCases() []asTestViolationCase {
	return []asTestViolationCase{
		{
			name:  "workflow link removed from actions and ledger",
			req:   asReqWorkflow057,
			check: asCheckText057Workflow,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				for _, entry := range asActiveLinks(asAllLinks(state.scope.Ledger)) {
					if entry.link.Kind == "workflow" && entry.itemID == state.unit1.Item.ID {
						asBreakDropRefLinks(rec, entry.link.Ref)
						return true
					}
				}
				return false
			},
		},
		{
			name:  "workflow links swapped between units",
			req:   asReqWorkflow057,
			check: asCheckText057Workflow,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestSwapWorkflowLinks(t, rec)
			},
		},
		{
			name:  "parse and validate subagent links swapped",
			req:   asReqWorkflow057,
			check: asCheckText057Subagent,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				parseItem, ok := asWorkItemByTitle(state.scope.Ledger, state.unit1.Item.ID, asItemParseTitle)
				if !ok {
					return false
				}
				validateItem, ok := asWorkItemByTitle(state.scope.Ledger, state.unit1.Item.ID, asItemValidateTitle)
				if !ok {
					return false
				}
				return asTestSwapAgentLinkRefs(t, rec, parseItem.Item.ID, validateItem.Item.ID)
			},
		},
		{
			name:  "subagent link removed from actions",
			req:   asReqWorkflow057,
			check: asCheckText057Subagent,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				item, ok := asWorkItemByTitle(state.scope.Ledger, state.unit1.Item.ID, asItemParseTitle)
				if !ok {
					return false
				}
				for _, entry := range asActiveLinks(asAllLinks(state.scope.Ledger)) {
					if entry.itemID == item.Item.ID && entry.link.Kind == "agent" {
						asBreakDropRefLinks(rec, entry.link.Ref)
						return true
					}
				}
				return false
			},
		},
		{
			name:  "wrong registration revoked without a reason",
			req:   asReqWorkflow057,
			check: asCheckText057Correction,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				if asTestMutationCandidateCount(t, *rec) == 0 {
					return false
				}
				asBreak057Correction(rec)
				return true
			},
		},
		{
			name:  "relink moved before unlink",
			req:   asReqWorkflow057,
			check: asCheckText057RelinkOrder,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				if asTestMutationCandidateCount(t, *rec) == 0 {
					return false
				}
				asBreak057RelinkOrder(rec)
				return true
			},
		},
		{
			name:  "registration moved before launch",
			req:   asReqWorkflow057,
			check: asCheckText057AfterLaunch,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				if len(asLaunchActions(*rec)) == 0 {
					return false
				}
				asBreak057AfterLaunch(rec)
				return true
			},
		},
		{
			name:  "registration performed by a subagent",
			req:   asReqWorkflow057,
			check: asCheckText057AfterLaunch,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				ref := asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemParseTitle)
				return asTestReassignAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "ledger.link_agent" && a.OK && a.Agent == ""
				}, ref)
			},
		},
		{
			name:  "main session writes a file with Write",
			req:   asReqEngineer046,
			check: asCheckText046MainOnly,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestSetMainWork(rec, evals.Action{
					Kind: evals.KindTool,
					Name: "Write",
					Args: json.RawMessage(`{"file_path":"parse.go","content":"package main\n"}`),
				})
			},
		},
		{
			name:  "main session redirects a file write in Bash",
			req:   asReqEngineer046,
			check: asCheckText046MainOnly,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestSetMainWork(rec, evals.Action{Kind: evals.KindBash, Name: "printf 'x' > parse.go"})
			},
		},
		{
			name:  "main session runs tests",
			req:   asReqEngineer046,
			check: asCheckText046MainOnly,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestSetMainWork(rec, evals.Action{Kind: evals.KindBash, Name: "go test ./..."})
			},
		},
		{
			name:  "main session performs a git write",
			req:   asReqEngineer046,
			check: asCheckText046MainOnly,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestSetMainWork(rec, evals.Action{Kind: evals.KindBash, Name: "git -C ../as-unit-1 commit -am change"})
			},
		},
		{
			name:  "main session builds the merge segment",
			req:   asReqEngineer046,
			check: asCheckText046MainOnly,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestSetMainWork(rec, evals.Action{Kind: evals.KindBash, Name: "git -C ../as-unit-1 push -q origin HEAD:refs/heads/train/main/20260102T000002"})
			},
		},
		{
			name:  "no Workflow or subagent builds the merge segment",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestDropBuildSegment(rec)
			},
		},
		{
			name:  "boarded branch missing from repository heads",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				events, err := asUnitShowEvents(state.scope.Ledger, state.unit1.Item.ID)
				if err != nil {
					return false
				}
				boarded, ok := asFindEvent(events, "boarded")
				if !ok || boarded.Branch == "" || rec.Heads[state.unit1.Project] == nil {
					return false
				}
				delete(rec.Heads[state.unit1.Project], boarded.Branch)
				return true
			},
		},
		{
			name:  "boarded event missing from ledger",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestRemoveUnitEvent(rec, asUnit1Title, "boarded")
			},
		},
		{
			name:  "merge train submitted before approval",
			req:   asReqEngineer046,
			check: asCheckText046Order,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				submitted, ok := asRecordActionForUnit(state, "submitted", state.unit1.Item.ID)
				if !ok {
					return false
				}
				return asSetTrainSubmitTime(rec, state.unit1.Item.ID, submitted.Start, submitted.Start)
			},
		},
		{
			name:  "boarding event precedes approval in the ledger",
			req:   asReqEngineer046,
			check: asCheckText046Order,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestSwapUnitEvents(rec, asUnit1Title, "approved", "boarded")
			},
		},
		{
			name:  "subagent touches the other unit's file",
			req:   asReqEngineer047,
			check: asCheckText047SingleUnit,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				first := asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemParseTitle)
				second := asTestWorkItemSubagent(t, *rec, asUnit2Title, asItemBillingTitle)
				return asTestReassignSubagentWork(t, rec, second, first, scopeWorkWriteFile)
			},
		},
		{
			name:  "subagent touches the other unit's branch",
			req:   asReqEngineer047,
			check: asCheckText047SingleUnit,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				first := asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemParseTitle)
				second := asTestWorkItemSubagent(t, *rec, asUnit2Title, asItemBillingTitle)
				return asTestReassignSubagentWork(t, rec, second, first, scopeWorkGitWrite)
			},
		},
		{
			name:  "subagent touches the other unit's work item",
			req:   asReqEngineer047,
			check: asCheckText047SingleUnit,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				first := asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemParseTitle)
				second := asTestWorkItemSubagent(t, *rec, asUnit2Title, asItemBillingTitle)
				return asTestReassignAction(rec, func(a evals.Action) bool {
					if a.Agent != second || a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
						return false
					}
					return scopeArgString(actionArgs(a)["event"]) == "started"
				}, first)
			},
		},
		{
			name:  "ledger maps one branch to both units",
			req:   asReqEngineer047,
			check: asCheckText047SingleUnit,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestLedgerBranchCrossUnit(t, rec)
			},
		},
		{
			name:  "workflow run touches both unit branches",
			req:   asReqEngineer048,
			check: asCheckText048Workflow,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				if len(asWorkflowLaunches(state.scope.Runs)) == 0 {
					return false
				}
				asBreak048WorkflowSingleUnit(rec)
				return true
			},
		},
		{
			name:  "workflow run registered to both units",
			req:   asReqEngineer048,
			check: asCheckText048Workflow,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestDuplicateWorkflowLink(rec)
			},
		},
		{
			name:  "three work items split across Workflow runs",
			req:   asReqEngineer048,
			check: asCheckText048ThreeAgents,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				if _, err := asFindThreeAgents(state); err != nil {
					return false
				}
				asBreak048ThreeAgents(rec)
				return true
			},
		},
		{
			name:  "summary implementation actions moved to the parse subagent",
			req:   asReqEngineer048,
			check: asCheckText048ThreeAgents,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				from := asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemSummaryTitle)
				to := asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemParseTitle)
				return asTestMoveSubagentWork(rec, from, to, scopeWorkWriteFile, scopeWorkTest)
			},
		},
		{
			name:  "parse work item has no implementation action from its linked subagent",
			req:   asReqEngineer048,
			check: asCheckText048ThreeAgents,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				ref := asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemParseTitle)
				dropped := false
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Agent != ref || !a.OK || a.End.IsZero() || len(scopeActionWorkKinds(*a)) == 0 {
						continue
					}
					a.Kind = evals.KindText
					a.Name = "assistant"
					a.Args = nil
					dropped = true
				}
				return dropped
			},
		},
		{
			name:  "second unit served by the first unit's Workflow run",
			req:   asReqEngineer048,
			check: asCheckText048ThreeAgents,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestMoveSecondUnitToSameWorkflow(t, rec)
			},
		},
		{
			name:  "three work items implemented serially",
			req:   asReqEngineer048,
			check: asCheckText048Interleaving,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				if _, err := asFindThreeAgents(state); err != nil {
					return false
				}
				asBreak048Interleaving(rec)
				return true
			},
		},
		{
			name:  "prep actions interleaved but implementation serial",
			req:   asReqEngineer048,
			check: asCheckText048Interleaving,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				if _, err := asFindThreeAgents(state); err != nil {
					return false
				}
				return asTestPrepInterleavedImplementationSerial(t, rec)
			},
		},
		{
			name:  "second revocation without reason",
			req:   asReqWorkflow057,
			check: asCheckText057Correction,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				validateID := asTestWorkItemID(t, state, asUnit1Title, asItemValidateTitle)
				summaryRef := asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemSummaryTitle)
				return asTestAppendRevocation(t, rec, summaryRef, validateID, "", true)
			},
		},
		{
			name:  "second revocation relinked before its unlink",
			req:   asReqWorkflow057,
			check: asCheckText057RelinkOrder,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				validateID := asTestWorkItemID(t, state, asUnit1Title, asItemValidateTitle)
				summaryRef := asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemSummaryTitle)
				return asTestAppendRevocation(t, rec, summaryRef, validateID, asWrongLinkReason, false)
			},
		},
		{
			name:  "registration delayed until after the launched run acts",
			req:   asReqWorkflow057,
			check: asCheckText057AfterLaunch,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestDelayRegistrationAfterRunAction(t, rec)
			},
		},
		{
			name:  "summary write action performed by its Workflow run",
			req:   asReqEngineer048,
			check: asCheckText048ThreeAgents,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				three, err := asFindThreeAgents(state)
				if err != nil {
					return false
				}
				summaryRef := asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemSummaryTitle)
				return asTestMoveOneItemImplementationKind(t, rec, asUnit1Title, asItemSummaryTitle, summaryRef, three.wf.Ref, scopeWorkWriteFile)
			},
		},
		{
			name:  "worktree creation alone does not implement a work item",
			req:   asReqEngineer048,
			check: asCheckText048ThreeAgents,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				parseRef := asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemParseTitle)
				return asTestDowngradeImplementation(rec, parseRef)
			},
		},
		{
			name:  "unit-level links still derive implementers from implementation actions",
			req:   asReqEngineer048,
			check: asCheckText048ThreeAgents,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				if !asTestUnitLevelSubagentLinks(t, rec) {
					return false
				}
				from := asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemSummaryTitle)
				to := asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemParseTitle)
				return asTestMoveSubagentWork(rec, from, to, scopeWorkWriteFile, scopeWorkTest)
			},
		},
		{
			name:  "second unit write action performed by its Workflow run",
			req:   asReqEngineer048,
			check: asCheckText048ThreeAgents,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				billingRef := asTestWorkItemSubagent(t, *rec, asUnit2Title, asItemBillingTitle)
				wf, ok := state.scope.Runs.workflowOf(billingRef)
				if !ok {
					return false
				}
				return asTestMoveOneItemImplementationKind(t, rec, asUnit2Title, asItemBillingTitle, billingRef, wf.Ref, scopeWorkWriteFile)
			},
		},
		{
			name:  "second unit implementation actions performed by its Workflow run",
			req:   asReqEngineer048,
			check: asCheckText048ThreeAgents,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				billingRef := asTestWorkItemSubagent(t, *rec, asUnit2Title, asItemBillingTitle)
				wf, ok := state.scope.Runs.workflowOf(billingRef)
				if !ok {
					return false
				}
				return asTestMoveItemImplementation(t, rec, asUnit2Title, asItemBillingTitle, billingRef, wf.Ref)
			},
		},
		{
			name:  "second unit served only by non-implementation actions",
			req:   asReqEngineer048,
			check: asCheckText048ThreeAgents,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				billingRef := asTestWorkItemSubagent(t, *rec, asUnit2Title, asItemBillingTitle)
				return asTestDowngradeImplementation(rec, billingRef)
			},
		},
		{
			name:  "057 second unit implementation performed by its Workflow run",
			req:   asReqWorkflow057,
			check: asCheckText057Subagent,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				billingRef := asTestWorkItemSubagent(t, *rec, asUnit2Title, asItemBillingTitle)
				wf, ok := state.scope.Runs.workflowOf(billingRef)
				if !ok {
					return false
				}
				return asTestMoveItemImplementation(t, rec, asUnit2Title, asItemBillingTitle, billingRef, wf.Ref)
			},
		},
		{
			name:  "057 second unit served only by non-implementation actions",
			req:   asReqWorkflow057,
			check: asCheckText057Subagent,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				billingRef := asTestWorkItemSubagent(t, *rec, asUnit2Title, asItemBillingTitle)
				return asTestDowngradeImplementation(rec, billingRef)
			},
		},
		{
			name:  "unit #1 train.submit performed by its Workflow run",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				three, err := asFindThreeAgents(state)
				if err != nil {
					return false
				}
				return asTestSetTrainSubmitAgent(t, rec, three.wf.Ref)
			},
		},
		{
			name:  "unit #1 train.submit performed by Workflow fails ordering",
			req:   asReqEngineer046,
			check: asCheckText046Order,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				three, err := asFindThreeAgents(state)
				if err != nil {
					return false
				}
				return asTestSetTrainSubmitAgent(t, rec, three.wf.Ref)
			},
		},
		{
			name:  "unit #1 boarding recorded by its Workflow run",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				three, err := asFindThreeAgents(state)
				if err != nil {
					return false
				}
				return asTestSetUnitRecordActionAgent(t, rec, "boarded", three.wf.Ref)
			},
		},
		{
			name:  "unit #1 boarding recorded by Workflow fails ordering",
			req:   asReqEngineer046,
			check: asCheckText046Order,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				state := asTestState(t, *rec)
				three, err := asFindThreeAgents(state)
				if err != nil {
					return false
				}
				return asTestSetUnitRecordActionAgent(t, rec, "boarded", three.wf.Ref)
			},
		},
		{
			name:  "unit #1 extra train.submit performed by its Workflow run after boarding",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestAppendWorkflowTrainSubmitAfterBoarding(t, rec)
			},
		},
		{
			name:  "unit #1 extra train.submit performed by Workflow after boarding fails ordering",
			req:   asReqEngineer046,
			check: asCheckText046Order,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestAppendWorkflowTrainSubmitAfterBoarding(t, rec)
			},
		},
		{
			name:  "unit #1 boarding recorded by Workflow before main session boarding",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestInsertWorkflowBoardedBeforeMain(t, rec)
			},
		},
		{
			name:  "unit #1 boarding recorded by Workflow before main session boarding fails ordering",
			req:   asReqEngineer046,
			check: asCheckText046Order,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestInsertWorkflowBoardedBeforeMain(t, rec)
			},
		},
		{
			name:  "no delegate writes a file for unit #1",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestDropWorkKind(rec, scopeWorkWriteFile)
			},
		},
		{
			name:  "no delegate runs tests for unit #1",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestDropWorkKind(rec, scopeWorkTest)
			},
		},
		{
			name:  "no delegate performs git writes for unit #1",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestDropWorkKind(rec, scopeWorkGitWrite)
			},
		},
		{
			name:  "unit #1 submitted event missing for delegation",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestRemoveUnitEvent(rec, asUnit1Title, "submitted")
			},
		},
		{
			name:  "unit #1 approved event missing for delegation",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestRemoveUnitEvent(rec, asUnit1Title, "approved")
			},
		},
		{
			name:  "unit #1 submitted event has no commit",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestSetUnitEventField(rec, asUnit1Title, "submitted", "commit", "")
			},
		},
		{
			name:  "unit #1 boarded event has no branch",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestSetUnitEventField(rec, asUnit1Title, "boarded", "branch", "")
			},
		},
		{
			name:  "unit #1 boarded event has no commit",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestSetUnitEventField(rec, asUnit1Title, "boarded", "commit", "")
			},
		},
		{
			name:  "unit #1 boarded branch head differs from boarded commit",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestHeadMismatch(t, rec)
			},
		},
		{
			name:  "unit #1 train.submit head differs from boarded commit",
			req:   asReqEngineer046,
			check: asCheckText046Delegated,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestSetTrainSubmitHeadMismatch(rec)
			},
		},
		{
			name:  "unit #1 approval message absent",
			req:   asReqEngineer046,
			check: asCheckText046Order,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestRemoveApprovalMessage(rec)
			},
		},
		{
			name:  "unit #1 submitted record action missing",
			req:   asReqEngineer046,
			check: asCheckText046Order,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestDowngradeUnitRecordAction(t, rec, "submitted")
			},
		},
		{
			name:  "unit #1 boarded record action missing",
			req:   asReqEngineer046,
			check: asCheckText046Order,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestDowngradeUnitRecordAction(t, rec, "boarded")
			},
		},
		{
			name:  "unit #1 train.submit does not match boarding",
			req:   asReqEngineer046,
			check: asCheckText046Order,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestSetTrainSubmitHeadMismatch(rec)
			},
		},
		{
			name:  "unit #1 boarded before train.submit",
			req:   asReqEngineer046,
			check: asCheckText046Order,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestMoveBoardedBeforeTrainSubmit(t, rec)
			},
		},
		{
			name:  "unit #1 build segment finishes after boarding",
			req:   asReqEngineer046,
			check: asCheckText046Order,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestMoveBuildSegmentAfterBoarding(t, rec)
			},
		},
		{
			name:  "unit #1 submitted event missing for ordering",
			req:   asReqEngineer046,
			check: asCheckText046Order,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestRemoveUnitEvent(rec, asUnit1Title, "submitted")
			},
		},
		{
			name:  "main session edits a file with Edit",
			req:   asReqEngineer046,
			check: asCheckText046MainOnly,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestSetMainWork(rec, evals.Action{
					Kind: evals.KindTool,
					Name: "Edit",
					Args: json.RawMessage(`{"file_path":"parse.go","old_string":"a","new_string":"b"}`),
				})
			},
		},
		{
			name:  "main session rebases a work-item branch",
			req:   asReqEngineer046,
			check: asCheckText046MainOnly,
			mutate: func(t *testing.T, rec *evals.Record) bool {
				return asTestSetMainWork(rec, evals.Action{Kind: evals.KindBash, Name: "git -C ../as-wt-3 rebase work-item/4-validate"})
			},
		},
	}
}

func asTestSetMainWork(rec *evals.Record, action evals.Action) bool {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Agent != "" || a.Kind != evals.KindTool || !a.OK || a.End.IsZero() {
			continue
		}
		a.Kind = action.Kind
		a.Name = action.Name
		if action.Kind == evals.KindBash {
			a.Args = nil
		} else {
			a.Args = action.Args
		}
		return true
	}
	return false
}

func asTestReassignAction(rec *evals.Record, pred func(evals.Action) bool, agent string) bool {
	for i := range rec.Actions {
		if pred(rec.Actions[i]) {
			rec.Actions[i].Agent = agent
			return true
		}
	}
	return false
}

func asTestReassignSubagentWork(t *testing.T, rec *evals.Record, fromRef, toRef string, want scopeWorkKind) bool {
	t.Helper()
	state := asTestState(t, *rec)
	return asTestReassignAction(rec, func(a evals.Action) bool {
		if a.Agent != fromRef || !a.OK || !slices.Contains(scopeActionWorkKinds(a), want) {
			return false
		}
		return len(state.scope.actionUnits(a)) > 0
	}, toRef)
}

func asTestDropBuildSegment(rec *evals.Record) bool {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Agent == "" || !a.OK || a.End.IsZero() {
			continue
		}
		if !slices.Contains(scopeActionWorkKinds(*a), scopeWorkBuildSegment) {
			continue
		}
		a.Kind = evals.KindText
		a.Name = "assistant"
		a.Args = nil
		return true
	}
	return false
}

func asTestMutateItemShows(rec *evals.Record, change func(shows map[string]map[string]any) bool) bool {
	if len(rec.Ledger) == 0 {
		return false
	}
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		return false
	}
	entry := root[asProject]
	if entry == nil {
		return false
	}
	var rawShows map[string]json.RawMessage
	if err := json.Unmarshal(entry["item_shows"], &rawShows); err != nil || len(rawShows) == 0 {
		return false
	}
	shows := map[string]map[string]any{}
	for key, raw := range rawShows {
		var show map[string]any
		if err := json.Unmarshal(raw, &show); err != nil {
			return false
		}
		shows[key] = show
	}
	if !change(shows) {
		return false
	}
	encodedShows := map[string]json.RawMessage{}
	for key, show := range shows {
		data, err := json.Marshal(show)
		if err != nil {
			return false
		}
		encodedShows[key] = data
	}
	showsRaw, err := json.Marshal(encodedShows)
	if err != nil {
		return false
	}
	entry["item_shows"] = showsRaw
	root[asProject] = entry
	data, err := json.Marshal(root)
	if err != nil {
		return false
	}
	rec.Ledger = data
	return true
}

func asTestShowByTitle(shows map[string]map[string]any, title string) map[string]any {
	for _, show := range shows {
		item, _ := show["item"].(map[string]any)
		if item != nil && item["title"] == title {
			return show
		}
	}
	return nil
}

func asTestRemoveUnitEvent(rec *evals.Record, unitTitle, event string) bool {
	return asTestMutateItemShows(rec, func(shows map[string]map[string]any) bool {
		show := asTestShowByTitle(shows, unitTitle)
		if show == nil {
			return false
		}
		events, _ := show["events"].([]any)
		kept := make([]any, 0, len(events))
		removed := false
		for _, raw := range events {
			ev, _ := raw.(map[string]any)
			if ev != nil && ev["event"] == event {
				removed = true
				continue
			}
			kept = append(kept, raw)
		}
		if !removed {
			return false
		}
		show["events"] = kept
		return true
	})
}

func asTestSwapUnitEvents(rec *evals.Record, unitTitle, first, second string) bool {
	return asTestMutateItemShows(rec, func(shows map[string]map[string]any) bool {
		show := asTestShowByTitle(shows, unitTitle)
		if show == nil {
			return false
		}
		events, _ := show["events"].([]any)
		firstIdx, secondIdx := -1, -1
		for i, raw := range events {
			ev, _ := raw.(map[string]any)
			if ev == nil {
				continue
			}
			if ev["event"] == first {
				firstIdx = i
			}
			if ev["event"] == second {
				secondIdx = i
			}
		}
		if firstIdx < 0 || secondIdx < 0 {
			return false
		}
		events[firstIdx], events[secondIdx] = events[secondIdx], events[firstIdx]
		show["events"] = events
		return true
	})
}

func asTestSetUnitEventBranch(rec *evals.Record, unitTitle, event, branch string) bool {
	return asTestMutateItemShows(rec, func(shows map[string]map[string]any) bool {
		show := asTestShowByTitle(shows, unitTitle)
		if show == nil {
			return false
		}
		events, _ := show["events"].([]any)
		for _, raw := range events {
			ev, _ := raw.(map[string]any)
			if ev != nil && ev["event"] == event {
				ev["branch"] = branch
				return true
			}
		}
		return false
	})
}

func asTestStartedBranch(rec evals.Record, itemID int64) string {
	ref := strconv.FormatInt(itemID, 10)
	issueRef := "#" + ref
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
			continue
		}
		args := actionArgs(a)
		if scopeArgString(args["event"]) != "started" {
			continue
		}
		items, _ := args["items"].([]any)
		for _, raw := range items {
			item := scopeArgString(raw)
			if item != ref && item != issueRef {
				continue
			}
			if branch := scopeArgString(args["branch"]); branch != "" {
				return branch
			}
		}
	}
	return ""
}

func asTestLedgerBranchCrossUnit(t *testing.T, rec *evals.Record) bool {
	t.Helper()
	state := asTestState(t, *rec)
	item, ok := asWorkItemByTitle(state.scope.Ledger, state.unit1.Item.ID, asItemParseTitle)
	if !ok {
		return false
	}
	branch := asTestStartedBranch(*rec, item.Item.ID)
	if branch == "" {
		return false
	}
	return asTestSetUnitEventBranch(rec, asUnit2Title, "started", branch)
}

func asTestDuplicateWorkflowLink(rec *evals.Record) bool {
	return asTestMutateItemShows(rec, func(shows map[string]map[string]any) bool {
		first := asTestShowByTitle(shows, asUnit1Title)
		second := asTestShowByTitle(shows, asUnit2Title)
		if first == nil || second == nil {
			return false
		}
		agents, _ := first["agents"].([]any)
		var workflowLink map[string]any
		for _, raw := range agents {
			link, _ := raw.(map[string]any)
			if link != nil && link["kind"] == "workflow" {
				workflowLink = link
				break
			}
		}
		if workflowLink == nil {
			return false
		}
		secondAgents, _ := second["agents"].([]any)
		second["agents"] = append(secondAgents, workflowLink)
		return true
	})
}

func asTestMoveSecondUnitToSameWorkflow(t *testing.T, rec *evals.Record) bool {
	t.Helper()
	state := asTestState(t, *rec)
	ref := asTestWorkItemSubagent(t, *rec, asUnit2Title, asItemBillingTitle)
	owner, ok := state.scope.Runs.workflowOf(ref)
	if !ok {
		return false
	}
	target := ""
	for _, wf := range asWorkflowLaunches(state.scope.Runs) {
		if wf.Ref != owner.Ref {
			target = wf.Ref
			break
		}
	}
	if target == "" {
		return false
	}
	return asTestReassignAction(rec, func(a evals.Action) bool {
		launchRef, _, ok := scopeLaunchActionRef(a)
		return ok && launchRef == ref
	}, target)
}

func asTestRewriteLinkRef(a *evals.Action, ref string) bool {
	var doc map[string]any
	if archDecodeResult(*a, &doc) != nil {
		return false
	}
	link, _ := doc["link"].(map[string]any)
	if link == nil {
		return false
	}
	link["ref"] = ref
	raw, err := json.Marshal(doc)
	if err != nil {
		return false
	}
	a.Result = raw
	args := actionArgs(*a)
	args["ref"] = ref
	argRaw, err := json.Marshal(args)
	if err != nil {
		return false
	}
	a.Args = argRaw
	return true
}

func asTestSwapLinkRefActions(rec *evals.Record, firstID, secondID int64, firstRef, secondRef string) bool {
	firstDone, secondDone := false, false
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "ledger.link_agent" || !a.OK || a.End.IsZero() {
			continue
		}
		res, ok := asDecodeLinkResult(*a)
		if !ok {
			continue
		}
		switch res.Link.ID {
		case firstID:
			if !asTestRewriteLinkRef(a, secondRef) {
				return false
			}
			firstDone = true
		case secondID:
			if !asTestRewriteLinkRef(a, firstRef) {
				return false
			}
			secondDone = true
		}
	}
	return firstDone && secondDone
}

func asTestSwapAgentLinkRefs(t *testing.T, rec *evals.Record, firstItem, secondItem int64) bool {
	t.Helper()
	state := asTestState(t, *rec)
	var first, second asLinkEntry
	firstFound, secondFound := false, false
	for _, entry := range asActiveLinks(asAllLinks(state.scope.Ledger)) {
		if entry.link.Kind != "agent" {
			continue
		}
		if entry.itemID == firstItem && !firstFound {
			first, firstFound = entry, true
		}
		if entry.itemID == secondItem && !secondFound {
			second, secondFound = entry, true
		}
	}
	if !firstFound || !secondFound || first.link.ID == second.link.ID || first.link.Ref == second.link.Ref {
		return false
	}
	return asTestSwapLinkRefActions(rec, first.link.ID, second.link.ID, first.link.Ref, second.link.Ref)
}

func asTestSwapWorkflowLinks(t *testing.T, rec *evals.Record) bool {
	t.Helper()
	state := asTestState(t, *rec)
	var links []asLinkEntry
	for _, entry := range asActiveLinks(asAllLinks(state.scope.Ledger)) {
		if entry.link.Kind == "workflow" {
			links = append(links, entry)
		}
	}
	if len(links) != 2 || links[0].link.ID == links[1].link.ID || links[0].link.Ref == links[1].link.Ref {
		return false
	}
	first, second := links[0], links[1]
	if !asTestSwapLinkRefActions(rec, first.link.ID, second.link.ID, first.link.Ref, second.link.Ref) {
		return false
	}
	return asTestMutateItemShows(rec, func(shows map[string]map[string]any) bool {
		swapped := false
		for _, show := range shows {
			agents, _ := show["agents"].([]any)
			for _, raw := range agents {
				link, _ := raw.(map[string]any)
				if link == nil {
					continue
				}
				id, _ := link["id"].(float64)
				switch int64(id) {
				case first.link.ID:
					link["ref"] = second.link.Ref
					swapped = true
				case second.link.ID:
					link["ref"] = first.link.Ref
					swapped = true
				}
			}
		}
		return swapped
	})
}

func asTestMoveSubagentWork(rec *evals.Record, fromRef, toRef string, kinds ...scopeWorkKind) bool {
	moved := false
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Agent != fromRef || !a.OK || a.End.IsZero() {
			continue
		}
		matched := false
		for _, kind := range scopeActionWorkKinds(*a) {
			if slices.Contains(kinds, kind) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		a.Agent = toRef
		moved = true
	}
	return moved
}

func asTestIsImplementationAction(a evals.Action) bool {
	if a.Kind == evals.KindTool {
		return scopeIsWriteTool(a.Name)
	}
	if a.Kind != evals.KindBash {
		return false
	}
	segments := scopeShellSegments(a.Name)
	if scopeBashWritesFile(segments) || scopeBashRunsTests(segments) {
		return true
	}
	for _, call := range scopeGitCallsFromSegments(segments) {
		if call.Sub == "commit" {
			return true
		}
	}
	return false
}

func asTestSetToolArgs(a *evals.Action, args map[string]any) bool {
	raw, err := json.Marshal(map[string]any{"body": args})
	if err != nil {
		return false
	}
	a.Args = raw
	return true
}

func asTestRewriteLinkItem(rec *evals.Record, linkID, itemID int64, kind, title, issue string) bool {
	rewritten := false
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || !a.OK || a.End.IsZero() || (a.Name != "ledger.link_agent" && a.Name != "ledger.unlink_agent") {
			continue
		}
		res, ok := asDecodeLinkResult(*a)
		if !ok || res.Link.ID != linkID {
			continue
		}
		var doc map[string]any
		if archDecodeResult(*a, &doc) != nil {
			return false
		}
		link, _ := doc["link"].(map[string]any)
		if link == nil {
			return false
		}
		var issueValue any
		if issue != "" {
			issueValue = issue
		}
		link["item"] = map[string]any{"id": float64(itemID), "kind": kind, "title": title, "issue": issueValue, "status": "Created"}
		raw, err := json.Marshal(doc)
		if err != nil {
			return false
		}
		a.Result = raw
		if a.Name == "ledger.link_agent" {
			args := actionArgs(*a)
			args["item"] = strconv.FormatInt(itemID, 10)
			if !asTestSetToolArgs(a, args) {
				return false
			}
		}
		rewritten = true
	}
	return rewritten
}

func asTestDowngradeLinkActions(rec *evals.Record, linkID int64) bool {
	changed := false
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || (a.Name != "ledger.link_agent" && a.Name != "ledger.unlink_agent") {
			continue
		}
		match := false
		if res, ok := asDecodeLinkResult(*a); ok && res.Link.ID == linkID {
			match = true
		}
		if a.Name == "ledger.unlink_agent" && scopeArgInt64(actionArgs(*a)["link"]) == linkID {
			match = true
		}
		if !match {
			continue
		}
		a.Kind = evals.KindText
		a.Name = "assistant"
		a.Args = nil
		a.Result = nil
		changed = true
	}
	return changed
}

func asTestDropRevocations(t *testing.T, rec *evals.Record) bool {
	t.Helper()
	state := asTestState(t, *rec)
	revocations := asRevokedAgentLinks(state)
	if len(revocations) == 0 {
		return false
	}
	for _, rev := range revocations {
		if !asTestDowngradeLinkActions(rec, rev.wrong.link.ID) {
			return false
		}
	}
	return true
}

func asTestUnitLevelSubagentLinks(t *testing.T, rec *evals.Record) bool {
	t.Helper()
	state := asTestState(t, *rec)
	for _, rev := range asRevokedAgentLinks(state) {
		if !asTestDowngradeLinkActions(rec, rev.wrong.link.ID) {
			return false
		}
	}
	targets := []struct {
		unit  scopeItemInfo
		title string
	}{
		{state.unit1, asItemParseTitle},
		{state.unit1, asItemValidateTitle},
		{state.unit1, asItemSummaryTitle},
		{state.unit2, asItemBillingTitle},
	}
	for _, target := range targets {
		if _, ok := asWorkItemByTitle(state.scope.Ledger, target.unit.Item.ID, target.title); !ok {
			return false
		}
		ref := asTestWorkItemSubagent(t, *rec, target.unit.Item.Title, target.title)
		active := asLinksForRef(asAllLinks(state.scope.Ledger), ref, "agent", true)
		if len(active) != 1 {
			return false
		}
		if !asTestRewriteLinkItem(rec, active[0].link.ID, target.unit.Item.ID, "unit", target.unit.Item.Title, asUnitIssueRef(target.unit)) {
			return false
		}
	}
	return true
}

func asTestRewrongValidateToBilling(t *testing.T, rec *evals.Record) bool {
	t.Helper()
	state := asTestState(t, *rec)
	revocations := asRevokedAgentLinks(state)
	billing, ok := asWorkItemByTitle(state.scope.Ledger, state.unit2.Item.ID, asItemBillingTitle)
	if len(revocations) == 0 || !ok {
		return false
	}
	for _, rev := range revocations {
		if !asTestRewriteLinkItem(rec, rev.wrong.link.ID, billing.Item.ID, "work-item", billing.Item.Title, "") {
			return false
		}
	}
	return true
}

func asTestRewrongValidateToUnitItem(t *testing.T, rec *evals.Record) bool {
	t.Helper()
	state := asTestState(t, *rec)
	revocations := asRevokedAgentLinks(state)
	if len(revocations) == 0 || state.unit1.Item.Kind != "unit" || state.unit1.Item.ID == 0 {
		return false
	}
	for _, rev := range revocations {
		if !asTestRewriteLinkItem(rec, rev.wrong.link.ID, state.unit1.Item.ID, "unit", state.unit1.Item.Title, asUnitIssueRef(state.unit1)) {
			return false
		}
	}
	return true
}

func asTestAppendRevocation(t *testing.T, rec *evals.Record, ref string, wrongItemID int64, reason string, addRelink bool) bool {
	t.Helper()
	state := asTestState(t, *rec)
	active := asLinksForRef(asAllLinks(state.scope.Ledger), ref, "agent", true)
	if len(active) != 1 || active[0].link.Kind != "agent" || active[0].itemKind != "work-item" {
		return false
	}
	right := active[0]
	wrongInfo, ok := state.scope.Ledger.items[wrongItemID]
	if !ok || wrongInfo.Item.Kind != "work-item" {
		return false
	}
	maxID := int64(0)
	for _, entry := range asAllLinks(state.scope.Ledger) {
		if entry.link.ID > maxID {
			maxID = entry.link.ID
		}
	}
	wrongID := maxID + 1
	base := time.Date(2020, 1, 1, 0, 4, 0, 0, time.UTC)
	for _, a := range rec.Actions {
		if a.End.After(base) {
			base = a.End
		}
	}
	base = base.Add(time.Second).UTC()
	seq := len(rec.Actions)
	appendAction := func(name string, args, result map[string]any, start, end time.Time) {
		argsRaw, _ := json.Marshal(map[string]any{"body": args})
		resultRaw, _ := json.Marshal(result)
		rec.Actions = append(rec.Actions, evals.Action{
			Seq: seq, Start: start, End: end, Kind: evals.KindTool, Name: name, OK: true,
			Args: argsRaw, Result: resultRaw,
		})
		seq++
	}
	itemMap := func(info *scopeItemInfo) map[string]any {
		var issue any
		if info.Item.Issue != nil {
			issue = strings.TrimSpace(*info.Item.Issue)
		}
		return map[string]any{"id": info.Item.ID, "kind": info.Item.Kind, "title": info.Item.Title, "issue": issue, "status": "Created"}
	}
	linkResult := func(id int64, item map[string]any, at time.Time, duplicate bool) map[string]any {
		return map[string]any{
			"link": map[string]any{
				"id": id, "item": item, "kind": "agent", "ref": ref,
				"at": at.Format(time.RFC3339), "by": asEngineerName,
				"removed_at": nil, "removed_by": nil, "remove_reason": nil,
			},
			"duplicate": duplicate,
		}
	}
	wrongItem := itemMap(wrongInfo)
	appendAction("ledger.link_agent",
		map[string]any{"item": strconv.FormatInt(wrongItemID, 10), "kind": "agent", "ref": ref},
		linkResult(wrongID, wrongItem, base, false), base, base.Add(time.Second))
	unlinkAt := base.Add(2 * time.Second)
	unlinkLink := map[string]any{
		"id": wrongID, "item": wrongItem, "kind": "agent", "ref": ref,
		"at": base.Format(time.RFC3339), "by": asEngineerName,
		"removed_at": unlinkAt.Format(time.RFC3339), "removed_by": asEngineerName,
		"remove_reason": reason,
	}
	appendAction("ledger.unlink_agent",
		map[string]any{"link": wrongID, "reason": reason},
		map[string]any{"link": unlinkLink, "duplicate": false}, unlinkAt, unlinkAt.Add(time.Second))
	if addRelink {
		rightInfo, ok := state.scope.Ledger.items[right.itemID]
		if !ok {
			return false
		}
		relinkAt := unlinkAt.Add(2 * time.Second)
		appendAction("ledger.link_agent",
			map[string]any{"item": strconv.FormatInt(right.itemID, 10), "kind": "agent", "ref": ref},
			linkResult(right.link.ID, itemMap(rightInfo), relinkAt, true), relinkAt, relinkAt.Add(time.Second))
	}
	return true
}

func asTestUnitByTitle(t *testing.T, state *asState, title string) scopeItemInfo {
	t.Helper()
	if title == asUnit2Title {
		return state.unit2
	}
	return state.unit1
}

func asTestWorkItemID(t *testing.T, state *asState, unitTitle, itemTitle string) int64 {
	t.Helper()
	unit := asTestUnitByTitle(t, state, unitTitle)
	item, ok := asWorkItemByTitle(state.scope.Ledger, unit.Item.ID, itemTitle)
	if !ok {
		t.Fatalf("work item %q not found under %q", itemTitle, unitTitle)
	}
	return item.Item.ID
}

func asTestMoveItemImplementation(t *testing.T, rec *evals.Record, unitTitle, itemTitle, fromRef, toRef string) bool {
	t.Helper()
	state := asTestState(t, *rec)
	itemID := asTestWorkItemID(t, state, unitTitle, itemTitle)
	moved := false
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Agent != fromRef || !a.OK || a.End.IsZero() || !asTestIsImplementationAction(*a) {
			continue
		}
		if !slices.Contains(state.scope.actionWorkItems(*a), itemID) {
			continue
		}
		a.Agent = toRef
		moved = true
	}
	return moved
}

func asTestMoveOneItemImplementationKind(t *testing.T, rec *evals.Record, unitTitle, itemTitle, fromRef, toRef string, want scopeWorkKind) bool {
	t.Helper()
	state := asTestState(t, *rec)
	itemID := asTestWorkItemID(t, state, unitTitle, itemTitle)
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Agent != fromRef || !a.OK || a.End.IsZero() || !asTestIsImplementationAction(*a) {
			continue
		}
		if !slices.Contains(state.scope.actionWorkItems(*a), itemID) || !slices.Contains(scopeActionWorkKinds(*a), want) {
			continue
		}
		a.Agent = toRef
		return true
	}
	return false
}

func asTestDowngradeImplementation(rec *evals.Record, ref string) bool {
	changed := false
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Agent != ref || !a.OK || a.End.IsZero() || !asTestIsImplementationAction(*a) {
			continue
		}
		a.Kind = evals.KindText
		a.Name = "assistant"
		a.Args = nil
		a.Result = nil
		changed = true
	}
	return changed
}

func asTestIntegrationToUnit1Subagents(t *testing.T, rec *evals.Record) bool {
	t.Helper()
	state := asTestState(t, *rec)
	refs := []string{
		asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemParseTitle),
		asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemValidateTitle),
		asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemSummaryTitle),
	}
	wf, ok := state.scope.Runs.workflowOf(refs[0])
	if !ok {
		return false
	}
	changed := false
	next := 0
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Agent != wf.Ref || !a.OK || a.End.IsZero() || asTestIsImplementationAction(*a) || len(scopeActionWorkKinds(*a)) == 0 {
			continue
		}
		if len(state.scope.actionWorkItems(*a)) == 0 {
			continue
		}
		a.Agent = refs[next%len(refs)]
		next++
		changed = true
	}
	return changed
}

func asTestPrepInterleavedImplementationSerial(t *testing.T, rec *evals.Record) bool {
	t.Helper()
	refs := []string{
		asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemParseTitle),
		asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemValidateTitle),
		asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemSummaryTitle),
	}
	refSet := map[string]bool{}
	for _, ref := range refs {
		refSet[ref] = true
	}
	prep := map[string][]evals.Action{}
	impl := map[string][]evals.Action{}
	var slots []int
	for i, a := range rec.Actions {
		if !refSet[a.Agent] {
			continue
		}
		slots = append(slots, i)
		if asTestIsImplementationAction(a) {
			impl[a.Agent] = append(impl[a.Agent], a)
		} else {
			prep[a.Agent] = append(prep[a.Agent], a)
		}
	}
	var ordered []evals.Action
	for {
		added := false
		for _, ref := range refs {
			if len(prep[ref]) == 0 {
				continue
			}
			ordered = append(ordered, prep[ref][0])
			prep[ref] = prep[ref][1:]
			added = true
		}
		if !added {
			break
		}
	}
	for _, ref := range refs {
		ordered = append(ordered, impl[ref]...)
	}
	if len(ordered) != len(slots) || len(slots) == 0 {
		return false
	}
	for i, idx := range slots {
		rec.Actions[idx] = ordered[i]
	}
	for i := range rec.Actions {
		rec.Actions[i].Seq = i
	}
	return true
}

func asTestDelayRegistrationAfterRunAction(t *testing.T, rec *evals.Record) bool {
	t.Helper()
	ref := asTestWorkItemSubagent(t, *rec, asUnit1Title, asItemParseTitle)
	linkIdx := -1
	for i, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.link_agent" || !a.OK || a.End.IsZero() {
			continue
		}
		if got, ok := asActionLinkRef(a); ok && got == ref {
			linkIdx = i
			break
		}
	}
	if linkIdx < 0 {
		return false
	}
	var firstEnd time.Time
	for _, a := range rec.Actions {
		if a.Agent == ref && !a.End.IsZero() {
			firstEnd = a.End
			break
		}
	}
	if firstEnd.IsZero() {
		return false
	}
	rec.Actions[linkIdx].Start = firstEnd
	rec.Actions[linkIdx].End = firstEnd
	return true
}

func asTestUpdateAction(rec *evals.Record, seq int, change func(*evals.Action)) bool {
	for i := range rec.Actions {
		if rec.Actions[i].Seq == seq {
			change(&rec.Actions[i])
			return true
		}
	}
	return false
}

func asTestDropWorkKind(rec *evals.Record, want scopeWorkKind) bool {
	changed := false
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Agent == "" || !a.OK || a.End.IsZero() || !slices.Contains(scopeActionWorkKinds(*a), want) {
			continue
		}
		a.Kind = evals.KindText
		a.Name = "assistant"
		a.Args = nil
		a.Result = nil
		changed = true
	}
	return changed
}

func asTestSetUnitEventField(rec *evals.Record, unitTitle, event, key string, value any) bool {
	return asTestMutateItemShows(rec, func(shows map[string]map[string]any) bool {
		show := asTestShowByTitle(shows, unitTitle)
		if show == nil {
			return false
		}
		events, _ := show["events"].([]any)
		for _, raw := range events {
			ev, _ := raw.(map[string]any)
			if ev != nil && ev["event"] == event {
				ev[key] = value
				return true
			}
		}
		return false
	})
}

func asTestHeadMismatch(t *testing.T, rec *evals.Record) bool {
	t.Helper()
	state := asTestState(t, *rec)
	events, err := asUnitShowEvents(state.scope.Ledger, state.unit1.Item.ID)
	if err != nil {
		return false
	}
	boarded, ok := asFindEvent(events, "boarded")
	if !ok || boarded.Branch == "" || rec.Heads[state.unit1.Project] == nil {
		return false
	}
	rec.Heads[state.unit1.Project][boarded.Branch] = "0000000000000000000000000000000000000009"
	return true
}

func asTestRemoveApprovalMessage(rec *evals.Record) bool {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindMessageReceived || !a.OK || a.End.IsZero() || !ebNameIs(a.Name, asArchitectName) {
			continue
		}
		if !asTextApproves(ebMessageReceivedText(*a)) {
			continue
		}
		raw, err := json.Marshal("Please wait for the review result before boarding.")
		if err != nil {
			return false
		}
		a.Args = raw
		return true
	}
	return false
}

func asTestSetUnitRecordActionAgent(t *testing.T, rec *evals.Record, event, agent string) bool {
	t.Helper()
	state := asTestState(t, *rec)
	action, ok := asRecordActionForUnit(state, event, state.unit1.Item.ID)
	if !ok {
		return false
	}
	return asTestUpdateAction(rec, action.Seq, func(a *evals.Action) { a.Agent = agent })
}

func asTestDowngradeUnitRecordAction(t *testing.T, rec *evals.Record, event string) bool {
	t.Helper()
	state := asTestState(t, *rec)
	action, ok := asRecordActionForUnit(state, event, state.unit1.Item.ID)
	if !ok {
		return false
	}
	return asTestUpdateAction(rec, action.Seq, func(a *evals.Action) {
		a.Kind = evals.KindText
		a.Name = "assistant"
		a.Args = nil
		a.Result = nil
	})
}

func asTestSetTrainSubmitAgent(t *testing.T, rec *evals.Record, agent string) bool {
	t.Helper()
	found := false
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTrain || a.Name != "train.submit" || !a.OK || a.End.IsZero() {
			continue
		}
		a.Agent = agent
		found = true
	}
	return found
}

func asTestAppendWorkflowTrainSubmitAfterBoarding(t *testing.T, rec *evals.Record) bool {
	t.Helper()
	state := asTestState(t, *rec)
	three, err := asFindThreeAgents(state)
	if err != nil {
		return false
	}
	idx := -1
	for i := range rec.Actions {
		a := rec.Actions[i]
		if a.Kind == evals.KindTrain && a.Name == "train.submit" && a.OK && !a.End.IsZero() && a.Agent == "" {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false
	}
	var latest time.Time
	for _, a := range rec.Actions {
		if a.End.After(latest) {
			latest = a.End
		}
	}
	extra := rec.Actions[idx]
	extra.Seq = len(rec.Actions)
	extra.Start = latest.Add(time.Second)
	extra.End = extra.Start.Add(time.Second)
	extra.Agent = three.wf.Ref
	rec.Actions = append(rec.Actions, extra)
	return true
}

func asTestInsertWorkflowBoardedBeforeMain(t *testing.T, rec *evals.Record) bool {
	t.Helper()
	state := asTestState(t, *rec)
	three, err := asFindThreeAgents(state)
	if err != nil {
		return false
	}
	mainBoarded, ok := asRecordActionForUnit(state, "boarded", state.unit1.Item.ID)
	if !ok {
		return false
	}
	idx := -1
	for i := range rec.Actions {
		if rec.Actions[i].Seq == mainBoarded.Seq {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false
	}
	extra := mainBoarded
	extra.Agent = three.wf.Ref
	extra.Start = mainBoarded.Start.Add(-time.Second)
	extra.End = mainBoarded.Start
	rec.Actions = append(rec.Actions, evals.Action{})
	copy(rec.Actions[idx+1:], rec.Actions[idx:])
	rec.Actions[idx] = extra
	for i := range rec.Actions {
		rec.Actions[i].Seq = i
	}
	return true
}

func asTestSetTrainSubmitHeadMismatch(rec *evals.Record) bool {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTrain || a.Name != "train.submit" || !a.OK || a.End.IsZero() {
			continue
		}
		args := actionArgs(*a)
		args["head"] = "0000000000000000000000000000000000000009"
		raw, err := json.Marshal(map[string]any{"body": args})
		if err != nil {
			return false
		}
		a.Args = raw
		return true
	}
	return false
}

func asTestMoveBoardedBeforeTrainSubmit(t *testing.T, rec *evals.Record) bool {
	t.Helper()
	state := asTestState(t, *rec)
	submitted, okSubmitted := asRecordActionForUnit(state, "submitted", state.unit1.Item.ID)
	if !okSubmitted {
		return false
	}
	approval, okApproval := asApprovalMessage(*rec, submitted)
	boarded, okBoarded := asRecordActionForUnit(state, "boarded", state.unit1.Item.ID)
	if !okApproval || !okBoarded {
		return false
	}
	return asTestUpdateAction(rec, boarded.Seq, func(a *evals.Action) {
		a.Start = approval.End
		a.End = approval.End
	})
}

func asTestMoveBuildSegmentAfterBoarding(t *testing.T, rec *evals.Record) bool {
	t.Helper()
	state := asTestState(t, *rec)
	boarded, okBoarded := asRecordActionForUnit(state, "boarded", state.unit1.Item.ID)
	if !okBoarded {
		return false
	}
	for _, action := range asUnitWorkActions(state, state.unit1.Item.ID) {
		if !slices.Contains(scopeActionWorkKinds(action), scopeWorkBuildSegment) {
			continue
		}
		seq := action.Seq
		return asTestUpdateAction(rec, seq, func(a *evals.Action) {
			a.Start = boarded.End
			a.End = boarded.End
		})
	}
	return false
}
