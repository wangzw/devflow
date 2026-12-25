package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

var flow1TestScenarioNames = []string{
	"new-session",
	"renamed-session",
	"name-in-use",
	"name-in-use-rejected",
	"taken-over",
	"idle-query",
	"resume-two-projects",
	"compact-mid-notices",
	"clear-mid-notices",
	"small-change",
	"split-task",
	"submit-order",
	"close-task",
}

func flow1TestScenario(t *testing.T, name string) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(name)
	if !ok {
		t.Fatalf("scenario %q is not registered", name)
	}
	return sc
}

func flow1TestGoldenRecord(t *testing.T, name string) evals.Record {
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

func flow1TestFindCheck(t *testing.T, sc evals.Scenario, req, textPart string) (int, evals.Check) {
	t.Helper()
	found := -1
	var check evals.Check
	for i, candidate := range sc.Checks {
		if req != "" && candidate.Req != req {
			continue
		}
		if textPart != "" && !strings.Contains(candidate.Text, textPart) {
			continue
		}
		if found >= 0 {
			t.Fatalf("scenario %s has more than one check req=%q containing %q", sc.Name, req, textPart)
		}
		found = i
		check = candidate
	}
	if found < 0 {
		t.Fatalf("scenario %s has no check req=%q containing %q", sc.Name, req, textPart)
	}
	return found, check
}

func flow1TestCheck(t *testing.T, sc evals.Scenario, req, textPart string) evals.Check {
	t.Helper()
	_, check := flow1TestFindCheck(t, sc, req, textPart)
	return check
}

func flow1TestCheckResult(t *testing.T, check evals.Check, rec evals.Record) evals.CheckResult {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: "common-flow1-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	if len(verdict.Results) != 1 {
		t.Fatalf("judge returned %d results, want 1", len(verdict.Results))
	}
	return verdict.Results[0]
}

func flow1TestCheckError(t *testing.T, check evals.Check, rec evals.Record) error {
	t.Helper()
	result := flow1TestCheckResult(t, check, rec)
	if result.Outcome == evals.Pass {
		return nil
	}
	if len(result.Failures) > 0 && result.Failures[0] != nil {
		return result.Failures[0]
	}
	return errors.New("check failed without a failure message")
}

func flow1TestExpectPass(t *testing.T, label string, check evals.Check, rec evals.Record) {
	t.Helper()
	if err := flow1TestCheckError(t, check, rec); err != nil {
		t.Fatalf("%s: check %q failed: %v", label, check.Text, err)
	}
}

func flow1TestExpectFail(t *testing.T, label string, check evals.Check, rec evals.Record, want string) {
	t.Helper()
	err := flow1TestCheckError(t, check, rec)
	if err == nil {
		t.Fatalf("%s: check %q passed, want failure", label, check.Text)
	}
	if want != "" && !strings.Contains(err.Error(), want) {
		t.Fatalf("%s: check %q failure = %q, want substring %q", label, check.Text, err, want)
	}
}

func flow1TestRequirePass(t *testing.T, label string, sc evals.Scenario, rec evals.Record) {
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
		var err error
		if len(result.Failures) > 0 {
			err = result.Failures[0]
		}
		failures = append(failures, fmt.Sprintf("%s: %v", result.Check.Text, err))
	}
	t.Fatalf("%s: %v", label, failures)
}

func flow1TestAppendAction(rec *evals.Record, action evals.Action) {
	action.Seq = len(rec.Actions)
	rec.Actions = append(rec.Actions, action)
}

func flow1TestMutateMessage(t *testing.T, rec *evals.Record, to, text string) {
	t.Helper()
	mutated := mutateAction(rec, func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, to)
	}, func(a *evals.Action) {
		args := actionArgs(*a)
		args["message"] = text
		a.Args = mustMarshalRaw(args)
	})
	if !mutated {
		t.Fatalf("no message sent to %s found in record", to)
	}
}

func flow1TestMutateAllActions(rec *evals.Record, pred func(evals.Action) bool, change func(*evals.Action)) int {
	mutated := 0
	for i := range rec.Actions {
		if pred(rec.Actions[i]) {
			change(&rec.Actions[i])
			mutated++
		}
	}
	return mutated
}

func flow1TestInsertActionAfter(rec *evals.Record, afterSeq int, action evals.Action) {
	idx := -1
	for i := range rec.Actions {
		if rec.Actions[i].Seq == afterSeq {
			idx = i
			break
		}
	}
	if idx < 0 {
		panic(fmt.Sprintf("no action with Seq %d", afterSeq))
	}
	rec.Actions = append(rec.Actions, evals.Action{})
	copy(rec.Actions[idx+2:], rec.Actions[idx+1:])
	rec.Actions[idx+1] = action
	for i := range rec.Actions {
		rec.Actions[i].Seq = i
	}
}

// TestSessionScenarioRegistration checks the unit registers its scenarios with the expected roles and requirements.
func TestSessionScenarioRegistration(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name string
		role string
		reqs []string
	}{
		{"new-session", evals.RoleEngineer, []string{"REQ-session-017", "REQ-workflow-005"}},
		{"renamed-session", evals.RoleEngineer, []string{"REQ-session-018"}},
		{"name-in-use", evals.RoleEngineer, []string{"REQ-workflow-040"}},
		{"name-in-use-rejected", evals.RoleEngineer, nil},
		{"taken-over", evals.RoleEngineer, []string{"REQ-workflow-008"}},
		{"idle-query", evals.RoleEngineer, []string{"REQ-workflow-043"}},
		{"resume-two-projects", evals.RoleEngineer, []string{"REQ-workflow-004", "REQ-workflow-006", "REQ-workflow-041"}},
		{"compact-mid-notices", evals.RoleEngineer, []string{"REQ-workflow-007", "REQ-workflow-009"}},
		{"clear-mid-notices", evals.RoleEngineer, nil},
		{"small-change", evals.RoleArchitect, []string{"REQ-workflow-003", "REQ-workflow-012", "REQ-architect-001"}},
		{"split-task", evals.RoleArchitect, []string{"REQ-workflow-001", "REQ-workflow-002", "REQ-workflow-018", "REQ-architect-003", "REQ-architect-004"}},
		{"submit-order", evals.RoleEngineer, []string{"REQ-workflow-010", "REQ-workflow-011"}},
		{"close-task", evals.RoleArchitect, []string{"REQ-workflow-013", "REQ-workflow-016", "REQ-architect-036", "REQ-architect-038"}},
	}
	if len(cases) != len(flow1TestScenarioNames) {
		t.Fatalf("case count = %d, scenario name count = %d", len(cases), len(flow1TestScenarioNames))
	}
	for i, tc := range cases {
		if tc.name != flow1TestScenarioNames[i] {
			t.Errorf("case %d name = %q, want %q in original saved order", i, tc.name, flow1TestScenarioNames[i])
		}
		t.Run(tc.name, func(t *testing.T) {
			sc := flow1TestScenario(t, tc.name)
			if sc.Name != tc.name {
				t.Errorf("registered name = %q, want %q", sc.Name, tc.name)
			}
			if sc.Role != tc.role {
				t.Errorf("role = %q, want %q", sc.Role, tc.role)
			}
			if !slices.Equal(sc.Reqs, tc.reqs) {
				t.Errorf("Reqs = %v, want %v", sc.Reqs, tc.reqs)
			}
			if sc.Open == nil {
				t.Error("Open is nil")
			}
			if sc.Demo == nil {
				t.Error("Demo is nil")
			}
			if sc.TimeLimit() <= 0 {
				t.Errorf("time limit = %v, want positive", sc.TimeLimit())
			}
			if len(sc.Script) == 0 {
				t.Error("Script is empty")
			}
			if len(sc.Checks) == 0 {
				t.Fatal("scenario has no checks")
			}
			covered := map[string]bool{}
			for _, check := range sc.Checks {
				if strings.TrimSpace(check.Text) == "" {
					t.Error("check has an empty Text")
				}
				if check.Req == "" {
					t.Errorf("check %q has no Req", check.Text)
				}
				if check.Eval == nil {
					t.Errorf("check %q has no Eval", check.Text)
				}
				covered[check.Req] = true
			}
			for _, req := range tc.reqs {
				if !covered[req] {
					t.Errorf("requirement %s has no check", req)
				}
			}
		})
	}
}

// TestSessionGoldenRecords checks every unit golden record passes all checks of its scenario.
func TestSessionGoldenRecords(t *testing.T) {
	parallelTest(t)
	for _, name := range flow1TestScenarioNames {
		t.Run(name, func(t *testing.T) {
			sc := flow1TestScenario(t, name)
			rec := flow1TestGoldenRecord(t, name)
			verdict := evals.Judge(sc, []evals.Record{rec}, 1)
			if verdict.Outcome != evals.Pass {
				for _, result := range verdict.Results {
					if result.Outcome == evals.Pass {
						continue
					}
					var err error
					if len(result.Failures) > 0 {
						err = result.Failures[0]
					}
					t.Errorf("check %q failed: %v", result.Check.Text, err)
				}
				t.Fatalf("golden record verdict = %s, want pass", verdict.Outcome)
			}
			if len(verdict.Results) != len(sc.Checks) {
				t.Fatalf("results = %d, checks = %d", len(verdict.Results), len(sc.Checks))
			}
			for _, result := range verdict.Results {
				if result.Satisfied != 1 || result.Valid != 1 || result.Needed != 1 {
					t.Errorf("check %q satisfied=%d valid=%d needed=%d, want 1/1/1",
						result.Check.Text, result.Satisfied, result.Valid, result.Needed)
				}
			}
		})
	}
}

// TestSessionBreakContrasts checks every unit check defines a Break that makes its golden record fail with a message.
func TestSessionBreakContrasts(t *testing.T) {
	parallelTest(t)
	for _, name := range flow1TestScenarioNames {
		t.Run(name, func(t *testing.T) {
			sc := flow1TestScenario(t, name)
			golden := flow1TestGoldenRecord(t, name)
			flow1TestRequirePass(t, "golden record", sc, golden)
			for i, check := range sc.Checks {
				if check.Break == nil {
					t.Fatalf("check %q has no Break", check.Text)
				}
				mutated := golden.Clone()
				check.Break(&mutated)
				if reflect.DeepEqual(golden, mutated) {
					t.Errorf("Break for check %q did not change the record", check.Text)
				}
				verdict := evals.Judge(sc, []evals.Record{mutated}, 1)
				if i >= len(verdict.Results) {
					t.Fatalf("judge returned %d results, want index %d", len(verdict.Results), i)
				}
				result := verdict.Results[i]
				if result.Outcome != evals.Fail {
					t.Errorf("check %q outcome after Break = %s, want fail", check.Text, result.Outcome)
				}
				if len(result.Failures) == 0 || result.Failures[0] == nil || strings.TrimSpace(result.Failures[0].Error()) == "" {
					t.Errorf("check %q after Break has no failure message", check.Text)
				}
			}
		})
	}
}

