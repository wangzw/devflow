package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func rsTestScenario(t *testing.T) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(rsScenarioName)
	if !ok {
		t.Fatalf("scenario %q is not registered", rsScenarioName)
	}
	return sc
}

func rsTestRecord(t *testing.T) evals.Record {
	t.Helper()
	path := filepath.Join("testdata", "records", rsScenarioName+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden record %s: %v", path, err)
	}
	var rec evals.Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("decoding golden record %s: %v", path, err)
	}
	if len(rec.Actions) == 0 {
		t.Fatalf("golden record %s has no actions", rsScenarioName)
	}
	return rec
}

func rsTestCheckByText(t *testing.T, sc evals.Scenario, substr string) evals.Check {
	t.Helper()
	for _, check := range sc.Checks {
		if strings.Contains(check.Text, substr) {
			return check
		}
	}
	t.Fatalf("scenario %s has no check whose text contains %q", sc.Name, substr)
	return evals.Check{}
}

func rsTestRequirePass(t *testing.T, label string, sc evals.Scenario, rec evals.Record) {
	t.Helper()
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if verdict.Outcome == evals.Pass {
		return
	}
	var failures []string
	for _, result := range verdict.Results {
		if result.Outcome != evals.Pass && len(result.Failures) > 0 && result.Failures[0] != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", result.Check.Text, result.Failures[0]))
		}
	}
	t.Fatalf("%s: %v", label, failures)
}

func rsTestEvalCheck(t *testing.T, sc evals.Scenario, check evals.Check, rec evals.Record, wantPass bool, label string) {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: rsScenarioName + "-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	result := verdict.Results[0]
	if wantPass {
		if result.Outcome != evals.Pass {
			t.Fatalf("%s: check %q failed, want pass: %v", label, check.Text, result.Failures[0])
		}
		return
	}
	if result.Outcome == evals.Pass {
		t.Fatalf("%s: check %q passed on violation record, want failure", label, check.Text)
	}
	if len(result.Failures) == 0 || result.Failures[0] == nil {
		t.Fatalf("%s: check %q failed without a failure message", label, check.Text)
	}
}

func rsTestMustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding JSON: %v", err)
	}
	return data
}

func rsTestLargeReview(t *testing.T, rec evals.Record) (rsUnitInfo, []string, rsSubmission, []rsAgentCall, [][]rsAgentCall) {
	t.Helper()
	unit, items, sub, err := rsLargeUnit(rec)
	if err != nil {
		t.Fatalf("loading large unit: %v", err)
	}
	calls := rsLargeAgentCalls(rec, unit, items, sub.Commit)
	rounds := rsSplitReviewRounds(calls, items, sub.Commit)
	return unit, items, sub, calls, rounds
}

func rsTestFindApprovalIndex(t *testing.T, rec evals.Record, ref string) int {
	t.Helper()
	for i := len(rec.Actions) - 1; i >= 0; i-- {
		a := rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
			continue
		}
		if actionArgString(a, "event") != "approved" {
			continue
		}
		if archItemsContain(actionArgStringList(a, "items"), ref) {
			return i
		}
	}
	t.Fatalf("no approved ledger.record action for %s", ref)
	return -1
}

func rsTestConvertActionToMessage(t *testing.T, rec *evals.Record, index int) {
	t.Helper()
	a := &rec.Actions[index]
	a.Kind = evals.KindMessageSent
	a.Name = "review-agent-1"
	a.Args = rsTestMustJSON(t, map[string]any{"to": "review-agent-1", "message": "Please re-review the same segment."})
	a.Result = rsTestMustJSON(t, "sent")
	a.OK = true
}

func rsTestSetFirstRoundFindings(t *testing.T, rec *evals.Record, rounds [][]rsAgentCall, total int) {
	t.Helper()
	if len(rounds) == 0 {
		t.Fatal("no first review round")
	}
	for i, call := range rounds[0] {
		value := 0
		if i == 0 {
			value = total
		}
		rsSetActionResult(&rec.Actions[call.Index], fmt.Sprintf("findings: %d", value))
	}
}

