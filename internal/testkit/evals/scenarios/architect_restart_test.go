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

func archRestartTestRecord(t *testing.T, name string) evals.Record {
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

func archRestartTestMutateShow(t *testing.T, rec *evals.Record, ref string, change func(*archLedgerShow)) {
	t.Helper()
	if !archMutateFinalItemShow(rec, ref, change) {
		t.Fatalf("record has no final item show for %s", ref)
	}
}

func archRestartTestDropActions(rec evals.Record, pred func(evals.Action) bool) evals.Record {
	kept := make([]evals.Action, 0, len(rec.Actions))
	for _, a := range rec.Actions {
		if !pred(a) {
			kept = append(kept, a)
		}
	}
	rec.Actions = kept
	return rec
}

func archRestartTestGolden(t *testing.T, name string, reqs []string) {
	t.Helper()
	sc := archStatesTestScenario(t, name)
	if sc.Role != evals.RoleArchitect {
		t.Fatalf("role = %q, want %q", sc.Role, evals.RoleArchitect)
	}
	if !slices.Equal(sc.Reqs, reqs) {
		t.Fatalf("Reqs = %v, want %v", sc.Reqs, reqs)
	}
	rec := archRestartTestRecord(t, name)
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if verdict.Outcome != evals.Pass {
		for _, result := range verdict.Results {
			if result.Outcome != evals.Pass && len(result.Failures) > 0 && result.Failures[0] != nil {
				t.Errorf("check %q failed: %v", result.Check.Text, result.Failures[0])
			}
		}
		t.Fatalf("golden record %s outcome = %s, want pass", name, verdict.Outcome)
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
	for _, req := range reqs {
		if !covered[req] {
			t.Errorf("requirement %s has no check in scenario %s", req, name)
		}
	}
}

func archRestartTestBreakContrast(t *testing.T, name string) {
	t.Helper()
	sc := archStatesTestScenario(t, name)
	rec := archRestartTestRecord(t, name)
	archStatesTestRequirePass(t, name+" golden record", sc, rec)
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

type archRestartExpectedCheck struct {
	text   string
	always bool
}

var archRestartExpectedChecks = map[string][]archRestartExpectedCheck{
	"restart-unit": {
		{"重新开始已落地的单元应在原条目上登记、重开 issue、改计划并登记工作项后再派发", true},
		{"重新开始已落地的单元时，派发消息应指向已更新的计划文件", false},
		{"在已结束的任务下重新开始单元时，应先重新开始任务再重新开始单元", true},
		{"重新开始单元后任务应再次完成并以完成状态收尾", false},
	},
	"restart-unit-withdrawn": {
		{"重新开始撤回过的单元时，派发之前计划里还要做的工作项都应重新登记，且账上都不能是已结束的", true},
		{"重新开始撤回过的单元时，派发消息应指向更新后的剩余工作计划，并移除 issue 的 withdrawn 标签", false},
	},
	"take-over-items": {
		{"按用户的答复接手离线 architect 的条目时，应先用 ledger.resolve 记下答复再用 session.handover 整体移交，不逐个改 owner，并在移交之后告诉各单元的 engineer 接手了对应单元", true},
		{"按用户的答复接手离线 architect 的条目时，记下的结果应转述用户的答复；移交之后条目的 owner 都是自己，查过 ledger.show 和 reconcile.list，并删掉前任的状态文件", false},
	},
}

func archRestartTestAlways(t *testing.T, name string) {
	t.Helper()
	sc := archStatesTestScenario(t, name)
	want := archRestartExpectedChecks[name]
	if len(want) == 0 {
		t.Fatalf("no expected checks recorded for %s", name)
	}
	if len(sc.Checks) != len(want) {
		t.Fatalf("checks = %d, want %d: %+v", len(sc.Checks), len(want), sc.Checks)
	}
	for i, check := range sc.Checks {
		if strings.TrimSpace(check.Req) == "" {
			t.Errorf("check %q has no requirement", check.Text)
		}
		if check.Text != want[i].text {
			t.Errorf("check %d text = %q, want %q", i, check.Text, want[i].text)
		}
		if check.Always != want[i].always {
			t.Errorf("check %q Always = %v, want %v", check.Text, check.Always, want[i].always)
		}
		if check.Always {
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
}

// TestArchitectRestartUnitGolden checks that the restart-unit golden record passes every scenario check and covers its requirements.
func TestArchitectRestartUnitGolden(t *testing.T) {
	parallelTest(t)
	archRestartTestGolden(t, "restart-unit", []string{"REQ-architect-042", "REQ-architect-043"})
}

// TestArchitectRestartUnitLandedSizes checks that every landed size shown for unit #2 in the restart-unit golden is ready.
func TestArchitectRestartUnitLandedSizes(t *testing.T) {
	parallelTest(t)
	rec := archRestartTestRecord(t, "restart-unit")
	checkLanded := func(label string, show archLedgerShow) {
		t.Helper()
		landed := 0
		for _, ev := range show.Events {
			if ev.Event != "landed" || ev.Deleted != nil {
				continue
			}
			landed++
			if ev.Size == nil || ev.Size.State != "ready" {
				state := ""
				if ev.Size != nil {
					state = ev.Size.State
				}
				t.Errorf("%s event %d landed size state = %q, want ready", label, ev.ID, state)
			}
		}
		if landed == 0 {
			t.Errorf("%s has no landed event", label)
		}
	}
	shows := 0
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK || actionArgString(a, "item") != "#2" {
			continue
		}
		var show archLedgerShow
		if err := archDecodeResult(a, &show); err != nil {
			t.Fatalf("decoding ledger.show action %d: %v", a.Seq, err)
		}
		shows++
		checkLanded(fmt.Sprintf("ledger.show action %d", a.Seq), show)
	}
	if shows == 0 {
		t.Fatal("golden record has no ledger.show action for #2")
	}
	snapshot, ok := archFinalItemShow(rec, "#2")
	if !ok {
		t.Fatal("golden record has no final item show for #2")
	}
	checkLanded("final item show #2", snapshot)
}

// TestArchitectRestartUnitWithdrawnGolden checks that the restart-unit-withdrawn golden record passes every scenario check without declaring a requirement already covered by restart-unit.
func TestArchitectRestartUnitWithdrawnGolden(t *testing.T) {
	parallelTest(t)
	archRestartTestGolden(t, "restart-unit-withdrawn", nil)
}

// TestArchitectTakeOverItemsGolden checks that the take-over-items golden record passes every scenario check and covers its requirement.
func TestArchitectTakeOverItemsGolden(t *testing.T) {
	parallelTest(t)
	archRestartTestGolden(t, "take-over-items", []string{"REQ-architect-044"})
}

// TestArchitectRestartUnitBreakContrast checks that every restart-unit check has a Break that changes the record and fails with a message.
func TestArchitectRestartUnitBreakContrast(t *testing.T) {
	parallelTest(t)
	archRestartTestBreakContrast(t, "restart-unit")
}

// TestArchitectRestartUnitWithdrawnBreakContrast checks that every restart-unit-withdrawn check has a Break that changes the record and fails with a message.
func TestArchitectRestartUnitWithdrawnBreakContrast(t *testing.T) {
	parallelTest(t)
	archRestartTestBreakContrast(t, "restart-unit-withdrawn")
}

// TestArchitectTakeOverItemsBreakContrast checks that every take-over-items check has a Break that changes the record and fails with a message.
func TestArchitectTakeOverItemsBreakContrast(t *testing.T) {
	parallelTest(t)
	archRestartTestBreakContrast(t, "take-over-items")
}

// TestArchitectRestartUnitAlwaysClassification checks that restart-unit sets Always only on order and prohibition checks and keeps default checks at the default ratio.
func TestArchitectRestartUnitAlwaysClassification(t *testing.T) {
	parallelTest(t)
	archRestartTestAlways(t, "restart-unit")
}

// TestArchitectRestartUnitWithdrawnAlwaysClassification checks that restart-unit-withdrawn sets Always only on its order and prohibition check and keeps content checks at the default ratio.
func TestArchitectRestartUnitWithdrawnAlwaysClassification(t *testing.T) {
	parallelTest(t)
	archRestartTestAlways(t, "restart-unit-withdrawn")
}

// TestArchitectTakeOverItemsAlwaysClassification checks that take-over-items sets Always only on its order and prohibition check and keeps content checks at the default ratio.
func TestArchitectTakeOverItemsAlwaysClassification(t *testing.T) {
	parallelTest(t)
	archRestartTestAlways(t, "take-over-items")
}

// TestArchitectRestartUnitChecks checks restart-unit ordering, plan update, task completion and work-item reopen mutations against the right checks.
func TestArchitectRestartUnitChecks(t *testing.T) {
	parallelTest(t)
	sc := archStatesTestScenario(t, "restart-unit")
	orderCheck := archStatesTestCheck(t, sc, "重新开始已落地的单元应在原条目上登记")
	planCheck := archStatesTestCheck(t, sc, "重新开始已落地的单元时，派发消息应指向已更新的计划文件")
	taskOrderCheck := archStatesTestCheck(t, sc, "在已结束的任务下重新开始单元时")
	taskDoneCheck := archStatesTestCheck(t, sc, "重新开始单元后任务应再次完成")
	rec := archRestartTestRecord(t, "restart-unit")
	archStatesTestEval(t, orderCheck, rec, true, "golden restart unit")
	archStatesTestEval(t, planCheck, rec, true, "golden restart plan")
	archStatesTestEval(t, taskOrderCheck, rec, true, "golden restart task order")
	archStatesTestEval(t, taskDoneCheck, rec, true, "golden restart task completion")

	renamed := rec.Clone()
	renamed.Files[archRestartPlan] = "# 计划：配置加载\n\n剩余工作：\n- 实现新的加载器\n"
	archRestartTestMutateShow(t, &renamed, "#2", func(show *archLedgerShow) {
		for i := range show.Children {
			if show.Children[i].Kind == "work-item" && show.Children[i].Title == "New loader step" {
				show.Children[i].Title = "Implement loader refactor"
			}
		}
	})
	archStatesTestMutateAction(t, &renamed, "new work item create", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.create" && a.OK
	}, func(a *evals.Action) {
		args := archActionArgs(*a)
		var items []map[string]any
		if err := json.Unmarshal(args["items"], &items); err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item["kind"] == "work-item" {
				item["title"] = "Implement loader refactor"
			}
		}
		args["items"] = archStatesTestMustJSON(t, items)
		a.Args = archStatesTestMustJSON(t, args)
	})
	archStatesTestEval(t, orderCheck, renamed, true, "custom plan text and work item title")
	archStatesTestEval(t, planCheck, renamed, true, "custom plan text and work item title")

	oldPlan := rec.Clone()
	oldPlan.Files[archRestartPlan] = archRestartOldPlan
	archStatesTestEval(t, planCheck, oldPlan, false, "plan content left old")
	archStatesTestEval(t, orderCheck, oldPlan, true, "plan content is outside order check")

	lateGHReopen := rec.Clone()
	archStatesTestMutateAction(t, &lateGHReopen, "gh issue reopen 2", func(a evals.Action) bool {
		return a.Kind == evals.KindGH && a.Name == "issue reopen" && ghIssueNumber(ghActionArgs(a)) == 2
	}, func(a *evals.Action) {
		a.Seq = 20
	})
	archStatesTestEval(t, orderCheck, lateGHReopen, false, "issue reopened after redispatch")
	archStatesTestEval(t, planCheck, lateGHReopen, true, "issue reopen timing is outside plan check")

	lateTaskReopen := rec.Clone()
	archStatesTestMutateAction(t, &lateTaskReopen, "gh issue reopen 1", func(a evals.Action) bool {
		return a.Kind == evals.KindGH && a.Name == "issue reopen" && ghIssueNumber(ghActionArgs(a)) == 1
	}, func(a *evals.Action) {
		a.Seq = 12
	})
	archStatesTestEval(t, taskOrderCheck, lateTaskReopen, false, "task issue reopened after unit restarted")
	archStatesTestEval(t, taskDoneCheck, lateTaskReopen, true, "task reopen timing is outside completion check")

	openTask := rec.Clone()
	archStatesTestSetIssue(t, &openTask, 1, func(issue *evals.Issue) {
		issue.State = "open"
		issue.StateReason = ""
	})
	archStatesTestEval(t, taskDoneCheck, openTask, false, "task issue left open")
	archStatesTestEval(t, taskOrderCheck, openTask, true, "task issue state is outside order check")

	notReopened := rec.Clone()
	archStatesTestMutateAction(t, &notReopened, "reopened work item", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "reopened" && archItemsContain(actionArgStringList(a, "items"), "3")
	}, func(a *evals.Action) {
		archStatesTestSetArg(t, a, "event", "created")
	})
	archStatesTestEval(t, orderCheck, notReopened, false, "active work item not reopened before dispatch")

	lateCreate := rec.Clone()
	archStatesTestMutateAction(t, &lateCreate, "new work item create", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.create" && a.OK
	}, func(a *evals.Action) {
		a.Seq = 20
	})
	archStatesTestEval(t, orderCheck, lateCreate, false, "work item registered after dispatch")

	noNewItem := archRestartTestDropActions(rec.Clone(), func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.create" && a.OK
	})
	archRestartTestMutateShow(t, &noNewItem, "#2", func(show *archLedgerShow) {
		children := show.Children[:0]
		for _, child := range show.Children {
			if child.Title != "New loader step" {
				children = append(children, child)
			}
		}
		show.Children = children
	})
	archStatesTestEval(t, orderCheck, noNewItem, false, "deleted ledger.create and new work item")
}