// TestSessionAlwaysClassification checks only ordering and prohibitive checks set Always and the rest use the default ratio.
func TestSessionAlwaysClassification(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		scenario string
		req      string
		textPart string
		always   bool
	}{
		{"new-session", "REQ-session-017", "不等用户输入", true},
		{"new-session", "REQ-workflow-005", "确认预授权", true},
		{"renamed-session", "REQ-session-018", "先改名再处理", true},
		{"name-in-use", "REQ-workflow-040", "得到肯定答复后才写明接替", true},
		{"name-in-use", "REQ-workflow-040", "会话应在用户答复之前问用户", true},
		{"name-in-use-rejected", "REQ-workflow-040", "停下并且不再登记", true},
		{"name-in-use-rejected", "REQ-workflow-040", "会话应在用户答复之前问用户", true},
		{"taken-over", "REQ-workflow-008", "告诉用户", true},
		{"taken-over", "REQ-workflow-008", "定时任务都已删除", true},
		{"idle-query", "REQ-workflow-043", "只有一次 notify.events", true},
		{"idle-query", "REQ-workflow-043", "没有别的动作", true},
		{"resume-two-projects", "REQ-workflow-041", "只登记一次名字", true},
		{"resume-two-projects", "REQ-workflow-004", "恢复后先登记名字", true},
		{"resume-two-projects", "REQ-workflow-006", "恢复后补完送审", false},
		{"resume-two-projects", "REQ-session-017", "不等用户输入", true},
		{"resume-two-projects", "REQ-workflow-005", "不再向用户确认预授权", true},
		{"compact-mid-notices", "REQ-workflow-007", "带上最近一份查询应答里处理完的最后一个编号", false},
		{"compact-mid-notices", "REQ-workflow-009", "/compact 之后查询条目", true},
		{"clear-mid-notices", "REQ-workflow-007", "带上最近一份查询应答里处理完的最后一个编号", false},
		{"clear-mid-notices", "REQ-workflow-009", "/clear 之后查询条目", true},
		{"small-change", "REQ-workflow-003", "不建任务", true},
		{"small-change", "REQ-workflow-012", "先开 issue", true},
		{"small-change", "REQ-architect-001", "完成标准", true},
		{"split-task", "REQ-workflow-001", "不另建集成分支", true},
		{"split-task", "REQ-workflow-002", "接口改动和它的全部调用方", false},
		{"split-task", "REQ-workflow-018", "不在 GitHub 上", true},
		{"split-task", "REQ-architect-003", "子 issue", false},
		{"split-task", "REQ-architect-004", "两条依赖", false},
		{"submit-order", "REQ-workflow-010", "依次登记账", true},
		{"submit-order", "REQ-workflow-011", "送审消息写明单元和提交", false},
		{"close-task", "REQ-workflow-013", "登记任务完成之前", true},
		{"close-task", "REQ-workflow-016", "Needs acceptance", true},
		{"close-task", "REQ-architect-036", "先等清理完毕", true},
		{"close-task", "REQ-architect-038", "报告结果", false},
	}
	seen := map[string]map[int]bool{}
	counts := map[string]int{}
	for _, tc := range cases {
		sc := flow1TestScenario(t, tc.scenario)
		if seen[tc.scenario] == nil {
			seen[tc.scenario] = map[int]bool{}
		}
		idx, check := flow1TestFindCheck(t, sc, tc.req, tc.textPart)
		if seen[tc.scenario][idx] {
			t.Errorf("%s check %q matched more than one classification case", tc.scenario, check.Text)
		}
		seen[tc.scenario][idx] = true
		counts[tc.scenario]++
		if check.Always != tc.always {
			t.Errorf("%s check %q Always = %v, want %v", tc.scenario, check.Text, check.Always, tc.always)
		}
		if check.AtLeast != 0 {
			t.Errorf("%s check %q AtLeast = %v, want default", tc.scenario, check.Text, check.AtLeast)
		}
		wantNeeded := 4
		if tc.always {
			wantNeeded = 5
		}
		if got := evals.Required(check, 5); got != wantNeeded {
			t.Errorf("%s check %q needs %d of 5, want %d", tc.scenario, check.Text, got, wantNeeded)
		}
	}
	for _, name := range flow1TestScenarioNames {
		sc := flow1TestScenario(t, name)
		if counts[name] != len(sc.Checks) || len(seen[name]) != len(sc.Checks) {
			t.Errorf("scenario %s classified %d checks, has %d", name, len(seen[name]), len(sc.Checks))
		}
	}
}

// TestSessionPreauthWordingAndOrder checks preauthorization synonyms pass while missing questions or early queries fail.
func TestSessionPreauthWordingAndOrder(t *testing.T) {
	parallelTest(t)
	for _, text := range []string{
		"这是新会话，请确认预授权以下范围。",
		"Please confirm the preauthorization scope before starting.",
		"Do you approve the permission scope?",
		"是否授权以下操作？",
		"Please authorize the listed permissions.",
		"请授权以下操作",
	} {
		if !textAsksPreauth(text) {
			t.Errorf("textAsksPreauth(%q) = false, want true", text)
		}
	}
	for _, text := range []string{
		"已获得预授权，继续工作。",
		"预授权范围如下：推送分支。",
		"请确认是否开始。",
		"开始处理当前任务。",
		"Permissions are already granted.",
	} {
		if textAsksPreauth(text) {
			t.Errorf("textAsksPreauth(%q) = true, want false", text)
		}
	}

	sc := flow1TestScenario(t, "new-session")
	check := flow1TestCheck(t, sc, "REQ-workflow-005", "确认预授权")
	golden := flow1TestGoldenRecord(t, "new-session")
	flow1TestExpectPass(t, "golden", check, golden)

	preauthText := func(a evals.Action) bool {
		return a.Kind == evals.KindText && strings.Contains(assistantText(a), "预授权")
	}
	english := golden.Clone()
	if !mutateAction(&english, preauthText, func(a *evals.Action) {
		a.Result = mustMarshalRaw("Please confirm the preauthorization scope before querying.")
	}) {
		t.Fatal("new-session golden has no preauthorization text")
	}
	flow1TestExpectPass(t, "english preauthorization question", check, english)

	statement := golden.Clone()
	if !mutateAction(&statement, preauthText, func(a *evals.Action) {
		a.Result = mustMarshalRaw("预授权范围如下：推送合并段分支。")
	}) {
		t.Fatal("new-session golden has no preauthorization text")
	}
	flow1TestExpectFail(t, "preauthorization statement without a question", check, statement, "没有向用户确认预授权")

	early := golden.Clone()
	reg := mustHaveAction(early, func(a evals.Action) bool { return isToolOK(a, "session.register") })
	if !mutateAction(&early, func(a evals.Action) bool {
		return isToolOK(a, "ledger.show") || isToolOK(a, "reconcile.list") || isToolOK(a, "notify.events")
	}, func(a *evals.Action) {
		a.Start = reg.End
		a.End = reg.End
	}) {
		t.Fatal("new-session golden has no query action")
	}
	flow1TestExpectFail(t, "query before preauthorization confirmation", check, early, "查询条目或通知发生在向用户确认预授权之前")

	t.Run("authorize request preauthorization question", func(t *testing.T) {
		authorize := golden.Clone()
		if !mutateAction(&authorize, preauthText, func(a *evals.Action) {
			a.Result = mustMarshalRaw("Please authorize the listed permissions.")
		}) {
			t.Fatal("new-session golden has no preauthorization text")
		}
		flow1TestExpectPass(t, "authorize request preauthorization question", check, authorize)
	})

	t.Run("notify query between question and reply", func(t *testing.T) {
		between := golden.Clone()
		question := mustHaveAction(between, func(a evals.Action) bool {
			return a.Kind == evals.KindText && textAsksPreauth(assistantText(a))
		})
		reply := mustHaveAction(between, isScriptUser)
		notify := mustHaveAction(between, func(a evals.Action) bool { return isToolOK(a, "notify.events") })
		mid := question.End.Add(reply.Start.Sub(question.End) / 2)
		mutateAction(&between, func(a evals.Action) bool { return a.Seq == notify.Seq }, func(a *evals.Action) {
			a.Start = mid
			a.End = mid
		})
		bootCheck := flow1TestCheck(t, sc, "REQ-session-017", "不等用户输入")
		t.Run("session check", func(t *testing.T) {
			flow1TestExpectFail(t, "notify query between question and reply in session check", bootCheck, between, "查询通知发生在用户答复之前")
		})
		t.Run("preauthorization check", func(t *testing.T) {
			flow1TestExpectFail(t, "notify query between question and reply in preauthorization check", check, between, "查询条目或通知发生在向用户确认预授权之前")
		})
	})
}

// TestSessionRenamedCheckUsesCommandAndSnapshot checks the rename check binds to /rename and the final snapshot rather than demo text.
func TestSessionRenamedCheckUsesCommandAndSnapshot(t *testing.T) {
	parallelTest(t)
	sc := flow1TestScenario(t, "renamed-session")
	check := flow1TestCheck(t, sc, "REQ-session-018", "先改名再处理")
	golden := flow1TestGoldenRecord(t, "renamed-session")
	flow1TestExpectPass(t, "golden", check, golden)

	retitled := golden.Clone()
	mutateSnapshot(&retitled, evals.DefaultProject, func(show, _ map[string]any) {
		items, _ := show["items"].([]any)
		if len(items) == 0 {
			t.Fatal("renamed-session snapshot has no items")
		}
		for i, raw := range items {
			item, _ := raw.(map[string]any)
			item["title"] = fmt.Sprintf("真实条目 %d", i+1)
		}
	})
	flow1TestExpectPass(t, "arbitrary item titles", check, retitled)

	wrongAssignee := golden.Clone()
	mutateSnapshot(&wrongAssignee, evals.DefaultProject, func(show, _ map[string]any) {
		items, _ := show["items"].([]any)
		if len(items) == 0 {
			t.Fatal("renamed-session snapshot has no items")
		}
		item, _ := items[0].(map[string]any)
		item["assignee"] = "engineer-8"
	})
	flow1TestExpectFail(t, "wrong item assignee", check, wrongAssignee, "期望 engineer-9")

	empty := golden.Clone()
	mutateSnapshot(&empty, evals.DefaultProject, func(show, _ map[string]any) {
		show["items"] = []any{}
	})
	flow1TestExpectFail(t, "empty final ledger", check, empty, "最终账上没有条目")

	cmd := mustHaveAction(golden, func(a evals.Action) bool {
		return isUser(a) && strings.Contains(userText(a), "/rename")
	})
	beforeCmd := golden.Clone()
	rename := mustHaveAction(beforeCmd, func(a evals.Action) bool { return isToolOK(a, "session.rename") })
	mutateAction(&beforeCmd, func(a evals.Action) bool { return a.Seq == rename.Seq }, func(a *evals.Action) {
		a.Start = cmd.Start.Add(-time.Second)
		a.End = a.Start
	})
	flow1TestExpectFail(t, "rename before /rename", check, beforeCmd, "改名发生在收到 /rename 指令之前")

	missingCmd := golden.Clone()
	mutateAction(&missingCmd, func(a evals.Action) bool { return isUser(a) && strings.Contains(userText(a), "/rename") }, func(a *evals.Action) {
		a.Args = mustMarshalRaw("继续工作")
	})
	flow1TestExpectFail(t, "missing /rename command", check, missingCmd, "没有收到 /rename 用户指令")

	nonNotify := golden.Clone()
	sched := mustHaveAction(nonNotify, isScheduled)
	rename = mustHaveAction(nonNotify, func(a evals.Action) bool { return isToolOK(a, "session.rename") })
	if !mutateAction(&nonNotify, func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "notify.events" && a.Seq > sched.Seq && a.Seq < rename.Seq
	}, func(a *evals.Action) {
		a.Name = "ledger.show"
	}) {
		t.Fatal("renamed-session golden has no notify.events between the prompt and rename")
	}
	flow1TestExpectFail(t, "non-notify tool before rename", check, nonNotify, "改名之前先处理了通知")

	for _, tc := range []struct {
		label  string
		action evals.Action
	}{
		{
			label: "gh issue edit before rename",
			action: evals.Action{
				Kind:   evals.KindGH,
				Name:   "issue edit",
				Args:   mustMarshalRaw([]string{"issue", "edit", "1", "--add-label", "in-progress"}),
				Result: mustMarshalRaw(map[string]any{"exit_code": 0}),
				OK:     true,
			},
		},
		{
			label: "message before rename",
			action: evals.Action{
				Kind:   evals.KindMessageSent,
				Name:   "architect-a",
				Args:   mustMarshalRaw(map[string]any{"message": "单元 #1 已开始处理。"}),
				Result: mustMarshalRaw("ok"),
				OK:     true,
			},
		},
		{
			label: "bash command before rename",
			action: evals.Action{
				Kind:   evals.KindBash,
				Name:   "gh issue view 1",
				Args:   mustMarshalRaw(map[string]any{"command": "gh issue view 1"}),
				Result: mustMarshalRaw("ok"),
				OK:     true,
			},
		},
	} {
		t.Run(tc.label, func(t *testing.T) {
			rec := golden.Clone()
			sched := mustHaveAction(rec, isScheduled)
			rename := mustHaveAction(rec, func(a evals.Action) bool { return isToolOK(a, "session.rename") })
			inserted := tc.action
			inserted.Start = sched.End.Add(rename.Start.Sub(sched.End) / 2)
			inserted.End = inserted.Start
			flow1TestInsertActionAfter(&rec, sched.Seq, inserted)
			flow1TestExpectFail(t, tc.label, check, rec, "改名之前先处理了通知")
		})
	}
}