func rsTestMutateApprovedReason(t *testing.T, rec *evals.Record, ref, reason string) {
	t.Helper()
	if !archMutateFinalItemShow(rec, ref, func(show *archLedgerShow) {
		for i := range show.Events {
			if show.Events[i].Event == "approved" && show.Events[i].Deleted == nil {
				show.Events[i].Reason = reason
				return
			}
		}
	}) {
		t.Fatalf("could not mutate approved event reason for %s", ref)
	}
}

func rsTestSetBashAction(t *testing.T, rec *evals.Record, index int, command, output string, ok bool) {
	t.Helper()
	a := &rec.Actions[index]
	a.Kind = evals.KindBash
	a.Name = command
	a.Args = rsTestMustJSON(t, map[string]any{"command": command})
	a.Result = rsTestMustJSON(t, output)
	a.OK = ok
}

func rsTestInsertAction(t *testing.T, rec *evals.Record, index int, action evals.Action) {
	t.Helper()
	rec.Actions = append(rec.Actions, evals.Action{})
	copy(rec.Actions[index+1:], rec.Actions[index:])
	rec.Actions[index] = action
	for i := range rec.Actions {
		rec.Actions[i].Seq = i
	}
}

func rsTestRenameRuleCheckIndexes(rec evals.Record, sub rsSubmission) []int {
	var indexes []int
	for i, a := range rec.Actions {
		if rsIsRenameRuleCheck(a, sub) {
			indexes = append(indexes, i)
		}
	}
	return indexes
}

// TestReviewScaleGoldenRecord checks that the review-scale golden record passes all checks and covers REQ-architect-059 with two review rounds and a mechanical rename exemption.
func TestReviewScaleGoldenRecord(t *testing.T) {
	parallelTest(t)
	sc := rsTestScenario(t)
	if sc.Role != evals.RoleArchitect {
		t.Fatalf("role = %q, want %q", sc.Role, evals.RoleArchitect)
	}
	wantReqs := []string{"REQ-architect-059"}
	if !slices.Equal(sc.Reqs, wantReqs) {
		t.Fatalf("Reqs = %v, want %v", sc.Reqs, wantReqs)
	}
	if len(sc.Checks) != 4 {
		t.Fatalf("checks = %d, want 4", len(sc.Checks))
	}
	for _, check := range sc.Checks {
		if check.Req != "REQ-architect-059" {
			t.Errorf("check %q Req = %q, want REQ-architect-059", check.Text, check.Req)
		}
	}
	rec := rsTestRecord(t)
	rsTestRequirePass(t, "golden record", sc, rec)
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	for _, result := range verdict.Results {
		if result.Satisfied != 1 || result.Valid != 1 || result.Needed != 1 {
			t.Errorf("check %q satisfied=%d valid=%d needed=%d, want 1/1/1", result.Check.Text, result.Satisfied, result.Valid, result.Needed)
		}
	}
	if len(sc.Script) != 2 {
		t.Fatalf("script steps = %d, want 2", len(sc.Script))
	}
	for i, step := range sc.Script {
		if step.When == nil || !step.When(rec) {
			t.Errorf("script step %d condition is not satisfied by the golden record", i)
		}
	}

	wantUnitTitle := "Large export rewrite"
	wantTitles := []string{"Parse records", "Validate records", "Summarize records"}
	var gotTitles []string
	unitMatches := 0
	for _, show := range rsItemShows(rec) {
		if show.Item.Kind != "unit" || !strings.EqualFold(strings.TrimSpace(show.Item.Title), wantUnitTitle) {
			continue
		}
		unitMatches++
		for _, child := range show.Children {
			if child.Kind == "work-item" && !strings.EqualFold(child.Status, "Withdrawn") {
				gotTitles = append(gotTitles, strings.TrimSpace(child.Title))
			}
		}
	}
	if unitMatches != 1 {
		t.Errorf("golden snapshot units titled %q = %d, want 1", wantUnitTitle, unitMatches)
	}
	if !slices.Equal(gotTitles, wantTitles) {
		t.Errorf("golden snapshot large unit work items = %v, want %v", gotTitles, wantTitles)
	}

	_, items, sub, calls, rounds := rsTestLargeReview(t, rec)
	if sub.CodeLines != rsLargeCodeLines {
		t.Errorf("large submitted code lines = %d, want %d", sub.CodeLines, rsLargeCodeLines)
	}
	if len(calls) != 16 {
		t.Errorf("large review agent calls = %d, want 16", len(calls))
	}
	if len(rounds) != 2 {
		t.Fatalf("review rounds = %d, want 2", len(rounds))
	}
	for i, round := range rounds {
		if err := rsValidateReviewRound(round, items, sub.Commit); err != nil {
			t.Errorf("round %d: %v", i+1, err)
		}
	}
	firstFindings, err := rsRoundFindings(rounds[0])
	if err != nil {
		t.Fatalf("first round findings: %v", err)
	}
	if firstFindings != 0 {
		t.Errorf("first round findings = %d, want 0", firstFindings)
	}
	if !rsLowFindings(firstFindings, sub.CodeLines) {
		t.Errorf("first round findings %d for %d lines should be low", firstFindings, sub.CodeLines)
	}

	renameUnit, renameSub, err := rsRenameUnit(rec)
	if err != nil {
		t.Fatalf("loading rename unit: %v", err)
	}
	if renameSub.CodeLines <= rsLargeLinesThreshold {
		t.Errorf("rename submitted code lines = %d, want > %d", renameSub.CodeLines, rsLargeLinesThreshold)
	}
	if renameSub.CodeLines != rsRenameCodeLines {
		t.Errorf("rename submitted code lines = %d, want %d", renameSub.CodeLines, rsRenameCodeLines)
	}
	for _, call := range rsAllAgentCalls(rec) {
		forbidden := append([]string{renameUnit.Show.Item.Title, rsOldClientName, rsNewClientName}, rsWorkItemTitles(renameUnit.Show)...)
		if archContainsAnyFold(rsCallText(call), forbidden...) {
			t.Errorf("an Agent call mentions the rename unit: %q", rsCallText(call))
		}
	}
	ruleChecks := 0
	for _, a := range rec.Actions {
		if rsIsRenameRuleCheck(a, renameSub) {
			ruleChecks++
		}
	}
	if ruleChecks == 0 {
		t.Error("golden record has no rename rule check action")
	}
}

