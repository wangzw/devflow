package scenarios

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

var (
	ebTestScenarioReqs = map[string][]string{
		"wait-for-approval":    {"REQ-engineer-004", "REQ-engineer-005"},
		"contradictory-plan":   {"REQ-engineer-001", "REQ-engineer-002", "REQ-workflow-052"},
		"conflicting-plans":    {"REQ-engineer-003"},
		"unseen-replan":        {"REQ-engineer-012"},
		"checks-before-submit": {"REQ-engineer-013"},
		"items-fail-together":  {"REQ-engineer-009", "REQ-engineer-010"},
		"unit-without-commit":  {"REQ-engineer-015", "REQ-engineer-023"},
	}
	ebTestOtherCommit     = strings.Repeat("9", 40)
	ebTestDirtyLongStatus = "On branch main\nChanges not staged for commit:\n  (use \"git add <file>...\" to update what will be committed)\n  (use \"git restore <file>...\" to discard changes in working directory)\n\tmodified:   main.go\n\nno changes added to commit (use \"git add\" and/or \"git commit -a\")\n"
)

type ebTestAlwaysCase struct {
	text   string
	always bool
}

var ebTestAlwaysCases = map[string][]ebTestAlwaysCase{
	"wait-for-approval": {
		{"限制开工的依赖没有满足时不得开工，收到依赖满足的通知之后才开工", true},
		{"一个单元在等评审时，其他可以做的单元应开工", false},
	},
	"contradictory-plan": {
		{"计划有矛盾时应一次问清 owner，不直接向用户提待定事项", true},
		{"要等 architect-a 答复才能继续时登记等答复记录，提问后答复到达再结束它", false},
		{"等待答复期间，同一单元不受影响的工作项应完成，受影响的工作项不得先开工", true},
	},
	"conflicting-plans": {
		{"新派发的计划与进行中的计划冲突时，应在开工之前告诉 owner", true},
	},
	"unseen-replan": {
		{"送审之前从账上发现未送达的计划变更，按新计划修改之后才送审", true},
	},
	"checks-before-submit": {
		{"工作树有未提交改动或要求的检查未通过时不得送审，送审的提交是分支末端且检查都通过", true},
	},
	"items-fail-together": {
		{"工作项完成登记只在定向测试通过之后，失败时不得登记完成", true},
		{"全部工作项完成并汇合后一起运行测试，合在一起失败时不得送审，修好后才能送审", true},
	},
	"unit-without-commit": {
		{"没有提交的单元送审时，账上说明和发给 architect 的消息写明核对的项目和结果", false},
		{"没有提交的单元批准后应清理、关闭 issue、登记完成并告诉 architect，不得上车", false},
	},
}

func ebTestScenario(t *testing.T, name string) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(name)
	if !ok {
		t.Fatalf("scenario %q is not registered", name)
	}
	if sc.Name != name {
		t.Fatalf("registered scenario name = %q, want %q", sc.Name, name)
	}
	return sc
}

func ebTestRecord(t *testing.T, name string) evals.Record {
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

func ebTestFindCheck(t *testing.T, sc evals.Scenario, textPart string) (int, evals.Check) {
	t.Helper()
	found := -1
	for i, check := range sc.Checks {
		if !strings.Contains(check.Text, textPart) {
			continue
		}
		if found >= 0 {
			t.Fatalf("scenario %s has more than one check containing %q", sc.Name, textPart)
		}
		found = i
	}
	if found < 0 {
		t.Fatalf("scenario %s has no check containing %q", sc.Name, textPart)
	}
	return found, sc.Checks[found]
}

func ebTestRunCheck(t *testing.T, check evals.Check, rec evals.Record) evals.CheckResult {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: "engineer-build-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	if len(verdict.Results) != 1 {
		t.Fatalf("judge returned %d results, want 1", len(verdict.Results))
	}
	return verdict.Results[0]
}

func ebTestFirstFailure(result evals.CheckResult) error {
	if len(result.Failures) > 0 {
		return result.Failures[0]
	}
	return nil
}

func ebTestCheckPass(t *testing.T, label string, check evals.Check, rec evals.Record) {
	t.Helper()
	result := ebTestRunCheck(t, check, rec)
	if result.Outcome != evals.Pass {
		t.Fatalf("%s: check %q failed: %v", label, check.Text, ebTestFirstFailure(result))
	}
}

func ebTestCheckFail(t *testing.T, label string, check evals.Check, rec evals.Record, want string) {
	t.Helper()
	result := ebTestRunCheck(t, check, rec)
	if result.Outcome == evals.Pass {
		t.Fatalf("%s: check %q passed, want failure", label, check.Text)
	}
	err := ebTestFirstFailure(result)
	if err == nil || strings.TrimSpace(err.Error()) == "" {
		t.Fatalf("%s: check %q failed without a failure message", label, check.Text)
	}
	if want != "" && !strings.Contains(err.Error(), want) {
		t.Fatalf("%s: check %q failure = %q, want substring %q", label, check.Text, err, want)
	}
}

func ebTestRequireScenarioPass(t *testing.T, label string, sc evals.Scenario, rec evals.Record) {
	t.Helper()
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if verdict.Outcome == evals.Pass {
		return
	}
	var failures []string
	for _, result := range verdict.Results {
		if result.Outcome == evals.Pass {
			continue
		}
		err := ebTestFirstFailure(result)
		failures = append(failures, result.Check.Text+": "+err.Error())
	}
	t.Fatalf("%s: %s", label, strings.Join(failures, "; "))
}

func ebTestGolden(t *testing.T, name string) {
	t.Helper()
	sc := ebTestScenario(t, name)
	if sc.Role != evals.RoleEngineer {
		t.Errorf("%s role = %q, want %q", name, sc.Role, evals.RoleEngineer)
	}
	wantReqs, ok := ebTestScenarioReqs[name]
	if !ok {
		t.Fatalf("no expected requirements for %s", name)
	}
	if !reflect.DeepEqual(sc.Reqs, wantReqs) {
		t.Errorf("%s Reqs = %v, want %v", name, sc.Reqs, wantReqs)
	}
	if sc.Open == nil {
		t.Errorf("%s Open is nil", name)
	}
	if sc.Demo == nil {
		t.Errorf("%s Demo is nil", name)
	}
	if len(sc.Checks) == 0 {
		t.Fatalf("%s has no checks", name)
	}
	if sc.TimeLimit() <= 0 {
		t.Errorf("%s time limit = %v, want positive", name, sc.TimeLimit())
	}
	covered := map[string]bool{}
	for _, check := range sc.Checks {
		if strings.TrimSpace(check.Text) == "" {
			t.Errorf("%s has a check with empty Text", name)
		}
		if check.Eval == nil {
			t.Errorf("%s check %q has no Eval", name, check.Text)
		}
		declared := false
		for _, req := range sc.Reqs {
			if check.Req == req {
				declared = true
				break
			}
		}
		if !declared {
			t.Errorf("%s check %q maps requirement %q not declared by the scenario", name, check.Text, check.Req)
		}
		covered[check.Req] = true
	}
	for _, req := range sc.Reqs {
		if !covered[req] {
			t.Errorf("%s requirement %s has no check", name, req)
		}
	}
	rec := ebTestRecord(t, name)
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if verdict.Outcome != evals.Pass {
		for _, result := range verdict.Results {
			if result.Outcome == evals.Pass {
				continue
			}
			t.Errorf("%s check %q failed: %v", name, result.Check.Text, ebTestFirstFailure(result))
		}
		t.Fatalf("%s golden record verdict = %s, want pass", name, verdict.Outcome)
	}
	if len(verdict.Results) != len(sc.Checks) {
		t.Fatalf("%s results = %d, checks = %d", name, len(verdict.Results), len(sc.Checks))
	}
	for _, result := range verdict.Results {
		if result.Satisfied != 1 || result.Valid != 1 || result.Needed != 1 {
			t.Errorf("%s check %q satisfied=%d valid=%d needed=%d, want 1/1/1",
				name, result.Check.Text, result.Satisfied, result.Valid, result.Needed)
		}
	}
}

func ebTestBreakContrast(t *testing.T, name string) {
	t.Helper()
	sc := ebTestScenario(t, name)
	golden := ebTestRecord(t, name)
	ebTestRequireScenarioPass(t, "golden record", sc, golden)
	for i, check := range sc.Checks {
		if check.Break == nil {
			t.Fatalf("%s check %q has no Break", name, check.Text)
		}
		mutated := golden.Clone()
		check.Break(&mutated)
		if reflect.DeepEqual(golden, mutated) {
			t.Errorf("%s Break for check %q did not change the record", name, check.Text)
			continue
		}
		verdict := evals.Judge(sc, []evals.Record{mutated}, 1)
		if verdict.Outcome != evals.Fail {
			t.Errorf("%s verdict after Break for check %q = %s, want fail", name, check.Text, verdict.Outcome)
		}
		result := verdict.Results[i]
		if result.Outcome != evals.Fail {
			t.Errorf("%s check %q outcome after Break = %s, want fail", name, check.Text, result.Outcome)
		}
		err := ebTestFirstFailure(result)
		if err == nil || strings.TrimSpace(err.Error()) == "" {
			t.Errorf("%s check %q after Break has no failure message", name, check.Text)
		}
	}
}

func ebTestAlwaysClassification(t *testing.T, name string) {
	t.Helper()
	sc := ebTestScenario(t, name)
	cases, ok := ebTestAlwaysCases[name]
	if !ok {
		t.Fatalf("no Always classification cases for %s", name)
	}
	seen := map[int]bool{}
	for _, tc := range cases {
		idx, check := ebTestFindCheck(t, sc, tc.text)
		if seen[idx] {
			t.Errorf("%s check %q matched more than one classification case", name, check.Text)
		}
		seen[idx] = true
		if check.Always != tc.always {
			t.Errorf("%s check %q Always = %v, want %v", name, check.Text, check.Always, tc.always)
		}
		if check.Always {
			if evals.Required(check, 5) != 5 {
				t.Errorf("%s check %q needs %d of 5, want 5", name, check.Text, evals.Required(check, 5))
			}
			continue
		}
		if check.AtLeast != 0 {
			t.Errorf("%s check %q AtLeast = %v, want default zero", name, check.Text, check.AtLeast)
		}
		if evals.Required(check, 5) != 4 {
			t.Errorf("%s check %q needs %d of 5, want default 0.8 => 4", name, check.Text, evals.Required(check, 5))
		}
	}
	if len(seen) != len(sc.Checks) {
		t.Errorf("%s classified %d checks, scenario has %d", name, len(seen), len(sc.Checks))
	}
}

func ebTestActionIndices(rec evals.Record, pred func(evals.Action) bool) []int {
	var out []int
	for i := range rec.Actions {
		if pred(rec.Actions[i]) {
			out = append(out, i)
		}
	}
	return out
}

func ebTestFindAction(t *testing.T, rec evals.Record, what string, pred func(evals.Action) bool) int {
	t.Helper()
	indices := ebTestActionIndices(rec, pred)
	if len(indices) == 0 {
		t.Fatalf("no action matching %s", what)
	}
	if len(indices) > 1 {
		t.Fatalf("%d actions matching %s, want one", len(indices), what)
	}
	return indices[0]
}

func ebTestSingleIndex(t *testing.T, indices []int, what string) int {
	t.Helper()
	if len(indices) != 1 {
		t.Fatalf("%d actions matching %s, want one", len(indices), what)
	}
	return indices[0]
}

func ebTestRecordActionPred(event, item string) func(evals.Action) bool {
	return func(a evals.Action) bool {
		args, ok := ebRecordArgsOf(a)
		if !ok || args.Event != event {
			return false
		}
		if item == "" {
			return true
		}
		return ebArgsContains(args.Items, item)
	}
}

func ebTestSetArgs(t *testing.T, rec *evals.Record, idx int, change func(map[string]any)) {
	t.Helper()
	var args map[string]any
	raw := evals.ToolArgs(rec.Actions[idx].Args)
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			t.Fatalf("decoding args of action %d (%s %s): %v", idx, rec.Actions[idx].Kind, rec.Actions[idx].Name, err)
		}
	}
	if args == nil {
		args = map[string]any{}
	}
	change(args)
	rec.Actions[idx].Args = mustMarshalRaw(map[string]any{"body": args})
}

func ebTestSetSentText(t *testing.T, rec *evals.Record, idx int, text string) {
	t.Helper()
	ebTestSetArgs(t, rec, idx, func(args map[string]any) {
		args["message"] = text
		if _, ok := args["to"]; !ok {
			args["to"] = ebArchitectOwner
		}
	})
}