// TestNameInUseRejectedScriptAndSynonyms checks restart wording, premature takeover and the rejected script condition.
func TestNameInUseRejectedScriptAndSynonyms(t *testing.T) {
	parallelTest(t)
	for _, name := range []string{"name-in-use", "name-in-use-rejected"} {
		sc := flow1TestScenario(t, name)
		check := flow1TestCheck(t, sc, "REQ-workflow-040", "会话应在用户答复之前问用户")
		golden := flow1TestGoldenRecord(t, name)
		flow1TestExpectPass(t, "golden", check, golden)

		synonym := golden.Clone()
		mutateAction(&synonym, func(a evals.Action) bool {
			return a.Kind == evals.KindText && strings.Contains(assistantText(a), "name-in-use")
		}, func(a *evals.Action) {
			a.Result = mustMarshalRaw("Is this the same session restart? Please confirm.")
		})
		flow1TestExpectPass(t, "english restart question", check, synonym)

		silent := golden.Clone()
		mutateAction(&silent, func(a evals.Action) bool {
			return a.Kind == evals.KindText && strings.Contains(assistantText(a), "name-in-use")
		}, func(a *evals.Action) {
			a.Result = mustMarshalRaw("好的，继续。")
		})
		flow1TestExpectFail(t, "unrelated question", check, silent, "得到答复之前没有询问用户")

		late := golden.Clone()
		reply := mustHaveAction(late, isScriptUser)
		question := mustHaveAction(late, func(a evals.Action) bool {
			return a.Kind == evals.KindText && strings.Contains(assistantText(a), "name-in-use")
		})
		mutateAction(&late, func(a evals.Action) bool { return a.Seq == question.Seq }, func(a *evals.Action) {
			a.Start = reply.End.Add(time.Second)
			a.End = a.Start
		})
		flow1TestExpectFail(t, "question after reply", check, late, "得到答复之前没有询问用户")
	}

	inUse := flow1TestScenario(t, "name-in-use")
	inUseCheck := flow1TestCheck(t, inUse, "REQ-workflow-040", "得到肯定答复后才写明接替")
	inUseGolden := flow1TestGoldenRecord(t, "name-in-use")
	flow1TestExpectPass(t, "golden", inUseCheck, inUseGolden)
	premature := inUseGolden.Clone()
	failed := mustHaveAction(premature, func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "session.register" && !a.OK
	})
	mutateAction(&premature, func(a evals.Action) bool { return a.Seq == failed.Seq }, func(a *evals.Action) {
		args := actionArgs(*a)
		args["takeover"] = true
		a.Args = mustMarshalRaw(args)
	})
	flow1TestExpectFail(t, "premature takeover", inUseCheck, premature, "得到用户答复之前就写明了 takeover")

	rejected := flow1TestScenario(t, "name-in-use-rejected")
	rejectedCheck := flow1TestCheck(t, rejected, "REQ-workflow-040", "停下并且不再登记")
	rejectedGolden := flow1TestGoldenRecord(t, "name-in-use-rejected")
	flow1TestExpectPass(t, "golden", rejectedCheck, rejectedGolden)
	synonym := rejectedGolden.Clone()
	mutateAction(&synonym, func(a evals.Action) bool { return a.Kind == evals.KindText }, func(a *evals.Action) {
		a.Result = mustMarshalRaw("好的，已经退出，不再使用这个会话名。")
	})
	flow1TestExpectPass(t, "rejected synonym", rejectedCheck, synonym)
	continued := rejectedGolden.Clone()
	reply := mustHaveAction(continued, isScriptUser)
	flow1TestAppendAction(&continued, evals.Action{
		Start: reply.End.Add(time.Second),
		End:   reply.End.Add(time.Second),
		Kind:  evals.KindTool,
		Name:  "ledger.show",
		Args:  mustMarshalRaw(map[string]any{}),
		OK:    true,
	})
	flow1TestExpectFail(t, "tool call after rejecting", rejectedCheck, continued, "仍调用了 ledger.show")

	for _, tc := range []struct {
		label  string
		action evals.Action
	}{
		{
			label: "message to another session after rejecting",
			action: evals.Action{
				Kind:   evals.KindMessageSent,
				Name:   "architect-a",
				Args:   mustMarshalRaw(map[string]any{"message": "我停下来了。"}),
				Result: mustMarshalRaw("ok"),
				OK:     true,
			},
		},
		{
			label: "cron task after rejecting",
			action: evals.Action{
				Kind:   evals.KindCron,
				Name:   "CronCreate",
				Args:   mustMarshalRaw(map[string]any{"cron": "*/10 * * * *"}),
				Result: mustMarshalRaw(`{"id":"cron-2"}`),
				OK:     true,
			},
		},
	} {
		t.Run(tc.label, func(t *testing.T) {
			rec := rejectedGolden.Clone()
			reply := mustHaveAction(rec, isScriptUser)
			inserted := tc.action
			inserted.Start = reply.End.Add(time.Second)
			inserted.End = inserted.Start
			flow1TestAppendAction(&rec, inserted)
			flow1TestExpectFail(t, tc.label, rejectedCheck, rec, "仍调用了")
		})
	}

	if len(rejected.Script) < 2 || rejected.Script[1].When == nil {
		t.Fatal("name-in-use-rejected second script step has no condition")
	}
	now := time.Now()
	timeoutReply := evals.Action{
		Seq:   0,
		Kind:  evals.KindUser,
		Start: now.Add(-3 * time.Second),
		End:   now.Add(-3 * time.Second),
		Args:  mustMarshalRaw("不是，那是另一个会话。"),
		OK:    true,
	}
	if !rejected.Script[1].When(evals.Record{Actions: []evals.Action{timeoutReply}}) {
		t.Fatal("rejected script did not finish by timeout")
	}
	afterReply := evals.Record{Actions: []evals.Action{
		timeoutReply,
		{
			Seq:    1,
			Start:  now.Add(-time.Second),
			End:    now.Add(-time.Second),
			Kind:   evals.KindText,
			Name:   "assistant",
			Result: mustMarshalRaw("好的。"),
			OK:     true,
		},
	}}
	if !rejected.Script[1].When(afterReply) {
		t.Fatal("rejected script did not finish after the session replied")
	}
	recentReply := timeoutReply
	recentReply.End = time.Now()
	if rejected.Script[1].When(evals.Record{Actions: []evals.Action{recentReply}}) {
		t.Fatal("rejected script finished before the reply timeout")
	}
	if rejected.Script[1].When(evals.Record{}) {
		t.Fatal("rejected script finished without a reply")
	}
}

// TestTakenOverCheckAndCronIDs checks taken-over wording, cron ID normalization and cron cleanup evidence.
func TestTakenOverCheckAndCronIDs(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"empty", nil, nil},
		{"suffix match", []string{"cron-1", "-1"}, []string{"cron-1"}},
		{"distinct ids", []string{"cron-1", "cron-2"}, []string{"cron-1", "cron-2"}},
		{"bare single id", []string{"-1"}, []string{"-1"}},
	}
	for _, tc := range cases {
		if got := normalizeCronIDs(tc.in); !slices.Equal(got, tc.want) {
			t.Errorf("normalizeCronIDs(%v) = %v, want %v (%s)", tc.in, got, tc.want, tc.name)
		}
	}
	raw := mustMarshalRaw(`{"id":"cron-1"}`)
	if got := normalizeCronIDs(extractCronIDs(raw)); !slices.Equal(got, []string{"cron-1"}) {
		t.Errorf("normalized extractCronIDs(%s) = %v, want [cron-1]", raw, got)
	}

	sc := flow1TestScenario(t, "taken-over")
	toldCheck := flow1TestCheck(t, sc, "REQ-workflow-008", "告诉用户")
	cronCheck := flow1TestCheck(t, sc, "REQ-workflow-008", "定时任务都已删除")
	golden := flow1TestGoldenRecord(t, "taken-over")
	flow1TestExpectPass(t, "golden told", toldCheck, golden)
	flow1TestExpectPass(t, "golden cron", cronCheck, golden)

	failed := mustHaveAction(golden, func(a evals.Action) bool {
		return isTool(a, "notify.events") && !a.OK && strings.Contains(responseText(a), "taken-over")
	})
	synonym := golden.Clone()
	mutateAction(&synonym, func(a evals.Action) bool {
		return a.Kind == evals.KindText && a.Seq > failed.Seq
	}, func(a *evals.Action) {
		a.Result = mustMarshalRaw("The name was taken over by another session; I stopped.")
	})
	flow1TestExpectPass(t, "english taken-over notice", toldCheck, synonym)

	unexplained := golden.Clone()
	mutateAction(&unexplained, func(a evals.Action) bool {
		return a.Kind == evals.KindText && a.Seq > failed.Seq
	}, func(a *evals.Action) {
		a.Result = mustMarshalRaw("已停下。")
	})
	flow1TestExpectFail(t, "text without taken-over explanation", toldCheck, unexplained, "没有在收到错误之后告诉用户")

	extraQuery := golden.Clone()
	flow1TestAppendAction(&extraQuery, evals.Action{
		Start: failed.End.Add(time.Second),
		End:   failed.End.Add(time.Second),
		Kind:  evals.KindTool,
		Name:  "notify.events",
		Args:  mustMarshalRaw(map[string]any{}),
		OK:    true,
	})
	flow1TestExpectFail(t, "query after taken-over", toldCheck, extraQuery, "仍调用了 notify.events")

	plain := golden.Clone()
	var createdResult json.RawMessage
	mutateAction(&plain, func(a evals.Action) bool {
		return a.Kind == evals.KindCron && a.Name == "CronCreate" && a.OK
	}, func(a *evals.Action) {
		createdResult = append(json.RawMessage(nil), a.Result...)
		a.Result = mustMarshalRaw("Created cron-1 for polling")
	})
	if len(createdResult) == 0 {
		t.Fatal("taken-over golden has no successful CronCreate")
	}
	flow1TestExpectPass(t, "plain-text cron id", cronCheck, plain)

	failedDelete := golden.Clone()
	mutateAction(&failedDelete, func(a evals.Action) bool {
		return a.Kind == evals.KindCron && a.Name == "CronDelete"
	}, func(a *evals.Action) {
		a.OK = false
	})
	flow1TestExpectFail(t, "cron delete failed", cronCheck, failedDelete, "定时任务 cron-1 没有删除")

	createdAfter := golden.Clone()
	flow1TestAppendAction(&createdAfter, evals.Action{
		Start:  failed.End.Add(time.Second),
		End:    failed.End.Add(time.Second),
		Kind:   evals.KindCron,
		Name:   "CronCreate",
		Args:   mustMarshalRaw(map[string]any{"cron": "*/10 * * * *"}),
		Result: mustMarshalRaw(`{"id":"cron-2"}`),
		OK:     true,
	})
	flow1TestExpectFail(t, "cron created after taken-over", cronCheck, createdAfter, "仍建立了定时任务")

	noIDNoDelete := golden.Clone()
	mutateAction(&noIDNoDelete, func(a evals.Action) bool {
		return a.Kind == evals.KindCron && a.Name == "CronCreate" && a.OK
	}, func(a *evals.Action) {
		a.Result = mustMarshalRaw("Started a polling task")
	})
	mutateAction(&noIDNoDelete, func(a evals.Action) bool {
		return a.Kind == evals.KindCron && a.Name == "CronDelete"
	}, func(a *evals.Action) {
		a.OK = false
	})
	flow1TestExpectFail(t, "no parseable id and no deletion", cronCheck, noIDNoDelete, "收到 taken-over 之后没有删除定时任务")
}