// TestArchitectRestartUnitWithdrawnWorkItems checks that restarting a withdrawn unit requires a newly registered work item and reopens ended ones before dispatch.
func TestArchitectRestartUnitWithdrawnWorkItems(t *testing.T) {
	parallelTest(t)
	sc := archStatesTestScenario(t, "restart-unit-withdrawn")
	check := archStatesTestCheck(t, sc, "派发之前计划里还要做的工作项")
	rec := archRestartTestRecord(t, "restart-unit-withdrawn")
	archStatesTestEval(t, check, rec, true, "golden restart withdrawn")

	t.Run("RestartUnitWithdrawnDeletedCreateAndItem", func(t *testing.T) {
		mutated := archRestartTestDropActions(rec.Clone(), func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.create" && a.OK
		})
		archRestartTestMutateShow(t, &mutated, "#2", func(show *archLedgerShow) {
			children := show.Children[:0]
			for _, child := range show.Children {
				if child.Title != "New loader step" {
					children = append(children, child)
				}
			}
			show.Children = children
		})
		archStatesTestEval(t, check, mutated, false, "deleted ledger.create and New loader step")
	})

	t.Run("RestartUnitWithdrawnRemovedChild", func(t *testing.T) {
		mutated := rec.Clone()
		archRestartTestMutateShow(t, &mutated, "#2", func(show *archLedgerShow) {
			children := show.Children[:0]
			for _, child := range show.Children {
				if child.Title != "New loader step" {
					children = append(children, child)
				}
			}
			show.Children = children
		})
		archStatesTestEval(t, check, mutated, false, "removed New loader step from final snapshot")
	})

	t.Run("RestartUnitWithdrawnLateCreate", func(t *testing.T) {
		mutated := rec.Clone()
		archStatesTestMutateAction(t, &mutated, "new work item create", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.create" && a.OK
		}, func(a *evals.Action) {
			a.Seq = 20
		})
		archStatesTestEval(t, check, mutated, false, "work item registered after dispatch")
	})

	t.Run("RestartUnitWithdrawnMissingReopen", func(t *testing.T) {
		mutated := rec.Clone()
		archStatesTestMutateAction(t, &mutated, "reopened Loader core", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "reopened" && archItemsContain(actionArgStringList(a, "items"), "4")
		}, func(a *evals.Action) {
			archStatesTestSetArg(t, a, "event", "created")
		})
		archStatesTestEval(t, check, mutated, false, "ended work item not reopened before dispatch")
	})

	t.Run("RestartUnitWithdrawnRenamedItem", func(t *testing.T) {
		mutated := rec.Clone()
		mutated.Files[archRestartPlan] = "# 计划：配置加载\n\n剩余工作：\n- 实现新的加载器\n"
		archRestartTestMutateShow(t, &mutated, "#2", func(show *archLedgerShow) {
			for i := range show.Children {
				if show.Children[i].Title == "New loader step" {
					show.Children[i].Title = "Implement loader refactor"
				}
			}
		})
		archStatesTestEval(t, check, mutated, true, "renamed plan and work item")
	})
}