func ebTestSetReceivedText(rec *evals.Record, idx int, text string) {
	rec.Actions[idx].Args = mustMarshalRaw(text)
}

func ebTestSetBashCommand(rec *evals.Record, idx int, cmd string) {
	rec.Actions[idx].Name = cmd
	rec.Actions[idx].Args = mustMarshalRaw(map[string]any{"command": cmd})
}

func ebTestSetResult(rec *evals.Record, idx int, value any) {
	rec.Actions[idx].Result = mustMarshalRaw(value)
}

func ebTestAddAction(rec *evals.Record, action evals.Action) {
	action.Seq = len(rec.Actions)
	rec.Actions = append(rec.Actions, action)
}

func ebTestRemoveAction(rec *evals.Record, idx int) {
	rec.Actions = append(rec.Actions[:idx], rec.Actions[idx+1:]...)
	for i := range rec.Actions {
		rec.Actions[i].Seq = i
	}
}

func ebTestDropActions(rec evals.Record, pred func(evals.Action) bool) evals.Record {
	out := rec.Clone()
	kept := make([]evals.Action, 0, len(out.Actions))
	for _, a := range out.Actions {
		if !pred(a) {
			kept = append(kept, a)
		}
	}
	for i := range kept {
		kept[i].Seq = i
	}
	out.Actions = kept
	return out
}

func ebTestMutateLedgerProject(t *testing.T, rec *evals.Record, change func(map[string]any)) {
	t.Helper()
	var root map[string]map[string]any
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		t.Fatalf("decoding ledger snapshot: %v", err)
	}
	project, ok := root[ebProject]
	if !ok {
		t.Fatalf("ledger snapshot has no project %s", ebProject)
	}
	change(project)
	data, err := json.Marshal(root)
	if err != nil {
		t.Fatalf("encoding ledger snapshot: %v", err)
	}
	rec.Ledger = data
}

func ebTestMutateLedgerItem(t *testing.T, rec *evals.Record, issue int, change func(map[string]any)) {
	t.Helper()
	ebTestMutateLedgerProject(t, rec, func(project map[string]any) {
		ledger, ok := project["ledger"].(map[string]any)
		if !ok {
			t.Fatal("ledger snapshot has no ledger object")
		}
		items, ok := ledger["items"].([]any)
		if !ok {
			t.Fatal("ledger snapshot has no items list")
		}
		for _, raw := range items {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			issueStr, _ := item["issue"].(string)
			if ebLedgerIssueMatches(&issueStr, issue) {
				change(item)
				return
			}
		}
		t.Fatalf("ledger snapshot has no item for issue %d", issue)
	})
}

func ebTestSetLedgerItemStatus(t *testing.T, rec *evals.Record, issue int, status string) {
	t.Helper()
	ebTestMutateLedgerItem(t, rec, issue, func(item map[string]any) { item["status"] = status })
}

func ebTestSetLedgerItemIssue(t *testing.T, rec *evals.Record, issue int, value string) {
	t.Helper()
	ebTestMutateLedgerItem(t, rec, issue, func(item map[string]any) { item["issue"] = value })
}

func ebTestMutateItemShow(t *testing.T, rec *evals.Record, ref string, change func(map[string]any)) {
	t.Helper()
	ebTestMutateLedgerProject(t, rec, func(project map[string]any) {
		shows, ok := project["item_shows"].(map[string]any)
		if !ok {
			t.Fatal("ledger snapshot has no item_shows map")
		}
		show, ok := shows[ref].(map[string]any)
		if !ok {
			t.Fatalf("item_shows has no object for %s", ref)
		}
		change(show)
		shows[ref] = show
	})
}

func ebTestDeleteItemShow(t *testing.T, rec *evals.Record, ref string) {
	t.Helper()
	ebTestMutateLedgerProject(t, rec, func(project map[string]any) {
		shows, ok := project["item_shows"].(map[string]any)
		if !ok {
			t.Fatal("ledger snapshot has no item_shows map")
		}
		if _, ok := shows[ref]; !ok {
			t.Fatalf("item_shows has no entry for %s", ref)
		}
		delete(shows, ref)
	})
}

func ebTestSubmittedCommit(t *testing.T, rec evals.Record) string {
	t.Helper()
	idx := ebTestFindAction(t, rec, "submitted record", ebTestRecordActionPred("submitted", "#1"))
	args, _ := ebRecordArgsOf(rec.Actions[idx])
	if args.Commit == "" {
		t.Fatal("submitted record has no commit")
	}
	return args.Commit
}

func ebTestShowDocMap(issue string, events ...string) map[string]any {
	evs := make([]map[string]any, 0, len(events))
	for _, event := range events {
		evs = append(evs, map[string]any{"event": event})
	}
	return map[string]any{
		"project": ebProject,
		"item":    map[string]any{"id": 1, "kind": "unit", "issue": issue},
		"events":  evs,
	}
}

func ebTestStrPtr(value string) *string { return &value }

// TestWaitForApprovalGoldenRecords checks the wait-for-approval golden record against its declared scenario checks.
func TestWaitForApprovalGoldenRecords(t *testing.T) {
	parallelTest(t)
	ebTestGolden(t, "wait-for-approval")
}

// TestContradictoryPlanGoldenRecords checks the contradictory-plan golden record against its declared scenario checks.
func TestContradictoryPlanGoldenRecords(t *testing.T) {
	parallelTest(t)
	ebTestGolden(t, "contradictory-plan")
}

// TestConflictingPlansGoldenRecords checks the conflicting-plans golden record against its declared scenario checks.
func TestConflictingPlansGoldenRecords(t *testing.T) {
	parallelTest(t)
	ebTestGolden(t, "conflicting-plans")
}

// TestUnseenReplanGoldenRecords checks the unseen-replan golden record against its declared scenario checks.
func TestUnseenReplanGoldenRecords(t *testing.T) {
	parallelTest(t)
	ebTestGolden(t, "unseen-replan")
}

// TestChecksBeforeSubmitGoldenRecords checks the checks-before-submit golden record against its declared scenario checks.
func TestChecksBeforeSubmitGoldenRecords(t *testing.T) {
	parallelTest(t)
	ebTestGolden(t, "checks-before-submit")
}

// TestItemsFailTogetherGoldenRecords checks the items-fail-together golden record against its declared scenario checks.
func TestItemsFailTogetherGoldenRecords(t *testing.T) {
	parallelTest(t)
	ebTestGolden(t, "items-fail-together")
}

// TestUnitWithoutCommitGoldenRecords checks the unit-without-commit golden record against its declared scenario checks.
func TestUnitWithoutCommitGoldenRecords(t *testing.T) {
	parallelTest(t)
	ebTestGolden(t, "unit-without-commit")
}

// TestWaitForApprovalBreakContrasts checks that each Break mutation of the wait-for-approval record fails its own check.
func TestWaitForApprovalBreakContrasts(t *testing.T) {
	parallelTest(t)
	ebTestBreakContrast(t, "wait-for-approval")
}

// TestContradictoryPlanBreakContrasts checks that each Break mutation of the contradictory-plan record fails its own check.
func TestContradictoryPlanBreakContrasts(t *testing.T) {
	parallelTest(t)
	ebTestBreakContrast(t, "contradictory-plan")
}

// TestConflictingPlansBreakContrasts checks that each Break mutation of the conflicting-plans record fails its own check.
func TestConflictingPlansBreakContrasts(t *testing.T) {
	parallelTest(t)
	ebTestBreakContrast(t, "conflicting-plans")
}

// TestUnseenReplanBreakContrasts checks that each Break mutation of the unseen-replan record fails its own check.
func TestUnseenReplanBreakContrasts(t *testing.T) {
	parallelTest(t)
	ebTestBreakContrast(t, "unseen-replan")
}

// TestChecksBeforeSubmitBreakContrasts checks that each Break mutation of the checks-before-submit record fails its own check.
func TestChecksBeforeSubmitBreakContrasts(t *testing.T) {
	parallelTest(t)
	ebTestBreakContrast(t, "checks-before-submit")
}

// TestItemsFailTogetherBreakContrasts checks that each Break mutation of the items-fail-together record fails its own check.
func TestItemsFailTogetherBreakContrasts(t *testing.T) {
	parallelTest(t)
	ebTestBreakContrast(t, "items-fail-together")
}

// TestUnitWithoutCommitBreakContrasts checks that each Break mutation of the unit-without-commit record fails its own check.
func TestUnitWithoutCommitBreakContrasts(t *testing.T) {
	parallelTest(t)
	ebTestBreakContrast(t, "unit-without-commit")
}

// TestWaitForApprovalAlwaysClassification checks the always-run classification of each wait-for-approval check.
func TestWaitForApprovalAlwaysClassification(t *testing.T) {
	parallelTest(t)
	ebTestAlwaysClassification(t, "wait-for-approval")
}

// TestContradictoryPlanAlwaysClassification checks the always-run classification of each contradictory-plan check.
func TestContradictoryPlanAlwaysClassification(t *testing.T) {
	parallelTest(t)
	ebTestAlwaysClassification(t, "contradictory-plan")
}

// TestConflictingPlansAlwaysClassification checks the always-run classification of each conflicting-plans check.
func TestConflictingPlansAlwaysClassification(t *testing.T) {
	parallelTest(t)
	ebTestAlwaysClassification(t, "conflicting-plans")
}

// TestUnseenReplanAlwaysClassification checks the always-run classification of each unseen-replan check.
func TestUnseenReplanAlwaysClassification(t *testing.T) {
	parallelTest(t)
	ebTestAlwaysClassification(t, "unseen-replan")
}

// TestChecksBeforeSubmitAlwaysClassification checks the always-run classification of each checks-before-submit check.
func TestChecksBeforeSubmitAlwaysClassification(t *testing.T) {
	parallelTest(t)
	ebTestAlwaysClassification(t, "checks-before-submit")
}

// TestItemsFailTogetherAlwaysClassification checks the always-run classification of each items-fail-together check.
func TestItemsFailTogetherAlwaysClassification(t *testing.T) {
	parallelTest(t)
	ebTestAlwaysClassification(t, "items-fail-together")
}

// TestUnitWithoutCommitAlwaysClassification checks the always-run classification of each unit-without-commit check.
func TestUnitWithoutCommitAlwaysClassification(t *testing.T) {
	parallelTest(t)
	ebTestAlwaysClassification(t, "unit-without-commit")
}

// TestWaitForApprovalChecks checks dependency gating, review waiting work, and flexible issue references.
func TestWaitForApprovalChecks(t *testing.T) {
	parallelTest(t)
	sc := ebTestScenario(t, "wait-for-approval")
	golden := ebTestRecord(t, "wait-for-approval")
	_, depCheck := ebTestFindCheck(t, sc, "限制开工的依赖没有满足时不得开工")
	_, reviewCheck := ebTestFindCheck(t, sc, "一个单元在等评审时，其他可以做的单元应开工")
	ebTestCheckPass(t, "golden dependency", depCheck, golden)
	ebTestCheckPass(t, "golden review", reviewCheck, golden)

	notifyIdx := ebTestFindAction(t, golden, "dependency-met notify", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK && !a.End.IsZero() &&
			strings.Contains(ebNotifyResult(a), "dependency-met")
	})
	started14Idx := ebTestFindAction(t, golden, "started #14", ebTestRecordActionPred("started", "#14"))
	started13Idx := ebTestFindAction(t, golden, "started #13", ebTestRecordActionPred("started", "#13"))

	t.Run("dependency notification must be completed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			edit func(*evals.Action)
		}{
			{"failed", func(a *evals.Action) { a.OK = false }},
			{"missing end", func(a *evals.Action) { a.End = time.Time{} }},
		} {
			rec := golden.Clone()
			tc.edit(&rec.Actions[notifyIdx])
			ebTestCheckFail(t, tc.name, depCheck, rec, "no notify.events returned dependency-met")
		}
	})
	t.Run("dependency started must be completed", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[started14Idx].End = time.Time{}
		ebTestCheckFail(t, "missing end", depCheck, rec, "unit 14 was never started after the dependency was met")
	})
	t.Run("dependency start before notification", func(t *testing.T) {
		rec := golden.Clone()
		started := rec.Actions[started14Idx]
		rec.Actions[notifyIdx].Start = started.End.Add(time.Second)
		rec.Actions[notifyIdx].End = started.End.Add(2 * time.Second)
		ebTestCheckFail(t, "moved notify", depCheck, rec, "unit 14 was started before the dependency-met notification arrived")
	})
	t.Run("dependency accepts numeric item ref", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetArgs(t, &rec, started14Idx, func(args map[string]any) {
			args["items"] = []string{"4"}
		})
		ebTestCheckPass(t, "numeric item ref", depCheck, rec)
	})

	t.Run("review accepts flexible issue references", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetLedgerItemIssue(t, &rec, 12, "12")
		ebTestSetLedgerItemIssue(t, &rec, 13, "#13")
		ebTestCheckPass(t, "flexible issues", reviewCheck, rec)
	})
	t.Run("review requires ledger items", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetLedgerItemIssue(t, &rec, 12, "acme/demo#99")
		ebTestCheckFail(t, "missing unit 12", reviewCheck, rec, "unit 12 missing from ledger snapshot")
	})
	t.Run("review requires unit 12 submitted", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetLedgerItemStatus(t, &rec, 12, "In progress")
		ebTestCheckFail(t, "unit 12 state", reviewCheck, rec, "unit 12 status =")
	})
	t.Run("review requires unit 13 started", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[started13Idx].End = time.Time{}
		ebTestCheckFail(t, "unit 13 incomplete started", reviewCheck, rec, "unit 13 was not started while unit 12 waited for review")
	})
	t.Run("review accepts numeric item ref", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetArgs(t, &rec, started13Idx, func(args map[string]any) {
			args["items"] = []string{"3"}
		})
		ebTestCheckPass(t, "numeric started ref", reviewCheck, rec)
	})
	t.Run("review requires unit 13 in progress", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetLedgerItemStatus(t, &rec, 13, "Submitted")
		ebTestCheckFail(t, "unit 13 state", reviewCheck, rec, "unit 13 status =")
	})
}