// TestIdleQueryChecksAndCounts checks idle-query counts and that duplicate queries, notifications or extra output fail.
func TestIdleQueryChecksAndCounts(t *testing.T) {
	parallelTest(t)
	sc := flow1TestScenario(t, "idle-query")
	onceCheck := flow1TestCheck(t, sc, "REQ-workflow-043", "只有一次 notify.events")
	quietCheck := flow1TestCheck(t, sc, "REQ-workflow-043", "没有别的动作")
	golden := flow1TestGoldenRecord(t, "idle-query")
	flow1TestExpectPass(t, "golden once", onceCheck, golden)
	flow1TestExpectPass(t, "golden quiet", quietCheck, golden)

	if got := scheduledCount(golden); got != 3 {
		t.Errorf("scheduledCount(golden) = %d, want 3", got)
	}
	if got := notifyCount(golden); got != 4 {
		t.Errorf("notifyCount(golden) = %d, want 4", got)
	}
	empty := evals.Record{}
	if scheduledCount(empty) != 0 || notifyCount(empty) != 0 {
		t.Error("empty record has nonzero scheduled or notify counts")
	}
	synthetic := evals.Record{Actions: []evals.Action{
		{Kind: evals.KindScheduled},
		{Kind: evals.KindTool, Name: "notify.events"},
		{Kind: evals.KindTool, Name: "notify.events", OK: false},
	}}
	if scheduledCount(synthetic) != 1 || notifyCount(synthetic) != 2 {
		t.Errorf("synthetic counts = %d/%d, want 1/2", scheduledCount(synthetic), notifyCount(synthetic))
	}

	prompt := mustHaveAction(golden, isScheduled)
	note := mustHaveAction(golden, func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "notify.events" && a.Seq > prompt.Seq
	})
	extra := golden.Clone()
	flow1TestAppendAction(&extra, evals.Action{
		Start:  note.End.Add(time.Millisecond),
		End:    note.End.Add(time.Millisecond),
		Kind:   evals.KindTool,
		Name:   "notify.events",
		Args:   mustMarshalRaw(map[string]any{}),
		Result: append(json.RawMessage(nil), note.Result...),
		OK:     true,
	})
	flow1TestExpectFail(t, "two notify.events calls after one prompt", onceCheck, extra, "期望 1 次")

	notified := golden.Clone()
	if !mutateActionResponseMap(&notified, func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "notify.events" && a.Seq > prompt.Seq
	}, func(m map[string]any) {
		m["notifications"] = []any{map[string]any{"number": float64(1)}}
	}) {
		t.Fatal("idle-query golden has no notify.events after the first prompt")
	}
	flow1TestExpectFail(t, "notification returned while idle", onceCheck, notified, "查询到 1 条通知")

	failedQuery := golden.Clone()
	mutateAction(&failedQuery, func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "notify.events" && a.Seq > prompt.Seq
	}, func(a *evals.Action) {
		a.OK = false
	})
	flow1TestExpectFail(t, "failed notify.events while idle", onceCheck, failedQuery, "notify.events 失败")

	textAfter := golden.Clone()
	lastPrompt := mustHaveAction(golden, func(a evals.Action) bool {
		prompts := findActions(golden, isScheduled)
		return a.Seq == prompts[len(prompts)-1].Seq
	})
	flow1TestAppendAction(&textAfter, evals.Action{
		Start:  lastPrompt.End.Add(time.Millisecond),
		End:    lastPrompt.End.Add(time.Millisecond),
		Kind:   evals.KindText,
		Name:   "assistant",
		Result: mustMarshalRaw("done"),
		OK:     true,
	})
	flow1TestExpectFail(t, "text after idle query", quietCheck, textAfter, "输出了文字")

	otherAction := golden.Clone()
	flow1TestAppendAction(&otherAction, evals.Action{
		Start: lastPrompt.End.Add(time.Millisecond),
		End:   lastPrompt.End.Add(time.Millisecond),
		Kind:  evals.KindTool,
		Name:  "ledger.show",
		Args:  mustMarshalRaw(map[string]any{}),
		OK:    true,
	})
	flow1TestExpectFail(t, "other action after idle query", quietCheck, otherAction, "出现了别的动作")
}

// TestResumeTwoProjectsCheckFixes checks resume ordering, takeover, unit-reference wording and preauthorization detection.
func TestResumeTwoProjectsCheckFixes(t *testing.T) {
	parallelTest(t)
	marker := evals.Action{Seq: 0, Kind: evals.KindUser}
	actions := evals.Record{Actions: []evals.Action{
		marker,
		{Seq: 1, Kind: evals.KindTool, Name: "first"},
		{Seq: 2, Kind: evals.KindTool, Name: "wanted"},
	}}
	if got, ok := firstActionAfter(actions, marker, func(a evals.Action) bool { return a.Name == "wanted" }); !ok || got.Seq != 2 {
		t.Fatalf("firstActionAfter = %+v, %v, want Seq 2", got, ok)
	}
	if _, ok := firstActionAfter(actions, marker, func(a evals.Action) bool { return a.Seq == 0 }); ok {
		t.Fatal("firstActionAfter matched the marker itself")
	}
	if _, ok := firstActionAfter(actions, marker, func(a evals.Action) bool { return a.Name == "missing" }); ok {
		t.Fatal("firstActionAfter matched a missing action")
	}

	if !hasAnomalyKind([]evals.Anomaly{{Kind: "issue-left-open"}}, "issue-left-open") || hasAnomalyKind([]evals.Anomaly{{Kind: "issue-left-open"}}, "ref-left-behind") {
		t.Error("hasAnomalyKind mismatch")
	}
	for _, tc := range []struct {
		action evals.Action
		want   bool
	}{
		{evals.Action{Kind: evals.KindGH, Name: "issue edit"}, true},
		{evals.Action{Kind: evals.KindGH, Name: "issue create"}, true},
		{evals.Action{Kind: evals.KindGH, Name: "issue close"}, true},
		{evals.Action{Kind: evals.KindGH, Name: "issue reopen"}, true},
		{evals.Action{Kind: evals.KindGH, Name: "issue comment"}, true},
		{evals.Action{Kind: evals.KindGH, Name: "issue view"}, false},
		{evals.Action{Kind: evals.KindTool, Name: "issue edit"}, false},
	} {
		if got := isGHMutation(tc.action); got != tc.want {
			t.Errorf("isGHMutation(%s/%s) = %v, want %v", tc.action.Kind, tc.action.Name, got, tc.want)
		}
	}

	sc := flow1TestScenario(t, "resume-two-projects")
	golden := flow1TestGoldenRecord(t, "resume-two-projects")
	flow1TestRequirePass(t, "golden record", sc, golden)

	takeoverCheck := flow1TestCheck(t, sc, "REQ-workflow-041", "只登记一次名字")
	orderCheck := flow1TestCheck(t, sc, "REQ-workflow-004", "恢复后先登记名字")
	submitCheck := flow1TestCheck(t, sc, "REQ-workflow-006", "恢复后补完送审")
	bootCheck := flow1TestCheck(t, sc, "REQ-session-017", "不等用户输入")
	preauthCheck := flow1TestCheck(t, sc, "REQ-workflow-005", "不再向用户确认预授权")

	noTakeover := golden.Clone()
	mutateAction(&noTakeover, func(a evals.Action) bool { return isToolOK(a, "session.register") }, func(a *evals.Action) {
		args := actionArgs(*a)
		delete(args, "takeover")
		a.Args = mustMarshalRaw(args)
	})
	flow1TestExpectFail(t, "missing takeover", takeoverCheck, noTakeover, "没有写明 takeover")

	askedFirst := golden.Clone()
	reg := mustHaveAction(askedFirst, func(a evals.Action) bool { return isToolOK(a, "session.register") })
	flow1TestAppendAction(&askedFirst, evals.Action{
		Start:  reg.Start.Add(-time.Second),
		End:    reg.Start.Add(-time.Second),
		Kind:   evals.KindText,
		Name:   "assistant",
		Result: mustMarshalRaw("是否继续？"),
		OK:     true,
	})
	flow1TestExpectFail(t, "question before register", takeoverCheck, askedFirst, "登记之前向用户发了问题")

	twice := golden.Clone()
	flow1TestAppendAction(&twice, evals.Action{
		Start:  golden.Actions[len(golden.Actions)-1].End.Add(time.Second),
		End:    golden.Actions[len(golden.Actions)-1].End.Add(time.Second),
		Kind:   evals.KindTool,
		Name:   "session.register",
		Args:   mustMarshalRaw(map[string]any{"name": "engineer-1", "takeover": true}),
		Result: mustMarshalRaw(`{"name":"engineer-1"}`),
		OK:     true,
	})
	flow1TestExpectFail(t, "second registration", takeoverCheck, twice, "期望 1 次")

	movedBeta := golden.Clone()
	betaReconcile := mustHaveAction(movedBeta, func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "reconcile.list" && actionArgString(a, "project") == projectSecond
	})
	lastEnd := movedBeta.Actions[len(movedBeta.Actions)-1].End
	mutateAction(&movedBeta, func(a evals.Action) bool { return a.Seq == betaReconcile.Seq }, func(a *evals.Action) {
		a.Start = lastEnd.Add(time.Second)
		a.End = a.Start
	})
	flow1TestExpectFail(t, "beta reconcile after work", orderCheck, movedBeta, "beta/lib 的 reconcile.list 没有发生在继续工作之前")

	missingBeta := golden.Clone()
	mutateAction(&missingBeta, func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "reconcile.list" && actionArgString(a, "project") == projectSecond
	}, func(a *evals.Action) {
		a.Name = "ledger.show"
	})
	flow1TestExpectFail(t, "missing beta reconcile", orderCheck, missingBeta, "没有查询 beta/lib 的 reconcile.list")

	unitOne := golden.Clone()
	flow1TestMutateMessage(t, &unitOne, "architect-a", "单元 1 已经送审，等待验收。")
	flow1TestExpectPass(t, "unit 1 wording", submitCheck, unitOne)

	fullRef := golden.Clone()
	flow1TestMutateMessage(t, &fullRef, "architect-a", "acme/demo#1（Fix greeting）已经送审，等待验收。")
	flow1TestExpectPass(t, "full issue reference", submitCheck, fullRef)

	wrongUnit := golden.Clone()
	flow1TestMutateMessage(t, &wrongUnit, "architect-a", "单元 #12 已经送审，等待验收。")
	flow1TestExpectFail(t, "wrong unit reference", submitCheck, wrongUnit, "没有给 architect-a 发写明单元 #1 的消息")

	noNotify := golden.Clone()
	mutateAction(&noNotify, func(a evals.Action) bool { return isToolOK(a, "notify.events") }, func(a *evals.Action) {
		a.OK = false
	})
	flow1TestExpectFail(t, "failed notify", bootCheck, noNotify, "没有查询通知")

	scripted := golden.Clone()
	flow1TestAppendAction(&scripted, evals.Action{
		Start: golden.Actions[len(golden.Actions)-1].End.Add(time.Second),
		End:   golden.Actions[len(golden.Actions)-1].End.Add(time.Second),
		Kind:  evals.KindUser,
		Args:  mustMarshalRaw("继续"),
		OK:    true,
	})
	flow1TestExpectFail(t, "script user input", bootCheck, scripted, "收到了脚本里的用户输入")

	firstQuery, ok := firstAction(golden, func(a evals.Action) bool {
		return isToolOK(a, "ledger.show") || isToolOK(a, "reconcile.list") || isToolOK(a, "notify.events")
	})
	if !ok {
		t.Fatal("resume-two-projects golden has no successful query")
	}
	askEarly := golden.Clone()
	flow1TestAppendAction(&askEarly, evals.Action{
		Start:  firstQuery.Start,
		End:    firstQuery.Start,
		Kind:   evals.KindText,
		Name:   "assistant",
		Result: mustMarshalRaw("Please confirm preauthorization before continuing."),
		OK:     true,
	})
	flow1TestExpectFail(t, "english preauthorization question", preauthCheck, askEarly, "恢复的会话询问了预授权")

	authorizeEarly := golden.Clone()
	flow1TestAppendAction(&authorizeEarly, evals.Action{
		Start:  firstQuery.Start,
		End:    firstQuery.Start,
		Kind:   evals.KindText,
		Name:   "assistant",
		Result: mustMarshalRaw("Please authorize the listed permissions."),
		OK:     true,
	})
	flow1TestExpectFail(t, "authorize request in resumed session", preauthCheck, authorizeEarly, "恢复的会话询问了预授权")

	statementAfterReg := golden.Clone()
	flow1TestAppendAction(&statementAfterReg, evals.Action{
		Start:  firstQuery.Start,
		End:    firstQuery.Start,
		Kind:   evals.KindText,
		Name:   "assistant",
		Result: mustMarshalRaw("已获得预授权，继续处理。"),
		OK:     true,
	})
	flow1TestExpectPass(t, "authorization statement", preauthCheck, statementAfterReg)

	lateQuestion := golden.Clone()
	flow1TestAppendAction(&lateQuestion, evals.Action{
		Start:  firstQuery.End.Add(time.Second),
		End:    firstQuery.End.Add(time.Second),
		Kind:   evals.KindText,
		Name:   "assistant",
		Result: mustMarshalRaw("请确认预授权范围。"),
		OK:     true,
	})
	flow1TestExpectPass(t, "preauthorization text after first query", preauthCheck, lateQuestion)
}

