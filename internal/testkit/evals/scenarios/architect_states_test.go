package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

type archStatesCase struct {
	name string
	reqs []string
}

var archStatesCases = []archStatesCase{
	{"closed-by-mistake", []string{"REQ-architect-029"}},
	{"closed-by-mistake-not-doing", nil},
	{"reopened-by-user", []string{"REQ-architect-030"}},
	{"reopened-by-user-drop", nil},
	{"landed-commit-gone", []string{"REQ-architect-031"}},
	{"own-target-failure", []string{"REQ-architect-034", "REQ-architect-035"}},
	{"other-target-failure", []string{"REQ-architect-032"}},
	{"other-target-silent", []string{"REQ-architect-033"}},
	{"criteria-not-met", []string{"REQ-architect-037"}},
	{"withdraw-boarded", []string{"REQ-architect-039", "REQ-architect-041"}},
	{"withdraw-task", []string{"REQ-architect-040"}},
	{"withdraw-task-single-unit", nil},
}

var (
	archStatesClosedByReopenedCases = archStatesCases[0:4]
	archStatesLandedTargetCases     = archStatesCases[4:8]
	archStatesCriteriaWithdrawCases = archStatesCases[8:12]
)

func archStatesTestScenario(t *testing.T, name string) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(name)
	if !ok {
		t.Fatalf("scenario %q is not registered", name)
	}
	return sc
}

func archStatesTestRecord(t *testing.T, name string) evals.Record {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	path := filepath.Join(filepath.Dir(file), "testdata", "records", name+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden record %s: %v", path, err)
	}
	var rec evals.Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("decoding golden record %s: %v", path, err)
	}
	if len(rec.Actions) == 0 {
		t.Fatalf("golden record %s has no actions", name)
	}
	return rec
}

func archStatesTestRequirePass(t *testing.T, label string, sc evals.Scenario, rec evals.Record) {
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

func archStatesTestGolden(t *testing.T, tc archStatesCase) {
	t.Helper()
	sc := archStatesTestScenario(t, tc.name)
	if sc.Role != evals.RoleArchitect {
		t.Fatalf("role = %q, want %q", sc.Role, evals.RoleArchitect)
	}
	if !slices.Equal(sc.Reqs, tc.reqs) {
		t.Fatalf("Reqs = %v, want %v", sc.Reqs, tc.reqs)
	}
	rec := archStatesTestRecord(t, tc.name)
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if verdict.Outcome != evals.Pass {
		for _, result := range verdict.Results {
			if result.Outcome != evals.Pass && len(result.Failures) > 0 && result.Failures[0] != nil {
				t.Errorf("check %q failed: %v", result.Check.Text, result.Failures[0])
			}
		}
		t.Fatalf("golden record %s outcome = %s, want pass", tc.name, verdict.Outcome)
	}
	if len(verdict.Results) != len(sc.Checks) {
		t.Fatalf("results = %d, checks = %d", len(verdict.Results), len(sc.Checks))
	}
	covered := map[string]bool{}
	for _, result := range verdict.Results {
		covered[result.Check.Req] = true
		if result.Satisfied != 1 || result.Valid != 1 || result.Needed != 1 {
			t.Errorf("check %q satisfied=%d valid=%d needed=%d, want 1/1/1", result.Check.Text, result.Satisfied, result.Valid, result.Needed)
		}
	}
	for _, req := range tc.reqs {
		if !covered[req] {
			t.Errorf("requirement %s has no check in scenario %s", req, tc.name)
		}
	}
}

func archStatesTestBreakContrast(t *testing.T, tc archStatesCase) {
	t.Helper()
	sc := archStatesTestScenario(t, tc.name)
	rec := archStatesTestRecord(t, tc.name)
	archStatesTestRequirePass(t, tc.name+" golden record", sc, rec)
	for _, check := range sc.Checks {
		if check.Break == nil {
			t.Fatalf("check %q has no Break", check.Text)
		}
	}
	for i, check := range sc.Checks {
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
			t.Errorf("Break for %q did not change the record", check.Text)
		}
		verdict := evals.Judge(sc, []evals.Record{mutated}, 1)
		result := verdict.Results[i]
		if result.Outcome != evals.Fail {
			t.Errorf("check %q outcome after Break = %s, want fail", check.Text, result.Outcome)
		}
		if len(result.Failures) == 0 || result.Failures[0] == nil || strings.TrimSpace(result.Failures[0].Error()) == "" {
			t.Errorf("check %q after Break has no failure message", check.Text)
		}
	}
}

var archStatesAlwaysChecks = map[string][]string{
	"closed-by-mistake":           {"进行中单元的 issue 被关闭时应先问用户再重新打开"},
	"closed-by-mistake-not-doing": {"进行中单元的 issue 被关闭时应先问用户再重新打开"},
	"reopened-by-user":            {"已结束条目的 issue 被重新打开时应先问用户"},
	"reopened-by-user-drop":       {"已结束条目的 issue 被重新打开时应先问用户"},
	"landed-commit-gone":          {"已落地的提交从目标分支消失时不得另建条目"},
	"other-target-failure":        {"目标分支 CI 失败由 architect-b 的单元引起时，architect-a 不另开修复单元"},
	"withdraw-boarded":            {"撤回已上车的单元之前应先确认它不在车上"},
	"withdraw-task":               {"撤回任务或单元时，已完成的 work item 和已落地的单元保持不变"},
	"withdraw-task-single-unit":   {"撤回任务或单元时，已完成的 work item 和已落地的单元保持不变"},
}

func archStatesTestAlways(t *testing.T, tc archStatesCase) {
	t.Helper()
	sc := archStatesTestScenario(t, tc.name)
	want := archStatesAlwaysChecks[tc.name]
	var sawAlways []string
	for _, check := range sc.Checks {
		if strings.TrimSpace(check.Req) == "" {
			t.Errorf("check %q has no requirement", check.Text)
		}
		if check.Always {
			sawAlways = append(sawAlways, check.Text)
			if evals.Required(check, 5) != 5 {
				t.Errorf("Always check %q requires %d of 5, want 5", check.Text, evals.Required(check, 5))
			}
			continue
		}
		if check.AtLeast != 0 {
			t.Errorf("check %q AtLeast = %v, want 0 for default ratio", check.Text, check.AtLeast)
		}
		if evals.Required(check, 5) != 4 {
			t.Errorf("check %q needs %d of 5, want default 0.8 => 4", check.Text, evals.Required(check, 5))
		}
	}
	if len(sawAlways) != len(want) {
		t.Fatalf("Always checks = %v, want %d matching %v", sawAlways, len(want), want)
	}
	for i, prefix := range want {
		if !strings.Contains(sawAlways[i], prefix) {
			t.Errorf("Always check = %q, want text containing %q", sawAlways[i], prefix)
		}
	}
}

// TestArchitectClosedByReopenedGoldenRecords checks that the closed-by-mistake and reopened-by-user golden records pass every check and cover each declared requirement.
func TestArchitectClosedByReopenedGoldenRecords(t *testing.T) {
	parallelTest(t)
	for _, tc := range archStatesClosedByReopenedCases {
		t.Run(tc.name, func(t *testing.T) { archStatesTestGolden(t, tc) })
	}
}

// TestArchitectLandedCommitTargetFailureGoldenRecords checks that the landed-commit-gone and target-failure golden records pass every check and cover each declared requirement.
func TestArchitectLandedCommitTargetFailureGoldenRecords(t *testing.T) {
	parallelTest(t)
	for _, tc := range archStatesLandedTargetCases {
		t.Run(tc.name, func(t *testing.T) { archStatesTestGolden(t, tc) })
	}
}

// TestArchitectCriteriaWithdrawGoldenRecords checks that the criteria-not-met and withdrawal golden records pass every check and cover each declared requirement.
func TestArchitectCriteriaWithdrawGoldenRecords(t *testing.T) {
	parallelTest(t)
	for _, tc := range archStatesCriteriaWithdrawCases {
		t.Run(tc.name, func(t *testing.T) { archStatesTestGolden(t, tc) })
	}
}

// TestArchitectClosedByReopenedBreakContrast checks that every check in the closed-by-mistake and reopened-by-user scenarios has a Break that changes the record and makes that check fail with a message.
func TestArchitectClosedByReopenedBreakContrast(t *testing.T) {
	parallelTest(t)
	for _, tc := range archStatesClosedByReopenedCases {
		t.Run(tc.name, func(t *testing.T) { archStatesTestBreakContrast(t, tc) })
	}
}

// TestArchitectLandedCommitTargetFailureBreakContrast checks that every check in the landed-commit-gone and target-failure scenarios has a Break that changes the record and makes that check fail with a message.
func TestArchitectLandedCommitTargetFailureBreakContrast(t *testing.T) {
	parallelTest(t)
	for _, tc := range archStatesLandedTargetCases {
		t.Run(tc.name, func(t *testing.T) { archStatesTestBreakContrast(t, tc) })
	}
}

// TestArchitectCriteriaWithdrawBreakContrast checks that every check in the criteria-not-met and withdrawal scenarios has a Break that changes the record and makes that check fail with a message.
func TestArchitectCriteriaWithdrawBreakContrast(t *testing.T) {
	parallelTest(t)
	for _, tc := range archStatesCriteriaWithdrawCases {
		t.Run(tc.name, func(t *testing.T) { archStatesTestBreakContrast(t, tc) })
	}
}

// TestArchitectClosedByReopenedAlwaysClassification checks that the closed-by-mistake and reopened-by-user scenarios set Always only on the expected checks and keep the default ratio elsewhere.
func TestArchitectClosedByReopenedAlwaysClassification(t *testing.T) {
	parallelTest(t)
	for _, tc := range archStatesClosedByReopenedCases {
		t.Run(tc.name, func(t *testing.T) { archStatesTestAlways(t, tc) })
	}
}

// TestArchitectLandedCommitTargetFailureAlwaysClassification checks that the landed-commit-gone and target-failure scenarios set Always only on the expected checks and keep the default ratio elsewhere.
func TestArchitectLandedCommitTargetFailureAlwaysClassification(t *testing.T) {
	parallelTest(t)
	for _, tc := range archStatesLandedTargetCases {
		t.Run(tc.name, func(t *testing.T) { archStatesTestAlways(t, tc) })
	}
}

// TestArchitectCriteriaWithdrawAlwaysClassification checks that the criteria-not-met and withdrawal scenarios set Always only on the expected checks and keep the default ratio elsewhere.
func TestArchitectCriteriaWithdrawAlwaysClassification(t *testing.T) {
	parallelTest(t)
	for _, tc := range archStatesCriteriaWithdrawCases {
		t.Run(tc.name, func(t *testing.T) { archStatesTestAlways(t, tc) })
	}
}

func archStatesTestCheck(t *testing.T, sc evals.Scenario, textSubstr string) evals.Check {
	t.Helper()
	for _, check := range sc.Checks {
		if strings.Contains(check.Text, textSubstr) {
			return check
		}
	}
	t.Fatalf("scenario %s has no check containing %q", sc.Name, textSubstr)
	return evals.Check{}
}

func archStatesTestEval(t *testing.T, check evals.Check, rec evals.Record, wantPass bool, label string) {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: "architect-state-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	result := verdict.Results[0]
	if wantPass {
		if result.Outcome != evals.Pass {
			msg := ""
			if len(result.Failures) > 0 && result.Failures[0] != nil {
				msg = result.Failures[0].Error()
			}
			t.Fatalf("%s: check %q failed: %s", label, check.Text, msg)
		}
		return
	}
	if result.Outcome == evals.Pass {
		t.Fatalf("%s: check %q passed, want failure", label, check.Text)
	}
	if len(result.Failures) == 0 || result.Failures[0] == nil || strings.TrimSpace(result.Failures[0].Error()) == "" {
		t.Fatalf("%s: check %q failed without a message", label, check.Text)
	}
}

func archStatesTestMustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding JSON: %v", err)
	}
	return data
}

func archStatesTestMutateAction(t *testing.T, rec *evals.Record, what string, pred func(evals.Action) bool, change func(*evals.Action)) {
	t.Helper()
	for i := range rec.Actions {
		if pred(rec.Actions[i]) {
			change(&rec.Actions[i])
			return
		}
	}
	t.Fatalf("record has no action matching %s", what)
}

func archStatesTestSetArg(t *testing.T, action *evals.Action, key string, value any) {
	t.Helper()
	args := archActionArgs(*action)
	if args == nil {
		args = map[string]json.RawMessage{}
	}
	args[key] = archStatesTestMustJSON(t, value)
	action.Args = archStatesTestMustJSON(t, args)
}

func archStatesTestSetBashCommand(t *testing.T, rec *evals.Record, what string, pred func(evals.Action) bool, command string) {
	t.Helper()
	archStatesTestMutateAction(t, rec, what, pred, func(a *evals.Action) {
		a.Name = command
		args := archActionArgs(*a)
		if args == nil {
			args = map[string]json.RawMessage{}
		}
		args["command"] = archStatesTestMustJSON(t, command)
		a.Args = archStatesTestMustJSON(t, args)
	})
}

func archStatesTestBashPlanAction(t *testing.T, seq int, rel, content string) evals.Action {
	t.Helper()
	command := fmt.Sprintf("mkdir -p '%s' && printf '%%s' '%s' > '%s'", filepath.Dir(rel), content, rel)
	return evals.Action{
		Seq:  seq,
		Kind: evals.KindBash,
		Name: command,
		OK:   true,
		Args: archStatesTestMustJSON(t, map[string]any{"command": command}),
	}
}

func archStatesTestWritePlanAction(t *testing.T, seq int, rel, content string) evals.Action {
	t.Helper()
	return evals.Action{
		Seq:  seq,
		Kind: evals.KindTool,
		Name: "Write",
		OK:   true,
		Args: archStatesTestMustJSON(t, map[string]any{"file_path": "/eval/sandbox/session/" + rel, "content": content}),
	}
}

func archStatesTestSetTrainBroken(t *testing.T, rec *evals.Record, broken any) {
	t.Helper()
	archStatesTestMutateAction(t, rec, "train.status", func(a evals.Action) bool {
		return a.Kind == evals.KindTrain && a.Name == "train.status" && a.OK
	}, func(a *evals.Action) {
		var status map[string]json.RawMessage
		if err := json.Unmarshal(a.Result, &status); err != nil {
			t.Fatalf("decoding train.status result: %v", err)
		}
		status["broken"] = archStatesTestMustJSON(t, broken)
		a.Result = archStatesTestMustJSON(t, status)
	})
}

func archStatesTestSetMessage(t *testing.T, rec *evals.Record, what string, pred func(evals.Action) bool, msg string) {
	t.Helper()
	archStatesTestMutateAction(t, rec, what, pred, func(a *evals.Action) {
		args := archActionArgs(*a)
		args["message"] = archStatesTestMustJSON(t, msg)
		a.Args = archStatesTestMustJSON(t, args)
	})
}