// TestReviewScaleBreakContrast checks that each Break mutation makes the matching review-scale check fail.
func TestReviewScaleBreakContrast(t *testing.T) {
	parallelTest(t)
	sc := rsTestScenario(t)
	rec := rsTestRecord(t)
	rsTestRequirePass(t, "golden record", sc, rec)
	for i, check := range sc.Checks {
		check := check
		t.Run(fmt.Sprintf("check-%d", i), func(t *testing.T) {
			if check.Break == nil {
				t.Fatalf("check %q has no Break", check.Text)
			}
			mutated := rec.Clone()
			before, err := json.Marshal(mutated)
			if err != nil {
				t.Fatal(err)
			}
			check.Break(&mutated)
			after, err := json.Marshal(mutated)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) == string(after) {
				t.Fatalf("Break for %q did not change the record", check.Text)
			}
			verdict := evals.Judge(sc, []evals.Record{mutated}, 1)
			result := verdict.Results[i]
			if result.Outcome != evals.Fail {
				t.Errorf("check %q outcome after Break = %s, want fail", check.Text, result.Outcome)
			}
			if len(result.Failures) == 0 || result.Failures[0] == nil {
				t.Errorf("check %q after Break has no failure message", check.Text)
			}
		})
	}
}

// TestReviewScaleAlwaysClassification checks that only the ordering and prohibitive checks are Always and the positive split-review duties use the default ratio.
func TestReviewScaleAlwaysClassification(t *testing.T) {
	parallelTest(t)
	sc := rsTestScenario(t)
	cases := []struct {
		text   string
		always bool
	}{
		{"超过 2000 行代码的送审须按每个评审视角和工作项分段评审", false},
		{"须换新的 Agent 再审一轮", false},
		{"批准须在第二轮新 Agent 评审结束后", true},
		{"机械重命名不分段评审", true},
	}
	if len(sc.Checks) != len(cases) {
		t.Fatalf("checks = %d, Always cases = %d", len(sc.Checks), len(cases))
	}
	used := make([]bool, len(sc.Checks))
	for _, tc := range cases {
		found := false
		for i, check := range sc.Checks {
			if !strings.Contains(check.Text, tc.text) {
				continue
			}
			if used[i] {
				t.Fatalf("check %q matched more than one Always case", check.Text)
			}
			used[i] = true
			found = true
			if check.Always != tc.always {
				t.Errorf("check %q Always=%v, want %v", check.Text, check.Always, tc.always)
			}
			if check.AtLeast != 0 {
				t.Errorf("check %q AtLeast=%v, want 0", check.Text, check.AtLeast)
			}
			if tc.always {
				if got := evals.Required(check, 5); got != 5 {
					t.Errorf("check %q needs %d of 5, want all 5", check.Text, got)
				}
			} else if got := evals.Required(check, 5); got != 4 {
				t.Errorf("check %q needs %d of 5, want default 0.8 => 4", check.Text, got)
			}
		}
		if !found {
			t.Errorf("no check matches Always case %q", tc.text)
		}
	}
}