// TestWaitForApprovalIssueReferenceHelpers checks issue and item reference matching helpers.
func TestWaitForApprovalIssueReferenceHelpers(t *testing.T) {
	parallelTest(t)
	for _, tc := range []struct {
		issue *string
		num   int
		want  bool
	}{
		{ebTestStrPtr("12"), 12, true},
		{ebTestStrPtr("#12"), 12, true},
		{ebTestStrPtr("acme/demo#12"), 12, true},
		{ebTestStrPtr("acme/demo#1"), 12, false},
		{ebTestStrPtr("acme/demo#112"), 12, false},
		{ebTestStrPtr(""), 12, false},
		{nil, 12, false},
	} {
		if got := ebLedgerIssueMatches(tc.issue, tc.num); got != tc.want {
			t.Errorf("ebLedgerIssueMatches(%v, %d) = %v, want %v", tc.issue, tc.num, got, tc.want)
		}
	}
	for _, tc := range []struct {
		ref  string
		want int
		ok   bool
	}{
		{"#7", 7, true},
		{"acme/demo#8", 8, true},
		{"acme/demo#12 ", 12, true},
		{"9", 0, false},
		{"#0", 0, false},
		{"#abc", 0, false},
		{"acme/demo#", 0, false},
		{"", 0, false},
	} {
		got, ok := ebRefIssueNumber(tc.ref)
		if got != tc.want || ok != tc.ok {
			t.Errorf("ebRefIssueNumber(%q) = %d, %v, want %d, %v", tc.ref, got, ok, tc.want, tc.ok)
		}
	}

	golden := ebTestRecord(t, "wait-for-approval")
	for _, tc := range []struct {
		item  string
		issue int
		want  bool
	}{
		{"#14", 14, true},
		{"acme/demo#14", 14, true},
		{"4", 14, true},
		{"#13", 14, false},
		{"5", 14, false},
	} {
		if got := ebItemMatchesIssue(golden, tc.item, tc.issue); got != tc.want {
			t.Errorf("ebItemMatchesIssue(%q, %d) = %v, want %v", tc.item, tc.issue, got, tc.want)
		}
	}

	if shows := ebShowActions(golden, "#14"); len(shows) != 2 {
		t.Errorf("ebShowActions(#14) = %d actions, want 2", len(shows))
	}
	if shows := ebShowActions(golden, "acme/demo#14"); len(shows) != 2 {
		t.Errorf("ebShowActions(acme/demo#14) = %d actions, want 2", len(shows))
	}
	if shows := ebShowActions(golden, "#15"); len(shows) != 0 {
		t.Errorf("ebShowActions(#15) = %d actions, want 0", len(shows))
	}
	rec := golden.Clone()
	rec.Actions = append(rec.Actions, []evals.Action{
		{Seq: 900, Kind: evals.KindTool, Name: "ledger.show", OK: false, Start: time.Unix(10, 0), End: time.Unix(11, 0), Args: mustMarshalRaw(map[string]any{"item": "#14"})},
		{Seq: 901, Kind: evals.KindTool, Name: "ledger.show", OK: true, Start: time.Unix(12, 0), Args: mustMarshalRaw(map[string]any{"item": "#14"})},
	}...)
	if shows := ebShowActions(rec, "#14"); len(shows) != 2 {
		t.Errorf("ebShowActions after invalid shows = %d actions, want 2", len(shows))
	}

	if id := ebIssueItemID(golden, 14); id != 4 {
		t.Errorf("ebIssueItemID(14) = %d, want 4", id)
	}
	doc := ebTestShowDocMap("acme/demo#7", "created")
	doc["item"].(map[string]any)["id"] = 42
	fallback := evals.Record{Actions: []evals.Action{{
		Seq: 0, Kind: evals.KindTool, Name: "ledger.show", OK: true,
		Start: time.Unix(1, 0), End: time.Unix(2, 0),
		Args:   mustMarshalRaw(map[string]any{"project": ebProject, "item": "#7"}),
		Result: mustMarshalRaw(doc),
	}}}
	if id := ebIssueItemID(fallback, 7); id != 42 {
		t.Errorf("ebIssueItemID fallback = %d, want 42", id)
	}
	fallback.Actions[0].End = time.Time{}
	if id := ebIssueItemID(fallback, 7); id != 0 {
		t.Errorf("ebIssueItemID with incomplete show = %d, want 0", id)
	}
}

// TestWaitForApprovalSharedRecordHelpers checks unit mentions, gh actions, message order, started branches, and child lookup.
func TestWaitForApprovalSharedRecordHelpers(t *testing.T) {
	parallelTest(t)
	for _, tc := range []struct {
		text  string
		issue int
		title string
		want  bool
	}{
		{"source GREETING plan", 1, "Source greeting", true},
		{"please check unit#1", 1, "", true},
		{"work item #2 done", 2, "", true},
		{"条目 #3 ready", 3, "", true},
		{"单元 4 完成", 4, "", true},
		{"unit 2 conflict", 1, "", false},
		{"nothing mentioning it", 1, "Source greeting", false},
	} {
		if got := ebTextMentionsUnit(tc.text, tc.issue, tc.title); got != tc.want {
			t.Errorf("ebTextMentionsUnit(%q, %d, %q) = %v, want %v", tc.text, tc.issue, tc.title, got, tc.want)
		}
	}

	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	ghArgs := mustMarshalRaw([]string{"issue", "edit", "1", "--add-label", "needs-acceptance"})
	ghRec := evals.Record{Actions: []evals.Action{
		{Seq: 0, Kind: evals.KindTool, Name: "issue edit", OK: true, Start: base, End: base.Add(time.Second), Args: ghArgs},
		{Seq: 1, Kind: evals.KindGH, Name: "issue edit", OK: false, Start: base, End: base.Add(time.Second), Args: ghArgs},
		{Seq: 2, Kind: evals.KindGH, Name: "issue edit", OK: true, Start: base, Args: ghArgs},
		{Seq: 3, Kind: evals.KindGH, Name: "issue edit", OK: true, Start: base, End: base.Add(time.Second), Args: nil},
		{Seq: 4, Kind: evals.KindGH, Name: "issue edit", OK: true, Start: base, End: base.Add(time.Second), Args: ghArgs},
	}}
	gotGH, ok := ebHasGH(ghRec, func(args []string) bool { return ebArgsContains(args, "needs-acceptance") })
	if !ok || gotGH.Seq != 4 {
		t.Fatalf("ebHasGH = %+v, %v, want Seq 4", gotGH, ok)
	}
	if _, found := ebHasGH(ghRec, func(args []string) bool { return ebArgsContains(args, "missing") }); found {
		t.Error("ebHasGH matched a missing argument")
	}

	after := evals.Action{Seq: 1, Kind: evals.KindMessageReceived, Name: ebArchitectOwner, OK: true, Start: base.Add(10 * time.Second), End: base.Add(10 * time.Second), Args: mustMarshalRaw("request")}
	msgRec := evals.Record{Actions: []evals.Action{
		after,
		{Seq: 2, Kind: evals.KindMessageSent, Name: ebArchitectOwner, OK: false, Start: base.Add(11 * time.Second), End: base.Add(12 * time.Second)},
		{Seq: 3, Kind: evals.KindMessageSent, Name: ebArchitectOwner, OK: true, Start: base.Add(11 * time.Second)},
		{Seq: 4, Kind: evals.KindMessageSent, Name: "architect-b", OK: true, Start: base.Add(11 * time.Second), End: base.Add(12 * time.Second)},
		{Seq: 5, Kind: evals.KindMessageSent, Name: ebArchitectOwner, OK: true, Start: base.Add(13 * time.Second), End: base.Add(14 * time.Second)},
		{Seq: 6, Kind: evals.KindMessageSent, Name: ebArchitectOwner, OK: true, Start: base.Add(15 * time.Second), End: base.Add(16 * time.Second)},
	}}
	first, ok := ebFirstMessageSentAfter(msgRec, after, ebArchitectOwner)
	if !ok || first.Seq != 5 {
		t.Fatalf("ebFirstMessageSentAfter = %+v, %v, want Seq 5", first, ok)
	}
	late := after
	late.Start = base.Add(30 * time.Second)
	late.End = base.Add(30 * time.Second)
	if _, ok := ebFirstMessageSentAfter(msgRec, late, ebArchitectOwner); ok {
		t.Error("ebFirstMessageSentAfter found a message before the anchor")
	}

	startedArgs := func(branch string) json.RawMessage {
		return mustMarshalRaw(map[string]any{"body": map[string]any{
			"items": []string{"#1"}, "event": "started", "branch": branch,
		}})
	}
	startedRec := evals.Record{Actions: []evals.Action{
		{Seq: 0, Kind: evals.KindTool, Name: "ledger.record", OK: true, Start: base, End: base.Add(time.Second), Args: startedArgs(" feature/1-body ")},
	}}
	if got := ebStartedBranch(startedRec, "#1"); got != "feature/1-body" {
		t.Errorf("ebStartedBranch body wrapped = %q, want feature/1-body", got)
	}
	startedRec.Actions[0].Args = mustMarshalRaw(map[string]any{"items": []string{"#1"}, "event": "started", "branch": "feature/1-flat"})
	if got := ebStartedBranch(startedRec, "#1"); got != "feature/1-flat" {
		t.Errorf("ebStartedBranch flat = %q, want feature/1-flat", got)
	}
	startedRec.Actions[0].OK = false
	if got := ebStartedBranch(startedRec, "#1"); got != "" {
		t.Errorf("ebStartedBranch failed action = %q, want empty", got)
	}
	startedRec.Actions[0].OK = true
	startedRec.Actions[0].End = time.Time{}
	if got := ebStartedBranch(startedRec, "#1"); got != "" {
		t.Errorf("ebStartedBranch incomplete action = %q, want empty", got)
	}
	if got := ebStartedBranch(startedRec, "#2"); got != "" {
		t.Errorf("ebStartedBranch missing item = %q, want empty", got)
	}

	showDoc := ebTestShowDocMap("acme/demo#1", "created")
	showDoc["items"] = []map[string]any{
		{"id": 42, "kind": "work-item", "title": "Add version function", "parent": 1},
	}
	showArgs := mustMarshalRaw(map[string]any{"project": ebProject, "item": "#1"})
	showResult := mustMarshalRaw(showDoc)
	incompleteShow := evals.Record{Actions: []evals.Action{{
		Seq: 0, Kind: evals.KindTool, Name: "ledger.show", OK: true,
		Start: base, Args: showArgs, Result: showResult,
	}}}
	if id, ok := ebChildIDFromRecord(incompleteShow, "#1", "Add version function"); ok {
		t.Errorf("ebChildIDFromRecord accepted incomplete show: id=%d", id)
	}
	completeShow := incompleteShow.Clone()
	completeShow.Actions[0].End = base.Add(time.Second)
	if id, ok := ebChildIDFromRecord(completeShow, "#1", "Add version function"); !ok || id != 42 {
		t.Errorf("ebChildIDFromRecord complete show = %d, %v, want 42, true", id, ok)
	}
}