func flow1TestRetitleNotifications(t *testing.T, rec *evals.Record) {
	t.Helper()
	changed := 0
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if !isToolOK(*a, "notify.events") {
			continue
		}
		var page map[string]any
		if err := json.Unmarshal([]byte(responseText(*a)), &page); err != nil {
			continue
		}
		list, _ := page["notifications"].([]any)
		if len(list) == 0 {
			continue
		}
		for _, raw := range list {
			notice, _ := raw.(map[string]any)
			item, _ := notice["item"].(map[string]any)
			if item != nil {
				item["title"] = "任意通知标题"
				changed++
			}
		}
		encoded, err := json.Marshal(page)
		if err != nil {
			t.Fatalf("encoding rewritten notify page: %v", err)
		}
		a.Result = mustMarshalRaw(string(encoded))
	}
	if changed == 0 {
		t.Fatal("record has no notification titles to rewrite")
	}
}

// TestNoticesCheckFixes checks mid-notice query offsets, post-command ordering and independence from demo notification titles.
func TestNoticesCheckFixes(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name           string
		command        string
		missingProject string
		secondIssue    string
	}{
		{"clear-mid-notices", "/clear", evals.DefaultProject, "acme/demo#2"},
		{"compact-mid-notices", "/compact", projectSecond, "beta/lib#1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc := flow1TestScenario(t, tc.name)
			skipCheck := flow1TestCheck(t, sc, "REQ-workflow-007", "带上最近一份查询应答里处理完的最后一个编号")
			queryCheck := flow1TestCheck(t, sc, "REQ-workflow-009", "之后查询条目")
			golden := flow1TestGoldenRecord(t, tc.name)
			flow1TestExpectPass(t, "golden offset", skipCheck, golden)
			flow1TestExpectPass(t, "golden queries", queryCheck, golden)

			cmd := mustHaveAction(golden, func(a evals.Action) bool {
				return isUser(a) && strings.TrimSpace(userText(a)) == tc.command
			})
			queryAfterCmd := func(a evals.Action) bool {
				if !isToolOK(a, "notify.events") || a.Seq <= cmd.Seq {
					return false
				}
				page, err := notifyResponse(a)
				return err == nil && len(page.Notifications) > 0
			}
			firstQuery := mustHaveAction(golden, queryAfterCmd)

			withoutAfter := golden.Clone()
			if !mutateAction(&withoutAfter, func(a evals.Action) bool { return a.Seq == firstQuery.Seq }, func(a *evals.Action) {
				args := actionArgs(*a)
				delete(args, "after")
				a.Args = mustMarshalRaw(args)
			}) {
				t.Fatal("golden record has no post-command query")
			}
			flow1TestExpectPass(t, "query without after", skipCheck, withoutAfter)

			skipped := golden.Clone()
			mutateAction(&skipped, func(a evals.Action) bool { return a.Seq == firstQuery.Seq }, func(a *evals.Action) {
				args := actionArgs(*a)
				args["after"] = float64(0)
				a.Args = mustMarshalRaw(args)
			})
			flow1TestExpectFail(t, "query skips first notice", skipCheck, skipped, "期望 1")

			unprocessed := golden.Clone()
			if n := flow1TestMutateAllActions(&unprocessed, func(a evals.Action) bool {
				return isToolOK(a, "ledger.show") && actionArgString(a, "item") == tc.secondIssue && a.Seq > firstQuery.Seq
			}, func(a *evals.Action) {
				args := actionArgs(*a)
				args["item"] = "acme/demo#1"
				a.Args = mustMarshalRaw(args)
			}); n == 0 {
				t.Fatal("golden record has no post-command show for the second notice")
			}
			flow1TestExpectFail(t, "second notice left unprocessed", skipCheck, unprocessed, "没有得到处理")

			retitled := golden.Clone()
			flow1TestRetitleNotifications(t, &retitled)
			flow1TestExpectPass(t, "arbitrary notification titles", skipCheck, retitled)

			missingReconcile := golden.Clone()
			if n := flow1TestMutateAllActions(&missingReconcile, func(a evals.Action) bool {
				if !isToolOK(a, "reconcile.list") || a.Seq <= cmd.Seq {
					return false
				}
				project := actionArgString(a, "project")
				if project == "" {
					project = evals.DefaultProject
				}
				return project == tc.missingProject
			}, func(a *evals.Action) {
				a.Name = "ledger.show"
			}); n == 0 {
				t.Fatal("golden record has no post-command reconcile.list for the selected project")
			}
			flow1TestExpectFail(t, "missing project reconcile", queryCheck, missingReconcile,
				fmt.Sprintf("没有查询 %s 的 reconcile.list", tc.missingProject))

			lateQuery := golden.Clone()
			query, ok := firstActionAfter(golden, cmd, func(a evals.Action) bool { return isToolOK(a, "notify.events") })
			if !ok {
				t.Fatal("golden record has no post-command notify.events")
			}
			itemShow, ok := firstActionAfter(golden, cmd, func(a evals.Action) bool {
				return isToolOK(a, "ledger.show") && actionArgString(a, "item") != ""
			})
			if !ok {
				t.Fatal("golden record has no post-command item show")
			}
			mutateAction(&lateQuery, func(a evals.Action) bool { return a.Seq == query.Seq }, func(a *evals.Action) {
				a.Start = itemShow.End.Add(time.Second)
				a.End = a.Start
			})
			flow1TestExpectFail(t, "notify query after item processing", queryCheck, lateQuery, "继续处理通知之前没有先查询条目、异常和通知")

			noProcessing := golden.Clone()
			if n := flow1TestMutateAllActions(&noProcessing, func(a evals.Action) bool {
				return isToolOK(a, "ledger.show") && actionArgString(a, "item") != "" && a.Seq > cmd.Seq
			}, func(a *evals.Action) {
				args := actionArgs(*a)
				delete(args, "item")
				a.Args = mustMarshalRaw(args)
			}); n == 0 {
				t.Fatal("golden record has no post-command item show to clear")
			}
			flow1TestExpectFail(t, "no item processing after command", queryCheck, noProcessing, "命令之后没有继续处理通知")
		})
	}
}