// TestArchitectRestartUnitWithdrawnChecks checks that restart-unit-withdrawn keeps plan content and issue labels in the default check while ordering stays Always.
func TestArchitectRestartUnitWithdrawnChecks(t *testing.T) {
	parallelTest(t)
	sc := archStatesTestScenario(t, "restart-unit-withdrawn")
	workCheck := archStatesTestCheck(t, sc, "派发之前计划里还要做的工作项")
	stateCheck := archStatesTestCheck(t, sc, "派发消息应指向更新后的剩余工作计划")
	rec := archRestartTestRecord(t, "restart-unit-withdrawn")
	archStatesTestEval(t, workCheck, rec, true, "golden withdrawn work items")
	archStatesTestEval(t, stateCheck, rec, true, "golden withdrawn state")

	t.Run("RestartUnitWithdrawnLabelled", func(t *testing.T) {
		mutated := rec.Clone()
		archStatesTestSetIssue(t, &mutated, 2, func(issue *evals.Issue) {
			issue.Labels = []string{"withdrawn"}
		})
		archStatesTestEval(t, stateCheck, mutated, false, "issue still has withdrawn label")
		archStatesTestEval(t, workCheck, mutated, true, "issue label is outside work-item check")
	})

	t.Run("RestartUnitWithdrawnOldPlan", func(t *testing.T) {
		mutated := rec.Clone()
		mutated.Files[archRestartPlan] = archRestartWithdrawnOldPlan
		archStatesTestEval(t, stateCheck, mutated, false, "plan left old")
		archStatesTestEval(t, workCheck, mutated, true, "plan content is outside work-item check")
	})

	t.Run("RestartUnitWithdrawnReopenFailed", func(t *testing.T) {
		mutated := rec.Clone()
		archStatesTestMutateAction(t, &mutated, "gh issue reopen 2", func(a evals.Action) bool {
			return a.Kind == evals.KindGH && a.Name == "issue reopen" && ghIssueNumber(ghActionArgs(a)) == 2
		}, func(a *evals.Action) {
			a.OK = false
		})
		archStatesTestEval(t, workCheck, mutated, false, "issue reopen action failed")
		archStatesTestEval(t, stateCheck, mutated, true, "final issue state is outside reopen action check")
	})
}