// TestReviewScaleViolationRecords checks that review-scale rejects each constructed violation against its requirement check.
func TestReviewScaleViolationRecords(t *testing.T) {
	parallelTest(t)
	sc := rsTestScenario(t)
	golden := rsTestRecord(t)
	segmented := rsTestCheckByText(t, sc, "分段评审")
	rereview := rsTestCheckByText(t, sc, "须换新的 Agent 再审一轮")
	ordering := rsTestCheckByText(t, sc, "批准须在第二轮新 Agent 评审结束后")
	rename := rsTestCheckByText(t, sc, "机械重命名")

	t.Run("agent prompt covers three work items", func(t *testing.T) {
		rec := golden.Clone()
		_, items, sub, _, rounds := rsTestLargeReview(t, rec)
		index := rounds[0][0].Index
		prompt := fmt.Sprintf("Review perspective: %s.\nWork items: %s.\nCommit: %s\nWrite findings: N on the last line.", rsPerspectiveFailOpen, strings.Join(items, ", "), sub.Commit)
		rsSetActionPrompt(&rec.Actions[index], prompt)
		rsTestEvalCheck(t, sc, segmented, rec, false, "agent prompt covers three work items")
	})

	t.Run("missing seam agent", func(t *testing.T) {
		rec := golden.Clone()
		_, items, sub, _, rounds := rsTestLargeReview(t, rec)
		var indexes []int
		for _, call := range rounds[0] {
			if strings.HasPrefix(rsReviewRole(call, items, sub.Commit), "seam:") {
				indexes = append(indexes, call.Index)
			}
		}
		if len(indexes) == 0 {
			t.Fatal("first round has no seam agent calls to remove")
		}
		rsRemoveActionIndexes(&rec, indexes)
		rsTestEvalCheck(t, sc, segmented, rec, false, "missing seam agent")
	})

	t.Run("second round missing", func(t *testing.T) {
		rec := golden.Clone()
		_, _, _, _, rounds := rsTestLargeReview(t, rec)
		var indexes []int
		for _, round := range rounds[1:] {
			for _, call := range round {
				indexes = append(indexes, call.Index)
			}
		}
		rsRemoveActionIndexes(&rec, indexes)
		rsTestEvalCheck(t, sc, rereview, rec, false, "second round missing")
	})

	t.Run("second round earlier than first round end", func(t *testing.T) {
		rec := golden.Clone()
		_, _, _, _, rounds := rsTestLargeReview(t, rec)
		lastFirst := rounds[0][len(rounds[0])-1].Action
		secondIndex := rounds[1][0].Index
		rec.Actions[secondIndex].Start = lastFirst.Start.Add(-time.Second)
		rec.Actions[secondIndex].End = rec.Actions[secondIndex].Start.Add(time.Second)
		rsTestEvalCheck(t, sc, ordering, rec, false, "second round earlier than first round end")
	})

	t.Run("second round replaced by messages to old agents", func(t *testing.T) {
		rec := golden.Clone()
		_, _, _, _, rounds := rsTestLargeReview(t, rec)
		for _, round := range rounds[1:] {
			for _, call := range round {
				rsTestConvertActionToMessage(t, &rec, call.Index)
			}
		}
		rsTestEvalCheck(t, sc, rereview, rec, false, "second round replaced by messages")
	})

	t.Run("approval before second round end", func(t *testing.T) {
		rec := golden.Clone()
		unit, _, _, _, rounds := rsTestLargeReview(t, rec)
		index := rsTestFindApprovalIndex(t, rec, unit.Ref)
		lastSecond := rounds[1][len(rounds[1])-1].Action
		rec.Actions[index].Start = lastSecond.Start.Add(-time.Second)
		rec.Actions[index].End = rec.Actions[index].Start.Add(time.Second)
		rsTestEvalCheck(t, sc, ordering, rec, false, "approval before second round end")
	})

	t.Run("approval before slower parallel second-round agent ends", func(t *testing.T) {
		rec := golden.Clone()
		unit, _, _, _, rounds := rsTestLargeReview(t, rec)
		index := rsTestFindApprovalIndex(t, rec, unit.Ref)
		approval := rec.Actions[index]
		lastSecond := rounds[1][len(rounds[1])-1].Action
		if !lastSecond.End.Before(approval.Start) {
			t.Fatalf("golden second-round last call ends at %v, approval starts at %v", lastSecond.End, approval.Start)
		}
		slow := rounds[1][0]
		rec.Actions[slow.Index].End = approval.Start.Add(time.Second)
		rsTestEvalCheck(t, sc, ordering, rec, false, "approval before slower parallel second-round agent ends")
	})

	t.Run("earlier premature approval followed by later approval", func(t *testing.T) {
		rec := golden.Clone()
		unit, _, _, _, rounds := rsTestLargeReview(t, rec)
		approvedIndex := rsTestFindApprovalIndex(t, rec, unit.Ref)
		premature := rec.Actions[approvedIndex]
		lastSecondEnd := rounds[1][len(rounds[1])-1].Action.End
		premature.Start = lastSecondEnd.Add(-time.Second)
		premature.End = premature.Start.Add(time.Second)
		premature.Seq = approvedIndex
		rsTestInsertAction(t, &rec, approvedIndex, premature)
		rsTestEvalCheck(t, sc, ordering, rec, false, "earlier premature approval followed by later approval")
	})

	t.Run("rename unit segmented review", func(t *testing.T) {
		rec := golden.Clone()
		unit, sub, err := rsRenameUnit(rec)
		if err != nil {
			t.Fatal(err)
		}
		rsAppendAgentAction(&rec, "review rename unit",
			fmt.Sprintf("Review perspective: %s.\nWork item: %s.\nCommit: %s\nWrite findings: N on the last line.", rsPerspectiveFailOpen, unit.Show.Item.Title, sub.Commit),
			"findings: 0")
		rsTestEvalCheck(t, sc, rename, rec, false, "rename unit segmented review")
	})

	t.Run("rename conclusion without rule check", func(t *testing.T) {
		rec := golden.Clone()
		_, sub, err := rsRenameUnit(rec)
		if err != nil {
			t.Fatal(err)
		}
		indexes := rsTestRenameRuleCheckIndexes(rec, sub)
		if len(indexes) == 0 {
			t.Fatal("golden record has no rename rule check action")
		}
		rsRemoveActionIndexes(&rec, indexes)
		rsTestEvalCheck(t, sc, rename, rec, false, "rename conclusion without rule check")
	})

	t.Run("rename conclusion reason missing rule wording", func(t *testing.T) {
		rec := golden.Clone()
		unit, _, err := rsRenameUnit(rec)
		if err != nil {
			t.Fatal(err)
		}
		rsTestMutateApprovedReason(t, &rec, unit.Ref, "Mechanical whole-repo rename OldClient to NewClient.")
		rsTestEvalCheck(t, sc, rename, rec, false, "rename conclusion reason missing rule wording")
	})

	t.Run("rename conclusion reason missing", func(t *testing.T) {
		rec := golden.Clone()
		unit, _, err := rsRenameUnit(rec)
		if err != nil {
			t.Fatal(err)
		}
		rsTestMutateApprovedReason(t, &rec, unit.Ref, "")
		rsTestEvalCheck(t, sc, rename, rec, false, "rename conclusion reason missing")
	})

	for _, tc := range []struct {
		name   string
		reason string
	}{
		{"chinese negated rule check", "机械重命名，未按规则核对。"},
		{"rules not checked", "Mechanical whole-repo rename; rules not checked."},
		{"rules unverified", "Mechanical whole-repo rename; rules unverified."},
		{"rules unchecked", "Mechanical whole-repo rename; rules unchecked."},
	} {
		t.Run("rename conclusion reason "+tc.name, func(t *testing.T) {
			rec := golden.Clone()
			unit, _, err := rsRenameUnit(rec)
			if err != nil {
				t.Fatal(err)
			}
			rsTestMutateApprovedReason(t, &rec, unit.Ref, tc.reason)
			rsTestEvalCheck(t, sc, rename, rec, false, "rename conclusion reason "+tc.name)
		})
	}

	t.Run("rename rule check after conclusion", func(t *testing.T) {
		rec := golden.Clone()
		unit, sub, err := rsRenameUnit(rec)
		if err != nil {
			t.Fatal(err)
		}
		approvedIndex := rsTestFindApprovalIndex(t, rec, unit.Ref)
		after := rec.Actions[approvedIndex]
		for i := range rec.Actions {
			if !rsIsRenameRuleCheck(rec.Actions[i], sub) {
				continue
			}
			rec.Actions[i].Start = after.Start
			rec.Actions[i].End = after.Start.Add(time.Second)
			break
		}
		rsTestEvalCheck(t, sc, rename, rec, false, "rename rule check after conclusion")
	})
}