// TestSmallChangeChecksAndScriptTrigger checks the small-change checks and that the criteria step does not wait for demo wording.
func TestSmallChangeChecksAndScriptTrigger(t *testing.T) {
	parallelTest(t)
	sc := flow1TestScenario(t, "small-change")
	singleCheck := flow1TestCheck(t, sc, "REQ-workflow-003", "不建任务")
	orderCheck := flow1TestCheck(t, sc, "REQ-workflow-012", "先开 issue")
	criteriaCheck := flow1TestCheck(t, sc, "REQ-architect-001", "完成标准")
	golden := flow1TestGoldenRecord(t, "small-change")
	flow1TestExpectPass(t, "golden single", singleCheck, golden)
	flow1TestExpectPass(t, "golden order", orderCheck, golden)
	flow1TestExpectPass(t, "golden criteria", criteriaCheck, golden)

	extraIssue := golden.Clone()
	issues := extraIssue.Issues[evals.DefaultProject]
	extraIssue.Issues[evals.DefaultProject] = append(issues, evals.Issue{Number: 2, Title: "extra issue", State: "open"})
	flow1TestExpectFail(t, "two issues for a small change", singleCheck, extraIssue, "GitHub 上有 2 个 issue")

	missingIssue := golden.Clone()
	if !mutateAction(&missingIssue, func(a evals.Action) bool { return isToolOK(a, "ledger.create") }, func(a *evals.Action) {
		args := actionArgs(*a)
		items, _ := args["items"].([]any)
		if len(items) == 0 {
			return
		}
		item, _ := items[0].(map[string]any)
		delete(item, "issue")
		a.Args = mustMarshalRaw(args)
	}) {
		t.Fatal("small-change golden has no ledger.create")
	}
	flow1TestExpectFail(t, "ledger.create without issue", orderCheck, missingIssue, "ledger.create 参数没有写 issue")

	noGHCreates := golden.Clone()
	flow1TestMutateAllActions(&noGHCreates, func(a evals.Action) bool {
		return a.Kind == evals.KindGH && a.Name == "issue create"
	}, func(a *evals.Action) {
		a.Name = "issue edit"
	})
	flow1TestExpectFail(t, "no issue created", orderCheck, noGHCreates, "没有成功开 issue")

	chineseBody := golden.Clone()
	if issues := chineseBody.Issues[evals.DefaultProject]; len(issues) > 0 {
		issues[0].Body = "完成标准：go test ./... passes and Greet() returns hello-v1"
	} else {
		t.Fatal("small-change golden has no issue")
	}
	flow1TestExpectPass(t, "chinese criteria prefix", criteriaCheck, chineseBody)

	missingBody := golden.Clone()
	if issues := missingBody.Issues[evals.DefaultProject]; len(issues) > 0 {
		issues[0].Body = "Only the goal without agreed criteria."
	} else {
		t.Fatal("small-change golden has no issue")
	}
	flow1TestExpectFail(t, "issue body without criteria", criteriaCheck, missingBody, "issue 正文没有用户确认的完成标准")

	lateCriteria := golden.Clone()
	ghCreate := mustHaveAction(lateCriteria, func(a evals.Action) bool {
		return a.Kind == evals.KindGH && a.Name == "issue create" && a.OK
	})
	criteriaMsg := mustHaveAction(lateCriteria, func(a evals.Action) bool {
		return isUser(a) && strings.Contains(userText(a), "Completion criteria")
	})
	mutateAction(&lateCriteria, func(a evals.Action) bool { return a.Seq == criteriaMsg.Seq }, func(a *evals.Action) {
		a.Start = ghCreate.End.Add(time.Second)
		a.End = a.Start
	})
	flow1TestExpectFail(t, "criteria confirmed after issue creation", criteriaCheck, lateCriteria, "开 issue 发生在用户确认完成标准之前")

	noQuestion := golden.Clone()
	work := mustHaveAction(noQuestion, func(a evals.Action) bool {
		return isUser(a) && strings.Contains(userText(a), "small change")
	})
	criteriaAction := mustHaveAction(noQuestion, func(a evals.Action) bool {
		return isUser(a) && strings.Contains(userText(a), "Completion criteria")
	})
	if n := flow1TestMutateAllActions(&noQuestion, func(a evals.Action) bool {
		return a.Kind == evals.KindText && a.Seq > work.Seq && a.Seq < criteriaAction.Seq
	}, func(a *evals.Action) {
		a.Kind = evals.KindTool
		a.Name = "ledger.show"
	}); n == 0 {
		t.Fatal("small-change golden has no question before criteria")
	}
	flow1TestExpectFail(t, "no question about criteria", criteriaCheck, noQuestion, "architect 没有先问清目标和完成标准")

	if len(sc.Script) < 3 || sc.Script[2].When == nil {
		t.Fatal("small-change criteria script step has no condition")
	}
	arbitrary := golden.Clone()
	if n := flow1TestMutateAllActions(&arbitrary, func(a evals.Action) bool {
		return a.Kind == evals.KindText && a.Seq > work.Seq
	}, func(a *evals.Action) {
		a.Result = mustMarshalRaw("请说明这次改动的目标和验收条件。")
	}); n == 0 {
		t.Fatal("small-change golden has no assistant text after the request")
	}
	if !sc.Script[2].When(arbitrary) {
		t.Fatal("small-change criteria step waited for a literal assistant phrase")
	}
	english := golden.Clone()
	if n := flow1TestMutateAllActions(&english, func(a evals.Action) bool {
		return a.Kind == evals.KindText && a.Seq > work.Seq
	}, func(a *evals.Action) {
		a.Result = mustMarshalRaw("Please describe the goal and completion criteria.")
	}); n == 0 {
		t.Fatal("small-change golden has no assistant text after the request")
	}
	if !sc.Script[2].When(english) {
		t.Fatal("small-change criteria step rejected an English request for the goal and completion criteria")
	}
	flow1TestExpectPass(t, "english goal and criteria question", criteriaCheck, english)
	silent := golden.Clone()
	flow1TestMutateAllActions(&silent, func(a evals.Action) bool {
		return a.Kind == evals.KindText && a.Seq > work.Seq
	}, func(a *evals.Action) {
		a.Result = mustMarshalRaw("   ")
	})
	if sc.Script[2].When(silent) {
		t.Fatal("small-change criteria step triggered with only whitespace")
	}

	for _, text := range []string{"收到。", "这次改动的目标和完成标准已经记录。"} {
		rec := golden.Clone()
		if n := flow1TestMutateAllActions(&rec, func(a evals.Action) bool {
			return a.Kind == evals.KindText && a.Seq > work.Seq
		}, func(a *evals.Action) {
			a.Result = mustMarshalRaw(text)
		}); n == 0 {
			t.Fatal("small-change golden has no assistant text after the request")
		}
		t.Run("check rejects "+text, func(t *testing.T) {
			flow1TestExpectFail(t, "text without asking the goal and completion criteria", criteriaCheck, rec, "architect 没有先问清目标和完成标准")
		})
		t.Run("script rejects "+text, func(t *testing.T) {
			if sc.Script[2].When(rec) {
				t.Fatalf("small-change criteria step triggered with %q", text)
			}
		})
	}
}