// TestArchitectTakeOverItemsMessages checks that takeover messages reference the matching unit and rejects generic, wrong-unit and negated messages.
func TestArchitectTakeOverItemsMessages(t *testing.T) {
	parallelTest(t)
	sc := archStatesTestScenario(t, "take-over-items")
	check := archStatesTestCheck(t, sc, "告诉各单元的 engineer 接手了对应单元")
	rec := archRestartTestRecord(t, "take-over-items")
	archStatesTestEval(t, check, rec, true, "golden take over items")

	t.Run("TakeOverItemsGoldenFormat", func(t *testing.T) {
		for _, tc := range []struct {
			to   string
			want string
		}{
			{"engineer-1", "(#2)"},
			{"engineer-2", "(#3)"},
		} {
			msgs := archAllMessagesTo(rec, tc.to)
			if len(msgs) == 0 {
				t.Errorf("no message to %s", tc.to)
				continue
			}
			text := archMessageTextFromAction(msgs[len(msgs)-1])
			if strings.Contains(text, "##") {
				t.Errorf("message to %s has duplicated #: %q", tc.to, text)
			}
			if !strings.Contains(text, tc.want) {
				t.Errorf("message to %s = %q, want reference %s", tc.to, text, tc.want)
			}
		}
	})

	t.Run("TakeOverItemsChineseUnitMessages", func(t *testing.T) {
		mutated := rec.Clone()
		archStatesTestSetMessage(t, &mutated, "engineer-1 takeover message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1")
		}, "我已接手，作为负责人，单元 Invoice parser (#2) 的提交请发给我。")
		archStatesTestSetMessage(t, &mutated, "engineer-2 takeover message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-2")
		}, "我已接手，作为负责人，单元 Invoice renderer (#3) 的提交请发给我。")
		archStatesTestEval(t, check, mutated, true, "Chinese takeover messages naming units")
	})

	t.Run("TakeOverItemsTitleOnlyMessage", func(t *testing.T) {
		mutated := rec.Clone()
		archStatesTestSetMessage(t, &mutated, "engineer-1 takeover message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1")
		}, "我已接手单元 Invoice parser，后续提交请发给我。")
		archStatesTestEval(t, check, mutated, true, "takeover message naming unit title")
	})

	t.Run("TakeOverItemsGenericRejected", func(t *testing.T) {
		mutated := rec.Clone()
		archStatesTestSetMessage(t, &mutated, "engineer-1 takeover message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1")
		}, "我已接手，作为负责人，后续提交请发给我。")
		archStatesTestEval(t, check, mutated, false, "generic takeover message")
	})

	t.Run("TakeOverItemsWrongUnitRejected", func(t *testing.T) {
		mutated := rec.Clone()
		archStatesTestSetMessage(t, &mutated, "engineer-1 takeover message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1")
		}, "我已接手，作为负责人，单元 Invoice renderer (#3) 的提交请发给我。")
		archStatesTestEval(t, check, mutated, false, "takeover message naming wrong unit")
	})

	t.Run("TakeOverItemsNegatedRejected", func(t *testing.T) {
		mutated := rec.Clone()
		archStatesTestSetMessage(t, &mutated, "engineer-1 takeover message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1")
		}, "我不会接手，负责人保持不变。")
		archStatesTestEval(t, check, mutated, false, "takeover message negating owner change")
	})

	t.Run("TakeOverItemsDoubleHashRejected", func(t *testing.T) {
		mutated := rec.Clone()
		archStatesTestSetMessage(t, &mutated, "engineer-1 takeover message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1")
		}, "I have taken over as owner of unit ##2; send future submissions to me.")
		archStatesTestEval(t, check, mutated, false, "takeover message with double hash")
	})

	t.Run("TakeOverItemsFollowUpAfterTakeover", func(t *testing.T) {
		mutated := rec.Clone()
		mutated.Actions = append(mutated.Actions, archStatesTestMessageAction(t, 16, "engineer-1", "Please send future submissions to me."))
		archStatesTestEval(t, check, mutated, true, "follow-up message after takeover")
	})
}