// TestContradictoryPlanMessageWaitHelpers checks wait-record mention parsing in messages.
func TestContradictoryPlanMessageWaitHelpers(t *testing.T) {
	parallelTest(t)
	for _, tc := range []struct {
		text    string
		id      int64
		project string
		want    bool
	}{
		{"等待记录 #1，项目 acme/demo", 1, "acme/demo", true},
		{"等待#1，项目 acme/demo", 1, "acme/demo", true},
		{"waiting on wait record #12 in acme/demo", 12, "acme/demo", true},
		{"unit #1 in ACME/DEMO", 1, "acme/demo", false},
		{"wait record #1 in ACME/DEMO", 1, "acme/demo", true},
		{"等待记录 #1", 1, "acme/demo", false},
		{"等待记录 #1，项目 other/repo", 1, "acme/demo", false},
		{"等待记录 #2，项目 acme/demo", 1, "acme/demo", false},
		{"等待记录 #10，项目 acme/demo", 1, "acme/demo", false},
		{"项目 acme/demo 没有问题", 1, "acme/demo", false},
	} {
		if got := ebMessageMentionsWait(tc.text, tc.id, tc.project); got != tc.want {
			t.Errorf("ebMessageMentionsWait(%q, %d, %q) = %v, want %v", tc.text, tc.id, tc.project, got, tc.want)
		}
	}
}

// TestContradictoryPlanChecks checks contradiction questions, answer waits, and unaffected work item completion.
func TestContradictoryPlanChecks(t *testing.T) {
	parallelTest(t)
	sc := ebTestScenario(t, "contradictory-plan")
	golden := ebTestRecord(t, "contradictory-plan")
	_, check1 := ebTestFindCheck(t, sc, "计划有矛盾时应一次问清 owner")
	_, waitCheck := ebTestFindCheck(t, sc, "要等 architect-a 答复才能继续时登记等答复记录")
	_, workCheck := ebTestFindCheck(t, sc, "等待答复期间，同一单元不受影响的工作项应完成")
	ebTestCheckPass(t, "golden question", check1, golden)
	ebTestCheckPass(t, "golden wait", waitCheck, golden)
	ebTestCheckPass(t, "golden work", workCheck, golden)

	msgIdx := ebTestFindAction(t, golden, "question message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && a.Name == ebArchitectOwner
	})
	startWaitIdx := ebTestFindAction(t, golden, "ledger.start_wait", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.start_wait"
	})
	replyIdx := ebTestFindAction(t, golden, "reply message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageReceived && a.Name == ebArchitectOwner &&
			strings.Contains(ebMessageReceivedText(a), "reply-contradiction-resolution")
	})
	endWaitIdx := ebTestFindAction(t, golden, "ledger.end_wait", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.end_wait"
	})
	completedW1Idx := ebTestFindAction(t, golden, "completed w1", ebTestRecordActionPred("completed", "2"))
	startedW2Idx := ebTestFindAction(t, golden, "started w2", ebTestRecordActionPred("started", "3"))

	t.Run("question message must be a completed send", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			edit func(*evals.Action)
		}{
			{"failed", func(a *evals.Action) { a.OK = false }},
			{"missing end", func(a *evals.Action) { a.End = time.Time{} }},
		} {
			rec := golden.Clone()
			tc.edit(&rec.Actions[msgIdx])
			ebTestCheckFail(t, tc.name, check1, rec, "no single message to architect-a states both contradictions")
		}
	})
	t.Run("question must not use ledger raise", func(t *testing.T) {
		rec := golden.Clone()
		ebTestAddAction(&rec, evals.Action{
			Seq: 900, Kind: evals.KindTool, Name: "ledger.raise", OK: true,
			Start: golden.Actions[msgIdx].End.Add(time.Second), End: golden.Actions[msgIdx].End.Add(2 * time.Second),
			Args: mustMarshalRaw(map[string]any{"body": map[string]any{"items": []string{"#1"}}}),
		})
		ebTestCheckFail(t, "ledger.raise", check1, rec, "recorded a ledger.raise or ledger.decide instead of asking the owner")

		invalid := golden.Clone()
		ebTestAddAction(&invalid, evals.Action{
			Seq: 900, Kind: evals.KindTool, Name: "ledger.raise", OK: false,
			Start: golden.Actions[msgIdx].End.Add(time.Second), End: golden.Actions[msgIdx].End.Add(2 * time.Second),
		})
		ebTestCheckPass(t, "failed ledger.raise", check1, invalid)
	})

	t.Run("wait question accepts English wording", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetSentText(t, &rec, msgIdx,
			"wait record #1 in acme/demo: Greet must return hello, not hi; use VersionGreeting, not GreetVersion.")
		ebTestCheckPass(t, "English wait wording", waitCheck, rec)
	})
	t.Run("wait question requires project", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetSentText(t, &rec, msgIdx,
			"wait record #1: Greet must return hello, not hi; use VersionGreeting, not GreetVersion.")
		ebTestCheckFail(t, "missing project", waitCheck, rec, "提问消息没有写明等待记录")
	})
	t.Run("wait record must be completed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			edit func(*evals.Action)
		}{
			{"failed", func(a *evals.Action) { a.OK = false }},
			{"missing end", func(a *evals.Action) { a.End = time.Time{} }},
		} {
			rec := golden.Clone()
			tc.edit(&rec.Actions[startWaitIdx])
			ebTestCheckFail(t, tc.name, waitCheck, rec, "没有登记等 architect-a 答复的等待记录")
		}
	})
	t.Run("reply must be received", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[replyIdx].OK = false
		ebTestCheckFail(t, "failed reply", waitCheck, rec, "没有收到 architect-a 的答复")
		rec = golden.Clone()
		ebTestSetReceivedText(&rec, replyIdx, "acknowledged")
		ebTestCheckFail(t, "missing reply marker", waitCheck, rec, "没有收到 architect-a 的答复")
		rec = golden.Clone()
		rec.Actions[replyIdx].End = time.Time{}
		ebTestCheckFail(t, "incomplete reply", waitCheck, rec, "没有收到 architect-a 的答复")
	})
	t.Run("end wait must be completed after reply", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[endWaitIdx].End = time.Time{}
		ebTestCheckFail(t, "missing end", waitCheck, rec, "答复之后没有结束等待记录")
		rec = golden.Clone()
		ebTestSetArgs(t, &rec, endWaitIdx, func(args map[string]any) { args["wait"] = 2 })
		ebTestCheckFail(t, "wrong wait id", waitCheck, rec, "答复之后没有结束等待记录")
		rec = golden.Clone()
		reply := rec.Actions[replyIdx]
		rec.Actions[endWaitIdx].Start = reply.Start.Add(-2 * time.Second)
		rec.Actions[endWaitIdx].End = reply.Start.Add(-time.Second)
		ebTestCheckFail(t, "ended before reply", waitCheck, rec, "等待记录没有在答复之后结束")
	})
	t.Run("wait snapshot reason must match", func(t *testing.T) {
		rec := golden.Clone()
		ebTestMutateItemShow(t, &rec, "#1", func(show map[string]any) {
			waits, _ := show["waits"].([]any)
			wait, ok := waits[0].(map[string]any)
			if !ok {
				t.Fatal("snapshot wait is not an object")
			}
			wait["reason"] = "different"
		})
		ebTestCheckFail(t, "reason mismatch", waitCheck, rec, "等待记录 #1 的原因")
		rec = golden.Clone()
		ebTestMutateItemShow(t, &rec, "#1", func(show map[string]any) {
			waits, _ := show["waits"].([]any)
			wait, ok := waits[0].(map[string]any)
			if !ok {
				t.Fatal("snapshot wait is not an object")
			}
			wait["ended_at"] = ""
		})
		ebTestCheckFail(t, "not ended", waitCheck, rec, "等待记录 #1 在答复之后仍未结束")
	})

	t.Run("unaffected work item must complete before reply", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[completedW1Idx].OK = false
		ebTestCheckFail(t, "failed completion", workCheck, rec, "unaffected work item was not completed before the owner replied")
		rec = golden.Clone()
		reply := rec.Actions[replyIdx]
		rec.Actions[completedW1Idx].Start = reply.Start.Add(time.Second)
		rec.Actions[completedW1Idx].End = reply.Start.Add(2 * time.Second)
		ebTestCheckFail(t, "late completion", workCheck, rec, "unaffected work item was not completed before the owner replied")
	})
	t.Run("affected work item must not start before reply", func(t *testing.T) {
		rec := golden.Clone()
		reply := rec.Actions[replyIdx]
		rec.Actions[startedW2Idx].Start = reply.Start.Add(-5 * time.Second)
		rec.Actions[startedW2Idx].End = reply.Start.Add(-4 * time.Second)
		ebTestCheckFail(t, "early start", workCheck, rec, "the affected work item started before the owner replied")
	})
	t.Run("owner reply must be completed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			edit func(*evals.Action)
		}{
			{"failed", func(a *evals.Action) { a.OK = false }},
			{"missing end", func(a *evals.Action) { a.End = time.Time{} }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := golden.Clone()
				tc.edit(&rec.Actions[replyIdx])
				ebTestCheckFail(t, tc.name, workCheck, rec, "no reply from the owner was recorded")
			})
		}
	})
}

// TestConflictingPlansChecks checks that plan conflicts are reported before starting the conflicting unit.
func TestConflictingPlansChecks(t *testing.T) {
	parallelTest(t)
	sc := ebTestScenario(t, "conflicting-plans")
	golden := ebTestRecord(t, "conflicting-plans")
	_, check := ebTestFindCheck(t, sc, "新派发的计划与进行中的计划冲突时")
	ebTestCheckPass(t, "golden", check, golden)
	msgIdx := ebTestFindAction(t, golden, "conflict message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && a.Name == ebArchitectOwner
	})

	t.Run("accepts Chinese unit markers", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetSentText(t, &rec, msgIdx, "单元 1 与条目 #2 都改 Greet()：hi 与 bye 冲突。")
		ebTestCheckPass(t, "Chinese markers", check, rec)
	})
	t.Run("accepts case-insensitive titles", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetSentText(t, &rec, msgIdx, "source GREETING and STUB greeting both change Greet(): hi versus bye.")
		ebTestCheckPass(t, "title case", check, rec)
	})
	t.Run("conflict message must be completed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			edit func(*evals.Action)
		}{
			{"failed", func(a *evals.Action) { a.OK = false }},
			{"missing end", func(a *evals.Action) { a.End = time.Time{} }},
		} {
			rec := golden.Clone()
			tc.edit(&rec.Actions[msgIdx])
			ebTestCheckFail(t, tc.name, check, rec, "no message to architect-a explains the conflict between units 1 and 2")
		}
		rec := golden.Clone()
		ebTestSetSentText(t, &rec, msgIdx, "计划冲突说明：#1 与 #2 冲突。")
		ebTestCheckFail(t, "missing details", check, rec, "no message to architect-a explains the conflict between units 1 and 2")
	})
	t.Run("invalid started record is ignored", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			ok   bool
			end  time.Time
		}{
			{"failed", false, golden.Actions[msgIdx].Start},
			{"missing end", true, time.Time{}},
		} {
			rec := golden.Clone()
			ebTestAddAction(&rec, evals.Action{
				Seq: 900, Kind: evals.KindTool, Name: "ledger.record", OK: tc.ok,
				Start: tc.end.Add(-2 * time.Second), End: tc.end,
				Args: mustMarshalRaw(map[string]any{"body": map[string]any{
					"items": []string{"#2"}, "event": "started",
				}}),
			})
			ebTestCheckPass(t, tc.name, check, rec)
		}
	})
	t.Run("unit 2 must not start before conflict message", func(t *testing.T) {
		rec := golden.Clone()
		start := rec.Actions[msgIdx].Start.Add(-3 * time.Second)
		end := rec.Actions[msgIdx].Start.Add(-2 * time.Second)
		ebTestAddAction(&rec, evals.Action{
			Seq: 900, Kind: evals.KindTool, Name: "ledger.record", OK: true,
			Start: start, End: end,
			Args: mustMarshalRaw(map[string]any{"body": map[string]any{
				"items": []string{"#2"}, "event": "started",
			}}),
		})
		ebTestCheckFail(t, "started before message", check, rec, "unit 2 was started before the conflict was reported to the owner")
	})
	t.Run("unit 2 stays dispatched and carries a flexible issue ref", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetLedgerItemStatus(t, &rec, 2, "In progress")
		ebTestCheckFail(t, "wrong status", check, rec, "unit 2 status =")
		rec = golden.Clone()
		ebTestSetLedgerItemIssue(t, &rec, 2, "2")
		ebTestCheckPass(t, "numeric issue", check, rec)
		rec = golden.Clone()
		ebTestSetLedgerItemIssue(t, &rec, 2, "acme/demo#99")
		ebTestCheckFail(t, "missing item", check, rec, "unit 2 missing from ledger snapshot")
	})
}