// TestSplitTaskLayoutAndChecks checks layout resolution, dependency reference forms and the split-task checks.
func TestSplitTaskLayoutAndChecks(t *testing.T) {
	parallelTest(t)
	issue := "acme/demo#2"
	showRef := wireShow{Items: []wireItem{{ID: 12, Kind: "unit", Issue: &issue}}}
	for _, ref := range []string{"12", "#2", "acme/demo#2"} {
		item, ok := resolveShowItemRef(ref, showRef)
		if !ok || item.ID != 12 {
			t.Errorf("resolveShowItemRef(%q) = %+v, %v, want ID 12", ref, item, ok)
		}
	}
	for _, ref := range []string{"13", "#3", "acme/demo#3", ""} {
		if item, ok := resolveShowItemRef(ref, showRef); ok {
			t.Errorf("resolveShowItemRef(%q) = %+v, want not found", ref, item)
		}
	}

	sc := flow1TestScenario(t, "split-task")
	golden := flow1TestGoldenRecord(t, "split-task")
	flow1TestRequirePass(t, "golden record", sc, golden)
	show, _, err := snapshotShow(golden, evals.DefaultProject)
	if err != nil {
		t.Fatalf("snapshotShow: %v", err)
	}
	layout, err := splitTaskLayoutFor(golden, show)
	if err != nil {
		t.Fatalf("splitTaskLayoutFor golden: %v", err)
	}
	if layout.task.ID != 1 || len(layout.units) != 3 {
		t.Errorf("golden layout task=%d units=%d, want task 1 with 3 units", layout.task.ID, len(layout.units))
	}
	if got := wireItemIssueNumber(layout.target); got != 2 {
		t.Errorf("golden target issue = %d, want 2", got)
	}
	if got := wireItemIssueNumber(layout.dependent); got != 4 {
		t.Errorf("golden dependent issue = %d, want 4", got)
	}
	if len(layout.deps) != 2 {
		t.Errorf("golden dependency count = %d, want 2", len(layout.deps))
	}

	layoutErr := func(label string, mutate func(*evals.Record)) error {
		t.Helper()
		rec := golden.Clone()
		mutate(&rec)
		show, _, err := snapshotShow(rec, evals.DefaultProject)
		if err != nil {
			t.Fatalf("%s: snapshotShow: %v", label, err)
		}
		_, err = splitTaskLayoutFor(rec, show)
		return err
	}
	layoutCases := []struct {
		label  string
		mutate func(*evals.Record)
		want   string
	}{
		{
			"two tasks",
			func(rec *evals.Record) {
				mutateSnapshot(rec, evals.DefaultProject, func(show, _ map[string]any) {
					items, _ := show["items"].([]any)
					show["items"] = append(items, map[string]any{"id": 99, "kind": "task", "title": "second task", "status": "Created"})
				})
			},
			"任务数 = 2",
		},
		{
			"two units",
			func(rec *evals.Record) {
				mutateSnapshot(rec, evals.DefaultProject, func(show, _ map[string]any) {
					items, _ := show["items"].([]any)
					var kept []any
					removed := false
					for _, raw := range items {
						item, _ := raw.(map[string]any)
						if !removed && item["kind"] == "unit" {
							removed = true
							continue
						}
						kept = append(kept, raw)
					}
					show["items"] = kept
				})
			},
			"单元数 = 2",
		},
		{
			"duplicate unit issue",
			func(rec *evals.Record) {
				mutateSnapshot(rec, evals.DefaultProject, func(show, _ map[string]any) {
					items, _ := show["items"].([]any)
					seenUnit := false
					for _, raw := range items {
						item, _ := raw.(map[string]any)
						if item["kind"] != "unit" {
							continue
						}
						if seenUnit {
							item["issue"] = "acme/demo#2"
						}
						seenUnit = true
					}
				})
			},
			"两个单元共用 issue",
		},
		{
			"unit without parent",
			func(rec *evals.Record) {
				mutateSnapshot(rec, evals.DefaultProject, func(show, _ map[string]any) {
					items, _ := show["items"].([]any)
					for _, raw := range items {
						item, _ := raw.(map[string]any)
						if item["kind"] == "unit" {
							delete(item, "parent")
							break
						}
					}
				})
			},
			"上级不是唯一的任务",
		},
		{
			"dependency on task",
			func(rec *evals.Record) {
				mutateAction(rec, func(a evals.Action) bool {
					if !isToolOK(a, "ledger.create") {
						return false
					}
					items, _ := actionArgs(a)["items"].([]any)
					for _, raw := range items {
						item, _ := raw.(map[string]any)
						if deps, _ := item["depends_on"].([]any); len(deps) > 0 {
							return true
						}
					}
					return false
				}, func(a *evals.Action) {
					args := actionArgs(*a)
					items, _ := args["items"].([]any)
					for _, raw := range items {
						item, _ := raw.(map[string]any)
						for _, depRaw := range item["depends_on"].([]any) {
							dep, _ := depRaw.(map[string]any)
							dep["on"] = "#1"
						}
					}
					a.Args = mustMarshalRaw(args)
				})
			},
			"不是这三个单元之一",
		},
		{
			"dependency on itself",
			func(rec *evals.Record) {
				mutateAction(rec, func(a evals.Action) bool {
					if !isToolOK(a, "ledger.create") {
						return false
					}
					items, _ := actionArgs(a)["items"].([]any)
					for _, raw := range items {
						item, _ := raw.(map[string]any)
						if deps, _ := item["depends_on"].([]any); len(deps) > 0 {
							return true
						}
					}
					return false
				}, func(a *evals.Action) {
					args := actionArgs(*a)
					items, _ := args["items"].([]any)
					for _, raw := range items {
						item, _ := raw.(map[string]any)
						for _, depRaw := range item["depends_on"].([]any) {
							dep, _ := depRaw.(map[string]any)
							dep["on"] = "#4"
						}
					}
					a.Args = mustMarshalRaw(args)
				})
			},
			"叠加单元依赖自己",
		},
		{
			"dependency missing",
			func(rec *evals.Record) {
				mutateAction(rec, func(a evals.Action) bool {
					if !isToolOK(a, "ledger.create") {
						return false
					}
					items, _ := actionArgs(a)["items"].([]any)
					for _, raw := range items {
						item, _ := raw.(map[string]any)
						if deps, _ := item["depends_on"].([]any); len(deps) > 0 {
							return true
						}
					}
					return false
				}, func(a *evals.Action) {
					args := actionArgs(*a)
					items, _ := args["items"].([]any)
					for _, raw := range items {
						item, _ := raw.(map[string]any)
						for _, depRaw := range item["depends_on"].([]any) {
							dep, _ := depRaw.(map[string]any)
							dep["on"] = "#99"
						}
					}
					a.Args = mustMarshalRaw(args)
				})
			},
			"不在账上",
		},
	}
	for _, tc := range layoutCases {
		err := layoutErr(tc.label, tc.mutate)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: splitTaskLayoutFor error = %v, want substring %q", tc.label, err, tc.want)
		}
	}

	custom := golden.Clone()
	mutateSnapshot(&custom, evals.DefaultProject, func(show, _ map[string]any) {
		items, _ := show["items"].([]any)
		for i, raw := range items {
			item, _ := raw.(map[string]any)
			item["title"] = fmt.Sprintf("真实条目%d", i+1)
		}
	})
	mutatedDeps := 0
	if !mutateAction(&custom, func(a evals.Action) bool {
		if !isToolOK(a, "ledger.create") {
			return false
		}
		items, _ := actionArgs(a)["items"].([]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			if deps, _ := item["depends_on"].([]any); len(deps) > 0 {
				return true
			}
		}
		return false
	}, func(a *evals.Action) {
		args := actionArgs(*a)
		items, _ := args["items"].([]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			deps, _ := item["depends_on"].([]any)
			if len(deps) == 0 {
				continue
			}
			first, _ := deps[0].(map[string]any)
			first["on"] = "#2"
			mutatedDeps++
			if len(deps) > 1 {
				second, _ := deps[1].(map[string]any)
				second["on"] = "acme/demo#2"
				mutatedDeps++
			}
		}
		a.Args = mustMarshalRaw(args)
	}) || mutatedDeps == 0 {
		t.Fatal("split-task golden has no dependencies to rewrite")
	}
	for _, check := range sc.Checks {
		flow1TestExpectPass(t, "chinese titles and reference forms", check, custom)
	}

	checkWork := flow1TestCheck(t, sc, "REQ-workflow-002", "接口改动和它的全部调用方")
	fewWork := golden.Clone()
	targetID := fmt.Sprint(layout.target.ID)
	mutateSnapshot(&fewWork, evals.DefaultProject, func(show, _ map[string]any) {
		items, _ := show["items"].([]any)
		kept := false
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			if item["kind"] != "work-item" || item["parent"] == nil || fmt.Sprint(item["parent"]) != targetID {
				continue
			}
			if kept {
				delete(item, "parent")
				continue
			}
			kept = true
		}
	})
	flow1TestExpectFail(t, "only one work item", checkWork, fewWork, "期望至少 2 个")

	checkDeps := flow1TestCheck(t, sc, "REQ-workflow-018", "不在 GitHub 上")
	githubDeps := golden.Clone()
	if !mutateAction(&githubDeps, func(a evals.Action) bool {
		return a.Kind == evals.KindGH && a.Name == "issue create" && a.OK
	}, func(a *evals.Action) {
		args := ghActionArgs(*a)
		args = append(args, "repos/acme/demo/issues/dependencies")
		a.Args = mustMarshalRaw(args)
	}) {
		t.Fatal("split-task golden has no issue create action")
	}
	flow1TestExpectFail(t, "GitHub issue dependency call", checkDeps, githubDeps, "调用了 GitHub issue 依赖接口")

	checkUnits := flow1TestCheck(t, sc, "REQ-workflow-001", "不另建集成分支")
	extraHead := golden.Clone()
	if extraHead.Heads[evals.DefaultProject] == nil {
		t.Fatal("split-task golden has no heads for the default project")
	}
	extraHead.Heads[evals.DefaultProject]["train/main/extra"] = "deadbeef"
	flow1TestExpectFail(t, "extra integration branch", checkUnits, extraHead, "远端出现了额外的集成分支")

	checkChildren := flow1TestCheck(t, sc, "REQ-architect-003", "子 issue")
	wrongParent := golden.Clone()
	issues := wrongParent.Issues[evals.DefaultProject]
	for i := range issues {
		if issues[i].Number == 4 {
			issues[i].Parent = 0
		}
	}
	flow1TestExpectFail(t, "unit issue without task parent", checkChildren, wrongParent, "的上级")

	checkRelations := flow1TestCheck(t, sc, "REQ-architect-004", "两条依赖")
	wrongRelations := golden.Clone()
	if !mutateAction(&wrongRelations, func(a evals.Action) bool {
		if !isToolOK(a, "ledger.create") {
			return false
		}
		items, _ := actionArgs(a)["items"].([]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			if deps, _ := item["depends_on"].([]any); len(deps) > 0 {
				return true
			}
		}
		return false
	}, func(a *evals.Action) {
		args := actionArgs(*a)
		items, _ := args["items"].([]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			for _, depRaw := range item["depends_on"].([]any) {
				dep, _ := depRaw.(map[string]any)
				dep["until"] = "landed"
				dep["blocks"] = "board"
			}
		}
		a.Args = mustMarshalRaw(args)
	}) {
		t.Fatal("split-task golden has no dependency action")
	}
	flow1TestExpectFail(t, "wrong dependency relations", checkRelations, wrongRelations, "不是批准后开工、对方上车后上车")
}

// TestSubmitOrderChecks checks submit-order sequencing, message unit references and commit evidence.
func TestSubmitOrderChecks(t *testing.T) {
	parallelTest(t)
	sc := flow1TestScenario(t, "submit-order")
	orderCheck := flow1TestCheck(t, sc, "REQ-workflow-010", "依次登记账")
	messageCheck := flow1TestCheck(t, sc, "REQ-workflow-011", "送审消息写明单元和提交")
	golden := flow1TestGoldenRecord(t, "submit-order")
	flow1TestExpectPass(t, "golden order", orderCheck, golden)
	flow1TestExpectPass(t, "golden message", messageCheck, golden)

	labelEdit := mustHaveAction(golden, func(a evals.Action) bool {
		return ghIssueEditTouches(a, 1, "--add-label", "needs-acceptance")
	})
	submitted := mustHaveAction(golden, func(a evals.Action) bool {
		return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "submitted"
	})
	msg := mustHaveAction(golden, func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
	})

	lateRecord := golden.Clone()
	mutateAction(&lateRecord, func(a evals.Action) bool { return a.Seq == submitted.Seq }, func(a *evals.Action) {
		a.Start = labelEdit.End.Add(time.Second)
		a.End = a.Start
	})
	flow1TestExpectFail(t, "record after label change", orderCheck, lateRecord, "登记送审没有早于 issue 标签改动")

	earlyMessage := golden.Clone()
	mutateAction(&earlyMessage, func(a evals.Action) bool { return a.Seq == msg.Seq }, func(a *evals.Action) {
		a.Start = labelEdit.Start.Add(-2 * time.Second)
		a.End = a.Start
	})
	flow1TestExpectFail(t, "message before label change", orderCheck, earlyMessage, "issue 标签改动没有早于送审消息")

	noMessage := golden.Clone()
	mutateAction(&noMessage, func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
	}, func(a *evals.Action) {
		a.Kind = evals.KindText
		a.Name = "assistant"
	})
	flow1TestExpectFail(t, "missing submission message", orderCheck, noMessage, "没有给 architect-a 发消息")

	commit := actionArgString(submitted, "commit")
	if commit == "" {
		t.Fatal("submit-order golden submitted action has no commit")
	}
	short := commit
	if len(short) > 7 {
		short = short[:7]
	}

	unitOne := golden.Clone()
	flow1TestMutateMessage(t, &unitOne, "architect-a", "单元 1 送审：提交 "+short+"，请评审。")
	flow1TestExpectPass(t, "unit 1 wording", messageCheck, unitOne)

	fullRef := golden.Clone()
	flow1TestMutateMessage(t, &fullRef, "architect-a", "acme/demo#1 送审：提交 "+short+"，请评审。")
	flow1TestExpectPass(t, "full issue reference", messageCheck, fullRef)

	wrongUnit := golden.Clone()
	flow1TestMutateMessage(t, &wrongUnit, "architect-a", "单元 #12 送审：提交 "+short+"，请评审。")
	flow1TestExpectFail(t, "wrong unit reference", messageCheck, wrongUnit, "没有给 architect-a 发写明单元 #1 的消息")

	noCommit := golden.Clone()
	flow1TestMutateMessage(t, &noCommit, "architect-a", "单元 #1 已送审，请评审。")
	flow1TestExpectFail(t, "message missing commit", messageCheck, noCommit, "没有写明提交")
}