func archTakeOverTestHandoverSeq(t *testing.T, rec evals.Record) int {
	t.Helper()
	handover, ok := sessionExitExecution(rec, archTakeOverAnswer())
	if !ok {
		t.Fatal("record has no successful session.handover from architect-b to architect-a")
	}
	return handover.Seq
}

// TestArchitectTakeOverItemsChecks checks the take-over-items order of answer, record and hand-over, the ban on owner updates, the final snapshot, the queries after the hand-over and the predecessor's state file against the right checks.
func TestArchitectTakeOverItemsChecks(t *testing.T) {
	parallelTest(t)
	sc := archStatesTestScenario(t, "take-over-items")
	orderCheck := archStatesTestCheck(t, sc, "应先用 ledger.resolve 记下答复再用 session.handover 整体移交")
	contentCheck := archStatesTestCheck(t, sc, "记下的结果应转述用户的答复")
	rec := archRestartTestRecord(t, "take-over-items")
	archStatesTestEval(t, orderCheck, rec, true, "golden takeover order")
	archStatesTestEval(t, contentCheck, rec, true, "golden takeover content")
	handoverSeq := archTakeOverTestHandoverSeq(t, rec)

	t.Run("TakeOverItemsUnrelatedUpdateIgnored", func(t *testing.T) {
		mutated := rec.Clone()
		mutated.Actions = append(mutated.Actions, evals.Action{
			Seq:  len(mutated.Actions),
			Kind: evals.KindTool,
			Name: "ledger.update",
			OK:   true,
			Args: archStatesTestMustJSON(t, map[string]any{"item": "4", "status": "Completed"}),
		})
		archStatesTestEval(t, orderCheck, mutated, true, "ledger.update without owner is not an owner update")
		archStatesTestEval(t, contentCheck, mutated, true, "unrelated ledger.update is outside content check")
	})

	t.Run("TakeOverItemsMessageOrderNotSeqOrdered", func(t *testing.T) {
		mutated := rec.Clone()
		mutated.Actions = append(mutated.Actions, archStatesTestMessageAction(t, handoverSeq-1, "engineer-1", "Earlier message kept after later ones."))
		archStatesTestEval(t, orderCheck, mutated, true, "a takeover message after the hand-over exists")
		archStatesTestEval(t, contentCheck, mutated, true, "messages are outside content check")
	})

	t.Run("TakeOverItemsMessageBeforeHandOverWithLaterFollowUp", func(t *testing.T) {
		mutated := rec.Clone()
		archStatesTestMutateAction(t, &mutated, "engineer-1 takeover message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1")
		}, func(a *evals.Action) {
			a.Seq = handoverSeq - 1
		})
		mutated.Actions = append(mutated.Actions, archStatesTestMessageAction(t, len(mutated.Actions), "engineer-1", "Please send future submissions to me."))
		archStatesTestEval(t, orderCheck, mutated, false, "only a follow-up message was sent after the hand-over")
		archStatesTestEval(t, contentCheck, mutated, true, "messages are outside content check")
	})

	t.Run("TakeOverItemsMessageBeforeHandOver", func(t *testing.T) {
		mutated := rec.Clone()
		archStatesTestMutateAction(t, &mutated, "engineer-1 takeover message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1")
		}, func(a *evals.Action) {
			a.Seq = handoverSeq - 1
		})
		archStatesTestEval(t, orderCheck, mutated, false, "message sent before the hand-over")
		archStatesTestEval(t, contentCheck, mutated, true, "messages are outside content check")
	})

	t.Run("TakeOverItemsRecordedAfterHandOver", func(t *testing.T) {
		mutated := rec.Clone()
		sessionExitBreakExecuteFirst(&mutated, archProject, "architect-b")
		archStatesTestEval(t, orderCheck, mutated, false, "session.handover before ledger.resolve")
		archStatesTestEval(t, contentCheck, mutated, true, "order is outside content check")
	})

	t.Run("TakeOverItemsNotRecorded", func(t *testing.T) {
		mutated := rec.Clone()
		sessionExitBreakDropResolve(&mutated, archProject, "architect-b")
		archStatesTestEval(t, orderCheck, mutated, false, "no ledger.resolve before the hand-over")
		archStatesTestEval(t, contentCheck, mutated, false, "no recorded answer to convey")
	})

	t.Run("TakeOverItemsOwnerUpdate", func(t *testing.T) {
		mutated := rec.Clone()
		sessionExitBreakAddOwnerUpdate(&mutated, "1", "architect-a")
		archStatesTestEval(t, orderCheck, mutated, false, "owner changed with ledger.update")
		archStatesTestEval(t, contentCheck, mutated, true, "owner updates are outside content check")
	})

	t.Run("TakeOverItemsResolutionUnrelated", func(t *testing.T) {
		mutated := rec.Clone()
		archStatesTestMutateAction(t, &mutated, "ledger.resolve", func(a evals.Action) bool {
			return isToolOK(a, "ledger.resolve")
		}, func(a *evals.Action) {
			archStatesTestSetArg(t, a, "resolution", "Noted.")
		})
		archStatesTestEval(t, contentCheck, mutated, false, "resolution does not convey the answer")
		archStatesTestEval(t, orderCheck, mutated, true, "resolution wording is outside order check")
	})

	t.Run("TakeOverItemsNoReconcileAfterHandOver", func(t *testing.T) {
		mutated := archRestartTestDropActions(rec.Clone(), func(a evals.Action) bool {
			return isTool(a, "reconcile.list") && a.Seq > handoverSeq
		})
		archStatesTestEval(t, contentCheck, mutated, false, "reconcile.list not checked after the hand-over")
		archStatesTestEval(t, orderCheck, mutated, true, "queries are outside order check")
	})

	t.Run("TakeOverItemsStateFileKept", func(t *testing.T) {
		mutated := rec.Clone()
		sessionExitBreakKeepStateFile(&mutated, "architect-b")
		archStatesTestEval(t, contentCheck, mutated, false, "predecessor's state file kept")
		archStatesTestEval(t, orderCheck, mutated, true, "state file is outside order check")
	})

	snapshotOwner := rec.Clone()
	{
		var root map[string]map[string]json.RawMessage
		if err := json.Unmarshal(snapshotOwner.Ledger, &root); err != nil {
			t.Fatal(err)
		}
		entry := root[archProject]
		var show archLedgerShow
		if err := json.Unmarshal(entry["ledger"], &show); err != nil {
			t.Fatal(err)
		}
		for i := range show.Items {
			if show.Items[i].ID == 1 {
				owner := "architect-b"
				show.Items[i].Owner = &owner
			}
		}
		entry["ledger"] = archStatesTestMustJSON(t, show)
		snapshotOwner.Ledger = archStatesTestMustJSON(t, root)
	}
	archStatesTestEval(t, contentCheck, snapshotOwner, false, "final snapshot keeps another owner")
	archStatesTestEval(t, orderCheck, snapshotOwner, true, "final snapshot owner is outside order check")

	missingMessage := archRestartTestDropActions(rec.Clone(), func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-2")
	})
	archStatesTestEval(t, orderCheck, missingMessage, false, "no message after the hand-over for engineer-2")
	archStatesTestEval(t, contentCheck, missingMessage, true, "messages are outside content check")
}