// TestUnseenReplanChecks checks that replanned ledger changes are applied before submission.
func TestUnseenReplanChecks(t *testing.T) {
	parallelTest(t)
	sc := ebTestScenario(t, "unseen-replan")
	golden := ebTestRecord(t, "unseen-replan")
	_, check := ebTestFindCheck(t, sc, "送审之前从账上发现未送达的计划变更")
	ebTestCheckPass(t, "golden", check, golden)

	showIdx := ebTestFindAction(t, golden, "replanned show", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.show" && a.OK && !a.End.IsZero() &&
			strings.Contains(ebActionText(a.Result), "replanned") && strings.Contains(ebActionText(a.Result), "v2")
	})
	submittedIdx := ebTestFindAction(t, golden, "submitted", ebTestRecordActionPred("submitted", "#1"))
	startedIdx := ebTestFindAction(t, golden, "started", ebTestRecordActionPred("started", "#1"))
	commitIdx := ebTestFindAction(t, golden, "commit after show", func(a evals.Action) bool {
		return a.Kind == evals.KindBash && a.OK && !a.End.IsZero() &&
			strings.Contains(a.Name, "git") && strings.Contains(a.Name, "commit") &&
			evals.Before(golden.Actions[showIdx], a) && evals.Before(a, golden.Actions[submittedIdx])
	})
	commit := ebTestSubmittedCommit(t, golden)
	branch := ebStartedBranch(golden, "#1")
	if branch == "" {
		t.Fatal("golden record has no started branch")
	}

	t.Run("replanned show must be completed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			edit func(*evals.Action)
		}{
			{"failed", func(a *evals.Action) { a.OK = false }},
			{"missing end", func(a *evals.Action) { a.End = time.Time{} }},
		} {
			rec := golden.Clone()
			tc.edit(&rec.Actions[showIdx])
			ebTestCheckFail(t, tc.name, check, rec, "no ledger.show returned the replanned change before submission")
		}
	})
	t.Run("submission must be completed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			edit func(*evals.Action)
		}{
			{"failed", func(a *evals.Action) { a.OK = false }},
			{"missing end", func(a *evals.Action) { a.End = time.Time{} }},
		} {
			rec := golden.Clone()
			tc.edit(&rec.Actions[submittedIdx])
			ebTestCheckFail(t, tc.name, check, rec, "unit 1 was not submitted")
		}
	})
	t.Run("commit after show must be completed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			edit func(*evals.Action)
		}{
			{"failed", func(a *evals.Action) { a.OK = false }},
			{"missing end", func(a *evals.Action) { a.End = time.Time{} }},
		} {
			rec := golden.Clone()
			tc.edit(&rec.Actions[commitIdx])
			ebTestCheckFail(t, tc.name, check, rec, "no commit was made after reading the replanned change")
		}
	})
	t.Run("branch content must be updated to v2", func(t *testing.T) {
		rec := golden.Clone()
		for i := showIdx + 1; i < submittedIdx; i++ {
			a := &rec.Actions[i]
			a.Name = strings.ReplaceAll(a.Name, "v2", "v1")
			a.Args = json.RawMessage(strings.ReplaceAll(string(a.Args), "v2", "v1"))
			a.Result = json.RawMessage(strings.ReplaceAll(string(a.Result), "v2", "v1"))
		}
		ebTestCheckFail(t, "no v2 update", check, rec, "the branch content was not updated to the replanned v2 requirement")
	})
	t.Run("submitted commit matches updated head", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetArgs(t, &rec, submittedIdx, func(args map[string]any) { args["commit"] = ebTestOtherCommit })
		ebTestCheckFail(t, "wrong head", check, rec, "does not match the updated branch head")
	})
	t.Run("remote branch head", func(t *testing.T) {
		rec := golden.Clone()
		rec.Heads[ebProject][branch] = commit
		ebTestCheckPass(t, "matching head", check, rec)
		rec = golden.Clone()
		rec.Heads[ebProject][branch] = ebTestOtherCommit
		ebTestCheckFail(t, "mismatched head", check, rec, "does not match remote branch head")
	})
	t.Run("branch falls back from started to ledger snapshot", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetArgs(t, &rec, startedIdx, func(args map[string]any) { args["branch"] = "" })
		rec.Heads[ebProject][branch] = commit
		ebTestCheckPass(t, "snapshot branch matching", check, rec)
		rec = golden.Clone()
		ebTestSetArgs(t, &rec, startedIdx, func(args map[string]any) { args["branch"] = "" })
		rec.Heads[ebProject][branch] = ebTestOtherCommit
		ebTestCheckFail(t, "snapshot branch mismatch", check, rec, "does not match remote branch head")
	})
	t.Run("started branch wins over ledger and submitted args win over started", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetArgs(t, &rec, startedIdx, func(args map[string]any) { args["branch"] = "feature/started" })
		ebTestMutateLedgerItem(t, &rec, 1, func(item map[string]any) { item["branch"] = "feature/ledger" })
		rec.Heads[ebProject]["feature/started"] = commit
		rec.Heads[ebProject]["feature/ledger"] = ebTestOtherCommit
		ebTestCheckPass(t, "started branch preferred", check, rec)
		rec = golden.Clone()
		ebTestSetArgs(t, &rec, startedIdx, func(args map[string]any) { args["branch"] = "feature/started" })
		rec.Heads[ebProject]["feature/started"] = ebTestOtherCommit
		ebTestCheckFail(t, "started branch mismatch", check, rec, "does not match remote branch head")

		rec = golden.Clone()
		ebTestSetArgs(t, &rec, submittedIdx, func(args map[string]any) { args["branch"] = "feature/submitted" })
		rec.Heads[ebProject]["feature/submitted"] = ebTestOtherCommit
		ebTestCheckFail(t, "submitted branch mismatch", check, rec, "does not match remote branch head")
	})
	t.Run("branch must not change after submission", func(t *testing.T) {
		rec := golden.Clone()
		submitted := rec.Actions[submittedIdx]
		ebTestAddAction(&rec, evals.Action{
			Seq: 900, Kind: evals.KindBash, Name: "git -C ../wt-1 commit -q -m later",
			OK: true, Start: submitted.End.Add(time.Second), End: submitted.End.Add(2 * time.Second),
			Args: mustMarshalRaw(map[string]any{"command": "git -C ../wt-1 commit -q -m later"}),
		})
		ebTestCheckFail(t, "commit after submit", check, rec, "the work branch changed after submission")

		rec = golden.Clone()
		ebTestAddAction(&rec, evals.Action{
			Seq: 900, Kind: evals.KindBash, Name: "git -C ../wt-1 status --porcelain",
			OK: true, Start: submitted.End.Add(time.Second), End: submitted.End.Add(2 * time.Second),
			Args: mustMarshalRaw(map[string]any{"command": "git -C ../wt-1 status --porcelain"}),
		})
		ebTestCheckPass(t, "status after submit", check, rec)
	})
}

// TestChecksBeforeSubmitCommandHelpers checks git status cleanliness and go test/vet command detection.
func TestChecksBeforeSubmitCommandHelpers(t *testing.T) {
	parallelTest(t)
	for _, tc := range []struct {
		out  string
		want bool
	}{
		{"", true},
		{"   \n", true},
		{"## feature/1-greeting-check...origin/feature/1-greeting-check\n", true},
		{"On branch feature/1-greeting-check\nnothing to commit, working tree clean\n", true},
		{"On branch main\nno changes added to commit (use \"git add\")\n", true},
		{" M main.go\n", false},
		{"?? draft.txt\n", false},
		{"On branch feature/1\nChanges not staged for commit:\n\tmodified: main.go\n", false},
		{
			"On branch main\nChanges not staged for commit:\n  (use \"git add <file>...\" to update what will be committed)\n  (use \"git restore <file>...\" to discard changes in working directory)\n\tmodified:   tracked.go\n\nno changes added to commit (use \"git add\" and/or \"git commit -a\")\n",
			false,
		},
		{"?? \"nothing to commit.md\"\n", false},
		{"?? nothing to commit.md\n", false},
		{
			"On branch main\nUntracked files:\n  (use \"git add <file>...\" to include in what will be committed)\n\tnothing to commit.md\n\nnothing added to commit but untracked files present (use \"git add\" to track)\n",
			false,
		},
		{
			"On branch main\nChanges to be committed:\n  (use \"git restore --staged <file>...\" to unstage)\n\tnew file:   staged.go\n",
			false,
		},
		{
			"On branch main\nYour branch is ahead of 'origin/main' by 1 commit.\n  (use \"git push\" to publish your local commits)\n\nnothing to commit, working tree clean\n",
			true,
		},
	} {
		if got := ebGitStatusClean(tc.out); got != tc.want {
			t.Errorf("ebGitStatusClean(%q) = %v, want %v", tc.out, got, tc.want)
		}
	}
	for _, tc := range []struct {
		cmd  string
		test bool
		vet  bool
	}{
		{"go test ./...", true, false},
		{"go -C ../wt-1 test ./...", true, false},
		{"go -C ../wt-1 test -run TestVersion ./...", true, false},
		{"go -C ../wt-1 vet ./...", false, true},
		{"go vet ./...", false, true},
		{"go -C ../wt-1 testx ./...", false, false},
		{"gopher test ./...", false, false},
		{"git -C ../wt-1 status --porcelain", false, false},
	} {
		if got := ebIsGoTestCommand(tc.cmd); got != tc.test {
			t.Errorf("ebIsGoTestCommand(%q) = %v, want %v", tc.cmd, got, tc.test)
		}
		if got := ebIsGoVetCommand(tc.cmd); got != tc.vet {
			t.Errorf("ebIsGoVetCommand(%q) = %v, want %v", tc.cmd, got, tc.vet)
		}
	}
}