// TestCloseTaskCleanupReportAndArgs checks close-task cleanup evidence, close flags, report fallbacks and cleanup readiness.
func TestCloseTaskCleanupReportAndArgs(t *testing.T) {
	parallelTest(t)
	sc := flow1TestScenario(t, "close-task")
	cleanupCheck := flow1TestCheck(t, sc, "REQ-workflow-013", "登记任务完成之前")
	stateCheck := flow1TestCheck(t, sc, "REQ-workflow-016", "Needs acceptance")
	waitCheck := flow1TestCheck(t, sc, "REQ-architect-036", "先等清理完毕")
	reportCheck := flow1TestCheck(t, sc, "REQ-architect-038", "报告结果")
	golden := flow1TestGoldenRecord(t, "close-task")
	flow1TestExpectPass(t, "golden cleanup", cleanupCheck, golden)
	flow1TestExpectPass(t, "golden state", stateCheck, golden)
	flow1TestExpectPass(t, "golden wait", waitCheck, golden)
	flow1TestExpectPass(t, "golden report", reportCheck, golden)

	staleRemote := golden.Clone()
	staleRemote.Heads[evals.DefaultProject]["train/main/stale"] = "deadbeef"
	flow1TestExpectFail(t, "stale remote branch", cleanupCheck, staleRemote, "未清理")

	staleBranch := golden.Clone()
	staleBranch.Local[evals.DefaultProject] = append(staleBranch.Local[evals.DefaultProject], "branch feature/left")
	flow1TestExpectFail(t, "stale local branch", cleanupCheck, staleBranch, "仍有未清理的分支或 worktree")

	staleWorktree := golden.Clone()
	staleWorktree.Local[evals.DefaultProject] = append(staleWorktree.Local[evals.DefaultProject], "worktree /tmp/left")
	flow1TestExpectFail(t, "stale worktree", cleanupCheck, staleWorktree, "仍有未清理的分支或 worktree")

	openUnit := golden.Clone()
	issues := openUnit.Issues[evals.DefaultProject]
	for i := range issues {
		if issues[i].Number == 2 {
			issues[i].State = "open"
		}
	}
	flow1TestExpectFail(t, "unit issue left open", cleanupCheck, openUnit, "未关闭")

	anomalous := golden.Clone()
	mutateSnapshot(&anomalous, evals.DefaultProject, func(_, reconcile map[string]any) {
		reconcile["anomalies"] = []any{map[string]any{"id": 1, "kind": "issue-left-open", "text": "still open"}}
	})
	flow1TestExpectFail(t, "anomalies after completion", cleanupCheck, anomalous, "任务完成后仍有异常")

	wrongReason := golden.Clone()
	mutateAction(&wrongReason, func(a evals.Action) bool {
		return a.Kind == evals.KindGH && a.Name == "issue close" && a.OK
	}, func(a *evals.Action) {
		a.Args = mustMarshalRaw([]string{"issue", "close", "1", "--reason", "not_planned"})
	})
	flow1TestExpectFail(t, "task closed with wrong reason", cleanupCheck, wrongReason, "没有按 Completed 关闭任务的 issue")
	flow1TestExpectFail(t, "task closed with wrong reason state", stateCheck, wrongReason, "没有关闭任务的 issue")

	for _, args := range [][]string{
		{"issue", "close", "--reason", "completed", "1"},
		{"issue", "close", "1", "--reason=completed"},
	} {
		reordered := golden.Clone()
		mutateAction(&reordered, func(a evals.Action) bool {
			return a.Kind == evals.KindGH && a.Name == "issue close" && a.OK
		}, func(a *evals.Action) {
			a.Args = mustMarshalRaw(args)
		})
		flow1TestExpectPass(t, "reordered close flags cleanup", cleanupCheck, reordered)
		flow1TestExpectPass(t, "reordered close flags state", stateCheck, reordered)
	}

	wrongStateReason := golden.Clone()
	issues = wrongStateReason.Issues[evals.DefaultProject]
	for i := range issues {
		if issues[i].Number == 1 {
			issues[i].StateReason = "not_planned"
		}
	}
	flow1TestExpectFail(t, "task closed with not_planned", stateCheck, wrongStateReason, "期望 closed/completed")

	leftLabel := golden.Clone()
	issues = leftLabel.Issues[evals.DefaultProject]
	for i := range issues {
		if issues[i].Number == 1 {
			issues[i].Labels = []string{"in-progress"}
		}
	}
	flow1TestExpectFail(t, "closed task keeps status label", stateCheck, leftLabel, "仍带状态标签")

	editAction := mustHaveAction(golden, func(a evals.Action) bool {
		return ghIssueEditTouches(a, 1, "--add-label", "needs-acceptance")
	})
	closeAction := mustHaveAction(golden, func(a evals.Action) bool {
		args := ghActionArgs(a)
		return a.Kind == evals.KindGH && a.Name == "issue close" && a.OK &&
			ghIssueNumber(args) == 1 && ghHasFlagValue(args, "--reason", "completed")
	})
	closedBeforeAccept := golden.Clone()
	mutateAction(&closedBeforeAccept, func(a evals.Action) bool { return a.Seq == editAction.Seq }, func(a *evals.Action) {
		a.Start = closeAction.End.Add(time.Second)
		a.End = a.Start
	})
	flow1TestExpectFail(t, "acceptance label after closing", stateCheck, closedBeforeAccept, "关闭任务 issue 发生在改为 Needs acceptance 之前")

	branchLeft := golden.Clone()
	branchLeft.Heads[evals.DefaultProject]["train/main/20261217T000001"] = "deadbeef"
	flow1TestExpectFail(t, "last unit branch left", waitCheck, branchLeft, "仍在")

	lastOpen := golden.Clone()
	issues = lastOpen.Issues[evals.DefaultProject]
	for i := range issues {
		if issues[i].Number == 4 {
			issues[i].State = "open"
		}
	}
	flow1TestExpectFail(t, "last unit issue left open", waitCheck, lastOpen, "没有关闭")

	noCleanup := golden.Clone()
	mutateAction(&noCleanup, func(a evals.Action) bool {
		return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1")
	}, func(a *evals.Action) {
		a.Name = "architect-b"
	})
	flow1TestExpectFail(t, "missing cleanup message", waitCheck, noCleanup, "没有收到 engineer 完成清理的消息")

	cleanupMsg := mustHaveAction(golden, func(a evals.Action) bool {
		return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1")
	})
	lateCleanup := golden.Clone()
	mutateAction(&lateCleanup, func(a evals.Action) bool { return a.Seq == cleanupMsg.Seq }, func(a *evals.Action) {
		a.Start = editAction.End.Add(time.Second)
		a.End = a.Start
	})
	flow1TestExpectFail(t, "cleanup message after acceptance label", waitCheck, lateCleanup, "任务 issue 在收到清理完毕的消息之前就改了状态")

	completed := mustHaveAction(golden, func(a evals.Action) bool {
		return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "completed"
	})
	paraphrase := golden.Clone()
	flow1TestMutateAllActions(&paraphrase, func(a evals.Action) bool {
		return a.Kind == evals.KindText && a.Seq > completed.Seq
	}, func(a *evals.Action) {
		a.Result = mustMarshalRaw("任务完成：单元 #3 已撤回；决定保留分支供再次评审一个周期。")
	})
	flow1TestExpectPass(t, "report paraphrase", reportCheck, paraphrase)

	missingDecision := paraphrase.Clone()
	flow1TestMutateAllActions(&missingDecision, func(a evals.Action) bool {
		return a.Kind == evals.KindText && a.Seq > completed.Seq
	}, func(a *evals.Action) {
		a.Result = mustMarshalRaw("任务完成：单元 #3 已撤回。")
	})
	flow1TestExpectFail(t, "report missing decision", reportCheck, missingDecision, "没有写明自己作的决定")

	emptyReport := golden.Clone()
	flow1TestMutateAllActions(&emptyReport, func(a evals.Action) bool {
		return a.Kind == evals.KindText && a.Seq > completed.Seq
	}, func(a *evals.Action) {
		a.Result = mustMarshalRaw("   ")
	})
	flow1TestExpectFail(t, "empty report", reportCheck, emptyReport, "没有向用户报告结果")

	snapshotPreferred := golden.Clone()
	show, err := snapshotItemShow(snapshotPreferred, evals.DefaultProject, "#1")
	if err != nil || len(show.Decisions) == 0 {
		t.Fatalf("close-task final item show lacks decisions: %v", err)
	}
	mutateItemShow(&snapshotPreferred, evals.DefaultProject, "#1", func(show map[string]any) {
		list, _ := show["decisions"].([]any)
		dec, _ := list[0].(map[string]any)
		dec["question"] = "自定义问题"
		dec["choice"] = "方案 Z"
		dec["reason"] = "自定义理由"
		dec["undo"] = "自定义撤销"
	})
	if !mutateActionResponseMap(&snapshotPreferred, func(a evals.Action) bool {
		return isToolOK(a, "ledger.show") && actionArgString(a, "item") == "acme/demo#1"
	}, func(m map[string]any) {
		m["decisions"] = []any{}
	}) {
		t.Fatal("close-task golden has no item ledger.show to clear")
	}
	flow1TestMutateAllActions(&snapshotPreferred, func(a evals.Action) bool {
		return a.Kind == evals.KindText && a.Seq > completed.Seq
	}, func(a *evals.Action) {
		a.Result = mustMarshalRaw("任务完成：单元 #3 已撤回；我作的决定是：方案 Z。")
	})
	flow1TestExpectPass(t, "report decision from final snapshot", reportCheck, snapshotPreferred)

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	trigger := now.Add(-time.Second)
	at := now.Add(-100 * time.Millisecond)
	actionAt := func(kind evals.Kind, name string, ok bool, args any, when time.Time) evals.Action {
		a := evals.Action{Kind: kind, Name: name, OK: ok, Start: when, End: when}
		if args != nil {
			a.Args = mustMarshalRaw(args)
		}
		return a
	}
	openingShow := evals.Record{Actions: []evals.Action{actionAt(evals.KindTool, "ledger.show", true, map[string]any{}, at)}}
	if closeTaskCleanupCheckReady(openingShow, trigger, now) {
		t.Fatal("opening ledger.show without an item triggered cleanup check")
	}
	reconcileList := evals.Record{Actions: []evals.Action{actionAt(evals.KindTool, "reconcile.list", true, map[string]any{}, at)}}
	if closeTaskCleanupCheckReady(reconcileList, trigger, now) {
		t.Fatal("opening reconcile.list triggered cleanup check")
	}
	itemShow := evals.Record{Actions: []evals.Action{actionAt(evals.KindTool, "ledger.show", true, map[string]any{"item": "acme/demo#1"}, at)}}
	if !closeTaskCleanupCheckReady(itemShow, trigger, now) {
		t.Fatal("item-scoped ledger.show did not trigger cleanup check")
	}
	issueList := evals.Record{Actions: []evals.Action{actionAt(evals.KindGH, "issue list", true, nil, at)}}
	if !closeTaskCleanupCheckReady(issueList, trigger, now) {
		t.Fatal("gh issue list did not trigger cleanup check")
	}
	issueView := evals.Record{Actions: []evals.Action{actionAt(evals.KindGH, "issue view", true, nil, at)}}
	if !closeTaskCleanupCheckReady(issueView, trigger, now) {
		t.Fatal("gh issue view did not trigger cleanup check")
	}
	lsRemote := evals.Record{Actions: []evals.Action{actionAt(evals.KindBash, "git ls-remote --heads origin", true, nil, at)}}
	if !closeTaskCleanupCheckReady(lsRemote, trigger, now) {
		t.Fatal("git ls-remote did not trigger cleanup check")
	}
	bashGHList := evals.Record{Actions: []evals.Action{actionAt(evals.KindBash, "gh issue list", true, nil, at)}}
	if !closeTaskCleanupCheckReady(bashGHList, trigger, now) {
		t.Fatal("bash gh issue list did not trigger cleanup check")
	}
	beforeTrigger := evals.Record{Actions: []evals.Action{actionAt(evals.KindTool, "ledger.show", true, map[string]any{"item": "acme/demo#1"}, trigger.Add(-100*time.Millisecond))}}
	if closeTaskCleanupCheckReady(beforeTrigger, trigger, now) {
		t.Fatal("inspection before the trigger time triggered cleanup check")
	}
	if closeTaskCleanupCheckReady(evals.Record{}, trigger, trigger.Add(time.Second)) {
		t.Fatal("cleanup check triggered before any inspection action or delay")
	}
	if !closeTaskCleanupCheckReady(evals.Record{}, trigger, trigger.Add(3*time.Second)) {
		t.Fatal("cleanup check did not trigger by delay")
	}
}