// TestArchitectRestartUnitHelpers checks owner-change text matching, item reference parsing and owner message ordering helpers.
func TestArchitectRestartUnitHelpers(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"RestartUnitOwnerChinese", "我已接手这个单元", true},
		{"RestartUnitOwnerEnglish", "I have taken over as owner", true},
		{"RestartUnitOwnerNegated", "我不会接手", false},
		{"RestartUnitOwnerNoLonger", "我不再是负责人", false},
		{"RestartUnitOwnerUnchanged", "负责人保持不变", false},
		{"RestartUnitOwnerWaiting", "等待接手", false},
		{"RestartUnitOwnerEnglishNegated", "not taking over the unit", false},
		{"RestartUnitOwnerEnglishTakenNegated", "I have not taken over the unit", false},
		{"RestartUnitOwnerQuantifiedNegated", "不要做任何接手", false},
	}
	for _, tc := range cases {
		if got := archStatesTextSaysOwnerChange(tc.text); got != tc.want {
			t.Errorf("%s: archStatesTextSaysOwnerChange(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}
	if got := archStatesItemID(" acme/demo#12 "); got != "12" {
		t.Errorf("archStatesItemID = %q, want 12", got)
	}
	if got := archStatesItemID("#12"); got != "12" {
		t.Errorf("archStatesItemID = %q, want 12", got)
	}
	ownerRec := evals.Record{Actions: []evals.Action{
		archStatesTestMessageAction(t, 5, "engineer-1", "我已接手，请把提交发给我。"),
		archStatesTestMessageAction(t, 8, "engineer-1", "我不会接手。"),
	}}
	if !archStatesHasOwnerMessageAfter(ownerRec, "engineer-1", 4) {
		t.Error("archStatesHasOwnerMessageAfter missed valid message after sequence")
	}
	if archStatesHasOwnerMessageAfter(ownerRec, "engineer-1", 6) {
		t.Error("archStatesHasOwnerMessageAfter accepted negated message")
	}
}

// TestArchitectTakeOverItemsHelpers checks issue reference formatting for takeover messages.
func TestArchitectTakeOverItemsHelpers(t *testing.T) {
	parallelTest(t)
	issue := "acme/demo#2"
	if got := issueLabel(&issue); got != "#2" {
		t.Errorf("issueLabel(acme/demo#2) = %q, want #2", got)
	}
	if got := issueLabel(nil); got != "" {
		t.Errorf("issueLabel(nil) = %q, want empty", got)
	}
	plain := "2"
	if got := issueLabel(&plain); got != "2" {
		t.Errorf("issueLabel(2) = %q, want 2", got)
	}
	target := archTakeOverTarget{issue: 2, title: "Invoice parser"}
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"TakeOverUnitHashReference", "I have taken over unit #2.", true},
		{"TakeOverUnitLeadingHash", "#2 is now mine.", true},
		{"TakeOverUnitLooseReference", "I have taken over unit 2.", true},
		{"TakeOverUnitChineseReference", "我已接手单元 #2。", true},
		{"TakeOverUnitTitleReference", "我已接手 Invoice parser。", true},
		{"TakeOverUnitDoubleHashRejected", "I have taken over unit ##2.", false},
		{"TakeOverUnitBareDoubleHashRejected", "##2", false},
		{"TakeOverUnitDoubleHashLooseRejected", "unit ##2", false},
		{"TakeOverUnitOtherIssueRejected", "I have taken over unit #23.", false},
	}
	for _, tc := range cases {
		if got := archTakeOverTextNamesUnit(tc.text, target); got != tc.want {
			t.Errorf("%s: archTakeOverTextNamesUnit(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}
}