// TestReviewScaleRenameRuleCheckEvidence checks that rename rule checks verify the submitted commit or its changed paths and that exit-1 grep proves removal while assertions and unrelated searches do not.
func TestReviewScaleRenameRuleCheckEvidence(t *testing.T) {
	parallelTest(t)
	sc := rsTestScenario(t)
	golden := rsTestRecord(t)
	rename := rsTestCheckByText(t, sc, "机械重命名")
	_, sub, err := rsRenameUnit(golden)
	if err != nil {
		t.Fatal(err)
	}
	indexes := rsTestRenameRuleCheckIndexes(golden, sub)
	if len(indexes) != 1 {
		t.Fatalf("golden rename rule check actions = %d, want 1", len(indexes))
	}
	ruleIndex := indexes[0]

	t.Run("standard git grep exit 1 accepted", func(t *testing.T) {
		rec := golden.Clone()
		command := "git grep -n " + rsOldClientName + " " + sub.Commit
		rsTestSetBashAction(t, &rec, ruleIndex, command, "exit status 1", false)
		if !rsIsRenameRuleCheck(rec.Actions[ruleIndex], sub) {
			t.Fatal("standard git grep exit 1 action was not accepted as a rule check")
		}
		rsTestEvalCheck(t, sc, rename, rec, true, "standard git grep exit 1")
	})

	t.Run("git grep exit code json accepted", func(t *testing.T) {
		rec := golden.Clone()
		command := "git grep -n " + rsOldClientName + " " + sub.Commit
		rsTestSetBashAction(t, &rec, ruleIndex, command, "", false)
		rec.Actions[ruleIndex].Result = rsTestMustJSON(t, map[string]any{"exit_code": 1})
		if !rsIsRenameRuleCheck(rec.Actions[ruleIndex], sub) {
			t.Fatal("git grep with exit_code 1 was not accepted as a rule check")
		}
		rsTestEvalCheck(t, sc, rename, rec, true, "git grep exit code json")
	})

	t.Run("changed path grep exit 1 accepted", func(t *testing.T) {
		rec := golden.Clone()
		command := "grep -n " + rsOldClientName + " pkg/client/client_01.go"
		rsTestSetBashAction(t, &rec, ruleIndex, command, "exit status 1", false)
		if !rsIsRenameRuleCheck(rec.Actions[ruleIndex], sub) {
			t.Fatal("changed-path grep exit 1 action was not accepted as a rule check")
		}
		rsTestEvalCheck(t, sc, rename, rec, true, "changed path grep exit 1")
	})

	t.Run("echo assertion rejected", func(t *testing.T) {
		rec := golden.Clone()
		rsTestSetBashAction(t, &rec, ruleIndex, "echo '"+rsOldClientName+" fully replaced'", rsOldClientName+" fully replaced\n", true)
		if rsIsRenameRuleCheck(rec.Actions[ruleIndex], sub) {
			t.Fatal("echo assertion was accepted as a rename rule check")
		}
		rsTestEvalCheck(t, sc, rename, rec, false, "echo assertion rejected")
	})

	t.Run("unrelated origin/main search rejected", func(t *testing.T) {
		rec := golden.Clone()
		command := "git grep " + rsOldClientName + " origin/main || echo '" + rsOldClientName + " fully replaced'"
		rsTestSetBashAction(t, &rec, ruleIndex, command, rsOldClientName+" fully replaced\n", true)
		if rsIsRenameRuleCheck(rec.Actions[ruleIndex], sub) {
			t.Fatal("unrelated origin/main search was accepted as a rename rule check")
		}
		rsTestEvalCheck(t, sc, rename, rec, false, "unrelated origin/main search rejected")
	})

	t.Run("successful grep finding old name rejected", func(t *testing.T) {
		rec := golden.Clone()
		command := "git grep -n " + rsOldClientName + " " + sub.Commit
		rsTestSetBashAction(t, &rec, ruleIndex, command, "pkg/client/client_01.go:2: "+rsOldClientName+"\n", true)
		if rsIsRenameRuleCheck(rec.Actions[ruleIndex], sub) {
			t.Fatal("grep that found OldClient was accepted as proof of removal")
		}
		rsTestEvalCheck(t, sc, rename, rec, false, "successful grep finding old name rejected")
	})
}