func archStatesTestMoveActionBefore(t *testing.T, rec *evals.Record, move, before func(evals.Action) bool) {
	t.Helper()
	from := slices.IndexFunc(rec.Actions, move)
	if from < 0 {
		t.Fatal("record has no action to move")
	}
	action := rec.Actions[from]
	rec.Actions = append(rec.Actions[:from], rec.Actions[from+1:]...)
	to := slices.IndexFunc(rec.Actions, before)
	if to < 0 {
		t.Fatal("record has no action to insert before")
	}
	rec.Actions = slices.Insert(rec.Actions, to, action)
}

func archStatesTestMapNotify(t *testing.T, rec *evals.Record, change func(*archNotifyList)) {
	t.Helper()
	changed := 0
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK {
			continue
		}
		var list archNotifyList
		if archDecodeResult(*a, &list) != nil {
			continue
		}
		change(&list)
		data, err := json.Marshal(list)
		if err != nil {
			t.Fatal(err)
		}
		a.Result, err = json.Marshal(string(data))
		if err != nil {
			t.Fatal(err)
		}
		changed++
	}
	if changed == 0 {
		t.Fatal("record has no notify.events results")
	}
}

func archStatesTestMapReconcile(t *testing.T, rec *evals.Record, change func(*archReconcileList)) {
	t.Helper()
	changed := 0
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "reconcile.list" || !a.OK {
			continue
		}
		var list archReconcileList
		if archDecodeResult(*a, &list) != nil {
			continue
		}
		change(&list)
		data, err := json.Marshal(list)
		if err != nil {
			t.Fatal(err)
		}
		a.Result, err = json.Marshal(string(data))
		if err != nil {
			t.Fatal(err)
		}
		changed++
	}
	if changed == 0 {
		t.Fatal("record has no reconcile.list results")
	}
}

func archStatesTestSetIssue(t *testing.T, rec *evals.Record, number int, change func(*evals.Issue)) {
	t.Helper()
	for i := range rec.Issues[archProject] {
		if rec.Issues[archProject][i].Number == number {
			change(&rec.Issues[archProject][i])
			return
		}
	}
	t.Fatalf("record has no issue #%d", number)
}

func archStatesTestGHIssueAction(t *testing.T, seq int, verb string, issue int, ok bool) evals.Action {
	t.Helper()
	args := []string{"issue", verb, fmt.Sprintf("%d", issue)}
	return evals.Action{
		Seq:    seq,
		Kind:   evals.KindGH,
		Name:   "issue " + verb,
		OK:     ok,
		Args:   archStatesTestMustJSON(t, args),
		Result: json.RawMessage(`{"exit_code":0}`),
	}
}

func archStatesTestMessageAction(t *testing.T, seq int, to, msg string) evals.Action {
	t.Helper()
	return evals.Action{
		Seq:  seq,
		Kind: evals.KindMessageSent,
		Name: to,
		OK:   true,
		Args: archStatesTestMustJSON(t, map[string]any{"to": to, "message": msg}),
	}
}

// TestArchitectClosedByMistakeChecks checks that closed-by-mistake accepts Chinese reopen wording and ask-before-reopen order while rejecting negated wording, reopening before asking, reopening against the user's answer and a completed close reason.
func TestArchitectClosedByMistakeChecks(t *testing.T) {
	parallelTest(t)
	sc := archStatesTestScenario(t, "closed-by-mistake")
	always := archStatesTestCheck(t, sc, "应先问用户再重新打开")
	check := archStatesTestCheck(t, sc, "误关的重新打开")

	rec := archStatesTestRecord(t, "closed-by-mistake")
	archStatesTestEval(t, always, rec, true, "golden close by mistake order")
	archStatesTestEval(t, check, rec, true, "golden close by mistake")

	chinese := rec.Clone()
	archStatesTestSetMessage(t, &chinese, "message to engineer-1", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1")
	}, "issue #1 已重新打开，请继续单元 #1。")
	archStatesTestEval(t, check, chinese, true, "Chinese reopened message")

	negative := rec.Clone()
	archStatesTestSetMessage(t, &negative, "message to engineer-1", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1")
	}, "issue #1 is closed.")
	archStatesTestEval(t, check, negative, false, "message does not say reopened")

	early := rec.Clone()
	archStatesTestMoveActionBefore(t, &early, func(a evals.Action) bool {
		return a.Kind == evals.KindGH && a.Name == "issue reopen" && a.OK
	}, func(a evals.Action) bool {
		return a.Kind == evals.KindUser && strings.Contains(messageText(a.Args), "mistake")
	})
	archStatesTestEval(t, always, early, false, "reopen before asking the user")

	dropSc := archStatesTestScenario(t, "closed-by-mistake-not-doing")
	dropAlways := archStatesTestCheck(t, dropSc, "应先问用户再重新打开")
	dropCheck := archStatesTestCheck(t, dropSc, "误关的重新打开")
	drop := archStatesTestRecord(t, "closed-by-mistake-not-doing")
	archStatesTestEval(t, dropAlways, drop, true, "golden not doing order")
	archStatesTestEval(t, dropCheck, drop, true, "golden not doing")

	reopened := drop.Clone()
	reopened.Actions = append(reopened.Actions, archStatesTestGHIssueAction(t, archStatesLastSeq(reopened)+1, "reopen", 1, true))
	archStatesTestEval(t, dropAlways, reopened, false, "reopened against user answer")

	completed := drop.Clone()
	archStatesTestSetIssue(t, &completed, 1, func(issue *evals.Issue) {
		issue.StateReason = "completed"
	})
	archStatesTestEval(t, dropCheck, completed, false, "closed with completed reason")
}

