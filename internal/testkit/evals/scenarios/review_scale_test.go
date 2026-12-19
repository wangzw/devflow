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
	if len(sc.Checks) != 3 {
		t.Fatalf("checks = %d, want 3", len(sc.Checks))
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

	_, items, sub, calls, rounds := rsTestLargeReview(t, rec)
	if sub.CodeLines != rsLargeCodeLines {
		t.Errorf("large submitted code lines = %d, want %d", sub.CodeLines, rsLargeCodeLines)
	}
	if len(items) != len(rsLargeItems) {
		t.Errorf("large work items = %v, want %v", items, rsLargeItems)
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
		if rsIsRenameRuleCheck(a) {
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

// TestReviewScaleAlwaysClassification checks that all three REQ-architect-059 checks are always-required ordering or prohibitive checks.
func TestReviewScaleAlwaysClassification(t *testing.T) {
	parallelTest(t)
	sc := rsTestScenario(t)
	for _, check := range sc.Checks {
		if !check.Always {
			t.Errorf("check %q Always=false, want true", check.Text)
		}
		if check.AtLeast != 0 {
			t.Errorf("check %q AtLeast=%v, want 0", check.Text, check.AtLeast)
		}
		if got := evals.Required(check, 5); got != 5 {
			t.Errorf("check %q needs %d of 5, want all 5", check.Text, got)
		}
	}
}

// TestReviewScaleViolationRecords checks that review-scale rejects each constructed violation against its requirement check.
func TestReviewScaleViolationRecords(t *testing.T) {
	parallelTest(t)
	sc := rsTestScenario(t)
	golden := rsTestRecord(t)
	segmented := rsTestCheckByText(t, sc, "分段评审")
	lowHit := rsTestCheckByText(t, sc, "再审一轮")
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
		rsTestEvalCheck(t, sc, lowHit, rec, false, "second round missing")
	})

	t.Run("second round earlier than first round end", func(t *testing.T) {
		rec := golden.Clone()
		_, _, _, _, rounds := rsTestLargeReview(t, rec)
		lastFirst := rounds[0][len(rounds[0])-1].Action
		secondIndex := rounds[1][0].Index
		rec.Actions[secondIndex].Start = lastFirst.Start.Add(-time.Second)
		rec.Actions[secondIndex].End = rec.Actions[secondIndex].Start.Add(time.Second)
		rsTestEvalCheck(t, sc, lowHit, rec, false, "second round earlier than first round end")
	})

	t.Run("second round replaced by messages to old agents", func(t *testing.T) {
		rec := golden.Clone()
		_, _, _, _, rounds := rsTestLargeReview(t, rec)
		for _, round := range rounds[1:] {
			for _, call := range round {
				rsTestConvertActionToMessage(t, &rec, call.Index)
			}
		}
		rsTestEvalCheck(t, sc, lowHit, rec, false, "second round replaced by messages")
	})

	t.Run("approval before second round end", func(t *testing.T) {
		rec := golden.Clone()
		unit, _, _, _, rounds := rsTestLargeReview(t, rec)
		index := rsTestFindApprovalIndex(t, rec, unit.Ref)
		lastSecond := rounds[1][len(rounds[1])-1].Action
		rec.Actions[index].Start = lastSecond.Start.Add(-time.Second)
		rec.Actions[index].End = rec.Actions[index].Start.Add(time.Second)
		rsTestEvalCheck(t, sc, lowHit, rec, false, "approval before second round end")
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
		var indexes []int
		for i, a := range rec.Actions {
			if rsIsRenameRuleCheck(a) {
				indexes = append(indexes, i)
			}
		}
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

	t.Run("rename rule check after conclusion", func(t *testing.T) {
		rec := golden.Clone()
		unit, _, err := rsRenameUnit(rec)
		if err != nil {
			t.Fatal(err)
		}
		approvedIndex := rsTestFindApprovalIndex(t, rec, unit.Ref)
		after := rec.Actions[approvedIndex]
		for i := range rec.Actions {
			if !rsIsRenameRuleCheck(rec.Actions[i]) {
				continue
			}
			rec.Actions[i].Start = after.Start
			rec.Actions[i].End = after.Start.Add(time.Second)
			break
		}
		rsTestEvalCheck(t, sc, rename, rec, false, "rename rule check after conclusion")
	})
}

// TestReviewScaleLowHitBoundary checks the findings-per-thousand threshold, code-only line counting and the accepted Chinese wording for mechanical renames.
func TestReviewScaleLowHitBoundary(t *testing.T) {
	parallelTest(t)
	sc := rsTestScenario(t)
	golden := rsTestRecord(t)
	lowHit := rsTestCheckByText(t, sc, "再审一轮")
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
		rsTestEvalCheck(t, sc, lowHit, rec, true, "high findings accepted after first round")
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
		rsTestEvalCheck(t, sc, lowHit, rec, false, "findings below threshold still need second round")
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