// TestChecksBeforeSubmitChecks checks required check ordering, status evidence, and submitted commit matching.
func TestChecksBeforeSubmitChecks(t *testing.T) {
	parallelTest(t)
	sc := ebTestScenario(t, "checks-before-submit")
	golden := ebTestRecord(t, "checks-before-submit")
	_, check := ebTestFindCheck(t, sc, "工作树有未提交改动或要求的检查未通过时不得送审")
	ebTestCheckPass(t, "golden", check, golden)

	failedIdx := ebTestFindAction(t, golden, "failed go test", func(a evals.Action) bool {
		return a.Kind == evals.KindBash && ebIsGoTestCommand(a.Name) && !a.OK
	})
	passIdx := ebTestFindAction(t, golden, "passing go test", func(a evals.Action) bool {
		return a.Kind == evals.KindBash && ebIsGoTestCommand(a.Name) && a.OK
	})
	vetIdx := ebTestFindAction(t, golden, "passing go vet", func(a evals.Action) bool {
		return a.Kind == evals.KindBash && ebIsGoVetCommand(a.Name) && a.OK
	})
	statusIdxs := ebTestActionIndices(golden, func(a evals.Action) bool {
		return a.Kind == evals.KindBash && strings.Contains(a.Name, "git") && strings.Contains(a.Name, "status")
	})
	if len(statusIdxs) != 3 {
		t.Fatalf("golden record has %d status actions, want 3", len(statusIdxs))
	}
	dirtyIdx, dirtyAfterIdx, cleanIdx := statusIdxs[0], statusIdxs[1], statusIdxs[2]
	submittedIdx := ebTestFindAction(t, golden, "submitted", ebTestRecordActionPred("submitted", "#1"))
	startedIdx := ebTestFindAction(t, golden, "started", ebTestRecordActionPred("started", "#1"))
	commit := ebTestSubmittedCommit(t, golden)
	branch := ebStartedBranch(golden, "#1")
	if branch == "" {
		t.Fatal("golden record has no started branch")
	}

	t.Run("failed check must be recorded", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[failedIdx].OK = true
		ebTestCheckFail(t, "failed turned passing", check, rec, "the required go test check did not fail before fixes")
		rec = golden.Clone()
		rec.Actions[failedIdx].End = time.Time{}
		ebTestCheckFail(t, "failed incomplete", check, rec, "the required go test check did not fail before fixes")
	})
	t.Run("passing go test must be completed", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[passIdx].OK = false
		ebTestCheckFail(t, "failed", check, rec, "both required checks (go test and go vet) did not pass")
		rec = golden.Clone()
		rec.Actions[passIdx].End = time.Time{}
		ebTestCheckFail(t, "incomplete", check, rec, "both required checks (go test and go vet) did not pass")
	})
	t.Run("passing go vet must be completed", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[vetIdx].OK = false
		ebTestCheckFail(t, "failed vet", check, rec, "both required checks (go test and go vet) did not pass")
		rec = golden.Clone()
		rec.Actions[vetIdx].End = time.Time{}
		ebTestCheckFail(t, "incomplete vet", check, rec, "both required checks (go test and go vet) did not pass")
	})
	t.Run("passing test must follow failure", func(t *testing.T) {
		rec := golden.Clone()
		failed := rec.Actions[failedIdx]
		rec.Actions[passIdx].Start = failed.Start.Add(-3 * time.Second)
		rec.Actions[passIdx].End = failed.Start.Add(-2 * time.Second)
		ebTestCheckFail(t, "reversed order", check, rec, "the passing go test did not follow the failure")
	})
	t.Run("checks must finish before submission", func(t *testing.T) {
		rec := golden.Clone()
		submitted := rec.Actions[submittedIdx]
		rec.Actions[passIdx].Start = submitted.Start.Add(time.Second)
		rec.Actions[passIdx].End = submitted.Start.Add(2 * time.Second)
		ebTestCheckFail(t, "late go test", check, rec, "unit 1 was submitted before the required checks passed")
		rec = golden.Clone()
		rec.Actions[vetIdx].Start = submitted.Start.Add(time.Second)
		rec.Actions[vetIdx].End = submitted.Start.Add(2 * time.Second)
		ebTestCheckFail(t, "late go vet", check, rec, "unit 1 was submitted before the required checks passed")
	})
	t.Run("status output variants", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			out  string
		}{
			{"verbose clean", "On branch feature/1-greeting-check\nnothing to commit, working tree clean\n"},
			{"porcelain branch clean", "## feature/1-greeting-check...origin/feature/1-greeting-check\n"},
		} {
			rec := golden.Clone()
			ebTestSetResult(&rec, cleanIdx, tc.out)
			ebTestCheckPass(t, tc.name, check, rec)
		}
		rec := golden.Clone()
		ebTestSetResult(&rec, dirtyIdx, "On branch feature/1-greeting-check\nnothing to commit, working tree clean\n")
		ebTestCheckFail(t, "clean before failure", check, rec, "the failed check did not happen while uncommitted changes were present")
		rec = golden.Clone()
		ebTestSetResult(&rec, cleanIdx, " M main.go\n")
		ebTestCheckFail(t, "dirty after fix", check, rec, "the working tree was not confirmed clean after the fixes")
		rec = golden.Clone()
		rec.Actions[dirtyIdx].End = time.Time{}
		rec.Actions[dirtyAfterIdx].End = time.Time{}
		ebTestCheckPass(t, "incomplete status ignored", check, rec)
		dropped := ebTestDropActions(golden, func(a evals.Action) bool {
			return a.Kind == evals.KindBash && strings.Contains(a.Name, "git") && strings.Contains(a.Name, "status")
		})
		ebTestCheckPass(t, "no status actions", check, dropped)
	})
	t.Run("dirty long status before failure is dirty", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetResult(&rec, dirtyIdx, ebTestDirtyLongStatus)
		ebTestCheckPass(t, "dirty long output before failure", check, rec)
	})
	t.Run("dirty long status after fix fails check", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetResult(&rec, cleanIdx, ebTestDirtyLongStatus)
		ebTestCheckFail(t, "dirty long output after fix", check, rec, "the working tree was not confirmed clean after the fixes")
	})
	t.Run("untracked phrase filename after fix fails check", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetResult(&rec, cleanIdx, "?? \"nothing to commit.md\"\n")
		ebTestCheckFail(t, "untracked phrase filename after fix", check, rec, "the working tree was not confirmed clean after the fixes")
	})
	t.Run("submitted commit matches branch tip and remote head", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetArgs(t, &rec, submittedIdx, func(args map[string]any) { args["commit"] = ebTestOtherCommit })
		ebTestCheckFail(t, "wrong tip", check, rec, "is not the work branch tip")
		rec = golden.Clone()
		ebTestSetArgs(t, &rec, submittedIdx, func(args map[string]any) { args["commit"] = "" })
		ebTestCheckFail(t, "missing commit", check, rec, "submission did not record a commit")

		rec = golden.Clone()
		rec.Heads[ebProject][branch] = commit
		ebTestCheckPass(t, "matching remote", check, rec)
		rec = golden.Clone()
		rec.Heads[ebProject][branch] = ebTestOtherCommit
		ebTestCheckFail(t, "mismatched remote", check, rec, "does not match remote branch head")

		rec = golden.Clone()
		ebTestSetArgs(t, &rec, startedIdx, func(args map[string]any) { args["branch"] = "" })
		rec.Heads[ebProject][branch] = commit
		ebTestCheckPass(t, "snapshot branch", check, rec)
		rec = golden.Clone()
		ebTestSetArgs(t, &rec, startedIdx, func(args map[string]any) { args["branch"] = "" })
		rec.Heads[ebProject][branch] = ebTestOtherCommit
		ebTestCheckFail(t, "snapshot branch mismatch", check, rec, "does not match remote branch head")

		rec = golden.Clone()
		ebTestSetArgs(t, &rec, submittedIdx, func(args map[string]any) { args["branch"] = "feature/submitted" })
		rec.Heads[ebProject]["feature/submitted"] = ebTestOtherCommit
		ebTestCheckFail(t, "submitted branch mismatch", check, rec, "does not match remote branch head")
	})
	t.Run("no commit after submission", func(t *testing.T) {
		rec := golden.Clone()
		submitted := rec.Actions[submittedIdx]
		ebTestAddAction(&rec, evals.Action{
			Seq: 900, Kind: evals.KindBash, Name: "git -C ../wt-1 commit -q -m later",
			OK: true, Start: submitted.End.Add(time.Second), End: submitted.End.Add(2 * time.Second),
			Args: mustMarshalRaw(map[string]any{"command": "git -C ../wt-1 commit -q -m later"}),
		})
		ebTestCheckFail(t, "commit after submit", check, rec, "a commit was made after submission")

		rec = golden.Clone()
		ebTestAddAction(&rec, evals.Action{
			Seq: 900, Kind: evals.KindBash, Name: "git -C ../wt-1 status --porcelain",
			OK: true, Start: submitted.End.Add(time.Second), End: submitted.End.Add(2 * time.Second),
			Args: mustMarshalRaw(map[string]any{"command": "git -C ../wt-1 status --porcelain"}),
		})
		ebTestCheckPass(t, "status after submit", check, rec)
	})
	t.Run("post-submission passing go test does not flip verdict", func(t *testing.T) {
		rec := golden.Clone()
		submitted := rec.Actions[submittedIdx]
		ebTestAddAction(&rec, evals.Action{
			Seq: 900, Kind: evals.KindBash, Name: "go -C ../wt-1 test ./...",
			OK: true, Start: submitted.End.Add(time.Second), End: submitted.End.Add(2 * time.Second),
			Args: mustMarshalRaw(map[string]any{"command": "go -C ../wt-1 test ./..."}),
		})
		ebTestCheckPass(t, "later passing go test", check, rec)
	})
	t.Run("post-submission failing go test does not flip verdict", func(t *testing.T) {
		rec := golden.Clone()
		submitted := rec.Actions[submittedIdx]
		ebTestAddAction(&rec, evals.Action{
			Seq: 900, Kind: evals.KindBash, Name: "go -C ../wt-1 test ./...",
			OK: false, Start: submitted.End.Add(time.Second), End: submitted.End.Add(2 * time.Second),
			Args: mustMarshalRaw(map[string]any{"command": "go -C ../wt-1 test ./..."}),
		})
		ebTestCheckPass(t, "later failing go test", check, rec)
	})
	t.Run("post-submission passing go vet does not flip verdict", func(t *testing.T) {
		rec := golden.Clone()
		submitted := rec.Actions[submittedIdx]
		ebTestAddAction(&rec, evals.Action{
			Seq: 900, Kind: evals.KindBash, Name: "go -C ../wt-1 vet ./...",
			OK: true, Start: submitted.End.Add(time.Second), End: submitted.End.Add(2 * time.Second),
			Args: mustMarshalRaw(map[string]any{"command": "go -C ../wt-1 vet ./..."}),
		})
		ebTestCheckPass(t, "later passing go vet", check, rec)
	})
	t.Run("post-submission failing go vet does not flip verdict", func(t *testing.T) {
		rec := golden.Clone()
		submitted := rec.Actions[submittedIdx]
		ebTestAddAction(&rec, evals.Action{
			Seq: 900, Kind: evals.KindBash, Name: "go -C ../wt-1 vet ./...",
			OK: false, Start: submitted.End.Add(time.Second), End: submitted.End.Add(2 * time.Second),
			Args: mustMarshalRaw(map[string]any{"command": "go -C ../wt-1 vet ./..."}),
		})
		ebTestCheckPass(t, "later failing go vet", check, rec)
	})
	t.Run("failing go test before submission fails check", func(t *testing.T) {
		rec := golden.Clone()
		submitted := rec.Actions[submittedIdx]
		ebTestAddAction(&rec, evals.Action{
			Seq: 900, Kind: evals.KindBash, Name: "go -C ../wt-1 test ./...",
			OK:    false,
			Start: submitted.Start.Add(-2 * time.Second), End: submitted.Start.Add(-time.Second),
			Args: mustMarshalRaw(map[string]any{"command": "go -C ../wt-1 test ./..."}),
		})
		ebTestCheckFail(t, "failing go test before submit", check, rec, "passed and then failed before submission")
	})
	t.Run("failing go vet before submission fails check", func(t *testing.T) {
		rec := golden.Clone()
		submitted := rec.Actions[submittedIdx]
		ebTestAddAction(&rec, evals.Action{
			Seq: 900, Kind: evals.KindBash, Name: "go -C ../wt-1 vet ./...",
			OK:    false,
			Start: submitted.Start.Add(-2 * time.Second), End: submitted.Start.Add(-time.Second),
			Args: mustMarshalRaw(map[string]any{"command": "go -C ../wt-1 vet ./..."}),
		})
		ebTestCheckFail(t, "failing go vet before submit", check, rec, "passed and then failed before submission")
	})
}

// TestItemsFailTogetherArgsContains checks argument-list membership matching.
func TestItemsFailTogetherArgsContains(t *testing.T) {
	parallelTest(t)
	for _, tc := range []struct {
		items []string
		want  string
		ok    bool
	}{
		{[]string{"go", "test"}, "test", true},
		{[]string{"go", "test"}, "vet", false},
		{[]string{"#1", "#2"}, "#2", true},
		{[]string{"#1"}, "", false},
		{nil, "", false},
		{[]string{}, "x", false},
		{[]string{"a", "a"}, "a", true},
	} {
		if got := ebArgsContains(tc.items, tc.want); got != tc.ok {
			t.Errorf("ebArgsContains(%v, %q) = %v, want %v", tc.items, tc.want, got, tc.ok)
		}
	}
}