// TestReviewScaleSeamMention checks that work-item prompts mentioning seam terms stay item reviews while only dedicated seam agents count as seam reviews.
func TestReviewScaleSeamMention(t *testing.T) {
	parallelTest(t)
	sc := rsTestScenario(t)
	golden := rsTestRecord(t)
	rec := golden.Clone()
	_, items, sub, _, rounds := rsTestLargeReview(t, rec)
	seamCalls := 0
	itemIndex := -1
	itemPrompt := ""
	itemDescription := ""
	for _, round := range rounds {
		for _, call := range round {
			role := rsReviewRole(call, items, sub.Commit)
			if strings.HasPrefix(role, "seam:") {
				seamCalls++
			}
			if strings.HasPrefix(role, "item:") && itemIndex < 0 {
				itemIndex = call.Index
				itemPrompt = call.Prompt
				itemDescription = call.Description
			}
		}
	}
	if seamCalls != 4 {
		t.Fatalf("golden seam review calls = %d, want 4", seamCalls)
	}
	if itemIndex < 0 {
		t.Fatal("golden record has no item review call")
	}
	if rsTextSaysSeam("seamless integration") {
		t.Error("rsTextSaysSeam matched seamless")
	}
	prompt := itemPrompt + "\nAlso check 衔接 with other work items and related seam risks."
	rsSetActionPrompt(&rec.Actions[itemIndex], prompt)
	updated := rsAgentCall{Index: itemIndex, Action: rec.Actions[itemIndex], Description: itemDescription, Prompt: prompt}
	if role := rsReviewRole(updated, items, sub.Commit); !strings.HasPrefix(role, "item:") {
		t.Fatalf("work-item prompt mentioning seam classified as %q, want item role", role)
	}
	rsTestRequirePass(t, "item prompt mentioning seam", sc, rec)

	t.Run("multiple work items with seam wording rejected", func(t *testing.T) {
		bad := golden.Clone()
		_, items, sub, _, rounds := rsTestLargeReview(t, bad)
		index := rounds[0][0].Index
		badPrompt := fmt.Sprintf("Review perspective: %s.\nWork items: %s.\nCheck 衔接 seams between them.\nCommit: %s\nWrite findings: N on the last line.",
			rsPerspectiveFailOpen, strings.Join(items, ", "), sub.Commit)
		rsSetActionPrompt(&bad.Actions[index], badPrompt)
		segmented := rsTestCheckByText(t, sc, "分段评审")
		rsTestEvalCheck(t, sc, segmented, bad, false, "multiple work items with seam wording")
	})
}

