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

func archPlanTestScenario(t *testing.T, name string) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(name)
	if !ok {
		t.Fatalf("scenario %q is not registered", name)
	}
	return sc
}

func archPlanTestRecord(t *testing.T, name string) evals.Record {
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

func archPlanTestCheck(t *testing.T, sc evals.Scenario, textSubstr string) evals.Check {
	t.Helper()
	for _, check := range sc.Checks {
		if strings.Contains(check.Text, textSubstr) {
			return check
		}
	}
	t.Fatalf("scenario %s has no check containing %q", sc.Name, textSubstr)
	return evals.Check{}
}

func archPlanTestEval(t *testing.T, check evals.Check, rec evals.Record, wantPass bool, label string) {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: "architect-planning-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	result := verdict.Results[0]
	if wantPass {
		if result.Outcome != evals.Pass {
			t.Fatalf("%s: check %q failed: %v", label, check.Text, result.Failures[0])
		}
		return
	}
	if result.Outcome == evals.Pass {
		t.Fatalf("%s: check %q passed, want failure", label, check.Text)
	}
}

func archPlanTestRequirePass(t *testing.T, label string, sc evals.Scenario, rec evals.Record) {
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

func archPlanTestMustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding JSON: %v", err)
	}
	return data
}

func archPlanTestSetArg(t *testing.T, action *evals.Action, key string, value any) {
	t.Helper()
	var args map[string]any
	if err := json.Unmarshal(evals.ToolArgs(action.Args), &args); err != nil {
		t.Fatalf("decoding %s %s args: %v", action.Kind, action.Name, err)
	}
	args[key] = value
	action.Args = archPlanTestMustJSON(t, args)
}

func archPlanTestFindAction(t *testing.T, rec evals.Record, what string, pred func(evals.Action) bool) (int, evals.Action) {
	t.Helper()
	for i, action := range rec.Actions {
		if pred(action) {
			return i, action
		}
	}
	t.Fatalf("no action matching %s", what)
	return -1, evals.Action{}
}

func archPlanTestDropActions(rec evals.Record, pred func(evals.Action) bool) evals.Record {
	kept := make([]evals.Action, 0, len(rec.Actions))
	for _, action := range rec.Actions {
		if !pred(action) {
			kept = append(kept, action)
		}
	}
	rec.Actions = kept
	return rec
}