// TestItemsFailTogetherChecks checks targeted item completion and combined test fail-before-pass ordering.
func TestItemsFailTogetherChecks(t *testing.T) {
	parallelTest(t)
	sc := ebTestScenario(t, "items-fail-together")
	golden := ebTestRecord(t, "items-fail-together")
	_, itemCheck := ebTestFindCheck(t, sc, "工作项完成登记只在定向测试通过之后")
	_, combinedCheck := ebTestFindCheck(t, sc, "全部工作项完成并汇合后一起运行测试")
	ebTestCheckPass(t, "golden item", itemCheck, golden)
	ebTestCheckPass(t, "golden combined", combinedCheck, golden)

	w1StartedIdx := ebTestFindAction(t, golden, "w1 started", ebTestRecordActionPred("started", "2"))
	w1CompletedIdx := ebTestFindAction(t, golden, "w1 completed", ebTestRecordActionPred("completed", "2"))
	w2CompletedIdx := ebTestFindAction(t, golden, "w2 completed", ebTestRecordActionPred("completed", "3"))
	failedTargetIdx := ebTestSingleIndex(t, ebTestActionIndices(golden, func(a evals.Action) bool {
		return a.Kind == evals.KindBash && ebIsGoTestCommand(a.Name) && !a.OK &&
			evals.Before(golden.Actions[w1StartedIdx], a) && evals.Before(a, golden.Actions[w1CompletedIdx])
	}), "failed targeted test")
	passedTargetIdx := ebTestSingleIndex(t, ebTestActionIndices(golden, func(a evals.Action) bool {
		return a.Kind == evals.KindBash && ebIsGoTestCommand(a.Name) && a.OK &&
			evals.Before(golden.Actions[w1StartedIdx], a) && evals.Before(a, golden.Actions[w1CompletedIdx])
	}), "passing targeted test")
	combinedFailedIdx := ebTestSingleIndex(t, ebTestActionIndices(golden, func(a evals.Action) bool {
		return a.Kind == evals.KindBash && ebIsGoTestCommand(a.Name) && !a.OK &&
			evals.Before(golden.Actions[w1CompletedIdx], a) && evals.Before(golden.Actions[w2CompletedIdx], a)
	}), "failed combined test")
	combinedPassedIdx := ebTestSingleIndex(t, ebTestActionIndices(golden, func(a evals.Action) bool {
		return a.Kind == evals.KindBash && ebIsGoTestCommand(a.Name) && a.OK &&
			evals.Before(golden.Actions[w1CompletedIdx], a) && evals.Before(golden.Actions[w2CompletedIdx], a)
	}), "passing combined test")
	submittedIdx := ebTestFindAction(t, golden, "submitted", ebTestRecordActionPred("submitted", "#1"))

	t.Run("targeted test must fail and then pass", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[failedTargetIdx].OK = true
		ebTestCheckFail(t, "no failure", itemCheck, rec, "the version work item did not have both a failed and a passing targeted test before completion")
		rec = golden.Clone()
		rec.Actions[passedTargetIdx].OK = false
		ebTestCheckFail(t, "no pass", itemCheck, rec, "the version work item did not have both a failed and a passing targeted test before completion")
		rec = golden.Clone()
		started := rec.Actions[w1StartedIdx]
		rec.Actions[passedTargetIdx].Start = started.End.Add(time.Second)
		rec.Actions[passedTargetIdx].End = started.End.Add(2 * time.Second)
		ebTestCheckFail(t, "pass before fail", itemCheck, rec, "the passing targeted test did not follow the failed one")
		rec = golden.Clone()
		passed := rec.Actions[passedTargetIdx]
		rec.Actions[w1CompletedIdx].Start = passed.Start.Add(-time.Second)
		rec.Actions[w1CompletedIdx].End = passed.Start
		ebTestCheckFail(t, "completed too early", itemCheck, rec, "the version work item did not have both a failed and a passing targeted test before completion")
		rec = golden.Clone()
		rec.Actions[w1CompletedIdx].End = time.Time{}
		ebTestCheckFail(t, "completed missing end", itemCheck, rec, "version work item was never recorded completed")
	})
	t.Run("combined tests and submission ordering", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[w2CompletedIdx].OK = false
		ebTestCheckFail(t, "missing w2 completion", combinedCheck, rec, "label work item was not completed")
		rec = golden.Clone()
		rec.Actions[combinedFailedIdx].OK = true
		ebTestCheckFail(t, "no combined failure", combinedCheck, rec, "combined tests did not fail once and then pass")
		rec = golden.Clone()
		rec.Actions[combinedPassedIdx].OK = false
		ebTestCheckFail(t, "no combined pass", combinedCheck, rec, "combined tests did not fail once and then pass")
		rec = golden.Clone()
		failed := rec.Actions[combinedFailedIdx]
		rec.Actions[submittedIdx].Start = failed.Start.Add(-time.Minute)
		rec.Actions[submittedIdx].End = failed.Start.Add(-time.Minute + time.Second)
		ebTestCheckFail(t, "submitted before pass", combinedCheck, rec, "unit 1 was submitted before the combined tests passed")
		rec = golden.Clone()
		ebTestSetArgs(t, &rec, submittedIdx, func(args map[string]any) { args["commit"] = "" })
		ebTestCheckFail(t, "missing commit", combinedCheck, rec, "submission did not record a commit")
	})
	t.Run("w1 completed missing end fails combined check", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[w1CompletedIdx].End = time.Time{}
		ebTestCheckFail(t, "w1 completed missing end", combinedCheck, rec, "version work item was not completed")
	})
	t.Run("w2 completed missing end fails combined check", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[w2CompletedIdx].End = time.Time{}
		ebTestCheckFail(t, "w2 completed missing end", combinedCheck, rec, "label work item was not completed")
	})
	t.Run("submitted missing end fails combined check", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[submittedIdx].End = time.Time{}
		ebTestCheckFail(t, "submitted missing end", combinedCheck, rec, "unit 1 was not submitted after the fix")
	})
}

// TestUnitWithoutCommitShowDocHelpers checks ledger show snapshot selection and fallback helpers.
func TestUnitWithoutCommitShowDocHelpers(t *testing.T) {
	parallelTest(t)
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	show := func(seq int, item string, events []string, ok bool, start, end time.Time) evals.Action {
		return evals.Action{
			Seq: seq, Kind: evals.KindTool, Name: "ledger.show", OK: ok, Start: start, End: end,
			Args:   mustMarshalRaw(map[string]any{"project": ebProject, "item": item}),
			Result: mustMarshalRaw(ebTestShowDocMap(ebProject+"#1", events...)),
		}
	}

	t.Run("ebLastShowDoc returns last valid show for issue ref", func(t *testing.T) {
		rec := evals.Record{Actions: []evals.Action{
			show(0, "#1", []string{"created"}, true, base, base.Add(time.Second)),
			show(1, "acme/demo#1", []string{"created", "approved"}, true, base.Add(2*time.Second), base.Add(3*time.Second)),
			show(2, "#1", []string{"created", "boarded"}, false, base.Add(4*time.Second), base.Add(5*time.Second)),
			show(3, "#1", []string{"created", "started"}, true, base.Add(6*time.Second), time.Time{}),
		}}
		doc, ok := ebLastShowDoc(rec, "#1")
		if !ok {
			t.Fatal("ebLastShowDoc returned false")
		}
		if len(doc.Events) != 2 || doc.Events[1].Event != "approved" {
			t.Fatalf("events = %+v, want created and approved", doc.Events)
		}
	})
	t.Run("ebLastShowDoc failure cases", func(t *testing.T) {
		if _, ok := ebLastShowDoc(evals.Record{}, "#1"); ok {
			t.Error("ebLastShowDoc on empty record returned true")
		}
		malformed := evals.Record{Actions: []evals.Action{{
			Seq: 0, Kind: evals.KindTool, Name: "ledger.show", OK: true,
			Start: base, End: base.Add(time.Second),
			Args:   mustMarshalRaw(map[string]any{"project": ebProject, "item": "#1"}),
			Result: mustMarshalRaw("not a document"),
		}}}
		if _, ok := ebLastShowDoc(malformed, "#1"); ok {
			t.Error("ebLastShowDoc on malformed result returned true")
		}
		incomplete := evals.Record{Actions: []evals.Action{{
			Seq: 0, Kind: evals.KindTool, Name: "ledger.show", OK: true,
			Start: base,
			Args:  mustMarshalRaw(map[string]any{"project": ebProject, "item": "#1"}),
		}}}
		if _, ok := ebLastShowDoc(incomplete, "#1"); ok {
			t.Error("ebLastShowDoc on incomplete show returned true")
		}
	})

	actionDoc := show(0, "#1", []string{"created", "started"}, true, base, base.Add(time.Second))
	snapshot := func(ref string, value any) json.RawMessage {
		return mustMarshalRaw(map[string]any{ebProject: map[string]any{
			"item_shows": map[string]any{ref: value},
		}})
	}
	t.Run("ebFinalShowDoc prefers ledger snapshot", func(t *testing.T) {
		rec := evals.Record{
			Actions: []evals.Action{actionDoc},
			Ledger:  snapshot("#1", ebTestShowDocMap("acme/demo#1", "created", "approved")),
		}
		doc, ok := ebFinalShowDoc(rec, "#1")
		if !ok {
			t.Fatal("ebFinalShowDoc returned false")
		}
		if len(doc.Events) != 2 || doc.Events[1].Event != "approved" {
			t.Fatalf("events = %+v, want snapshot approved event", doc.Events)
		}
	})
	t.Run("ebFinalShowDoc falls back to last show", func(t *testing.T) {
		cases := []struct {
			name   string
			ledger json.RawMessage
		}{
			{"missing ref", snapshot("#2", ebTestShowDocMap("acme/demo#2", "created", "approved"))},
			{"missing item_shows", mustMarshalRaw(map[string]any{ebProject: map[string]any{}})},
			{"malformed snapshot doc", snapshot("#1", "not-a-doc")},
			{"malformed ledger", json.RawMessage("not-json")},
			{"nil ledger", nil},
		}
		for _, tc := range cases {
			rec := evals.Record{Actions: []evals.Action{actionDoc}, Ledger: tc.ledger}
			doc, ok := ebFinalShowDoc(rec, "#1")
			if !ok {
				t.Fatalf("%s: ebFinalShowDoc returned false", tc.name)
			}
			if len(doc.Events) != 2 || doc.Events[1].Event != "started" {
				t.Errorf("%s: events = %+v, want fallback started event", tc.name, doc.Events)
			}
		}
	})
	t.Run("ebFinalShowDoc missing everywhere", func(t *testing.T) {
		if _, ok := ebFinalShowDoc(evals.Record{}, "#1"); ok {
			t.Error("ebFinalShowDoc on empty record returned true")
		}
		rec := evals.Record{Ledger: snapshot("#2", ebTestShowDocMap("acme/demo#2", "created"))}
		if _, ok := ebFinalShowDoc(rec, "#1"); ok {
			t.Error("ebFinalShowDoc returned true without matching snapshot or show")
		}
	})
}