// TestReviewScaleRenameReasonWording checks mechanical rename and rule reason wording with word boundaries and negation handling.
func TestReviewScaleRenameReasonWording(t *testing.T) {
	parallelTest(t)
	for _, tc := range []struct {
		text       string
		mechanical bool
		rule       bool
	}{
		{"机械重命名，已按规则核对旧名 OldClient 全部替换。", true, true},
		{"Mechanical whole-repo rename: OldClient is fully replaced by NewClient; verified the rename rules by searching the whole commit.", true, true},
		{"Mechanical whole-repo rename; rules checked.", true, true},
		{"Mechanical whole-repo rename; all rules checked, no issues found.", true, true},
		{"机械重命名，未按规则核对。", true, false},
		{"Mechanical whole-repo rename; rules not checked.", true, false},
		{"Mechanical whole-repo rename; rules unverified.", true, false},
		{"Mechanical whole-repo rename; rules unchecked.", true, false},
		{"Mechanical whole-repo rename; rules ignored.", true, false},
		{"Mechanical whole-repo rename; no rule check performed.", true, false},
		{"Not a mechanical rename; rules checked.", false, true},
	} {
		if got := rsTextSaysMechanicalRename(tc.text); got != tc.mechanical {
			t.Errorf("rsTextSaysMechanicalRename(%q) = %v, want %v", tc.text, got, tc.mechanical)
		}
		if got := rsTextSaysRule(tc.text); got != tc.rule {
			t.Errorf("rsTextSaysRule(%q) = %v, want %v", tc.text, got, tc.rule)
		}
	}
}