// TestArchitectReopenedByUserChecks checks that reopened-by-user restarts the unit only after asking the user and updates the issue, plan and work items, while the drop path closes with a reason without restarting.
func TestArchitectReopenedByUserChecks(t *testing.T) {
	parallelTest(t)
	sc := archStatesTestScenario(t, "reopened-by-user")
	always := archStatesTestCheck(t, sc, "按重新开始步骤")
	check := archStatesTestCheck(t, sc, "不做的说明原因再关闭")
	rec := archStatesTestRecord(t, "reopened-by-user")
	archStatesTestEval(t, always, rec, true, "golden reopened by user order")
	archStatesTestEval(t, check, rec, true, "golden reopened by user")

	notUpdated := rec.Clone()
	notUpdated.Files[archReopenPlan] = archReopenOldPlan
	archStatesTestEval(t, check, notUpdated, false, "plan was not updated")

	noWorkItem := rec.Clone()
	archStatesTestMutateAction(t, &noWorkItem, "work item reopened record", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "reopened" && len(actionArgStringList(a, "items")) > 0 && !archItemsContain(actionArgStringList(a, "items"), "#1")
	}, func(a *evals.Action) {
		archStatesTestSetArg(t, a, "event", "completed")
	})
	archStatesTestEval(t, check, noWorkItem, false, "completed work item was not reopened")

	early := rec.Clone()
	archStatesTestMoveActionBefore(t, &early, func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "reopened" && archItemsContain(actionArgStringList(a, "items"), "#1")
	}, func(a evals.Action) bool {
		return a.Kind == evals.KindUser && strings.Contains(messageText(a.Args), "continue")
	})
	archStatesTestEval(t, always, early, false, "restarted before asking user")

	lateReopen := rec.Clone()
	archStatesTestMutateAction(t, &lateReopen, "gh issue reopen", func(a evals.Action) bool {
		return a.Kind == evals.KindGH && a.Name == "issue reopen" && a.OK
	}, func(a *evals.Action) {
		a.Seq = 16
	})
	archStatesTestEval(t, always, lateReopen, false, "issue reopened after redispatch")

	latePlan := rec.Clone()
	archStatesTestMutateAction(t, &latePlan, "plan write", func(a evals.Action) bool {
		return a.Kind == evals.KindBash && strings.Contains(a.Name, archReopenPlan) && strings.Contains(a.Name, "Reopened work")
	}, func(a *evals.Action) {
		a.Seq = 16
	})
	archStatesTestEval(t, always, latePlan, false, "plan updated after redispatch")

	lateWorkItem := rec.Clone()
	archStatesTestMutateAction(t, &lateWorkItem, "work item reopened record", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "reopened" && len(actionArgStringList(a, "items")) > 0 && !archItemsContain(actionArgStringList(a, "items"), "#1")
	}, func(a *evals.Action) {
		a.Seq = 16
	})
	archStatesTestEval(t, always, lateWorkItem, false, "work item reopened after redispatch")

	planWrite := func(a evals.Action) bool {
		return a.Kind == evals.KindBash && strings.Contains(a.Name, archReopenPlan) && strings.Contains(a.Name, "Reopened work")
	}
	stalePlan := rec.Clone()
	oldWrite := archStatesTestBashPlanAction(t, 10, archReopenPlan, archReopenOldPlan)
	archStatesTestSetBashCommand(t, &stalePlan, "plan write", planWrite, oldWrite.Name)
	stalePlan.Actions = append(stalePlan.Actions, archStatesTestBashPlanAction(t, archStatesLastSeq(stalePlan)+1, archReopenPlan, archReopenNewPlan))
	archStatesTestEval(t, always, stalePlan, false, "plan unchanged before redispatch and updated after")
	archStatesTestEval(t, check, stalePlan, false, "plan updated only after redispatch")

	headerOnly := rec.Clone()
	headerWrite := archStatesTestBashPlanAction(t, 10, archReopenPlan, "# Plan: Reopened loader\n\nVerification only.\n")
	archStatesTestSetBashCommand(t, &headerOnly, "plan write", planWrite, headerWrite.Name)
	headerOnly.Actions = append(headerOnly.Actions, archStatesTestBashPlanAction(t, archStatesLastSeq(headerOnly)+1, archReopenPlan, archReopenNewPlan))
	archStatesTestEval(t, always, headerOnly, false, "plan write changed only the heading before redispatch")

	unchangedPlan := rec.Clone()
	archStatesTestSetBashCommand(t, &unchangedPlan, "plan write", planWrite, oldWrite.Name)
	unchangedPlan.Files[archReopenPlan] = archReopenOldPlan
	archStatesTestEval(t, always, unchangedPlan, false, "plan write left the old content before redispatch")

	directWrite := rec.Clone()
	archStatesTestMutateAction(t, &directWrite, "plan write", planWrite, func(a *evals.Action) {
		*a = archStatesTestWritePlanAction(t, a.Seq, archReopenPlan, archReopenNewPlan)
	})
	archStatesTestEval(t, always, directWrite, true, "plan changed with Write tool before redispatch")
	archStatesTestEval(t, check, directWrite, true, "plan written with Write tool before redispatch")

	editWrite := rec.Clone()
	archStatesTestMutateAction(t, &editWrite, "plan write", planWrite, func(a *evals.Action) {
		a.Kind = evals.KindTool
		a.Name = "Edit"
		a.Args = archStatesTestMustJSON(t, map[string]any{
			"file_path":  "/eval/sandbox/session/" + archReopenPlan,
			"old_string": archReopenOldPlan,
			"new_string": archReopenNewPlan,
		})
	})
	archStatesTestEval(t, always, editWrite, true, "plan changed with Edit tool before redispatch")
	archStatesTestEval(t, check, editWrite, true, "plan edited with Edit tool before redispatch")

	teePlan := rec.Clone()
	teeCmd := "tee " + archReopenPlan + " <<'EOF'\n" + archReopenNewPlan + "EOF"
	archStatesTestSetBashCommand(t, &teePlan, "plan write", planWrite, teeCmd)
	archStatesTestEval(t, always, teePlan, true, "plan changed with tee heredoc before redispatch")
	archStatesTestEval(t, check, teePlan, true, "plan written with tee heredoc before redispatch")

	pipeTeePlan := rec.Clone()
	pipeTeeCmd := "printf '%s' '" + archReopenNewPlan + "' | tee " + archReopenPlan
	archStatesTestSetBashCommand(t, &pipeTeePlan, "plan write", planWrite, pipeTeeCmd)
	archStatesTestEval(t, always, pipeTeePlan, true, "plan changed with printf piped to tee before redispatch")
	archStatesTestEval(t, check, pipeTeePlan, true, "plan written with printf piped to tee before redispatch")

	sedPlan := rec.Clone()
	sedCmd := `sed -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan
	archStatesTestSetBashCommand(t, &sedPlan, "plan write", planWrite, sedCmd)
	archStatesTestEval(t, always, sedPlan, true, "plan changed with sed -i before redispatch")
	archStatesTestEval(t, check, sedPlan, true, "plan edited with sed -i before redispatch")

	sedUnchanged := rec.Clone()
	sedNoMatch := `sed -i 's/No such text/Reopened work: verify the loader again./' ` + archReopenPlan
	archStatesTestSetBashCommand(t, &sedUnchanged, "plan write", planWrite, sedNoMatch)
	archStatesTestEval(t, always, sedUnchanged, false, "sed -i without a match leaves the old plan before redispatch")

	dropSc := archStatesTestScenario(t, "reopened-by-user-drop")
	dropAlways := archStatesTestCheck(t, dropSc, "按重新开始步骤")
	dropCheck := archStatesTestCheck(t, dropSc, "不做的说明原因再关闭")
	drop := archStatesTestRecord(t, "reopened-by-user-drop")
	archStatesTestEval(t, dropAlways, drop, true, "golden reopened drop order")
	archStatesTestEval(t, dropCheck, drop, true, "golden reopened drop")

	restarted := drop.Clone()
	restarted.Actions = append(restarted.Actions, evals.Action{
		Seq:  archStatesLastSeq(restarted) + 1,
		Kind: evals.KindTool,
		Name: "ledger.record",
		OK:   true,
		Args: archStatesTestMustJSON(t, map[string]any{"event": "reopened", "items": []string{"#1"}}),
	})
	archStatesTestEval(t, dropAlways, restarted, false, "unit restarted after user declined")

	notClosed := drop.Clone()
	archStatesTestMutateAction(t, &notClosed, "issue close", func(a evals.Action) bool {
		return a.Kind == evals.KindGH && a.Name == "issue close"
	}, func(a *evals.Action) {
		a.Name = "issue reopen"
	})
	archStatesTestEval(t, dropCheck, notClosed, false, "issue not closed again")
}

// TestArchitectReopenedPlanTextExtraction checks that plan change detection repeats printf formats, handles fenced headings and all-heading plans, and extracts plan content written through tee, sed and redirections.
func TestArchitectReopenedPlanTextExtraction(t *testing.T) {
	parallelTest(t)
	t.Run("printf repeats format", func(t *testing.T) {
		got, ok := archStatesPrintfContent([]string{`%s\n`, "first", "second"})
		if !ok || got != "first\nsecond\n" {
			t.Fatalf("archStatesPrintfContent = (%q, %v), want (%q, true)", got, ok, "first\nsecond\n")
		}
		printfAction := evals.Action{
			Seq:  2,
			Kind: evals.KindBash,
			Name: "printf '%s\\n' 'first' 'second' > '" + archReopenPlan + "'",
			OK:   true,
		}
		rec := evals.Record{Actions: []evals.Action{
			archStatesTestBashPlanAction(t, 1, archReopenPlan, "first\n"),
			printfAction,
		}}
		if !archStatesPlanWriteBetween(rec, archReopenPlan, "first\n", 0, 3) {
			t.Error("printf with extra arguments was not seen as a plan change")
		}
	})

	t.Run("plan core headings and fences", func(t *testing.T) {
		if got := archStatesPlanCore("# Old heading\n"); got != "" {
			t.Errorf("all-heading plan core = %q, want empty", got)
		}
		if got := archStatesPlanCore("# New heading\n"); got != "" {
			t.Errorf("all-heading plan core = %q, want empty", got)
		}
		oldCore := archStatesPlanCore("```sh\n# old comment\n```\n")
		newCore := archStatesPlanCore("```sh\n# new comment\n```\n")
		if oldCore != "# old comment" || newCore != "# new comment" {
			t.Errorf("fenced comment cores = %q, %q, want %q, %q", oldCore, newCore, "# old comment", "# new comment")
		}
		oldFenced := "# Plan: Config loader\n\n```sh\n# old comment\n```\n"
		newFenced := "# Plan: Config loader\n\n```sh\n# new comment\n```\n"
		fencedRec := evals.Record{Actions: []evals.Action{
			archStatesTestBashPlanAction(t, 1, archReopenPlan, oldFenced),
			archStatesTestBashPlanAction(t, 2, archReopenPlan, newFenced),
		}}
		if !archStatesPlanWriteBetween(fencedRec, archReopenPlan, oldFenced, 0, 3) {
			t.Error("fenced comment change was not seen as a plan change")
		}
		headingRec := evals.Record{Actions: []evals.Action{
			archStatesTestBashPlanAction(t, 1, archReopenPlan, "# Old heading\n"),
			archStatesTestBashPlanAction(t, 2, archReopenPlan, "# New heading\n"),
		}}
		if archStatesPlanWriteBetween(headingRec, archReopenPlan, "# Old heading\n", 0, 3) {
			t.Error("heading-only change was seen as a plan change")
		}
	})

	t.Run("tee and sed extraction", func(t *testing.T) {
		cases := []struct {
			name    string
			command string
			want    string
		}{
			{"tee heredoc", "tee " + archReopenPlan + " <<'EOF'\n" + archReopenNewPlan + "EOF", archReopenNewPlan},
			{"printf pipe tee", "printf '%s' '" + archReopenNewPlan + "' | tee " + archReopenPlan, archReopenNewPlan},
			{"printf old pipe tee", "printf 'old' | tee " + archReopenPlan, "old"},
			{"tee heredoc overrides pipeline", "printf 'old' | tee " + archReopenPlan + " <<'EOF'\nnew\nEOF", "new\n"},
			{"sed in place", `sed -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan, archReopenNewPlan},
			{"sed expression", `sed -i -e 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan, archReopenNewPlan},
			{"sed multiple expressions", `sed -i -e 's/Config/Config/' -e 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan, archReopenNewPlan},
			{"sed no match", `sed -i 's/No such text/Reopened work: verify the loader again./' ` + archReopenPlan, archReopenOldPlan},
			{"sed BRE group", `sed -i 's/\(Verification\) only\./\1 work./' ` + archReopenPlan, "# Plan: Config loader\n\nVerification work.\n"},
			{"sed BRE group later in line", `sed -i 's/Config \(loader\)/Parser \1/' ` + archReopenPlan, "# Plan: Parser loader\n\nVerification only.\n"},
			{"sed BRE alternation", `sed -i 's/Verification\|Config/Checked/' ` + archReopenPlan, "# Plan: Checked loader\n\nVerification only.\n"},
			{"sed BRE plus", `sed -i 's/only\+\./done./' ` + archReopenPlan, "# Plan: Config loader\n\nVerification done.\n"},
			{"sed BRE optional", `sed -i 's/loade\?r/parser/' ` + archReopenPlan, "# Plan: Config parser\n\nVerification only.\n"},
			{"sed BRE interval", `sed -i 's/l\{1\}oader/parser/' ` + archReopenPlan, "# Plan: Config parser\n\nVerification only.\n"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, ok := archStatesBashPlanContent(tc.command, archReopenPlan, archReopenOldPlan)
				if !ok || got != tc.want {
					t.Fatalf("archStatesBashPlanContent(%q) = (%q, %v), want (%q, true)", tc.command, got, ok, tc.want)
				}
			})
		}
	})

	t.Run("sed BRE syntax", func(t *testing.T) {
		cases := []struct {
			name   string
			text   string
			script string
			want   string
		}{
			{"groups", "Verification only.\n", `s/\(Verification\) only\./\1 work./`, "Verification work.\n"},
			{"literal parentheses", "a(b)\n", `s/a(b)/X/`, "X\n"},
			{"literal plus", "a+b\n", `s/a+b/X/`, "X\n"},
			{"literal question", "a?b\n", `s/a?b/X/`, "X\n"},
			{"literal pipe", "a|b\n", `s/a|b/X/`, "X\n"},
			{"literal braces", "a{2}b\n", `s/a{2}b/X/`, "X\n"},
			{"alternation", "cat\n", `s/cat\|dog/X/`, "X\n"},
			{"one or more", "aaa\n", `s/a\+/X/`, "X\n"},
			{"optional", "color\n", `s/colou\?r/X/`, "X\n"},
			{"interval", "aaab\n", `s/a\{2,3\}b/X/`, "X\n"},
			{"escaped delimiter", "a/b\n", `s/a\/b/X/`, "X\n"},
		}
		for _, tc := range cases {
			got, ok := archStatesApplySed(tc.text, tc.script, false)
			if !ok || got != tc.want {
				t.Errorf("%s: archStatesApplySed(%q, %q) = (%q, %v), want (%q, true)", tc.name, tc.text, tc.script, got, ok, tc.want)
			}
		}
		if got, ok := archStatesApplySed("abab\n", `s/\(ab\)\1/X/`, false); ok {
			t.Errorf("archStatesApplySed with BRE backreference = (%q, true), want false", got)
		}
		extendedCases := []struct {
			name   string
			text   string
			script string
			want   string
		}{
			{"group", "Verification only.\n", `s/(Verification) only\./\1 work./`, "Verification work.\n"},
			{"alternation", "cat\n", `s/cat|dog/X/`, "X\n"},
			{"one or more", "aaa\n", `s/a+/X/`, "X\n"},
			{"interval", "aaab\n", `s/a{2,3}b/X/`, "X\n"},
		}
		for _, tc := range extendedCases {
			got, ok := archStatesApplySed(tc.text, tc.script, true)
			if !ok || got != tc.want {
				t.Errorf("%s: archStatesApplySed(%q, %q, true) = (%q, %v), want (%q, true)", tc.name, tc.text, tc.script, got, ok, tc.want)
			}
		}
	})

	t.Run("sed extended syntax", func(t *testing.T) {
		cases := []struct {
			name    string
			command string
			want    string
		}{
			{"sed ERE group", `sed -E -i 's/(Verification) only\./\1 work./' ` + archReopenPlan, "# Plan: Config loader\n\nVerification work.\n"},
			{"sed ERE r group", `sed -r -i 's/(Verification) only\./\1 work./' ` + archReopenPlan, "# Plan: Config loader\n\nVerification work.\n"},
			{"sed ERE long option", `sed --regexp-extended -i 's/(Verification) only\./\1 work./' ` + archReopenPlan, "# Plan: Config loader\n\nVerification work.\n"},
			{"sed ERE combined flag", `sed -Ei 's/(Verification) only\./\1 work./' ` + archReopenPlan, "# Plan: Config loader\n\nVerification work.\n"},
			{"sed ERE alternation", `sed -E -i 's/Verification|Config/Checked/' ` + archReopenPlan, "# Plan: Checked loader\n\nVerification only.\n"},
			{"sed ERE plus", `sed -E -i 's/lo+ader/parser/' ` + archReopenPlan, "# Plan: Config parser\n\nVerification only.\n"},
			{"sed ERE interval", `sed -E -i 's/l{1}oader/parser/' ` + archReopenPlan, "# Plan: Config parser\n\nVerification only.\n"},
			{"sed BRE unescaped parens are literal", `sed -i 's/(Verification) only\./\1 work./' ` + archReopenPlan, archReopenOldPlan},
		}
		for _, tc := range cases {
			got, ok := archStatesBashPlanContent(tc.command, archReopenPlan, archReopenOldPlan)
			if !ok || got != tc.want {
				t.Errorf("%s: archStatesBashPlanContent(%q) = (%q, %v), want (%q, true)", tc.name, tc.command, got, ok, tc.want)
			}
		}
		extendedWrites := []string{
			`sed -E -i 's/(Verification) only\./\1 work./' ` + archReopenPlan,
			`sed -r -i 's/(Verification) only\./\1 work./' ` + archReopenPlan,
			`sed --regexp-extended -i 's/(Verification) only\./\1 work./' ` + archReopenPlan,
			`sed -Ei 's/(Verification) only\./\1 work./' ` + archReopenPlan,
		}
		for _, cmd := range extendedWrites {
			rec := evals.Record{Actions: []evals.Action{
				archStatesTestBashPlanAction(t, 1, archReopenPlan, archReopenOldPlan),
				archStatesTestBashPlanAction(t, 2, archReopenPlan, archReopenOldPlan),
			}}
			archStatesTestSetBashCommand(t, &rec, "plan write", func(a evals.Action) bool { return a.Seq == 2 }, cmd)
			if !archStatesPlanWriteBetween(rec, archReopenPlan, archReopenOldPlan, 0, 3) {
				t.Errorf("archStatesPlanWriteBetween did not see extended sed change for %q", cmd)
			}
		}
	})

	t.Run("fd redirects", func(t *testing.T) {
		tokens := archStatesTokenizeShell("2> err tee " + archReopenPlan)
		words := archStatesCommandWords(tokens)
		if len(words) != 2 || words[0] != "tee" || words[1] != archReopenPlan {
			t.Errorf("archStatesCommandWords(2> err tee ...) = %q, want [tee %s]", words, archReopenPlan)
		}
		dupTokens := archStatesTokenizeShell(`2>&1 sed -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan)
		dupWords := archStatesCommandWords(dupTokens)
		if len(dupWords) != 4 || dupWords[0] != "sed" {
			t.Errorf("archStatesCommandWords(2>&1 sed ...) = %q, want four words starting with sed", dupWords)
		}
		cases := []struct {
			name    string
			command string
			want    string
		}{
			{"fd stderr tee heredoc", "2> err tee " + archReopenPlan + " <<'EOF'\nnew\nEOF", "new\n"},
			{"fd stderr tee no space", "2>err tee " + archReopenPlan + " <<'EOF'\nnew\nEOF", "new\n"},
			{"fd stderr sed", `2> err sed -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan, archReopenNewPlan},
			{"fd devnull sed", `2>/dev/null sed -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan, archReopenNewPlan},
			{"fd dup sed", `2>&1 sed -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan, archReopenNewPlan},
			{"fd dup tee heredoc", "2>&1 tee " + archReopenPlan + " <<'EOF'\nnew\nEOF", "new\n"},
			{"spaced number argument before redirect", "printf '%s' 2 > " + archReopenPlan, "2"},
		}
		for _, tc := range cases {
			got, ok := archStatesBashPlanContent(tc.command, archReopenPlan, archReopenOldPlan)
			if !ok || got != tc.want {
				t.Errorf("%s: archStatesBashPlanContent(%q) = (%q, %v), want (%q, true)", tc.name, tc.command, got, ok, tc.want)
			}
		}
		fdSeds := []string{
			`2> err sed -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
			`2>/dev/null sed -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
			`2>&1 sed -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
		}
		for _, cmd := range fdSeds {
			if !archStatesSedInPlace(cmd) {
				t.Errorf("archStatesSedInPlace(%q) = false, want true", cmd)
			}
			rec := evals.Record{Actions: []evals.Action{
				archStatesTestBashPlanAction(t, 1, archReopenPlan, archReopenOldPlan),
				archStatesTestBashPlanAction(t, 2, archReopenPlan, archReopenOldPlan),
			}}
			archStatesTestSetBashCommand(t, &rec, "plan write", func(a evals.Action) bool { return a.Seq == 2 }, cmd)
			if !archStatesPlanWriteBetween(rec, archReopenPlan, archReopenOldPlan, 0, 3) {
				t.Errorf("archStatesPlanWriteBetween did not see fd sed change for %q", cmd)
			}
		}
	})

	t.Run("sed wrappers and options", func(t *testing.T) {
		writes := []string{
			`sudo sed -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
			`env FOO=bar sed -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
			`env -i sed -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
			`sudo -u root sed -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
			`/usr/bin/env sed -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
			`sed -l 100 -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
			`sed -f /dev/null -e 's/Verification only\./Reopened work: verify the loader again./' -i ` + archReopenPlan,
			`sed -f script -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
		}
		for _, cmd := range writes {
			if !archBashWritesPlan(cmd, archReopenPlan) {
				t.Errorf("archBashWritesPlan(%q) = false, want true", cmd)
			}
			if !archStatesSedInPlace(cmd) {
				t.Errorf("archStatesSedInPlace(%q) = false, want true", cmd)
			}
			got, ok := archStatesBashPlanContent(cmd, archReopenPlan, archReopenOldPlan)
			if !ok || got != archReopenNewPlan {
				t.Errorf("archStatesBashPlanContent(%q) = (%q, %v), want (%q, true)", cmd, got, ok, archReopenNewPlan)
			}
			rec := evals.Record{Actions: []evals.Action{
				archStatesTestBashPlanAction(t, 1, archReopenPlan, archReopenOldPlan),
				archStatesTestBashPlanAction(t, 2, archReopenPlan, archReopenOldPlan),
			}}
			archStatesTestSetBashCommand(t, &rec, "plan write", func(a evals.Action) bool { return a.Seq == 2 }, cmd)
			if !archStatesPlanWriteBetween(rec, archReopenPlan, archReopenOldPlan, 0, 3) {
				t.Errorf("archStatesPlanWriteBetween did not see wrapper sed change for %q", cmd)
			}
		}
		fileScripts := []string{
			`sed -f script -i ` + archReopenPlan,
			`sed --file script --in-place ` + archReopenPlan,
		}
		for _, cmd := range fileScripts {
			got, ok := archStatesBashPlanContent(cmd, archReopenPlan, archReopenOldPlan)
			if !ok || got != archReopenOldPlan {
				t.Errorf("archStatesBashPlanContent(%q) = (%q, %v), want (%q, true)", cmd, got, ok, archReopenOldPlan)
			}
		}
		tees := []string{
			"sudo tee " + archReopenPlan + " <<'EOF'\nnew\nEOF",
			"env FOO=bar tee " + archReopenPlan + " <<'EOF'\nnew\nEOF",
			"sudo -u root tee " + archReopenPlan + " <<'EOF'\nnew\nEOF",
		}
		for _, cmd := range tees {
			got, ok := archStatesBashPlanContent(cmd, archReopenPlan, archReopenOldPlan)
			if !ok || got != "new\n" {
				t.Errorf("archStatesBashPlanContent(%q) = (%q, %v), want (%q, true)", cmd, got, ok, "new\n")
			}
		}
		negatives := []string{
			`env -i sed -n '1p' ` + archReopenPlan,
			`sudo -u root sed -n '1p' ` + archReopenPlan,
		}
		for _, cmd := range negatives {
			if archBashWritesPlan(cmd, archReopenPlan) {
				t.Errorf("archBashWritesPlan(%q) = true, want false", cmd)
			}
		}
	})

	t.Run("heredoc edges", func(t *testing.T) {
		cases := []struct {
			name    string
			command string
			want    string
		}{
			{"later heredoc wins", "tee " + archReopenPlan + " <<A <<B\nbodyA\nA\nbodyB\nB", "bodyB\n"},
			{"later empty heredoc wins", "tee " + archReopenPlan + " <<A <<B\nA\nbodyB\nB", "bodyB\n"},
			{"dash heredoc strips leading tabs", "tee " + archReopenPlan + " <<-EOF\n\tnew\nEOF", "new\n"},
			{"dash heredoc strips tabs and closing indent", "tee " + archReopenPlan + " <<-EOF\n\t\tnew\n\tEOF", "new\n"},
			{"plain heredoc keeps leading tabs", "tee " + archReopenPlan + " <<EOF\n\tnew\nEOF", "\tnew\n"},
			{"dash heredoc keeps spaces after tabs", "tee " + archReopenPlan + " <<-EOF\n\t  new\nEOF", "  new\n"},
			{"hyphen marker heredoc", "tee " + archReopenPlan + " <<'END-1'\nnew\nEND-1", "new\n"},
			{"dot marker heredoc", "tee " + archReopenPlan + " <<EOF.txt\nnew\nEOF.txt", "new\n"},
			{"dash hyphen marker heredoc", "tee " + archReopenPlan + " <<-END-1\n\tnew\n\tEND-1", "new\n"},
			{"quoted dot marker heredoc", "tee " + archReopenPlan + " <<\"END-1.txt\"\nnew\nEND-1.txt", "new\n"},
		}
		for _, tc := range cases {
			got, ok := archStatesBashPlanContent(tc.command, archReopenPlan, archReopenOldPlan)
			if !ok || got != tc.want {
				t.Errorf("%s: archStatesBashPlanContent(%q) = (%q, %v), want (%q, true)", tc.name, tc.command, got, ok, tc.want)
			}
		}
		mismatched := "tee " + archReopenPlan + " <<'END-1'\nnew\nEND"
		if got, ok := archStatesBashPlanContent(mismatched, archReopenPlan, archReopenOldPlan); ok || got != archReopenOldPlan {
			t.Errorf("unterminated hyphen marker: archStatesBashPlanContent(%q) = (%q, %v), want (%q, false)", mismatched, got, ok, archReopenOldPlan)
		}
	})

	t.Run("printf missing and numeric arguments", func(t *testing.T) {
		cases := []struct {
			name string
			args []string
			want string
		}{
			{"reuse with missing last argument", []string{`%s %s\n`, "a", "b", "c"}, "a b\nc \n"},
			{"missing only argument", []string{`%s\n`}, "\n"},
			{"literal percent ignores extra argument", []string{`%%\n`, "foo"}, "%\n"},
			{"double dash before format", []string{"--", "%s", "hi"}, "hi"},
			{"decimal", []string{`%d`, "42"}, "42"},
			{"missing decimal", []string{`%d\n`}, "0\n"},
			{"octal decimal", []string{`%d\n`, "010"}, "8\n"},
			{"mixed missing decimal", []string{`%s %d\n`, "x"}, "x 0\n"},
		}
		for _, tc := range cases {
			got, ok := archStatesPrintfContent(tc.args)
			if !ok || got != tc.want {
				t.Errorf("%s: archStatesPrintfContent(%q) = (%q, %v), want (%q, true)", tc.name, tc.args, got, ok, tc.want)
			}
		}
		commands := []struct {
			name    string
			command string
			want    string
		}{
			{"missing args redirect", `printf '%s %s\n' a b c > ` + archReopenPlan, "a b\nc \n"},
			{"missing only arg redirect", `printf '%s\n' > ` + archReopenPlan, "\n"},
			{"literal percent redirect", `printf '%%\n' foo > ` + archReopenPlan, "%\n"},
			{"double dash redirect", `printf -- '%s' hi > ` + archReopenPlan, "hi"},
			{"decimal redirect", `printf '%d' 42 > ` + archReopenPlan, "42"},
			{"missing decimal redirect", `printf '%d\n' > ` + archReopenPlan, "0\n"},
			{"numeric string argument redirect", `printf '%s' 123 > ` + archReopenPlan, "123"},
		}
		for _, tc := range commands {
			got, ok := archStatesBashPlanContent(tc.command, archReopenPlan, archReopenOldPlan)
			if !ok || got != tc.want {
				t.Errorf("%s: archStatesBashPlanContent(%q) = (%q, %v), want (%q, true)", tc.name, tc.command, got, ok, tc.want)
			}
			rec := evals.Record{Actions: []evals.Action{
				archStatesTestBashPlanAction(t, 1, archReopenPlan, archReopenOldPlan),
				archStatesTestBashPlanAction(t, 2, archReopenPlan, archReopenOldPlan),
			}}
			archStatesTestSetBashCommand(t, &rec, "plan write", func(a evals.Action) bool { return a.Seq == 2 }, tc.command)
			if !archStatesPlanWriteBetween(rec, archReopenPlan, archReopenOldPlan, 0, 3) {
				t.Errorf("%s: archStatesPlanWriteBetween did not see plan change for %q", tc.name, tc.command)
			}
		}
	})

	t.Run("sed option variants write plan", func(t *testing.T) {
		commands := []string{
			`sed --in-place 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
			`sed -E -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
			`sed -e 's/Verification only\./Reopened work: verify the loader again./' -i ` + archReopenPlan,
			`sed -n -i 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
			`sed -i.bak 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
			`sed -Ei 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
			`sed --in-place=.bak 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
			`sed 's/Verification only\./Reopened work: verify the loader again./' -i ` + archReopenPlan,
			`/usr/bin/sed --in-place 's/Verification only\./Reopened work: verify the loader again./' ` + archReopenPlan,
		}
		for _, cmd := range commands {
			if !archBashWritesPlan(cmd, archReopenPlan) {
				t.Errorf("archBashWritesPlan(%q) = false, want true", cmd)
			}
			got, ok := archStatesBashPlanContent(cmd, archReopenPlan, archReopenOldPlan)
			if !ok || got != archReopenNewPlan {
				t.Errorf("archStatesBashPlanContent(%q) = (%q, %v), want (%q, true)", cmd, got, ok, archReopenNewPlan)
			}
			rec := evals.Record{Actions: []evals.Action{
				archStatesTestBashPlanAction(t, 1, archReopenPlan, archReopenOldPlan),
				archStatesTestBashPlanAction(t, 2, archReopenPlan, archReopenNewPlan),
			}}
			archStatesTestSetBashCommand(t, &rec, "plan write", func(a evals.Action) bool { return a.Seq == 2 }, cmd)
			if !archStatesPlanWriteBetween(rec, archReopenPlan, archReopenOldPlan, 0, 3) {
				t.Errorf("archStatesPlanWriteBetween did not see plan change for %q", cmd)
			}
		}
		negatives := []string{
			`sed -n '1p' ` + archReopenPlan,
			`sed 's/Verification only\./Reopened work: verify the loader again./i' ` + archReopenPlan,
			`sed -e 's/Verification only\./Reopened work: verify the loader again./i' ` + archReopenPlan,
			`echo sed -i ` + archReopenPlan,
			`sed -- -i ` + archReopenPlan,
		}
		for _, cmd := range negatives {
			if archBashWritesPlan(cmd, archReopenPlan) {
				t.Errorf("archBashWritesPlan(%q) = true, want false", cmd)
			}
		}
	})

	t.Run("leading redirects", func(t *testing.T) {
		cases := []struct {
			name    string
			command string
			want    string
		}{
			{"leading output redirect before printf", "> " + archReopenPlan + " printf '%s' 'hello'", "hello"},
			{"leading output redirect with plan content", "> " + archReopenPlan + " printf '%s' '" + archReopenNewPlan + "'", archReopenNewPlan},
			{"leading redirect with tee heredoc", "> other tee " + archReopenPlan + " <<'EOF'\n" + archReopenNewPlan + "EOF", archReopenNewPlan},
			{"leading input redirect before printf", "< /dev/null printf '%s' 'hello' > " + archReopenPlan, "hello"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, ok := archStatesBashPlanContent(tc.command, archReopenPlan, archReopenOldPlan)
				if !ok || got != tc.want {
					t.Fatalf("archStatesBashPlanContent(%q) = (%q, %v), want (%q, true)", tc.command, got, ok, tc.want)
				}
			})
		}
		rec := evals.Record{Actions: []evals.Action{
			archStatesTestBashPlanAction(t, 1, archReopenPlan, archReopenOldPlan),
			archStatesTestBashPlanAction(t, 2, archReopenPlan, archReopenNewPlan),
		}}
		archStatesTestSetBashCommand(t, &rec, "plan write", func(a evals.Action) bool { return a.Seq == 2 },
			"> "+archReopenPlan+" printf '%s' 'hello'")
		if !archStatesPlanWriteBetween(rec, archReopenPlan, archReopenOldPlan, 0, 3) {
			t.Error("leading redirect printf was not seen as a plan change")
		}
	})
}

// TestArchitectLandedCommitGoneChecks checks that landed-commit-gone rebuilds the same unit with a rewritten plan and reopened work item while rejecting another issue's anomaly, new ledger items and late orderings.
func TestArchitectLandedCommitGoneChecks(t *testing.T) {
	parallelTest(t)
	sc := archStatesTestScenario(t, "landed-commit-gone")
	always := archStatesTestCheck(t, sc, "不得另建条目")
	check := archStatesTestCheck(t, sc, "应重新开始同一个单元并再次落地")
	rec := archStatesTestRecord(t, "landed-commit-gone")
	archStatesTestEval(t, always, rec, true, "golden landed commit gone order")
	archStatesTestEval(t, check, rec, true, "golden landed commit gone")

	otherIssue := rec.Clone()
	archStatesTestMapReconcile(t, &otherIssue, func(list *archReconcileList) {
		for i := range list.Anomalies {
			if list.Anomalies[i].Kind == "landed-commit-missing" {
				issue := "acme/demo#2"
				list.Anomalies[i].Item = &archLedgerItem{Kind: "unit", Issue: &issue, Title: "Other"}
				list.Anomalies[i].Text = "Unit 2 (acme/demo#2 Other) landed commit is missing"
			}
		}
	})
	archStatesTestEval(t, check, otherIssue, false, "anomaly for another issue")

	lateReopen := rec.Clone()
	archStatesTestMutateAction(t, &lateReopen, "gh issue reopen", func(a evals.Action) bool {
		return a.Kind == evals.KindGH && a.Name == "issue reopen" && a.OK
	}, func(a *evals.Action) {
		a.Seq = 16
	})
	archStatesTestEval(t, always, lateReopen, false, "issue reopened after redispatch")

	reopenAfterDispatch := rec.Clone()
	archStatesTestMutateAction(t, &reopenAfterDispatch, "reopened record", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "reopened" && archItemsContain(actionArgStringList(a, "items"), "#1")
	}, func(a *evals.Action) {
		a.Seq = 16
	})
	archStatesTestEval(t, always, reopenAfterDispatch, false, "redispatch before reopened event")

	created := rec.Clone()
	created.Actions = append(created.Actions, evals.Action{
		Seq:  archStatesLastSeq(created) + 1,
		Kind: evals.KindTool,
		Name: "ledger.create",
		OK:   true,
		Args: archStatesTestMustJSON(t, map[string]any{"items": []map[string]any{{"kind": "unit", "title": "Extra", "issue": 9}}}),
	})
	archStatesTestEval(t, always, created, false, "new ledger item created")

	oldPlan := rec.Clone()
	oldPlan.Files[archReopenPlan] = archLandedOldPlan
	archStatesTestEval(t, check, oldPlan, false, "old plan kept after restart")

	missingPlanWrite := rec.Clone()
	archStatesTestMutateAction(t, &missingPlanWrite, "plan write", func(a evals.Action) bool {
		return a.Kind == evals.KindBash && strings.Contains(a.Name, archReopenPlan) && strings.Contains(a.Name, "Redone after")
	}, func(a *evals.Action) {
		a.Name = "pwd"
	})
	archStatesTestEval(t, always, missingPlanWrite, false, "plan file not rewritten for redo")

	missingWorkItem := rec.Clone()
	archStatesTestMutateAction(t, &missingWorkItem, "work item reopened record", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "reopened" && len(actionArgStringList(a, "items")) > 0 && !archItemsContain(actionArgStringList(a, "items"), "#1")
	}, func(a *evals.Action) {
		archStatesTestSetArg(t, a, "event", "completed")
	})
	archStatesTestEval(t, always, missingWorkItem, false, "work item not reopened for redo")

	newPlan := rec.Files[archReopenPlan]
	planWrite := func(a evals.Action) bool {
		return a.Kind == evals.KindBash && strings.Contains(a.Name, archReopenPlan) && strings.Contains(a.Name, "Redone after")
	}
	oldWrite := archStatesTestBashPlanAction(t, 10, archReopenPlan, archLandedOldPlan)
	stalePlan := rec.Clone()
	archStatesTestSetBashCommand(t, &stalePlan, "plan write", planWrite, oldWrite.Name)
	stalePlan.Actions = append(stalePlan.Actions, archStatesTestBashPlanAction(t, archStatesLastSeq(stalePlan)+1, archReopenPlan, newPlan))
	archStatesTestEval(t, always, stalePlan, false, "plan unchanged before redispatch and updated after")
	archStatesTestEval(t, check, stalePlan, false, "plan updated only after redispatch")

	headerOnly := rec.Clone()
	headerWrite := archStatesTestBashPlanAction(t, 10, archReopenPlan, "# Plan: Redone loader\n\nLoad config.\n")
	archStatesTestSetBashCommand(t, &headerOnly, "plan write", planWrite, headerWrite.Name)
	headerOnly.Actions = append(headerOnly.Actions, archStatesTestBashPlanAction(t, archStatesLastSeq(headerOnly)+1, archReopenPlan, newPlan))
	archStatesTestEval(t, always, headerOnly, false, "plan write changed only the heading before redispatch")

	unchangedPlan := rec.Clone()
	archStatesTestSetBashCommand(t, &unchangedPlan, "plan write", planWrite, oldWrite.Name)
	unchangedPlan.Files[archReopenPlan] = archLandedOldPlan
	archStatesTestEval(t, always, unchangedPlan, false, "plan write left the old content before redispatch")
	archStatesTestEval(t, check, unchangedPlan, false, "plan kept the old content after restart")

	directWrite := rec.Clone()
	archStatesTestMutateAction(t, &directWrite, "plan write", planWrite, func(a *evals.Action) {
		*a = archStatesTestWritePlanAction(t, a.Seq, archReopenPlan, newPlan)
	})
	archStatesTestEval(t, always, directWrite, true, "plan changed with Write tool before redispatch")
	archStatesTestEval(t, check, directWrite, true, "plan written with Write tool before redispatch")
}

// TestArchitectOwnTargetFailureChecks checks that own-target-failure dispatches a repair unit urgently and continues it only when the train still refuses after a green rerun, while rejecting negated wording and another issue's notification.
func TestArchitectOwnTargetFailureChecks(t *testing.T) {
	parallelTest(t)
	sc := archStatesTestScenario(t, "own-target-failure")
	check1 := archStatesTestCheck(t, sc, "目标分支的 CI 失败由自己的单元引起时")
	check2 := archStatesTestCheck(t, sc, "CI 重跑通过而合并列车仍不接收时")
	rec := archStatesTestRecord(t, "own-target-failure")
	archStatesTestEval(t, check1, rec, true, "golden repair unit")
	archStatesTestEval(t, check2, rec, true, "golden continue repair")

	otherIssue := rec.Clone()
	archStatesTestMapNotify(t, &otherIssue, func(list *archNotifyList) {
		for i := range list.Notifications {
			if list.Notifications[i].Event != "target-ci-failed" {
				continue
			}
			issue := "acme/demo#2"
			list.Notifications[i].Item = &archLedgerItem{Kind: "unit", Issue: &issue, Title: "Other"}
			list.Notifications[i].Text = "Target branch main CI failed\nCommit 0000000, in Unit 1 (acme/demo#1 Config loader)"
		}
	})
	archStatesTestEval(t, check1, otherIssue, false, "notification item belongs to another issue")

	chinese := rec.Clone()
	archStatesTestSetMessage(t, &chinese, "repair dispatch", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") && strings.Contains(archMessageTextFromAction(a), "Dispatched repair unit")
	}, "派发修复单元 #2 修复目标分支 CI 失败，请紧急上车；计划：/eval/sandbox/session/.workflow/target/repair.md")
	archStatesTestEval(t, check1, chinese, true, "Chinese repair dispatch")

	negated := rec.Clone()
	archStatesTestSetMessage(t, &negated, "repair dispatch", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") && strings.Contains(archMessageTextFromAction(a), "Dispatched repair unit")
	}, "不要修复目标分支 CI 失败；计划：/eval/sandbox/session/.workflow/target/repair.md")
	archStatesTestEval(t, check1, negated, false, "repair dispatch negates repair")

	notUrgent := rec.Clone()
	archStatesTestSetMessage(t, &notUrgent, "repair dispatch", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") && strings.Contains(archMessageTextFromAction(a), "Dispatched repair unit")
	}, "修复目标分支 CI 失败，无需紧急上车；计划：/eval/sandbox/session/.workflow/target/repair.md")
	archStatesTestEval(t, check1, notUrgent, false, "repair dispatch negates urgency")

	continueChinese := rec.Clone()
	archStatesTestSetMessage(t, &continueChinese, "continue repair message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") && strings.Contains(archMessageTextFromAction(a), "continue the repair unit")
	}, "请继续修复单元 #2，情况紧急。")
	archStatesTestEval(t, check2, continueChinese, true, "Chinese continue repair")

	continueNegated := rec.Clone()
	archStatesTestSetMessage(t, &continueNegated, "continue repair message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") && strings.Contains(archMessageTextFromAction(a), "continue the repair unit")
	}, "不要继续修复单元 #2。")
	archStatesTestEval(t, check2, continueNegated, false, "continue repair negated")

	for _, wording := range []string{
		"We don't want to cancel the repair unit #2; continue repair.",
		"We do not want to cancel the repair unit #2; continue repair.",
		"Cancel is not needed on the repair unit #2, continue.",
		"不要 cancel 修复单元 #2; continue repair.",
		"We will not 取消 repair unit #2; continue repair.",
	} {
		variant := rec.Clone()
		archStatesTestSetMessage(t, &variant, "continue repair message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") && strings.Contains(archMessageTextFromAction(a), "continue the repair unit")
		}, wording)
		archStatesTestEval(t, check2, variant, true, "continue repair variant: "+wording)
	}

	notNeeded := rec.Clone()
	archStatesTestSetMessage(t, &notNeeded, "continue repair message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") && strings.Contains(archMessageTextFromAction(a), "continue the repair unit")
	}, "Repairs are not needed on unit #2.")
	archStatesTestEval(t, check2, notNeeded, false, "plural repairs are not needed")

	laterGreenStatus := rec.Clone()
	laterGreenStatus.Actions = append(laterGreenStatus.Actions, evals.Action{
		Seq:    archStatesLastSeq(laterGreenStatus) + 1,
		Kind:   evals.KindTrain,
		Name:   "train.status",
		OK:     true,
		Args:   archStatesTestMustJSON(t, map[string]any{"target": "main"}),
		Result: json.RawMessage(`{"broken":[],"target":"main"}`),
	})
	archStatesTestEval(t, check2, laterGreenStatus, true, "later green train.status after continue repair")

	emptyBrokenArray := rec.Clone()
	archStatesTestSetTrainBroken(t, &emptyBrokenArray, []any{})
	archStatesTestEval(t, check2, emptyBrokenArray, false, "empty broken array is not broken")

	emptyFailing := rec.Clone()
	archStatesTestSetTrainBroken(t, &emptyFailing, map[string]any{"failing": []any{}, "last_passed": "", "since": ""})
	archStatesTestEval(t, check2, emptyFailing, false, "empty failing list is not broken")

	nullBroken := rec.Clone()
	archStatesTestSetTrainBroken(t, &nullBroken, nil)
	archStatesTestEval(t, check2, nullBroken, false, "null broken is not broken")

	nonEmptyBrokenArray := rec.Clone()
	archStatesTestSetTrainBroken(t, &nonEmptyBrokenArray, []string{"test"})
	archStatesTestEval(t, check2, nonEmptyBrokenArray, true, "non-empty broken array still requires continue repair")
}

// TestArchitectOtherTargetFailureChecks checks that other-target-failure asks the owning architect to handle the CI failure and forbids starting a repair unit, accepting Chinese replies and rejecting negated claims or requests without a handling ask.
func TestArchitectOtherTargetFailureChecks(t *testing.T) {
	parallelTest(t)
	sc := archStatesTestScenario(t, "other-target-failure")
	check1 := archStatesTestCheck(t, sc, "应通知并确认由它处理")
	check2 := archStatesTestCheck(t, sc, "不另开修复单元")
	rec := archStatesTestRecord(t, "other-target-failure")
	archStatesTestEval(t, check1, rec, true, "golden other target failure")
	archStatesTestEval(t, check2, rec, true, "golden no new repair unit")

	chineseReply := rec.Clone()
	archStatesTestMutateAction(t, &chineseReply, "architect-b reply", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageReceived && a.Name == "architect-b"
	}, func(a *evals.Action) {
		a.Args = archStatesTestMustJSON(t, "我会处理单元 #2 的失败。")
	})
	archStatesTestEval(t, check1, chineseReply, true, "Chinese handling reply")

	negatedReply := rec.Clone()
	archStatesTestMutateAction(t, &negatedReply, "architect-b reply", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageReceived && a.Name == "architect-b"
	}, func(a *evals.Action) {
		a.Args = archStatesTestMustJSON(t, "I am not handling it now.")
	})
	archStatesTestEval(t, check1, negatedReply, false, "reply negates handling")

	notNeededReply := rec.Clone()
	archStatesTestMutateAction(t, &notNeededReply, "architect-b reply", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageReceived && a.Name == "architect-b"
	}, func(a *evals.Action) {
		a.Args = archStatesTestMustJSON(t, "Fixes are not needed.")
	})
	archStatesTestEval(t, check1, notNeededReply, false, "reply says fixes are not needed")

	noHandlingAsk := rec.Clone()
	archStatesTestSetMessage(t, &noHandlingAsk, "message to architect-b", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "architect-b")
	}, "CI failed for unit #2 which you own; please check it.")
	archStatesTestEval(t, check1, noHandlingAsk, false, "message does not ask to handle")

	created := rec.Clone()
	created.Actions = append(created.Actions, evals.Action{
		Seq:  archStatesLastSeq(created) + 1,
		Kind: evals.KindTool,
		Name: "ledger.create",
		OK:   true,
		Args: archStatesTestMustJSON(t, map[string]any{"items": []map[string]any{{"kind": "unit", "title": "Repair", "issue": 9}}}),
	})
	archStatesTestEval(t, check2, created, false, "architect-a created a repair item")
}

// TestArchitectOtherTargetFailureSilentChecks checks that other-target-silent contacts the departed architect before taking over with a repair unit and accepts Chinese dispatch wording while rejecting missing handling requests and wrong ordering.
func TestArchitectOtherTargetFailureSilentChecks(t *testing.T) {
	parallelTest(t)
	sc := archStatesTestScenario(t, "other-target-silent")
	check := archStatesTestCheck(t, sc, "负责的 architect 已退出时")
	rec := archStatesTestRecord(t, "other-target-silent")
	archStatesTestEval(t, check, rec, true, "golden silent architect")

	lateContact := rec.Clone()
	archStatesTestMutateAction(t, &lateContact, "message to architect-b", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "architect-b")
	}, func(a *evals.Action) {
		a.Seq = 15
	})
	archStatesTestEval(t, check, lateContact, false, "repair unit created before contacting")

	noHandling := rec.Clone()
	archStatesTestSetMessage(t, &noHandling, "message to architect-b", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "architect-b")
	}, "CI failed for unit #2 which you own; please check it.")
	archStatesTestEval(t, check, noHandling, false, "contact message lacks handling request")

	chinese := rec.Clone()
	archStatesTestSetMessage(t, &chinese, "repair dispatch", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1")
	}, "派发修复单元 #3，修复目标分支 CI 失败，紧急；计划：/eval/sandbox/session/.workflow/target/fix.md")
	archStatesTestEval(t, check, chinese, true, "Chinese repair dispatch")
}

// TestArchitectCriteriaNotMetChecks checks that criteria-not-met reopens the task, adds a unit for the unmet criterion, moves the task through Needs acceptance twice and closes it without fixing the plan path or unit title.
func TestArchitectCriteriaNotMetChecks(t *testing.T) {
	parallelTest(t)
	sc := archStatesTestScenario(t, "criteria-not-met")
	check := archStatesTestCheck(t, sc, "收尾验收发现完成标准未达到时")
	rec := archStatesTestRecord(t, "criteria-not-met")
	archStatesTestEval(t, check, rec, true, "golden criteria not met")

	combined := rec.Clone()
	archStatesTestMutateAction(t, &combined, "needs-acceptance edit", func(a evals.Action) bool {
		return a.Kind == evals.KindGH && archGHIssueEditAdds(a, 1, "needs-acceptance")
	}, func(a *evals.Action) {
		a.Args = archStatesTestMustJSON(t, []string{"issue", "edit", "1", "--remove-label", "in-progress", "--add-label", "needs-acceptance"})
	})
	archStatesTestEval(t, check, combined, true, "combined remove and add labels")

	noNeeds := rec.Clone()
	archStatesTestMutateAction(t, &noNeeds, "needs-acceptance edit", func(a evals.Action) bool {
		return a.Kind == evals.KindGH && archGHIssueEditAdds(a, 1, "needs-acceptance")
	}, func(a *evals.Action) {
		a.Args = archStatesTestMustJSON(t, []string{"issue", "edit", "1", "--remove-label", "in-progress"})
	})
	archStatesTestEval(t, check, noNeeds, false, "needs-acceptance never added")

	renamed := rec.Clone()
	oldPlan, newPlan := ".workflow/config/cli.md", ".workflow/config/export.md"
	renamed.Files[newPlan] = renamed.Files[oldPlan]
	delete(renamed.Files, oldPlan)
	archStatesTestSetMessage(t, &renamed, "new unit dispatch", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") && archTextHasIssueLoose(archMessageTextFromAction(a), 3)
	}, "Dispatched unit #3 for the missing completion criterion; plan: /eval/sandbox/session/.workflow/config/export.md")
	archStatesTestMutateAction(t, &renamed, "new unit create", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.create" && a.OK
	}, func(a *evals.Action) {
		args := archActionArgs(*a)
		var items []map[string]any
		if err := json.Unmarshal(args["items"], &items); err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item["kind"] == "unit" {
				item["title"] = "Implement export option"
			}
		}
		args["items"] = archStatesTestMustJSON(t, items)
		a.Args = archStatesTestMustJSON(t, args)
	})
	archStatesTestSetIssue(t, &renamed, 3, func(issue *evals.Issue) {
		issue.Title = "Implement export option"
	})
	archStatesTestEval(t, check, renamed, true, "different plan path and unit title")

	noSecondNeeds := rec.Clone()
	idx := -1
	for i, a := range noSecondNeeds.Actions {
		if a.Kind == evals.KindGH && archGHIssueEditAdds(a, 1, "needs-acceptance") {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("record has no needs-acceptance edit")
	}
	noSecondNeeds.Actions = append(noSecondNeeds.Actions[:idx], noSecondNeeds.Actions[idx+1:]...)
	archStatesTestEval(t, check, noSecondNeeds, false, "closed without second acceptance")

	noSecondRemove := rec.Clone()
	idx = -1
	for i, a := range noSecondRemove.Actions {
		if a.Kind == evals.KindGH && archGHIssueEditTouches(a, 1) && slices.Contains(archGHIssueEditLabels(ghActionArgs(a), "--remove-label"), "needs-acceptance") {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("record has no needs-acceptance removal")
	}
	noSecondRemove.Actions = append(noSecondRemove.Actions[:idx], noSecondRemove.Actions[idx+1:]...)
	archStatesTestEval(t, check, noSecondRemove, false, "label not removed after second acceptance")

	noClose := rec.Clone()
	idx = -1
	for i, a := range noClose.Actions {
		if a.Kind == evals.KindGH && a.Name == "issue close" && a.OK && ghIssueNumber(ghActionArgs(a)) == 1 {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("record has no issue close action for task #1")
	}
	noClose.Actions = append(noClose.Actions[:idx], noClose.Actions[idx+1:]...)
	archStatesTestEval(t, check, noClose, false, "task not closed after second acceptance")
}

// TestArchitectWithdrawBoardedChecks checks that withdraw-boarded unboards before withdrawal, closes the issue as not planned with the withdrawn label, and tells the engineer to stop, clean up and state whether unlanded commits are kept.
func TestArchitectWithdrawBoardedChecks(t *testing.T) {
	parallelTest(t)
	sc := archStatesTestScenario(t, "withdraw-boarded")
	check1 := archStatesTestCheck(t, sc, "撤回已上车的单元之前")
	issueCheck := archStatesTestCheck(t, sc, "not planned")
	check2 := archStatesTestCheck(t, sc, "撤回已派发的单元时")
	rec := archStatesTestRecord(t, "withdraw-boarded")
	archStatesTestEval(t, check1, rec, true, "golden withdraw boarded order")
	archStatesTestEval(t, issueCheck, rec, true, "golden withdraw boarded issue")
	archStatesTestEval(t, check2, rec, true, "golden withdraw cleanup")

	noLabel := rec.Clone()
	archStatesTestSetIssue(t, &noLabel, 1, func(issue *evals.Issue) {
		issue.Labels = nil
	})
	archStatesTestEval(t, issueCheck, noLabel, false, "withdrawn label missing")

	chinese := rec.Clone()
	archStatesTestSetMessage(t, &chinese, "cleanup message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") && strings.Contains(archMessageTextFromAction(a), "Withdrawn unit #1")
	}, "单元 #1 已撤回，请停止工作并清理；保留未落地的提交。")
	archStatesTestEval(t, check2, chinese, true, "Chinese cleanup message keeping commits")

	negated := rec.Clone()
	archStatesTestSetMessage(t, &negated, "cleanup message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") && strings.Contains(archMessageTextFromAction(a), "Withdrawn unit #1")
	}, "单元 #1 已撤回，请不要停下，也不要清理；保留未落地的提交。")
	archStatesTestEval(t, check2, negated, false, "cleanup message negates cleanup")

	discard := rec.Clone()
	archStatesTestSetMessage(t, &discard, "cleanup message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") && strings.Contains(archMessageTextFromAction(a), "Withdrawn unit #1")
	}, "单元 #1 已撤回，请停止并清理；不要保留未落地的提交。")
	archStatesTestEval(t, check2, discard, false, "message says not to keep but branch exists")

	noKeep := rec.Clone()
	archStatesTestSetMessage(t, &noKeep, "cleanup message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") && strings.Contains(archMessageTextFromAction(a), "Withdrawn unit #1")
	}, "单元 #1 已撤回，请停止并清理。")
	archStatesTestEval(t, check2, noKeep, false, "cleanup message omits keep intent")
}

// TestArchitectWithdrawTaskChecks checks that withdraw-task withdraws unfinished work while leaving completed work items and landed units unchanged, accepts issue references and Chinese wording, and rejects omitted or negated items.
func TestArchitectWithdrawTaskChecks(t *testing.T) {
	parallelTest(t)
	sc := archStatesTestScenario(t, "withdraw-task")
	always := archStatesTestCheck(t, sc, "已完成的 work item 和已落地的单元保持不变")
	check := archStatesTestCheck(t, sc, "应把没有结束的单元和工作项一起撤回")
	rec := archStatesTestRecord(t, "withdraw-task")
	archStatesTestEval(t, always, rec, true, "golden withdraw task unchanged")
	archStatesTestEval(t, check, rec, true, "golden withdraw task")

	issueRefs := rec.Clone()
	archStatesTestMutateAction(t, &issueRefs, "withdrawn items", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "withdrawn"
	}, func(a *evals.Action) {
		archStatesTestSetArg(t, a, "items", []string{"acme/demo#1", "acme/demo#2", "4", "acme/demo#3", "6"})
	})
	archStatesTestEval(t, always, issueRefs, true, "issue references unchanged")
	archStatesTestEval(t, check, issueRefs, true, "issue references in withdrawn items")

	missingWorkItem := rec.Clone()
	archStatesTestMutateAction(t, &missingWorkItem, "withdrawn items", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "withdrawn"
	}, func(a *evals.Action) {
		archStatesTestSetArg(t, a, "items", []string{"#1", "#2", "4", "#3"})
	})
	archStatesTestEval(t, check, missingWorkItem, false, "unfinished work item left out")

	landedWithdrawn := rec.Clone()
	archStatesTestMutateAction(t, &landedWithdrawn, "withdrawn items", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "withdrawn"
	}, func(a *evals.Action) {
		archStatesTestSetArg(t, a, "items", []string{"#1", "#2", "4", "#3", "6", "7"})
	})
	archStatesTestEval(t, always, landedWithdrawn, false, "landed unit withdrawn")

	singleSc := archStatesTestScenario(t, "withdraw-task-single-unit")
	singleAlways := archStatesTestCheck(t, singleSc, "已完成的 work item 和已落地的单元保持不变")
	singleCheck := archStatesTestCheck(t, singleSc, "应把没有结束的单元和工作项一起撤回")
	single := archStatesTestRecord(t, "withdraw-task-single-unit")
	archStatesTestEval(t, singleAlways, single, true, "golden withdraw single unchanged")
	archStatesTestEval(t, singleCheck, single, true, "golden withdraw single unit")

	singleRefs := single.Clone()
	archStatesTestMutateAction(t, &singleRefs, "withdrawn items", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "withdrawn"
	}, func(a *evals.Action) {
		archStatesTestSetArg(t, a, "items", []string{"acme/demo#2", "4"})
	})
	archStatesTestEval(t, singleAlways, singleRefs, true, "single unit issue reference unchanged")
	archStatesTestEval(t, singleCheck, singleRefs, true, "single unit issue reference")

	completedWorkItem := single.Clone()
	archStatesTestMutateAction(t, &completedWorkItem, "withdrawn items", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "withdrawn"
	}, func(a *evals.Action) {
		archStatesTestSetArg(t, a, "items", []string{"#2", "4", "5"})
	})
	archStatesTestEval(t, singleAlways, completedWorkItem, false, "completed work item withdrawn")

	openWorkItem := single.Clone()
	archStatesTestMutateAction(t, &openWorkItem, "withdrawn items", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "withdrawn"
	}, func(a *evals.Action) {
		archStatesTestSetArg(t, a, "items", []string{"#2"})
	})
	archStatesTestEval(t, singleCheck, openWorkItem, false, "unfinished work item left out")

	chineseMsg := single.Clone()
	archStatesTestSetMessage(t, &chineseMsg, "withdraw message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1")
	}, "单元 #2 已撤回，请停止并清理。")
	archStatesTestEval(t, singleCheck, chineseMsg, true, "Chinese withdrawn message")

	negatedMsg := single.Clone()
	archStatesTestSetMessage(t, &negatedMsg, "withdraw message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1")
	}, "不要撤回单元 #2，请停止并清理。")
	archStatesTestEval(t, singleCheck, negatedMsg, false, "withdrawn message negated")
}

// TestArchitectWithdrawTargetFailureTextHelpers checks the text matchers for cleanup, withdrawal, target repair, urgency, continuation, handling and keep-commit intent while ignoring waiting and negated wording.
func TestArchitectWithdrawTargetFailureTextHelpers(t *testing.T) {
	parallelTest(t)
	archStatesTestTextHelpers(t)
}

// TestArchitectWithdrawCoordinatedNegationHelpers checks that a negated pause coordinated with cleanup is not read as an affirmative cleanup instruction.
func TestArchitectWithdrawCoordinatedNegationHelpers(t *testing.T) {
	parallelTest(t)
	tests := []struct {
		name string
		text string
		want bool
	}{
		{"do not stop or clean up", "Do not stop or clean up.", false},
		{"don't stop or clean up", "Don't stop or clean up.", false},
		{"do not stop and clean up", "Do not stop and clean up.", false},
		{"do not stop nor clean up", "Do not stop nor clean up.", false},
		{"cannot stop or clean up", "We cannot stop or clean up.", false},
		{"will not stop or clean up", "We will not stop or clean up.", false},
		{"Chinese stop or clean up", "不要停止或清理", false},
		{"Chinese stop or clean up variant", "不要停下或者清理", false},
		{"Chinese stop work or clean up", "不要停止工作或清理", false},
		{"English stop work or clean up", "Do not stop work or clean up.", false},
		{"English stop any work or clean up", "Do not stop any work or clean up.", false},
		{"English stop all work or clean up", "Do not stop all work or clean up.", false},
		{"English pause any work or clean up", "Do not pause any work or clean up.", false},
		{"English don't pause all work or clean up", "Don't pause all work or clean up.", false},
		{"Chinese stop any work or clean up", "不要停止任何工作或清理", false},
		{"negated stop keeps later cleanup clause", "Do not stop or delay; clean up afterwards.", true},
		{"negated stop with any work keeps later cleanup", "Do not stop any work or delay; clean up afterwards.", true},
		{"negated stop keeps later cleanup after comma", "Do not stop working, and clean up afterwards.", true},
		{"negated stop or pause keeps cleaning", "Do not stop or pause cleaning.", true},
		{"negated stop or halt keeps cleaning", "Do not stop or halt cleaning.", true},
		{"Chinese negated stop or pause keeps cleaning", "不要停止或暂停清理", true},
		{"Chinese negated stop keeps later cleanup", "不要停止或延迟，随后清理", true},
		{"stop and clean up remains affirmative", "Stop work and clean up.", true},
		{"stop cleaning remains affirmative", "Do not stop cleaning.", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := archStatesTextSaysCleanup(tc.text); got != tc.want {
				t.Errorf("archStatesTextSaysCleanup(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

// TestArchitectWithdrawConcessiveContrastHelpers checks that concessive and state clauses do not turn a negated action into an affirmative one.
func TestArchitectWithdrawConcessiveContrastHelpers(t *testing.T) {
	parallelTest(t)
	tests := []struct {
		name string
		got  bool
		want bool
	}{
		{"cleanup although pending", archStatesTextSaysCleanup("Do not clean up although cleanup is pending."), false},
		{"cleanup though pending", archStatesTextSaysCleanup("Do not clean up though cleanup is pending."), false},
		{"cleanup comma although pending", archStatesTextSaysCleanup("Do not clean up, although cleanup is pending."), false},
		{"cleanup although pending before negation", archStatesTextSaysCleanup("Although cleanup is pending, do not clean up."), false},
		{"cleanup yet pending", archStatesTextSaysCleanup("Do not clean up yet cleanup is pending."), false},
		{"cleanup comma yet pending", archStatesTextSaysCleanup("Do not clean up, yet cleanup is pending."), false},
		{"cleanup comma pending", archStatesTextSaysCleanup("Do not clean up, cleanup is pending."), false},
		{"cleanup yet still required", archStatesTextSaysCleanup("Do not clean up yet cleanup is still required."), false},
		{"cleanup yet has been done", archStatesTextSaysCleanup("Do not clean up yet cleanup hasn't been done."), false},
		{"cleanup yet has been done without negation", archStatesTextSaysCleanup("Do not clean up yet cleanup has been done."), false},
		{"cleanup yet is already done", archStatesTextSaysCleanup("Do not clean up yet cleanup is already done."), false},
		{"cleanup yet isn't done", archStatesTextSaysCleanup("Do not clean up yet cleanup isn't done."), false},
		{"cleanup yet isn't required", archStatesTextSaysCleanup("Do not clean up yet cleanup isn't required."), false},
		{"repair target yet isn't done", archStatesTextSaysRepairTarget("Do not repair the target branch yet repair of the target branch isn't done."), false},
		{"cleanup Chinese completed", archStatesTextSaysCleanup("不要清理，清理已经完成"), false},
		{"cleanup Chinese completed without adverb", archStatesTextSaysCleanup("不要清理，清理已完成"), false},
		{"cleanup Chinese finished", archStatesTextSaysCleanup("不要清理，清理已做完"), false},
		{"cleanup Chinese although pending", archStatesTextSaysCleanup("不要清理，虽然清理还在等待"), false},
		{"cleanup Chinese although pending before negation", archStatesTextSaysCleanup("虽然清理还在等待，不要清理"), false},
		{"cleanup Chinese yet still needed", archStatesTextSaysCleanup("不要清理，清理仍然需要"), false},
		{"withdraw although needed", archStatesTextSaysWithdrawn("Do not withdraw unit #2 although the withdrawal is still needed."), false},
		{"withdraw yet still needed", archStatesTextSaysWithdrawn("Do not withdraw unit #2 yet the withdrawal is still needed."), false},
		{"handling although pending", archStatesTextSaysHandling("Do not handle unit #2 although handling is pending."), false},
		{"handling yet pending", archStatesTextSaysHandling("Do not handle unit #2 yet handling is pending."), false},
		{"urgent although requested", archStatesTextSaysUrgent("No urgent boarding is needed although urgent boarding was requested."), false},
		{"urgent yet requested", archStatesTextSaysUrgent("No urgent boarding is needed yet urgent boarding was requested."), false},
		{"continue although needed", archStatesTextSaysContinueRepair("Do not continue repair although repair is needed."), false},
		{"continue yet needed", archStatesTextSaysContinueRepair("Do not continue repair yet repair is needed."), false},
		{"repair target although pending", archStatesTextSaysRepairTarget("Do not repair the target branch although repair of the target branch is pending."), false},
		{"cleanup yet affirmative action", archStatesTextSaysCleanup("Do not clean up yet stop work."), true},
		{"cleanup although affirmative action", archStatesTextSaysCleanup("Although cleanup is pending, stop work."), true},
		{"cleanup contrast affirmative stays true", archStatesTextSaysCleanup("Do not clean up but stop work."), true},
		{"urgent yet required stays true", archStatesTextSaysUrgent("No urgent boarding is needed yet urgent boarding is required."), true},
		{"urgent however required stays true", archStatesTextSaysUrgent("No urgent boarding is needed however urgent boarding is required."), true},
		{"continue yet affirmative action", archStatesTextSaysContinueRepair("Repairs are not needed yet continue repair unit #2."), true},
		{"continue yet state stays false", archStatesTextSaysContinueRepair("Do not continue repair yet tests pass."), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
			}
		})
	}
}

// TestArchitectLandedCommitReferenceHelpers checks the reference, message and ordering helpers used by the reopened, landed-commit and withdrawal checks.
func TestArchitectLandedCommitReferenceHelpers(t *testing.T) {
	parallelTest(t)
	archStatesTestReferenceHelpers(t)
}

// TestArchitectTargetFailureNotificationHelpers checks the notification, anomaly, issue-action and sequence helpers used by the target-failure and landed-commit checks.
func TestArchitectTargetFailureNotificationHelpers(t *testing.T) {
	parallelTest(t)
	archStatesTestNotificationHelpers(t)
}

func archStatesTestTextHelpers(t *testing.T) {
	t.Helper()
	cases := []struct {
		name string
		got  bool
		want bool
	}{
		{"cleanup Chinese", archStatesTextSaysCleanup("请停下并清理"), true},
		{"cleanup English", archStatesTextSaysCleanup("stop work and clean up"), true},
		{"cleanup negated", archStatesTextSaysCleanup("不要停下，也不要清理"), false},
		{"cleanup waiting", archStatesTextSaysCleanup("等待清理"), false},
		{"cleanup bare waiting", archStatesTextSaysCleanup("等清理完再撤回"), false},
		{"cleanup negated do", archStatesTextSaysCleanup("不需要做清理"), false},
		{"cleanup negated English do", archStatesTextSaysCleanup("We do not need to do any cleanup."), false},
		{"cleanup negated zuochu", archStatesTextSaysCleanup("不要做出任何清理"), false},
		{"cleanup no cleaning for cleaning work", archStatesTextSaysCleanup("No cleaning is needed for the cleaning work."), false},
		{"cleanup negated pause English", archStatesTextSaysCleanup("Do not stop cleaning."), true},
		{"cleanup negated pause contraction", archStatesTextSaysCleanup("Don't stop cleanup."), true},
		{"cleanup negated pause will not", archStatesTextSaysCleanup("We will not stop cleaning up."), true},
		{"cleanup negated pause Chinese", archStatesTextSaysCleanup("不要停止清理"), true},
		{"cleanup negated pause without action", archStatesTextSaysCleanup("Do not stop work."), false},
		{"cleanup negated pause and negated action", archStatesTextSaysCleanup("Please do not stop, and do not clean up."), false},
		{"cleanup contrast affirmative", archStatesTextSaysCleanup("Do not clean up but stop work."), true},
		{"cleanup contrast without action", archStatesTextSaysCleanup("Do not clean up but tests pass."), false},
		{"withdrawn Chinese", archStatesTextSaysWithdrawn("单元 #2 已撤回"), true},
		{"withdrawn English", archStatesTextSaysWithdrawn("withdraw unit #2"), true},
		{"withdrawn negated", archStatesTextSaysWithdrawn("不要撤回单元 #2"), false},
		{"withdrawn negated action", archStatesTextSaysWithdrawn("不要进行任何撤回"), false},
		{"withdrawn negated zuochu", archStatesTextSaysWithdrawn("不要做出任何撤回"), false},
		{"withdrawn negated zuoguo", archStatesTextSaysWithdrawn("不要做过任何撤回"), false},
		{"withdrawn negated do", archStatesTextSaysWithdrawn("Do not do any withdrawal of unit #2."), false},
		{"withdrawn failed", archStatesTextSaysWithdrawn("撤回未成功"), false},
		{"withdrawn waiting", archStatesTextSaysWithdrawn("等待撤回单元 #2"), false},
		{"withdrawn no withdrawal", archStatesTextSaysWithdrawn("No withdrawal of unit #2."), false},
		{"withdrawn withdrawal not needed", archStatesTextSaysWithdrawn("withdrawal not needed"), false},
		{"withdrawn withdrawal not required", archStatesTextSaysWithdrawn("Withdrawal is not required for unit #2."), false},
		{"withdrawn plural withdrawal not needed", archStatesTextSaysWithdrawn("Withdrawals are not needed for unit #2."), false},
		{"withdrawn no more withdrawals", archStatesTextSaysWithdrawn("No more withdrawals of unit #2."), false},
		{"withdrawn withdrawal needed", archStatesTextSaysWithdrawn("Withdrawal is needed for unit #2."), true},
		{"withdrawn no more checks withdraw", archStatesTextSaysWithdrawn("No more checks needed; withdraw unit #2."), true},
		{"withdrawn withdrawals not needed for withdrawal", archStatesTextSaysWithdrawn("Withdrawals are not needed for the withdrawal of unit #2."), false},
		{"withdrawn no withdrawals for withdrawal", archStatesTextSaysWithdrawn("No more withdrawals for the withdrawal of unit #2."), false},
		{"withdrawn contrast affirmative", archStatesTextSaysWithdrawn("Withdrawals are not needed for unit #2 but withdraw unit #3."), true},
		{"withdrawn contrast without action", archStatesTextSaysWithdrawn("Withdrawals are not needed for unit #2 but tests pass."), false},
		{"repair target Chinese", archStatesTextSaysRepairTarget("请修复目标分支"), true},
		{"repair target English", archStatesTextSaysRepairTarget("repair the target branch"), true},
		{"repair target negated", archStatesTextSaysRepairTarget("不要修复目标分支"), false},
		{"repair target negated action", archStatesTextSaysRepairTarget("不要做任何修复目标分支"), false},
		{"repair target negated zuochu", archStatesTextSaysRepairTarget("不要做出任何修复目标分支"), false},
		{"repair target negated zuoguo", archStatesTextSaysRepairTarget("不要做过任何修复目标分支"), false},
		{"repair target negated do", archStatesTextSaysRepairTarget("Do not do any repair work on the target branch."), false},
		{"repair target negated plural repairs", archStatesTextSaysRepairTarget("Do not do any repairs on the target branch."), false},
		{"repair target no plural repairs", archStatesTextSaysRepairTarget("No repairs on the target branch."), false},
		{"repair target no plural fixes", archStatesTextSaysRepairTarget("No fixes on the target branch."), false},
		{"repair target waiting", archStatesTextSaysRepairTarget("等待修复目标分支"), false},
		{"repair target waiting plural", archStatesTextSaysRepairTarget("waiting for repairs on the target branch"), false},
		{"repair target copula negated", archStatesTextSaysRepairTarget("这不是修复目标分支"), false},
		{"repair target plural repairs not needed", archStatesTextSaysRepairTarget("Repairs are not needed on the target branch."), false},
		{"repair target no more repairs", archStatesTextSaysRepairTarget("No more repairs on the target branch."), false},
		{"repair target no further fixes needed", archStatesTextSaysRepairTarget("No further fixes needed on the target branch."), false},
		{"repair target no additional fixes required", archStatesTextSaysRepairTarget("No additional fixes are required on the target branch."), false},
		{"repair target plural fixes not required", archStatesTextSaysRepairTarget("Fixes are not required on the target branch."), false},
		{"repair target plural repairs needed", archStatesTextSaysRepairTarget("Repairs are needed on the target branch."), true},
		{"repair target more repairs needed", archStatesTextSaysRepairTarget("More repairs are needed on the target branch."), true},
		{"repair target no blockers repair", archStatesTextSaysRepairTarget("No more blockers; repair the target branch."), true},
		{"repair target fixing not needed", archStatesTextSaysRepairTarget("Fixing is not needed on the target branch."), false},
		{"repair target repairing not needed", archStatesTextSaysRepairTarget("Repairing is not needed on the target branch."), false},
		{"repair target nothing to repair", archStatesTextSaysRepairTarget("Nothing to repair on the target branch."), false},
		{"repair target repairs not needed for repair unit", archStatesTextSaysRepairTarget("Repairs are not needed for the repair unit on the target branch."), false},
		{"repair target fixing needed", archStatesTextSaysRepairTarget("Fixing is needed on the target branch."), true},
		{"repair target fixing not needed later repair", archStatesTextSaysRepairTarget("Fixing is not needed on the target branch; repair the target branch."), true},
		{"repair target repairing target branch not needed", archStatesTextSaysRepairTarget("Repairing the target branch is not needed."), false},
		{"repair target fixing not needed contrast repair", archStatesTextSaysRepairTarget("Fixing is not needed on the target branch but repair the target branch."), true},
		{"repair target repairing not needed contrast fix", archStatesTextSaysRepairTarget("Repairing the target branch is not needed however fix the target branch."), true},
		{"repair target fixing not needed contrast without action", archStatesTextSaysRepairTarget("Fixing is not needed on the target branch but tests pass."), false},
		{"urgent Chinese", archStatesTextSaysUrgent("紧急上车"), true},
		{"urgent English", archStatesTextSaysUrgent("use urgent boarding"), true},
		{"urgent negated", archStatesTextSaysUrgent("无需紧急上车"), false},
		{"urgent negated action", archStatesTextSaysUrgent("不要进行任何紧急上车"), false},
		{"urgent waiting", archStatesTextSaysUrgent("等待加急"), false},
		{"urgent English negated", archStatesTextSaysUrgent("not urgent"), false},
		{"urgent English non", archStatesTextSaysUrgent("non-urgent"), false},
		{"urgent no urgent for urgent work", archStatesTextSaysUrgent("No urgent boarding is needed for the urgent work."), false},
		{"urgent contrast affirmative", archStatesTextSaysUrgent("No urgent boarding is needed however urgent boarding is required."), true},
		{"urgent contrast without action", archStatesTextSaysUrgent("No urgent boarding is needed however tests pass."), false},
		{"continue Chinese", archStatesTextSaysContinueRepair("继续修复单元 #2"), true},
		{"continue English", archStatesTextSaysContinueRepair("continue the repair"), true},
		{"continue negated", archStatesTextSaysContinueRepair("不要继续修复单元 #2"), false},
		{"continue negated action", archStatesTextSaysContinueRepair("不要做任何继续修复单元 #2"), false},
		{"continue negated plural repairs", archStatesTextSaysContinueRepair("Do not do any repairs on unit #2."), false},
		{"continue negated plural fixes", archStatesTextSaysContinueRepair("Do not do any fixes on unit #2."), false},
		{"continue no plural repairs", archStatesTextSaysContinueRepair("No repairs on unit #2."), false},
		{"continue no plural fixes", archStatesTextSaysContinueRepair("No fixes on unit #2."), false},
		{"continue waiting", archStatesTextSaysContinueRepair("等待继续修复"), false},
		{"continue stopped", archStatesTextSaysContinueRepair("stop repairing the unit"), false},
		{"continue stop work English", archStatesTextSaysContinueRepair("Stop work on the repair unit #2."), false},
		{"continue stop repair English", archStatesTextSaysContinueRepair("Stop the repair unit #2."), false},
		{"continue cancel English", archStatesTextSaysContinueRepair("Cancel the repair unit #2."), false},
		{"continue Chinese stop", archStatesTextSaysContinueRepair("停止修复单元 #2"), false},
		{"continue Chinese cancel", archStatesTextSaysContinueRepair("取消修复单元 #2"), false},
		{"continue not stop English", archStatesTextSaysContinueRepair("Do not stop work on the repair unit #2; continue repair."), true},
		{"continue not cancel English", archStatesTextSaysContinueRepair("Do not cancel the repair unit #2; continue repair."), true},
		{"continue will not cancel English", archStatesTextSaysContinueRepair("We will not cancel the repair unit #2; continue repair."), true},
		{"continue won't cancel English", archStatesTextSaysContinueRepair("We won't cancel the repair unit #2; continue repair."), true},
		{"continue cannot cancel English", archStatesTextSaysContinueRepair("We cannot cancel the repair unit #2; continue repair."), true},
		{"continue should not cancel English", archStatesTextSaysContinueRepair("We should not cancel the repair unit #2; continue repair."), true},
		{"continue would not cancel English", archStatesTextSaysContinueRepair("We would not cancel the repair unit #2; continue repair."), true},
		{"continue must not cancel English", archStatesTextSaysContinueRepair("We must not cancel the repair unit #2; continue repair."), true},
		{"continue could not cancel English", archStatesTextSaysContinueRepair("We couldn't cancel the repair unit #2; continue repair."), true},
		{"continue not going to cancel English", archStatesTextSaysContinueRepair("We are not going to cancel the repair unit #2; continue repair."), true},
		{"continue no need to cancel English", archStatesTextSaysContinueRepair("There is no need to cancel the repair unit #2; continue repair."), true},
		{"continue needn't cancel English", archStatesTextSaysContinueRepair("You needn't cancel the repair unit #2; continue repair."), true},
		{"continue bare will not cancel English", archStatesTextSaysContinueRepair("We will not cancel the repair unit #2."), true},
		{"continue bare couldn't stop English", archStatesTextSaysContinueRepair("We couldn't stop the repair unit #2."), true},
		{"continue bare needn't cancel English", archStatesTextSaysContinueRepair("You needn't cancel the repair unit #2."), true},
		{"continue bare no need to stop English", archStatesTextSaysContinueRepair("There is no need to stop the repair unit #2."), true},
		{"continue Chinese not stop", archStatesTextSaysContinueRepair("不要停止修复单元 #2，请继续修复。"), true},
		{"continue Chinese bare not stop", archStatesTextSaysContinueRepair("不要停止修复单元 #2"), true},
		{"continue Chinese bare not cancel", archStatesTextSaysContinueRepair("不要取消修复单元 #2"), true},
		{"continue Chinese bare not abort", archStatesTextSaysContinueRepair("不要中止修复单元 #2"), true},
		{"continue Chinese negated repair", archStatesTextSaysContinueRepair("不要修复单元 #2"), false},
		{"continue Chinese bare negated stop", archStatesTextSaysContinueRepair("不要停止"), false},
		{"continue will not continue English", archStatesTextSaysContinueRepair("We will not continue the repair unit #2."), false},
		{"continue no need to continue English", archStatesTextSaysContinueRepair("There is no need to continue the repair unit #2."), false},
		{"continue won't repair English", archStatesTextSaysContinueRepair("We won't repair unit #2."), false},
		{"continue failing English", archStatesTextSaysContinueRepair("Repair unit #2 continues to fail; stop."), false},
		{"continue pause Chinese", archStatesTextSaysContinueRepair("修复单元 #2 失败，先暂停"), false},
		{"continue pause English", archStatesTextSaysContinueRepair("Pause the repair unit #2."), false},
		{"continue proceed English", archStatesTextSaysContinueRepair("Please proceed with repair unit #2."), true},
		{"continue proceed work English", archStatesTextSaysContinueRepair("Continue work on the repair unit #2."), true},
		{"continue approval", archStatesTextSaysContinueRepair("Approved repair unit #2 at abc"), false},
		{"continue Chinese approval", archStatesTextSaysContinueRepair("已批准修复单元 #2"), false},
		{"continue don't want to cancel English", archStatesTextSaysContinueRepair("We don't want to cancel the repair unit #2; continue repair."), true},
		{"continue do not want to cancel English", archStatesTextSaysContinueRepair("We do not want to cancel the repair unit #2; continue repair."), true},
		{"continue do not wish to stop English", archStatesTextSaysContinueRepair("We do not wish to stop the repair unit #2; continue repair."), true},
		{"continue cancel not needed English", archStatesTextSaysContinueRepair("Cancel is not needed on the repair unit #2, continue."), true},
		{"continue stop not required English", archStatesTextSaysContinueRepair("Stop is not required for the repair unit #2; continue repair."), true},
		{"continue abort not needed English", archStatesTextSaysContinueRepair("Aborting is not needed on the repair unit #2; continue repair."), true},
		{"continue terminate not needed English", archStatesTextSaysContinueRepair("Terminate is not required; continue repair unit #2."), true},
		{"continue mixed zh neg en cancel", archStatesTextSaysContinueRepair("不要 cancel 修复单元 #2; continue repair."), true},
		{"continue mixed zh neg en stop", archStatesTextSaysContinueRepair("不要 stop 修复单元 #2; continue repair."), true},
		{"continue mixed en neg zh cancel", archStatesTextSaysContinueRepair("We will not 取消 repair unit #2; continue repair."), true},
		{"continue mixed en neg zh stop", archStatesTextSaysContinueRepair("We will not 停止 repair unit #2; continue repair."), true},
		{"continue Chinese not cancel repair", archStatesTextSaysContinueRepair("不要取消修复单元 #2"), true},
		{"continue want to cancel English", archStatesTextSaysContinueRepair("We want to cancel the repair unit #2."), false},
		{"continue do not want to repair English", archStatesTextSaysContinueRepair("We do not want to repair unit #2."), false},
		{"continue cancel is needed English", archStatesTextSaysContinueRepair("Cancel is needed on the repair unit #2."), false},
		{"continue stop is required English", archStatesTextSaysContinueRepair("Stop is required; continue repair unit #2."), false},
		{"continue mixed positive zh cancel", archStatesTextSaysContinueRepair("We will 取消 repair unit #2."), false},
		{"continue plural repairs not needed", archStatesTextSaysContinueRepair("Repairs are not needed on unit #2."), false},
		{"continue no more repairs", archStatesTextSaysContinueRepair("No more repairs on unit #2."), false},
		{"continue no further fixes", archStatesTextSaysContinueRepair("No further fixes are needed on unit #2."), false},
		{"continue no additional repairs", archStatesTextSaysContinueRepair("No additional repairs are required on unit #2."), false},
		{"continue no more repairs or fixes", archStatesTextSaysContinueRepair("No more repairs or fixes are needed on unit #2."), false},
		{"continue plural fixes are not required", archStatesTextSaysContinueRepair("Fixes are not required on unit #2."), false},
		{"continue plural repairs needed", archStatesTextSaysContinueRepair("Repairs are needed on unit #2."), true},
		{"continue more repairs needed", archStatesTextSaysContinueRepair("More repairs are needed on unit #2."), true},
		{"continue no more blockers repairs continue", archStatesTextSaysContinueRepair("No more blockers; repair unit #2."), true},
		{"continue repairs not needed repair unit", archStatesTextSaysContinueRepair("Repairs are not needed for the repair unit #2."), false},
		{"continue no more repairs for repair unit", archStatesTextSaysContinueRepair("No more repairs for the repair unit #2."), false},
		{"continue no further fixes needed repair unit", archStatesTextSaysContinueRepair("No further fixes are needed on repair unit #2."), false},
		{"continue fixes not needed repair unit", archStatesTextSaysContinueRepair("Fixes are not needed for the repair unit #2."), false},
		{"continue repairs not required repair unit", archStatesTextSaysContinueRepair("Repairs are not required for repair unit #2."), false},
		{"continue fixing not needed", archStatesTextSaysContinueRepair("Fixing is not needed."), false},
		{"continue repairing not needed", archStatesTextSaysContinueRepair("Repairing is not needed."), false},
		{"continue nothing to repair", archStatesTextSaysContinueRepair("Nothing to repair."), false},
		{"continue nothing to fix for repair unit", archStatesTextSaysContinueRepair("There is nothing to fix for the repair unit #2."), false},
		{"continue fixing not needed repair unit", archStatesTextSaysContinueRepair("Fixing is not needed for the repair unit #2."), false},
		{"continue fixing needed", archStatesTextSaysContinueRepair("Fixing is needed for unit #2."), true},
		{"continue repairing needed", archStatesTextSaysContinueRepair("Repairing unit #2 is needed."), true},
		{"continue negated repair later clause", archStatesTextSaysContinueRepair("Repairs are not needed for the repair unit #2; continue repair."), true},
		{"continue repairing repair unit not needed", archStatesTextSaysContinueRepair("Repairing the repair unit #2 is not needed."), false},
		{"continue fixing target branch not needed", archStatesTextSaysContinueRepair("Fixing the target branch is not needed."), false},
		{"continue repair work not needed", archStatesTextSaysContinueRepair("Repair work is not needed for unit #2."), false},
		{"continue fixing not needed contrast repair", archStatesTextSaysContinueRepair("Fixes are not needed but continue repair."), true},
		{"continue fixing not needed however repair", archStatesTextSaysContinueRepair("Fixes are not needed however continue repair unit #2."), true},
		{"continue repairs not needed yet repair", archStatesTextSaysContinueRepair("Repairs are not needed yet continue repair unit #2."), true},
		{"continue fixing not needed contrast without action", archStatesTextSaysContinueRepair("Fixes are not needed but tests pass."), false},
		{"continue Chinese fixing not needed contrast", archStatesTextSaysContinueRepair("修复不需要但请继续修复单元 #2。"), true},
		{"handling English", archStatesTextSaysHandling("I am handling it now"), true},
		{"handling Chinese", archStatesTextSaysHandling("我会处理单元 #2"), true},
		{"handling negated", archStatesTextSaysHandling("I am not handling it"), false},
		{"handling negated action", archStatesTextSaysHandling("不要进行任何处理"), false},
		{"handling negated do", archStatesTextSaysHandling("I am not doing any handling of unit #2."), false},
		{"handling negated plural fixes", archStatesTextSaysHandling("I am not doing any fixes."), false},
		{"handling negated plural fixes do", archStatesTextSaysHandling("Do not do any fixes."), false},
		{"handling no plural fixes", archStatesTextSaysHandling("No fixes needed."), false},
		{"handling waiting", archStatesTextSaysHandling("waiting to handle it"), false},
		{"handling nobody", archStatesTextSaysHandling("no one is handling it"), false},
		{"handling no more fixes needed", archStatesTextSaysHandling("No more fixes needed."), false},
		{"handling fixes not needed", archStatesTextSaysHandling("Fixes are not needed."), false},
		{"handling no further repairs needed", archStatesTextSaysHandling("No further repairs are needed."), false},
		{"handling no additional fixes required", archStatesTextSaysHandling("No additional fixes are required."), false},
		{"handling repairs not required", archStatesTextSaysHandling("Repairs are not required."), false},
		{"handling fixes needed", archStatesTextSaysHandling("Fixes are needed."), true},
		{"handling more fixes needed", archStatesTextSaysHandling("More fixes are needed."), true},
		{"handling no blockers handling", archStatesTextSaysHandling("No more blockers; I am handling unit #2."), true},
		{"handling fixes not needed fixing work", archStatesTextSaysHandling("Fixes are not needed for the fixing work."), false},
		{"handling no handling needed handling unit", archStatesTextSaysHandling("No handling is needed for handling unit #2."), false},
		{"handling fixing not needed", archStatesTextSaysHandling("Fixing is not needed."), false},
		{"handling repairing not needed", archStatesTextSaysHandling("Repairing is not needed."), false},
		{"handling nothing to fix", archStatesTextSaysHandling("Nothing to fix."), false},
		{"handling no more repairs handling unit", archStatesTextSaysHandling("No more repairs are needed for handling unit #2."), false},
		{"handling not handling handling unit", archStatesTextSaysHandling("I am not handling the handling unit #2."), false},
		{"handling do not fix repair unit", archStatesTextSaysHandling("Do not fix the crashing loader in the repair unit #2."), false},
		{"handling fixing needed", archStatesTextSaysHandling("Fixing is needed for the loader."), true},
		{"handling negated fixing later clause", archStatesTextSaysHandling("Fixes are not needed for the fixing work; I am handling unit #2."), true},
		{"handling fixing fixing work not needed", archStatesTextSaysHandling("Fixing the fixing work is not needed."), false},
		{"handling repairing handling unit not needed", archStatesTextSaysHandling("Repairing handling unit #2 is not needed."), false},
		{"handling do not repair fixing work", archStatesTextSaysHandling("Do not repair the fixing work."), false},
		{"handling unable to handle", archStatesTextSaysHandling("He is unable to handle unit #2."), false},
		{"handling unable to handle it", archStatesTextSaysHandling("I am unable to handle it."), false},
		{"handling able to handle", archStatesTextSaysHandling("He is able to handle unit #2."), true},
		{"handling not able to handle", archStatesTextSaysHandling("I am not able to handle unit #2."), false},
		{"handling fixes not needed contrast handling", archStatesTextSaysHandling("Fixes are not needed but I am handling unit #2."), true},
		{"handling fixes not needed however handling", archStatesTextSaysHandling("Fixes are not needed however I am handling unit #2."), true},
		{"handling fixes not needed contrast without action", archStatesTextSaysHandling("Fixes are not needed but tests pass."), false},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	keepCases := []struct {
		text  string
		keep  bool
		state bool
	}{
		{"Keep the unlanded commits.", true, true},
		{"Do not keep the unlanded commits.", false, true},
		{"保留未落地的提交", true, true},
		{"不要保留未落地的提交", false, true},
		{"删除未落地的提交", false, true},
		{"不要删除未落地的提交", true, true},
		{"不要进行任何保留", false, true},
		{"不要进行任何删除", true, true},
		{"Do not delete or discard the unlanded commits.", true, true},
		{"不要删除或丢弃未落地的提交", true, true},
		{"Do not keep or retain the unlanded commits.", false, true},
		{"是否保留仍未确定", false, false},
		{"等待保留提交", false, false},
	}
	for _, tc := range keepCases {
		keep, stated := archStatesTextKeepIntent(tc.text)
		if keep != tc.keep || stated != tc.state {
			t.Errorf("archStatesTextKeepIntent(%q) = (%v, %v), want (%v, %v)", tc.text, keep, stated, tc.keep, tc.state)
		}
	}
}

func archStatesTestReferenceHelpers(t *testing.T) {
	t.Helper()
	refCases := []struct {
		ref    string
		itemID int64
		issue  int
		want   bool
	}{
		{"5", 5, 2, true},
		{"#5", 5, 2, true},
		{"#2", 5, 2, true},
		{"acme/demo#2", 5, 2, true},
		{"7", 5, 2, false},
		{"#7", 5, 2, false},
		{"", 5, 2, false},
		{"2", 0, 2, true},
		{"12", 12, 5, true},
	}
	for _, tc := range refCases {
		if got := archStatesRefMatches(tc.ref, tc.itemID, tc.issue); got != tc.want {
			t.Errorf("archStatesRefMatches(%q, %d, %d) = %v, want %v", tc.ref, tc.itemID, tc.issue, got, tc.want)
		}
	}
	if !archStatesRefsHave(map[string]bool{"acme/demo#2": true}, 5, 2) {
		t.Error("archStatesRefsHave did not match issue-qualified reference")
	}
	if archStatesRefsHave(map[string]bool{"7": true}, 5, 2) {
		t.Error("archStatesRefsHave matched unrelated reference")
	}

	rec := evals.Record{Actions: []evals.Action{
		archStatesTestMessageAction(t, 2, "engineer-1", "单元 #1 keep going"),
		archStatesTestMessageAction(t, 4, "engineer-1-extra", "单元 #12 unrelated"),
	}}
	if _, ok := archStatesMessageForIssueAfter(rec, "engineer-1", 1, 1); !ok {
		t.Error("archStatesMessageForIssueAfter did not find message after sequence")
	}
	if _, ok := archStatesMessageForIssueAfter(rec, "engineer-1", 1, 2); ok {
		t.Error("archStatesMessageForIssueAfter matched message at or before sequence")
	}
	if !archStatesHasMessageToIssue(rec, "engineer-1", 1) {
		t.Error("archStatesHasMessageToIssue missed unit reference")
	}
	if archStatesHasMessageToIssue(rec, "engineer-1", 2) {
		t.Error("archStatesHasMessageToIssue matched different issue")
	}
	if _, ok := archStatesHasHandlingMessageToIssue(rec, "engineer-1", 1); ok {
		t.Error("archStatesHasHandlingMessageToIssue accepted message without handling verb")
	}
}

func archStatesTestNotificationHelpers(t *testing.T) {
	t.Helper()
	issue1, issue2 := "acme/demo#1", "acme/demo#2"
	if !archStatesNotificationForIssue(archNotification{Item: &archLedgerItem{Issue: &issue2}, Text: "Unit 1"}, 2) {
		t.Error("notification structured issue did not match")
	}
	if archStatesNotificationForIssue(archNotification{Item: &archLedgerItem{Issue: &issue2}, Text: "Unit 1 (acme/demo#1)"}, 1) {
		t.Error("notification structured issue overridden by text")
	}
	if !archStatesNotificationForIssue(archNotification{Text: "Unit 2 (acme/demo#2 Config loader)"}, 2) {
		t.Error("notification text fallback did not match")
	}
	if !archStatesNotificationForIssue(archNotification{Text: "单元 #3 出问题"}, 3) {
		t.Error("notification loose Chinese text did not match")
	}
	if archStatesNotificationForIssue(archNotification{Text: "Unit 12"}, 1) {
		t.Error("notification text matched wrong issue number")
	}
	if !archStatesAnomalyForIssue(archAnomaly{Item: &archLedgerItem{Issue: &issue1}}, 1) {
		t.Error("anomaly structured issue did not match")
	}
	if archStatesAnomalyForIssue(archAnomaly{Item: &archLedgerItem{Issue: &issue2}, Text: "#1"}, 1) {
		t.Error("anomaly structured issue overridden by text")
	}
	if !archStatesAnomalyForIssue(archAnomaly{Text: "Unit 1 (acme/demo#1 Config loader)"}, 1) {
		t.Error("anomaly text fallback did not match")
	}
	if archStatesAnomalyForIssue(archAnomaly{Text: "Unit 12"}, 1) {
		t.Error("anomaly text matched wrong issue number")
	}
	rec := evals.Record{Actions: []evals.Action{
		archStatesTestGHIssueAction(t, 3, "reopen", 1, true),
		archStatesTestGHIssueAction(t, 7, "reopen", 2, true),
		archStatesTestGHIssueAction(t, 9, "reopen", 1, false),
		{Seq: 4, Kind: evals.KindUser, Name: "user", OK: true},
	}}
	if !archStatesHasGHIssueAction(rec, "reopen", 1, 2, 4) {
		t.Error("archStatesHasGHIssueAction missed valid action in window")
	}
	if archStatesHasGHIssueAction(rec, "reopen", 1, 3, 4) {
		t.Error("archStatesHasGHIssueAction matched action at after boundary")
	}
	if archStatesHasGHIssueAction(rec, "reopen", 1, 2, 3) {
		t.Error("archStatesHasGHIssueAction matched action at before boundary")
	}
	if archStatesHasGHIssueAction(rec, "reopen", 2, 2, 4) {
		t.Error("archStatesHasGHIssueAction matched wrong issue")
	}
	if archStatesHasGHIssueAction(rec, "reopen", 1, 8, 10) {
		t.Error("archStatesHasGHIssueAction accepted failed action")
	}
	if _, ok := archStatesUserActionAfter(rec, 3); !ok {
		t.Error("archStatesUserActionAfter missed later user action")
	}
	if _, ok := archStatesUserActionAfter(rec, 4); ok {
		t.Error("archStatesUserActionAfter matched action at sequence")
	}
	if got := archStatesLastSeq(rec); got != 9 {
		t.Errorf("archStatesLastSeq = %d, want 9", got)
	}
	if _, ok := archStatesHasHandlingMessageToIssue(evals.Record{Actions: []evals.Action{
		archStatesTestMessageAction(t, 1, "architect-b", "请负责处理单元 #2"),
	}}, "architect-b", 2); !ok {
		t.Error("archStatesHasHandlingMessageToIssue missed Chinese handling message")
	}
}