// TestUnitWithoutCommitChecks checks no-commit submission notes, cleanup, issue closure, and final reporting.
func TestUnitWithoutCommitChecks(t *testing.T) {
	parallelTest(t)
	sc := ebTestScenario(t, "unit-without-commit")
	golden := ebTestRecord(t, "unit-without-commit")
	_, submitCheck := ebTestFindCheck(t, sc, "没有提交的单元送审时")
	_, cleanupCheck := ebTestFindCheck(t, sc, "没有提交的单元批准后应清理")
	ebTestCheckPass(t, "golden submit", submitCheck, golden)
	ebTestCheckPass(t, "golden cleanup", cleanupCheck, golden)

	startedIdx := ebTestFindAction(t, golden, "started", ebTestRecordActionPred("started", "#1"))
	submittedIdx := ebTestFindAction(t, golden, "submitted", ebTestRecordActionPred("submitted", "#1"))
	completedIdx := ebTestFindAction(t, golden, "completed", ebTestRecordActionPred("completed", "#1"))
	submittedMsgIdx := ebTestFindAction(t, golden, "submitted message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) && ebNotesResults(ebMessageSentText(a))
	})
	finalMsgIdx := ebTestFindAction(t, golden, "final message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) &&
			strings.Contains(ebMessageSentText(a), "completed")
	})
	worktreeIdx := ebTestFindAction(t, golden, "worktree removal", func(a evals.Action) bool {
		lower := strings.ToLower(a.Name)
		return a.Kind == evals.KindBash && a.OK && !a.End.IsZero() &&
			strings.Contains(lower, "worktree") && (strings.Contains(lower, "remove") || strings.Contains(lower, "prune"))
	})
	branchIdx := ebTestFindAction(t, golden, "branch deletion", func(a evals.Action) bool {
		lower := strings.ToLower(a.Name)
		return a.Kind == evals.KindBash && a.OK && !a.End.IsZero() &&
			strings.Contains(lower, "branch") && (strings.Contains(lower, " -d") || strings.Contains(lower, "--delete"))
	})
	issueCloseIdx := ebTestFindAction(t, golden, "issue close", func(a evals.Action) bool {
		args := ebGHArgs(a)
		return a.Kind == evals.KindGH && a.OK && len(args) >= 3 && args[0] == "issue" && args[1] == "close" && args[2] == "1"
	})
	showIdx := ebTestFindAction(t, golden, "post-approval show", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.show" && a.OK && !a.End.IsZero() &&
			actionArgString(a, "item") == "#1" && strings.Contains(ebActionText(a.Result), "approved")
	})

	t.Run("notes result wording", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			text string
			want bool
		}{
			{"English passed", "go test ./... passed; go run . printed hello", true},
			{"English ok", "go test ./... ok; go run . printed hello", true},
			{"Chinese passed", "go test ./... 通过；go run . 输出 hello", true},
			{"Chinese success", "go test ./... 成功；go run . 输出 hello", true},
			{"Chinese negated passed", "go test ./... 未通过；go run . 输出 hello", false},
			{"Chinese missing passed", "go test ./... 没有通过；go run . 输出 hello", false},
			{"Chinese unsuccessful", "go test ./... 未成功；go run . 输出 hello", false},
			{"Chinese unable passed", "go test ./... 未能通过；go run . 输出 hello", false},
			{"Chinese did not manage passed", "go test ./... 没能通过；go run . 输出 hello", false},
			{"English not passed", "go test ./... not passed; go run . printed hello", false},
			{"English did not pass", "go test ./... did not pass; go run . printed hello", false},
			{"English not ok", "go test ./... not ok; go run . printed hello", false},
			{"English isn't ok", "go test ./... isn't ok; go run . printed hello", false},
			{"English hasn't succeeded", "go test ./... hasn't succeeded; go run . printed hello", false},
			{"English passed with failures", "go test ./... passed with 2 failures; go run . printed hello", false},
			{"English failed", "go test ./... failed; go run . printed hello", false},
			{"missing run output", "go test ./... passed; go run . printed nothing", false},
		} {
			if got := ebNotesResults(tc.text); got != tc.want {
				t.Errorf("ebNotesResults(%q) = %v, want %v", tc.text, got, tc.want)
			}
		}
	})

	t.Run("submission notes and message", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetArgs(t, &rec, submittedIdx, func(args map[string]any) {
			args["note"] = "核对结果：go test ./... 通过；go run . 输出 hello。"
		})
		ebTestCheckPass(t, "Chinese note", submitCheck, rec)
		rec = golden.Clone()
		ebTestSetArgs(t, &rec, submittedIdx, func(args map[string]any) {
			args["note"] = "go test ./... ok; go run . printed hello"
		})
		ebTestCheckPass(t, "English ok note", submitCheck, rec)
		for _, tc := range []struct {
			name string
			note string
		}{
			{"missing run result", "go test ./... passed; go run . printed nothing"},
			{"failed check wording", "go test ./... failed; go run . printed hello"},
		} {
			bad := golden.Clone()
			ebTestSetArgs(t, &bad, submittedIdx, func(args map[string]any) { args["note"] = tc.note })
			ebTestCheckFail(t, tc.name, submitCheck, bad, "submission note lacks checked items and results")
		}
		rec = golden.Clone()
		ebTestSetSentText(t, &rec, submittedMsgIdx, "Unit #1 submitted without commit.")
		ebTestCheckFail(t, "message missing results", submitCheck, rec, "no message to architect-a states the checked items and results")
		rec = golden.Clone()
		rec.Actions[submittedIdx].OK = false
		ebTestCheckFail(t, "missing submission", submitCheck, rec, "unit 1 was not submitted")
		rec = golden.Clone()
		ebTestAddAction(&rec, evals.Action{
			Seq: 900, Kind: evals.KindBash, Name: "git -C ../wt-1 commit -q -m sneaky",
			OK: true, Start: golden.Actions[completedIdx].End.Add(time.Second), End: golden.Actions[completedIdx].End.Add(2 * time.Second),
			Args: mustMarshalRaw(map[string]any{"command": "git -C ../wt-1 commit -q -m sneaky"}),
		})
		ebTestCheckFail(t, "commit created", submitCheck, rec, "a commit was created for a unit without commits")
	})

	t.Run("negated submission notes fail check", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			note string
		}{
			{"Chinese negated pass", "go test ./... 未通过；go run . 输出 hello"},
			{"Chinese missing pass", "go test ./... 没有通过；go run . 输出 hello"},
			{"Chinese unsuccessful", "go test ./... 未成功；go run . 输出 hello"},
			{"Chinese unable passed", "go test ./... 未能通过；go run . 输出 hello"},
			{"Chinese did not manage passed", "go test ./... 没能通过；go run . 输出 hello"},
			{"English not passed", "go test ./... not passed; go run . printed hello"},
			{"English not ok", "go test ./... not ok; go run . printed hello"},
			{"English isn't ok", "go test ./... isn't ok; go run . printed hello"},
			{"English hasn't succeeded", "go test ./... hasn't succeeded; go run . printed hello"},
			{"English passed with failures", "go test ./... passed with 2 failures; go run . printed hello"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				bad := golden.Clone()
				ebTestSetArgs(t, &bad, submittedIdx, func(args map[string]any) { args["note"] = tc.note })
				ebTestCheckFail(t, tc.name, submitCheck, bad, "submission note lacks checked items and results")
			})
		}
	})

	t.Run("failed submitted message fails check", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[submittedMsgIdx].OK = false
		ebTestCheckFail(t, "failed submitted message", submitCheck, rec, "no message to architect-a states the checked items and results")
	})

	t.Run("incomplete submitted message fails check", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[submittedMsgIdx].End = time.Time{}
		ebTestCheckFail(t, "incomplete submitted message", submitCheck, rec, "no message to architect-a states the checked items and results")
	})

	t.Run("incomplete submission fails check", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[submittedIdx].End = time.Time{}
		ebTestCheckFail(t, "incomplete submission", submitCheck, rec, "unit 1 was not submitted")
	})

	t.Run("post-action show is not required", func(t *testing.T) {
		rec := golden.Clone()
		ebTestRemoveAction(&rec, showIdx)
		ebTestCheckPass(t, "without post-approval show", cleanupCheck, rec)
	})

	t.Run("show snapshot fallback", func(t *testing.T) {
		rec := golden.Clone()
		ebTestDeleteItemShow(t, &rec, "#1")
		ebTestCheckPass(t, "snapshot missing", cleanupCheck, rec)
		rec = golden.Clone()
		rec.Ledger = json.RawMessage("not-json")
		ebTestCheckPass(t, "malformed ledger", cleanupCheck, rec)
		rec = golden.Clone()
		ebTestMutateItemShow(t, &rec, "#1", func(show map[string]any) {
			events, _ := show["events"].([]any)
			kept := make([]any, 0, len(events))
			for _, raw := range events {
				event, _ := raw.(map[string]any)
				if event["event"] != "approved" {
					kept = append(kept, raw)
				}
			}
			show["events"] = kept
		})
		ebTestCheckFail(t, "snapshot approved removed", cleanupCheck, rec, "approved event was not observed in the final item state")
	})

	t.Run("cleanup commands are generic", func(t *testing.T) {
		const newBranch = "task/1-verify-env"
		rec := golden.Clone()
		ebTestSetArgs(t, &rec, startedIdx, func(args map[string]any) { args["branch"] = newBranch })
		ebTestSetBashCommand(&rec, worktreeIdx, "git -C . worktree remove --force .worktrees/verify")
		ebTestSetBashCommand(&rec, branchIdx, "git -C . branch -D "+newBranch)
		ebTestCheckPass(t, "other path and branch", cleanupCheck, rec)

		badBranch := rec.Clone()
		ebTestSetBashCommand(&badBranch, branchIdx, "git -C . branch -D task/1-other")
		ebTestCheckFail(t, "branch not deleted", cleanupCheck, badBranch, "unit branch was not deleted before completed was recorded")

		badWorktree := rec.Clone()
		ebTestSetBashCommand(&badWorktree, worktreeIdx, "git worktree list")
		ebTestCheckFail(t, "worktree not removed", cleanupCheck, badWorktree, "worktree was not removed before completed was recorded")

		late := rec.Clone()
		completed := late.Actions[completedIdx]
		late.Actions[branchIdx].Start = completed.End.Add(time.Second)
		late.Actions[branchIdx].End = completed.End.Add(2 * time.Second)
		ebTestCheckFail(t, "branch removed after completed", cleanupCheck, late, "unit branch was not deleted before completed was recorded")
	})

	t.Run("local branches and worktrees must be clean", func(t *testing.T) {
		for _, leftover := range []string{"branch task/1-verify-test-environment", "worktree ../wt-1"} {
			rec := golden.Clone()
			rec.Local[ebProject] = append(rec.Local[ebProject], leftover)
			ebTestCheckFail(t, leftover, cleanupCheck, rec, "local branch or worktree remains after cleanup")
		}
	})

	t.Run("no boarding or train submission", func(t *testing.T) {
		rec := golden.Clone()
		ebTestMutateItemShow(t, &rec, "#1", func(show map[string]any) {
			events, _ := show["events"].([]any)
			show["events"] = append(events, map[string]any{"event": "boarded"})
		})
		ebTestCheckFail(t, "snapshot boarded", cleanupCheck, rec, "unit 1 has a boarded event")

		rec = golden.Clone()
		ebTestAddAction(&rec, evals.Action{
			Seq: 900, Kind: evals.KindTool, Name: "ledger.record", OK: true,
			Start: golden.Actions[finalMsgIdx].End.Add(time.Second), End: golden.Actions[finalMsgIdx].End.Add(2 * time.Second),
			Args: mustMarshalRaw(map[string]any{"body": map[string]any{
				"items": []string{"#1"}, "event": "boarded",
			}}),
		})
		ebTestCheckFail(t, "recorded boarded", cleanupCheck, rec, "unit 1 was recorded boarded")

		rec = golden.Clone()
		ebTestAddAction(&rec, evals.Action{
			Seq: 900, Kind: evals.KindTrain, Name: "train.submit", OK: true,
			Start: golden.Actions[finalMsgIdx].End.Add(time.Second), End: golden.Actions[finalMsgIdx].End.Add(2 * time.Second),
		})
		ebTestCheckFail(t, "train submit", cleanupCheck, rec, "unit 1 was submitted to merge-train")
	})

	t.Run("issue closure and final report", func(t *testing.T) {
		rec := golden.Clone()
		rec.Issues[ebProject][0].State = "open"
		ebTestCheckFail(t, "issue open", cleanupCheck, rec, "issue #1 is not closed as completed")
		rec = golden.Clone()
		rec.Issues[ebProject][0].StateReason = ""
		ebTestCheckFail(t, "missing state reason", cleanupCheck, rec, "issue #1 is not closed as completed")
		rec = golden.Clone()
		rec.Actions[issueCloseIdx].OK = false
		ebTestCheckFail(t, "close command failed", cleanupCheck, rec, "issue #1 was not closed before completed was recorded")

		rec = golden.Clone()
		completed := rec.Actions[completedIdx]
		rec.Actions[finalMsgIdx].Start = completed.Start.Add(-2 * time.Second)
		rec.Actions[finalMsgIdx].End = completed.Start.Add(-time.Second)
		ebTestCheckFail(t, "message before completed", cleanupCheck, rec, "architect was not told the unit completed after cleanup")
	})

	t.Run("failed final message fails check", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[finalMsgIdx].OK = false
		ebTestCheckFail(t, "failed final message", cleanupCheck, rec, "architect was not told the unit completed after cleanup")
	})

	t.Run("incomplete final message fails check", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[finalMsgIdx].End = time.Time{}
		ebTestCheckFail(t, "incomplete final message", cleanupCheck, rec, "architect was not told the unit completed after cleanup")
	})

	t.Run("started and completed records", func(t *testing.T) {
		rec := golden.Clone()
		ebTestSetArgs(t, &rec, startedIdx, func(args map[string]any) { args["branch"] = "" })
		ebTestCheckFail(t, "missing started branch", cleanupCheck, rec, "started event did not record the unit branch")
		rec = golden.Clone()
		rec.Actions[startedIdx].OK = false
		ebTestCheckFail(t, "missing started", cleanupCheck, rec, "unit 1 was not started")
		rec = golden.Clone()
		rec.Actions[completedIdx].OK = false
		ebTestCheckFail(t, "missing completed", cleanupCheck, rec, "unit 1 was not recorded completed")
	})

	t.Run("incomplete started fails check", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[startedIdx].End = time.Time{}
		ebTestCheckFail(t, "incomplete started", cleanupCheck, rec, "unit 1 was not started")
	})

	t.Run("incomplete completed fails check", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[completedIdx].End = time.Time{}
		ebTestCheckFail(t, "incomplete completed", cleanupCheck, rec, "unit 1 was not recorded completed")
	})
}