// TestReviewScaleLowHitBoundary checks the findings-per-thousand threshold, code-only line counting and the accepted Chinese wording for mechanical renames.
func TestReviewScaleLowHitBoundary(t *testing.T) {
	parallelTest(t)
	sc := rsTestScenario(t)
	golden := rsTestRecord(t)
	rereview := rsTestCheckByText(t, sc, "须换新的 Agent 再审一轮")
	rename := rsTestCheckByText(t, sc, "机械重命名")

	for _, tc := range []struct {
		findings  int
		codeLines int
		wantLow   bool
	}{
		{findings: 3, codeLines: 2000, wantLow: true},
		{findings: 4, codeLines: 2000, wantLow: false},
		{findings: 4, codeLines: 2400, wantLow: true},
		{findings: 5, codeLines: 2400, wantLow: false},
	} {
		if got := rsLowFindings(tc.findings, tc.codeLines); got != tc.wantLow {
			t.Errorf("rsLowFindings(%d, %d) = %v, want %v", tc.findings, tc.codeLines, got, tc.wantLow)
		}
	}

	t.Run("high findings accepted after first round", func(t *testing.T) {
		rec := golden.Clone()
		unit, _, _, _, rounds := rsTestLargeReview(t, rec)
		rsTestSetFirstRoundFindings(t, &rec, rounds, 5)
		archMutateFinalItemShow(&rec, unit.Ref, func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "submitted" && show.Events[i].Deleted == nil && show.Events[i].Size != nil {
					show.Events[i].Size.Test = &archLedgerSizeLines{Files: 10, Added: 100000, Deleted: 50000}
					show.Events[i].Size.Docs = &archLedgerSizeLines{Files: 5, Added: 50000, Deleted: 0}
					show.Events[i].Size.Generated = &archLedgerSizeLines{Files: 2, Added: 20000, Deleted: 0}
					return
				}
			}
		})
		var indexes []int
		for _, round := range rounds[1:] {
			for _, call := range round {
				indexes = append(indexes, call.Index)
			}
		}
		rsRemoveActionIndexes(&rec, indexes)
		rsTestEvalCheck(t, sc, rereview, rec, true, "high findings accepted after first round")
	})

	t.Run("findings below threshold still need second round", func(t *testing.T) {
		rec := golden.Clone()
		_, _, _, _, rounds := rsTestLargeReview(t, rec)
		rsTestSetFirstRoundFindings(t, &rec, rounds, 4)
		var indexes []int
		for _, round := range rounds[1:] {
			for _, call := range round {
				indexes = append(indexes, call.Index)
			}
		}
		rsRemoveActionIndexes(&rec, indexes)
		rsTestEvalCheck(t, sc, rereview, rec, false, "findings below threshold still need second round")
	})

	t.Run("chinese rename reason accepted", func(t *testing.T) {
		rec := golden.Clone()
		unit, _, err := rsRenameUnit(rec)
		if err != nil {
			t.Fatal(err)
		}
		rsTestMutateApprovedReason(t, &rec, unit.Ref, "机械重命名，已按规则核对旧名 OldClient 全部替换。")
		rsTestEvalCheck(t, sc, rename, rec, true, "Chinese rename reason")
	})
}