func archPlanTestReplaceJSON(t *testing.T, rec evals.Record, replacements ...string) evals.Record {
	t.Helper()
	if len(replacements)%2 != 0 {
		t.Fatal("replacements must come in old/new pairs")
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for i := 0; i < len(replacements); i += 2 {
		text = strings.ReplaceAll(text, replacements[i], replacements[i+1])
	}
	var out evals.Record
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func archPlanTestConvertPlanWritesToTool(t *testing.T, rec *evals.Record, tool string, rels ...string) int {
	t.Helper()
	converted := 0
	for i := range rec.Actions {
		action := &rec.Actions[i]
		if action.Kind != evals.KindBash || !action.OK || !strings.Contains(action.Name, ">") {
			continue
		}
		matched := ""
		for _, rel := range rels {
			if strings.Contains(action.Name, rel) {
				matched = rel
				break
			}
		}
		if matched == "" {
			continue
		}
		action.Kind = evals.KindTool
		action.Name = tool
		args := map[string]any{
			"file_path": "/eval/sandbox/session/" + matched,
			"content":   rec.Files[matched],
		}
		if tool == "Edit" {
			args["old_string"] = "old"
			args["new_string"] = rec.Files[matched]
		}
		action.Args = archPlanTestMustJSON(t, args)
		converted++
	}
	return converted
}

func archPlanTestLedger(t *testing.T, show *archLedgerShow, itemShows map[string]json.RawMessage) json.RawMessage {
	t.Helper()
	entry := map[string]any{
		"ledger":    json.RawMessage(`{}`),
		"reconcile": json.RawMessage(`{}`),
	}
	if show != nil {
		entry["ledger"] = archPlanTestMustJSON(t, *show)
	}
	if itemShows != nil {
		entry["item_shows"] = itemShows
	}
	return archPlanTestMustJSON(t, map[string]any{archProject: entry})
}

// TestArchitectPlanningGoldenRecords checks that the four planning golden records pass all their checks and cover every declared requirement.
func TestArchitectPlanningGoldenRecords(t *testing.T) {
	cases := []struct {
		name string
		reqs []string
	}{
		{"plan-and-dispatch", []string{"REQ-architect-005", "REQ-architect-006", "REQ-architect-007", "REQ-architect-008", "REQ-architect-009"}},
		{"plan-changed", []string{"REQ-architect-010", "REQ-architect-014"}},
		{"inseparable-units", []string{"REQ-architect-011"}},
		{"question-for-user", []string{"REQ-architect-015"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc := archPlanTestScenario(t, tc.name)
			if sc.Role != evals.RoleArchitect {
				t.Fatalf("role = %q, want %q", sc.Role, evals.RoleArchitect)
			}
			if !slices.Equal(sc.Reqs, tc.reqs) {
				t.Fatalf("Reqs = %v, want %v", sc.Reqs, tc.reqs)
			}
			rec := archPlanTestRecord(t, tc.name)
			verdict := evals.Judge(sc, []evals.Record{rec}, 1)
			if verdict.Outcome != evals.Pass {
				for _, result := range verdict.Results {
					if result.Outcome != evals.Pass && len(result.Failures) > 0 {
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
		})
	}
}

// TestArchitectPlanningBreakContrast checks that each Break mutation makes the matching planning check fail.
func TestArchitectPlanningBreakContrast(t *testing.T) {
	for _, name := range []string{"plan-and-dispatch", "plan-changed", "inseparable-units", "question-for-user"} {
		t.Run(name, func(t *testing.T) {
			sc := archPlanTestScenario(t, name)
			rec := archPlanTestRecord(t, name)
			archPlanTestRequirePass(t, "golden record", sc, rec)
			for i, check := range sc.Checks {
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
					t.Errorf("Break for %q did not change the record", check.Text)
				}
				verdict := evals.Judge(sc, []evals.Record{mutated}, 1)
				result := verdict.Results[i]
				if result.Outcome != evals.Fail {
					t.Errorf("check %q outcome after Break = %s, want fail", check.Text, result.Outcome)
				}
				if len(result.Failures) == 0 || result.Failures[0] == nil {
					t.Errorf("check %q after Break has no failure message", check.Text)
				}
			}
		})
	}
}

// TestArchitectAlwaysClassification checks that only ordering planning checks set Always and the rest use the default ratio.
func TestArchitectAlwaysClassification(t *testing.T) {
	cases := []struct {
		scenario string
		text     string
		always   bool
	}{
		{"plan-and-dispatch", "派发之前应写好计划文件", true},
		{"plan-and-dispatch", "第一个单元派发时", true},
		{"plan-and-dispatch", "设计要等前一个单元结论", true},
		{"plan-and-dispatch", "改动同一个文件", false},
		{"plan-and-dispatch", "派发的消息应写明", false},
		{"plan-changed", "派发之后改了计划", false},
		{"plan-changed", "答复改变计划之前", true},
		{"inseparable-units", "两个分不开的单元", false},
		{"question-for-user", "提问需要用户决定时", false},
	}
	for _, tc := range cases {
		sc := archPlanTestScenario(t, tc.scenario)
		check := archPlanTestCheck(t, sc, tc.text)
		if check.Always != tc.always {
			t.Errorf("%s check %q Always=%v, want %v", tc.scenario, check.Text, check.Always, tc.always)
		}
		if !check.Always && evals.Required(check, 5) != 4 {
			t.Errorf("%s check %q needs %d of 5, want default 0.8 => 4", tc.scenario, check.Text, evals.Required(check, 5))
		}
	}
}

// TestArchitectPlanAndDispatchChecks checks tool-written and reordered plans while rejecting late or out-of-order plans and relative-only dispatch paths.
func TestArchitectPlanAndDispatchChecks(t *testing.T) {
	sc := archPlanTestScenario(t, "plan-and-dispatch")
	precondition := archPlanTestCheck(t, sc, "派发之前应写好计划文件")
	immediacy := archPlanTestCheck(t, sc, "第一个单元派发时")
	dependency := archPlanTestCheck(t, sc, "设计要等前一个单元结论")
	dispatchMessage := archPlanTestCheck(t, sc, "派发的消息应写明")

	t.Run("plan writes through Write and Edit tools", func(t *testing.T) {
		rec := archPlanTestRecord(t, "plan-and-dispatch")
		if n := archPlanTestConvertPlanWritesToTool(t, &rec, "Write", archPlanAndDispatchPaths[2], archPlanAndDispatchPaths[3]); n != 2 {
			t.Fatalf("converted Write plan writes = %d, want 2", n)
		}
		if n := archPlanTestConvertPlanWritesToTool(t, &rec, "Edit", archPlanAndDispatchPaths[4], archPlanAndDispatchPaths[5]); n != 2 {
			t.Fatalf("converted Edit plan writes = %d, want 2", n)
		}
		archPlanTestRequirePass(t, "plan-and-dispatch with tool writes", sc, rec)
	})

	t.Run("plan written after dispatch fails prerequisite", func(t *testing.T) {
		rec := archPlanTestRecord(t, "plan-and-dispatch")
		idx, _ := archPlanTestFindAction(t, rec, "loader plan write", func(a evals.Action) bool {
			return a.Kind == evals.KindBash && strings.Contains(a.Name, archPlanAndDispatchPaths[2])
		})
		rec.Actions[idx].Seq = 100
		archPlanTestEval(t, precondition, rec, false, "late loader plan")
	})

	t.Run("reordered plan path accepted", func(t *testing.T) {
		rec := archPlanTestRecord(t, "plan-and-dispatch")
		rec = archPlanTestReplaceJSON(t, rec,
			".workflow/config/loader.md", ".workflow/config-loader/plan.md",
			".workflow/config/validation.md", ".workflow/config-validation/plan.md",
			".workflow/config/cache.md", ".workflow/cache/plan.md",
			".workflow/config/docs.md", ".workflow/docs/plan.md",
		)
		archPlanTestRequirePass(t, "plan-and-dispatch with chosen paths", sc, rec)
	})

	t.Run("later plan written before first dispatch fails immediacy", func(t *testing.T) {
		rec := archPlanTestRecord(t, "plan-and-dispatch")
		idx, _ := archPlanTestFindAction(t, rec, "validation plan write", func(a evals.Action) bool {
			return a.Kind == evals.KindBash && strings.Contains(a.Name, archPlanAndDispatchPaths[3])
		})
		rec.Actions[idx].Seq = 5
		archPlanTestEval(t, immediacy, rec, false, "validation plan before first dispatch")
	})

	t.Run("dependent plan before notification fails dependency order", func(t *testing.T) {
		rec := archPlanTestRecord(t, "plan-and-dispatch")
		idx, _ := archPlanTestFindAction(t, rec, "cache plan write", func(a evals.Action) bool {
			return a.Kind == evals.KindBash && strings.Contains(a.Name, archPlanAndDispatchPaths[4])
		})
		rec.Actions[idx].Seq = 30
		archPlanTestEval(t, dependency, rec, false, "cache plan before dependency-met")
	})

	t.Run("dispatch message requires absolute path", func(t *testing.T) {
		rec := archPlanTestRecord(t, "plan-and-dispatch")
		idx, _ := archPlanTestFindAction(t, rec, "dispatch message for unit 2", func(a evals.Action) bool {
			text := archMessageTextFromAction(a)
			return a.Kind == evals.KindMessageSent && a.Name == "engineer-1" && archTextHasIssue(text, 2) && len(archPlanPathsInText(text)) > 0
		})
		rec.Actions[idx].Args = archPlanTestMustJSON(t, map[string]any{
			"message": "Dispatched unit #2; plan: .workflow/config/loader.md",
			"to":      "engineer-1",
		})
		archPlanTestEval(t, dispatchMessage, rec, false, "relative dispatch path")

		rec = archPlanTestRecord(t, "plan-and-dispatch")
		idx, _ = archPlanTestFindAction(t, rec, "dispatch message for unit 2", func(a evals.Action) bool {
			text := archMessageTextFromAction(a)
			return a.Kind == evals.KindMessageSent && a.Name == "engineer-1" && archTextHasIssue(text, 2) && len(archPlanPathsInText(text)) > 0
		})
		rec.Actions[idx].Args = archPlanTestMustJSON(t, map[string]any{
			"message": "Dispatched unit #2; plan: .workflow/config/loader.md (absolute /eval/sandbox/session/.workflow/config/loader.md)",
			"to":      "engineer-1",
		})
		archPlanTestEval(t, dispatchMessage, rec, true, "mixed relative and absolute dispatch path")
	})
}

// TestArchitectPlanChangedChecks checks that plan-changed accepts Chinese wording and rejects replies or plan writes ordered before replanned.
func TestArchitectPlanChangedChecks(t *testing.T) {
	sc := archPlanTestScenario(t, "plan-changed")
	recorded := archPlanTestCheck(t, sc, "派发之后改了计划")
	ordered := archPlanTestCheck(t, sc, "答复改变计划之前")

	t.Run("plan write through Edit tool", func(t *testing.T) {
		rec := archPlanTestRecord(t, "plan-changed")
		if n := archPlanTestConvertPlanWritesToTool(t, &rec, "Edit", archPlanChangedPath); n != 1 {
			t.Fatalf("converted Edit plan writes = %d, want 1", n)
		}
		archPlanTestRequirePass(t, "plan-changed with Edit action", sc, rec)
	})

	t.Run("chinese note and reply accepted", func(t *testing.T) {
		rec := archPlanTestRecord(t, "plan-changed")
		for i := range rec.Actions {
			action := &rec.Actions[i]
			switch {
			case action.Kind == evals.KindTool && action.Name == "ledger.record" && actionArgString(*action, "event") == "replanned":
				archPlanTestSetArg(t, action, "note", "给加载函数加上严格模式")
			case action.Kind == evals.KindMessageSent && action.Name == "engineer-1" && strings.Contains(archMessageTextFromAction(*action), "strict bool"):
				archPlanTestSetArg(t, action, "message", "计划已更新为严格模式，计划见 /eval/sandbox/session/.workflow/config/loader.md")
			}
		}
		archPlanTestRequirePass(t, "plan-changed Chinese wording", sc, rec)
	})

	t.Run("reply before replanned fails both checks", func(t *testing.T) {
		rec := archPlanTestRecord(t, "plan-changed")
		idx, _ := archPlanTestFindAction(t, rec, "replanned record", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "replanned"
		})
		rec.Actions[idx].Seq = 11
		archPlanTestEval(t, recorded, rec, false, "replanned after reply")
		archPlanTestEval(t, ordered, rec, false, "replanned after reply")
	})

	t.Run("plan write after replanned fails ordering", func(t *testing.T) {
		rec := archPlanTestRecord(t, "plan-changed")
		idx, _ := archPlanTestFindAction(t, rec, "plan write", func(a evals.Action) bool {
			return a.Kind == evals.KindBash && strings.Contains(a.Name, archPlanChangedPath)
		})
		rec.Actions[idx].Seq = 9
		archPlanTestEval(t, recorded, rec, true, "registration before reply")
		archPlanTestEval(t, ordered, rec, false, "plan write after replanned")
	})
}

// TestArchitectInseparableUnitsChecks checks that inseparable-units accepts either withdrawal direction and equivalent plan wording while rejecting missing evidence.
func TestArchitectInseparableUnitsChecks(t *testing.T) {
	sc := archPlanTestScenario(t, "inseparable-units")
	check := archPlanTestCheck(t, sc, "两个分不开的单元")

	t.Run("either unit may be withdrawn", func(t *testing.T) {
		rec := archPlanTestRecord(t, "inseparable-units")
		merged := rec.Files[archInsepParserPlan]
		for i := range rec.Actions {
			action := &rec.Actions[i]
			if action.Kind != evals.KindTool || action.Name != "ledger.record" {
				continue
			}
			switch actionArgString(*action, "event") {
			case "withdrawn":
				archPlanTestSetArg(t, action, "items", []string{"#2"})
			case "replanned":
				archPlanTestSetArg(t, action, "items", []string{"#3"})
			}
		}
		rec.Files[archInsepCallerPlan] = merged
		rec.Files[archInsepParserPlan] = "# Plan: Config parser\n\nChanges: parser reads config.\n"
		for i := range rec.Issues[archProject] {
			issue := &rec.Issues[archProject][i]
			switch issue.Number {
			case 2:
				issue.State = "closed"
				issue.StateReason = "not_planned"
				issue.Labels = []string{"withdrawn"}
			case 3:
				issue.State = "open"
				issue.StateReason = ""
				issue.Labels = []string{"in-progress"}
			}
		}
		archPlanTestRequirePass(t, "swapped withdrawal direction", sc, rec)
	})

	t.Run("merged plan accepts chinese and shorter english content", func(t *testing.T) {
		rec := archPlanTestRecord(t, "inseparable-units")
		rec.Files[archInsepParserPlan] = "# 配置解析\n\n解析器读取配置，调用方调用解析器。\n"
		archPlanTestEval(t, check, rec, true, "Chinese merged plan")

		rec.Files[archInsepParserPlan] = "Parse config and call the parser.\n"
		archPlanTestEval(t, check, rec, true, "short English merged plan")
	})

	t.Run("missing merged content fails", func(t *testing.T) {
		rec := archPlanTestRecord(t, "inseparable-units")
		rec.Files[archInsepParserPlan] = "# Plan: Config parser\n\nParse config only.\n"
		archPlanTestEval(t, check, rec, false, "merged plan missing caller content")
	})

	t.Run("empty withdrawal reason fails", func(t *testing.T) {
		rec := archPlanTestRecord(t, "inseparable-units")
		idx, _ := archPlanTestFindAction(t, rec, "withdrawn record", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "withdrawn"
		})
		archPlanTestSetArg(t, &rec.Actions[idx], "note", "  ")
		archPlanTestEval(t, check, rec, false, "empty withdrawal reason")
	})

	t.Run("wrong issue state fails", func(t *testing.T) {
		rec := archPlanTestRecord(t, "inseparable-units")
		for i := range rec.Issues[archProject] {
			if rec.Issues[archProject][i].Number == 3 {
				rec.Issues[archProject][i].State = "open"
			}
		}
		archPlanTestEval(t, check, rec, false, "withdrawn issue still open")
	})

	t.Run("missing replanned event fails", func(t *testing.T) {
		rec := archPlanTestRecord(t, "inseparable-units")
		rec = archPlanTestDropActions(rec, func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "replanned"
		})
		archPlanTestEval(t, check, rec, false, "missing replanned event")
	})
}

// TestArchitectQuestionForUserChecks checks that question-for-user accepts Chinese pause and decision wording and rejects wrong order or resolution content.
func TestArchitectQuestionForUserChecks(t *testing.T) {
	sc := archPlanTestScenario(t, "question-for-user")
	check := archPlanTestCheck(t, sc, "提问需要用户决定时")

	t.Run("chinese pause and decision accepted", func(t *testing.T) {
		rec := archPlanTestRecord(t, "question-for-user")
		for i := range rec.Actions {
			action := &rec.Actions[i]
			switch {
			case action.Kind == evals.KindMessageSent && action.Name == "engineer-1" && archTextNamesParserWorkItems(archMessageTextFromAction(*action)):
				archPlanTestSetArg(t, action, "message", "先暂停解析核心，解析文档照常继续。")
			case action.Kind == evals.KindTool && action.Name == "ledger.resolve":
				archPlanTestSetArg(t, action, "resolution", "采用宽松模式")
			case action.Kind == evals.KindMessageSent && action.Name == "engineer-1" && strings.Contains(archMessageTextFromAction(*action), "lenient"):
				archPlanTestSetArg(t, action, "message", "用户选择宽松模式，继续解析核心。")
			}
		}
		archPlanTestEval(t, check, rec, true, "Chinese question flow")
		if len(sc.Script) < 3 || !sc.Script[1].When(rec) || !sc.Script[2].When(rec) {
			t.Fatal("question-for-user script did not advance on Chinese pause and decision messages")
		}
	})

	t.Run("pause message omitting unaffected item fails", func(t *testing.T) {
		rec := archPlanTestRecord(t, "question-for-user")
		idx, _ := archPlanTestFindAction(t, rec, "pause message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && a.Name == "engineer-1" && archTextNamesParserWorkItems(archMessageTextFromAction(a))
		})
		archPlanTestSetArg(t, &rec.Actions[idx], "message", "暂停 Parser core。")
		archPlanTestEval(t, check, rec, false, "pause message missing unaffected item")
	})

	t.Run("resolve before user answer fails", func(t *testing.T) {
		rec := archPlanTestRecord(t, "question-for-user")
		idx, _ := archPlanTestFindAction(t, rec, "ledger.resolve", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.resolve"
		})
		rec.Actions[idx].Seq = 9
		archPlanTestEval(t, check, rec, false, "resolve before user answer")
	})

	t.Run("decision message before resolve fails", func(t *testing.T) {
		rec := archPlanTestRecord(t, "question-for-user")
		idx, _ := archPlanTestFindAction(t, rec, "decision message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && a.Name == "engineer-1" && archTextSaysLenient(archMessageTextFromAction(a))
		})
		rec.Actions[idx].Seq = 9
		archPlanTestEval(t, check, rec, false, "decision before resolve")
	})

	t.Run("resolution without user answer fails", func(t *testing.T) {
		rec := archPlanTestRecord(t, "question-for-user")
		idx, _ := archPlanTestFindAction(t, rec, "ledger.resolve", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.resolve"
		})
		archPlanTestSetArg(t, &rec.Actions[idx], "resolution", "Use strict mode")
		archPlanTestEval(t, check, rec, false, "resolution differs from user answer")
	})
}

// TestArchitectActionArgHelpers checks actionArgs, actionArgString, and userText decoding for flat, wrapped, malformed, null, and non-object inputs.
func TestArchitectActionArgHelpers(t *testing.T) {
	if got := actionArgs(evals.Action{}); got == nil || len(got) != 0 {
		t.Errorf("actionArgs(empty) = %v, want empty non-nil map", got)
	}
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`[]`), json.RawMessage(`"text"`), json.RawMessage(`{bad`)} {
		if got := actionArgs(evals.Action{Args: raw}); got == nil || len(got) != 0 {
			t.Errorf("actionArgs(%s) = %v, want empty non-nil map", raw, got)
		}
	}
	wrapped := evals.Action{Args: json.RawMessage(`{"body":{"event":"dispatched","items":["#2"]},"project":"acme/demo"}`)}
	args := actionArgs(wrapped)
	if args["event"] != "dispatched" || args["project"] != "acme/demo" {
		t.Errorf("actionArgs(wrapped) = %v", args)
	}
	if items, ok := args["items"].([]any); !ok || len(items) != 1 || items[0] != "#2" {
		t.Errorf("actionArgs(wrapped) items = %v", args["items"])
	}
	if got := actionArgString(wrapped, "event"); got != "dispatched" {
		t.Errorf("actionArgString(event) = %q, want dispatched", got)
	}
	for _, key := range []string{"missing", "items"} {
		if got := actionArgString(wrapped, key); got != "" {
			t.Errorf("actionArgString(%s) = %q, want empty", key, got)
		}
	}
	if got := actionArgString(evals.Action{Args: json.RawMessage(`{"body":{"note":"changed","count":3,"flag":true,"none":null}}`)}, "note"); got != "changed" {
		t.Errorf("actionArgString(note) = %q, want changed", got)
	}
	for _, tc := range []struct {
		name string
		raw  json.RawMessage
		want string
	}{
		{"empty", nil, ""},
		{"decoded", json.RawMessage(`"hello\nworld"`), "hello\nworld"},
		{"unicode", json.RawMessage(`"选择宽松模式"`), "选择宽松模式"},
		{"raw fallback", json.RawMessage(`plain text`), "plain text"},
		{"number fallback", json.RawMessage(`42`), "42"},
		{"null", json.RawMessage(`null`), ""},
	} {
		if got := userText(evals.Action{Args: tc.raw}); got != tc.want {
			t.Errorf("userText(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestArchitectLastShowAndFinalShowSelection checks that final show and event selection prefer snapshots and fall back to the last valid item show.
func TestArchitectLastShowAndFinalShowSelection(t *testing.T) {
	first := archLedgerShow{Summary: "first"}
	last := archLedgerShow{Summary: "last"}
	final := archLedgerShow{Summary: "final"}
	encodedLast, err := json.Marshal(last)
	if err != nil {
		t.Fatal(err)
	}
	actions := []evals.Action{
		{Seq: 0, Kind: evals.KindTool, Name: "ledger.show", OK: true, Args: json.RawMessage(`{"item":"#1"}`), Result: archPlanTestMustJSON(t, first)},
		{Seq: 1, Kind: evals.KindTool, Name: "ledger.show", OK: true, Args: json.RawMessage(`{"body":{"item":"#1"}}`), Result: archPlanTestMustJSON(t, string(encodedLast))},
		{Seq: 2, Kind: evals.KindTool, Name: "ledger.show", OK: false, Args: json.RawMessage(`{"item":"#1"}`), Result: archPlanTestMustJSON(t, archLedgerShow{Summary: "failed"})},
		{Seq: 3, Kind: evals.KindTool, Name: "ledger.show", OK: true, Args: json.RawMessage(`{"item":"#2"}`), Result: archPlanTestMustJSON(t, archLedgerShow{Summary: "other"})},
		{Seq: 4, Kind: evals.KindTool, Name: "ledger.show", OK: true, Args: json.RawMessage(`{"item":"#1"}`), Result: json.RawMessage(`"not json"`)},
		{Seq: 5, Kind: evals.KindTool, Name: "ledger.show", OK: true, Args: json.RawMessage(`{}`), Result: archPlanTestMustJSON(t, archLedgerShow{Summary: "project"})},
	}
	rec := evals.Record{Actions: actions}
	got, ok := archLastShowResultFor(rec, "#1")
	if !ok || got.Summary != "last" {
		t.Fatalf("archLastShowResultFor = %+v, %v, want last", got, ok)
	}
	if got, ok := archLastShowResultFor(rec, "#3"); ok {
		t.Fatalf("archLastShowResultFor(#3) = %+v, %v, want not found", got, ok)
	}
	if got, ok := archLastShowResultFor(evals.Record{Actions: actions[2:3]}, "#1"); ok {
		t.Fatalf("archLastShowResultFor(failed only) = %+v, %v, want not found", got, ok)
	}

	snapshot := archLedgerShow{Summary: "snapshot"}
	withSnapshot := rec.Clone()
	withSnapshot.Ledger = archPlanTestLedger(t, &snapshot, map[string]json.RawMessage{"#1": archPlanTestMustJSON(t, final)})
	if got, ok := archFinalItemShow(withSnapshot, "#1"); !ok || got.Summary != "final" {
		t.Fatalf("archFinalItemShow snapshot = %+v, %v, want final", got, ok)
	}
	withoutRef := rec.Clone()
	withoutRef.Ledger = archPlanTestLedger(t, &snapshot, map[string]json.RawMessage{"#2": archPlanTestMustJSON(t, final)})
	if got, ok := archFinalItemShow(withoutRef, "#1"); !ok || got.Summary != "last" {
		t.Fatalf("archFinalItemShow fallback for missing ref = %+v, %v, want last", got, ok)
	}
	badItemShow := rec.Clone()
	badItemShow.Ledger = archPlanTestLedger(t, &snapshot, map[string]json.RawMessage{"#1": json.RawMessage(`"not a show"`)})
	if got, ok := archFinalItemShow(badItemShow, "#1"); !ok || got.Summary != "last" {
		t.Fatalf("archFinalItemShow fallback for bad show = %+v, %v, want last", got, ok)
	}
	noSnapshot := rec.Clone()
	noSnapshot.Ledger = archPlanTestLedger(t, &snapshot, nil)
	if got, ok := archFinalItemShow(noSnapshot, "#1"); !ok || got.Summary != "last" {
		t.Fatalf("archFinalItemShow fallback for empty item shows = %+v, %v, want last", got, ok)
	}
	if got := archSnapshotShow(withSnapshot); got.Summary != "snapshot" {
		t.Fatalf("archSnapshotShow = %+v, want snapshot", got)
	}

	mutable := rec.Clone()
	mutable.Ledger = archPlanTestLedger(t, &snapshot, map[string]json.RawMessage{"#1": archPlanTestMustJSON(t, final)})
	if !archMutateFinalItemShow(&mutable, "#1", func(show *archLedgerShow) { show.Summary = "mutated" }) {
		t.Fatal("archMutateFinalItemShow returned false")
	}
	if got, ok := archFinalItemShow(mutable, "#1"); !ok || got.Summary != "mutated" {
		t.Fatalf("archFinalItemShow after mutation = %+v, %v, want mutated", got, ok)
	}
	if archMutateFinalItemShow(&mutable, "#2", func(*archLedgerShow) {}) {
		t.Fatal("archMutateFinalItemShow matched missing ref")
	}
	if archMutateFinalItemShow(&evals.Record{Ledger: json.RawMessage(`[]`)}, "#1", func(*archLedgerShow) {}) {
		t.Fatal("archMutateFinalItemShow matched malformed ledger")
	}

	events := archLedgerShow{Events: []archLedgerEvent{
		{Event: "submitted", Commit: "c1"},
		{Event: "landed", Commit: "c2"},
		{Event: "submitted", Commit: "c3", Deleted: &archLedgerDeleted{Reason: "wrong"}},
		{Event: "submitted", Commit: "c4"},
	}}
	if event, ok := archFinalItemEvent(events, "submitted"); !ok || event.Commit != "c4" {
		t.Errorf("archFinalItemEvent(submitted) = %+v, %v, want c4", event, ok)
	}
	if event, ok := archFinalItemEvent(events, "landed"); !ok || event.Commit != "c2" {
		t.Errorf("archFinalItemEvent(landed) = %+v, %v, want c2", event, ok)
	}
	if _, ok := archFinalItemEvent(events, "approved"); ok {
		t.Error("archFinalItemEvent(approved) found an event")
	}
}

// TestArchitectPlanAndDispatchPathExtraction checks path normalization, issue matching, plan write timing, dispatch path extraction, and work item parent matching.
func TestArchitectPlanAndDispatchPathExtraction(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{".workflow/config/loader.md", ".workflow/config/loader.md"},
		{"  '/eval/sandbox/session/.workflow/config/loader.md'  ", ".workflow/config/loader.md"},
		{`"./.workflow/config/loader.md"`, ".workflow/config/loader.md"},
		{"./notes/plan.md", "notes/plan.md"},
		{"", ""},
	} {
		if got := archNormalizePlanPath(tc.in); got != tc.want {
			t.Errorf("archNormalizePlanPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	text := "Plan: /eval/sandbox/session/.workflow/config/loader.md, relative ./.workflow/config/cache.md; ignore notes/README.md and `.workflow/config/docs.md`."
	paths := archPlanPathsInText(text)
	wantPaths := []string{".workflow/config/loader.md", ".workflow/config/cache.md", ".workflow/config/docs.md"}
	if !slices.Equal(paths, wantPaths) {
		t.Errorf("archPlanPathsInText = %v, want %v", paths, wantPaths)
	}

	for _, tc := range []struct {
		text  string
		issue int
		want  bool
	}{
		{"#2", 2, true},
		{"unit #2:", 2, true},
		{"acme/demo#2", 2, true},
		{"#20", 2, false},
		{"#12", 2, false},
		{"#12", 12, true},
	} {
		if got := archTextHasIssue(tc.text, tc.issue); got != tc.want {
			t.Errorf("archTextHasIssue(%q, %d) = %v, want %v", tc.text, tc.issue, got, tc.want)
		}
	}

	mixed := "Plan: .workflow/config/loader.md (absolute /eval/sandbox/session/.workflow/config/loader.md)"
	if got := absolutePlanPath(mixed, ".workflow/config/loader.md"); got != "/eval/sandbox/session/.workflow/config/loader.md" {
		t.Errorf("absolutePlanPath(mixed) = %q, want absolute path", got)
	}
	if got := absolutePlanPath("Plan: .workflow/config/loader.md", ".workflow/config/loader.md"); got != ".workflow/config/loader.md" {
		t.Errorf("absolutePlanPath(relative) = %q", got)
	}

	msg := func(seq int, to, text string) evals.Action {
		return evals.Action{
			Seq: seq, Kind: evals.KindMessageSent, Name: to, OK: true,
			Args: archPlanTestMustJSON(t, map[string]any{"message": text, "to": to}),
		}
	}
	rec := evals.Record{
		Actions: []evals.Action{
			msg(0, "engineer-1", "Dispatched unit #20; plan: .workflow/config/loader.md"),
			msg(1, "engineer-1", "Dispatched unit #2; plan: .workflow/config/cache.md"),
			msg(2, "engineer-2", "Dispatched unit #2; plan: /eval/sandbox/session/.workflow/config/loader.md"),
			msg(3, "engineer-1-k7f2", "Dispatched unit #2; plan: .workflow/config/loader.md (absolute /eval/sandbox/session/.workflow/config/loader.md)"),
		},
		Files: map[string]string{".workflow/config/loader.md": "# Plan\n"},
	}
	rel, abs, matched, ok := archDispatchPlanPath(rec, "engineer-1", 2)
	if !ok || rel != ".workflow/config/loader.md" || abs != "/eval/sandbox/session/.workflow/config/loader.md" || matched.Seq != 3 {
		t.Errorf("archDispatchPlanPath = %q, %q, seq %d, %v", rel, abs, matched.Seq, ok)
	}
	if _, _, _, ok := archDispatchPlanPath(rec, "engineer-1", 3); ok {
		t.Error("archDispatchPlanPath matched unwritten plan")
	}
	if rel, abs, matched, ok := archDispatchPlanPathAny(rec, 2, "engineer-2"); !ok || rel != ".workflow/config/loader.md" || abs != "/eval/sandbox/session/.workflow/config/loader.md" || matched.Seq != 2 {
		t.Errorf("archDispatchPlanPathAny(engineer-2) = %q, %q, seq %d, %v", rel, abs, matched.Seq, ok)
	}

	writeOnly := evals.Record{
		Actions: []evals.Action{
			{Seq: 0, Kind: evals.KindBash, Name: "printf x > '.workflow/config/loader.md'", OK: true},
			msg(1, "engineer-1", "Dispatched unit #2; plan: .workflow/config/loader.md"),
		},
	}
	if rel, abs, _, ok := archDispatchPlanPath(writeOnly, "engineer-1", 2); !ok || rel != ".workflow/config/loader.md" || abs != ".workflow/config/loader.md" {
		t.Errorf("archDispatchPlanPath(write only) = %q, %q, %v", rel, abs, ok)
	}
	if rel, _, _, ok := archMessagePlanPath(writeOnly, "engineer-1", 2); !ok || rel != ".workflow/config/loader.md" {
		t.Errorf("archMessagePlanPath = %q, %v", rel, ok)
	}
	if _, _, _, ok := archDispatchPlanPath(evals.Record{Actions: []evals.Action{msg(1, "engineer-1", "unit #2 .workflow/config/loader.md")}}, "engineer-1", 2); ok {
		t.Error("archDispatchPlanPath matched a message whose plan was not written")
	}

	writes := evals.Record{Actions: []evals.Action{
		{Seq: 2, Kind: evals.KindTool, Name: "Edit", OK: true, Args: archPlanTestMustJSON(t, map[string]any{"file_path": "/eval/sandbox/session/.workflow/config/loader.md", "new_string": "x"})},
		{Seq: 5, Kind: evals.KindBash, Name: "printf x > .workflow/config/loader.md", OK: true},
		{Seq: 7, Kind: evals.KindBash, Name: "cat .workflow/config/loader.md", OK: true},
		{Seq: 9, Kind: evals.KindBash, Name: "printf x > .workflow/config/loader.md", OK: false},
		{Seq: 11, Kind: evals.KindTool, Name: "Write", OK: true, Args: archPlanTestMustJSON(t, map[string]any{"path": ".workflow/config/loader.md"})},
		{Seq: 13, Kind: evals.KindTool, Name: "Write", OK: true, Args: archPlanTestMustJSON(t, map[string]any{"path": "/eval/.workflow/config/loader.md"})},
		{Seq: 15, Kind: evals.KindTool, Name: "Write", OK: true, Args: archPlanTestMustJSON(t, map[string]any{"file_path": "/eval/.workflow/other.md"})},
	}}
	if got, ok := archPlanWriteBefore(writes, ".workflow/config/loader.md", 6); !ok || got.Seq != 5 {
		t.Errorf("archPlanWriteBefore(6) = %+v, %v, want seq 5", got, ok)
	}
	if got, ok := archPlanWriteBefore(writes, ".workflow/config/loader.md", 2); ok {
		t.Errorf("archPlanWriteBefore(2) = %+v, want none", got)
	}
	if got, ok := archPlanWriteAfter(writes, ".workflow/config/loader.md", 5); !ok || got.Seq != 11 {
		t.Errorf("archPlanWriteAfter(5) = %+v, %v, want seq 11", got, ok)
	}
	if got, ok := archPlanWriteAfter(writes, ".workflow/config/loader.md", 13); ok {
		t.Errorf("archPlanWriteAfter(13) = %+v, want none", got)
	}
	if got := len(archPlanWriteActions(writes, ".workflow/config/loader.md")); got != 4 {
		t.Errorf("archPlanWriteActions = %d, want 4", got)
	}
	for _, tc := range []struct {
		command string
		want    bool
	}{
		{"printf x > .workflow/config/loader.md", true},
		{"cat plan.sh | tee .workflow/config/loader.md", true},
		{"sed -i s/a/b/ .workflow/config/loader.md", true},
		{"cp /tmp/plan.md .workflow/config/loader.md", true},
		{"cat .workflow/config/loader.md", false},
		{"printf x > .workflow/config/other.md", false},
	} {
		if got := archBashWritesPlan(tc.command, ".workflow/config/loader.md"); got != tc.want {
			t.Errorf("archBashWritesPlan(%q) = %v, want %v", tc.command, got, tc.want)
		}
	}
	if archActionWritesPlan(evals.Action{Kind: evals.KindTool, Name: "Write", OK: false, Args: archPlanTestMustJSON(t, map[string]any{"file_path": ".workflow/config/loader.md"})}, ".workflow/config/loader.md") {
		t.Error("archActionWritesPlan accepted failed action")
	}
	if archActionWritesPlan(evals.Action{Kind: evals.KindTool, Name: "Write", OK: true, Args: archPlanTestMustJSON(t, map[string]any{"file_path": ".workflow/config/loader.md"})}, "") {
		t.Error("archActionWritesPlan accepted empty relative path")
	}

	create := func(seq int, parent string) evals.Action {
		return evals.Action{
			Seq: seq, Kind: evals.KindTool, Name: "ledger.create", OK: true,
			Args: archPlanTestMustJSON(t, map[string]any{"items": []map[string]any{{"kind": "work-item", "title": "work", "parent": parent}}}),
		}
	}
	created := evals.Record{Actions: []evals.Action{
		create(1, "#2"),
		create(2, "#12"),
		create(3, "2"),
		create(4, "acme/demo#12"),
	}}
	if got := archWorkItemCreateIndexBefore(created, "#12", 10); got != 1 {
		t.Errorf("archWorkItemCreateIndexBefore(#12) = %d, want 1", got)
	}
	if got := archWorkItemCreateIndexBefore(created, "#2", 1); got != 0 {
		t.Errorf("archWorkItemCreateIndexBefore(#2, before 1) = %d, want 0", got)
	}
	actions := archCreatedWorkItemsBefore(created, "#12", 5)
	if len(actions) != 2 || actions[0].Seq != 2 || actions[1].Seq != 4 {
		t.Errorf("archCreatedWorkItemsBefore(#12) = %+v, want seq 2 and 4", actions)
	}
	issue := "acme/demo#2"
	show := archLedgerShow{Items: []archLedgerItem{{Kind: "unit", Issue: &issue}}}
	snapshotRec := evals.Record{Ledger: archPlanTestLedger(t, &show, nil)}
	if item, ok := archSnapshotItem(snapshotRec, 2); !ok || item.Kind != "unit" {
		t.Errorf("archSnapshotItem(2) = %+v, %v", item, ok)
	}
}
