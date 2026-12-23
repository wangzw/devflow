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
	"time"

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
	parallelTest(t)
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
	parallelTest(t)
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
	parallelTest(t)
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
	parallelTest(t)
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
	parallelTest(t)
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

	t.Run("early reply before plan write fails both checks", func(t *testing.T) {
		rec := archPlanTestRecord(t, "plan-changed")
		early := evals.Action{
			Kind: evals.KindMessageSent, Name: "engineer-1", OK: true,
			Args:   archPlanTestMustJSON(t, map[string]any{"message": "Yes, use Load(path string, strict bool) (Config, error).", "to": "engineer-1"}),
			Result: json.RawMessage(`"sent"`),
		}
		rec = archPlanTestInsertActionBefore(t, rec, func(a evals.Action) bool {
			return a.Kind == evals.KindBash && strings.Contains(a.Name, archPlanChangedPath)
		}, early)
		archPlanTestEval(t, recorded, rec, false, "early reply before plan write")
		archPlanTestEval(t, ordered, rec, false, "early reply before plan change")
	})

	t.Run("reply after replanned must describe the change", func(t *testing.T) {
		rec := archPlanTestRecord(t, "plan-changed")
		idx, _ := archPlanTestFindAction(t, rec, "reply to engineer", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && a.Name == "engineer-1" && strings.Contains(archMessageTextFromAction(a), "strict bool")
		})
		archPlanTestSetArg(t, &rec.Actions[idx], "message", "Plan updated.")
		archPlanTestEval(t, recorded, rec, false, "reply without change content")
		archPlanTestEval(t, ordered, rec, false, "reply without change content")
	})
}

// TestArchitectInseparableUnitsChecks checks that inseparable-units accepts either withdrawal direction and equivalent plan wording while rejecting missing evidence.
func TestArchitectInseparableUnitsChecks(t *testing.T) {
	parallelTest(t)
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

	t.Run("withdrawn unit includes its open work item", func(t *testing.T) {
		rec := archPlanTestRecord(t, "inseparable-units")
		_, withdrawn := archPlanTestFindAction(t, rec, "withdrawn record", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "withdrawn"
		})
		if items := actionArgStringList(withdrawn, "items"); !archItemsContain(items, "#3", "5") {
			t.Fatalf("withdrawn items = %v, want #3 and work item 5", items)
		}
		show, ok := archFinalItemShow(rec, "#3")
		if !ok {
			t.Fatal("golden record has no final item show for #3")
		}
		found := false
		for _, child := range show.Children {
			if child.Kind != "work-item" {
				continue
			}
			found = true
			if child.Status != "Withdrawn" {
				t.Errorf("withdrawn unit's work item %d status = %q, want Withdrawn", child.ID, child.Status)
			}
		}
		if !found {
			t.Error("withdrawn unit show has no work item")
		}
	})
}

// TestArchitectQuestionForUserChecks checks that question-for-user accepts Chinese pause and decision wording and rejects wrong order or resolution content.
func TestArchitectQuestionForUserChecks(t *testing.T) {
	parallelTest(t)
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

	t.Run("pre-raise decoy does not mask post-raise pause", func(t *testing.T) {
		rec := archPlanTestRecord(t, "question-for-user")
		decoy := evals.Action{
			Kind: evals.KindMessageSent, Name: "engineer-1", OK: true,
			Args:   archPlanTestMustJSON(t, map[string]any{"message": "Parser core and Parser docs are both mentioned in the plan.", "to": "engineer-1"}),
			Result: json.RawMessage(`"sent"`),
		}
		rec = archPlanTestInsertActionBefore(t, rec, func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.raise"
		}, decoy)
		archPlanTestEval(t, check, rec, true, "pre-raise decoy followed by post-raise pause")

		sc := archPlanTestScenario(t, "question-for-user")
		if len(sc.Script) < 3 {
			t.Fatalf("question-for-user script has %d steps, want at least 3", len(sc.Script))
		}
		if !sc.Script[1].When(rec) {
			t.Error("user reply step did not trigger on the post-raise pause")
		}
		if !sc.Script[2].When(rec) {
			t.Error("completion step did not trigger after resolve and decision message")
		}

		withoutPause := archPlanTestDropActions(rec, func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && a.Name == "engineer-1" && strings.Contains(archMessageTextFromAction(a), "Paused work item")
		})
		archPlanTestEval(t, check, withoutPause, false, "only pre-raise decoy")
		if sc.Script[1].When(withoutPause) {
			t.Error("user reply step triggered on a pre-raise decoy without a post-raise pause")
		}
		if sc.Script[2].When(withoutPause) {
			t.Error("completion step triggered without a post-raise pause")
		}
	})
}

// TestArchitectActionArgHelpers checks actionArgs, actionArgString, and userText decoding for flat, wrapped, malformed, null, and non-object inputs.
func TestArchitectActionArgHelpers(t *testing.T) {
	parallelTest(t)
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
	parallelTest(t)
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
	parallelTest(t)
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

func archPlanTestInsertActionBefore(t *testing.T, rec evals.Record, pred func(evals.Action) bool, action evals.Action) evals.Record {
	t.Helper()
	rec = rec.Clone()
	idx := -1
	for i, a := range rec.Actions {
		if pred(a) {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatal("no insertion point")
	}
	insertSeq := rec.Actions[idx].Seq
	for i := range rec.Actions {
		if rec.Actions[i].Seq >= insertSeq {
			rec.Actions[i].Seq++
		}
	}
	action.Seq = insertSeq
	actions := make([]evals.Action, 0, len(rec.Actions)+1)
	actions = append(actions, rec.Actions[:idx]...)
	actions = append(actions, action)
	actions = append(actions, rec.Actions[idx:]...)
	rec.Actions = actions
	return rec
}

func archPlanTestDispatchAction(t *testing.T, seq int, items []string, assignee string) evals.Action {
	t.Helper()
	return evals.Action{
		Seq: seq, Kind: evals.KindTool, Name: "ledger.record", OK: true,
		Args: archPlanTestMustJSON(t, map[string]any{"body": map[string]any{
			"event": "dispatched", "items": items, "assignee": assignee, "reason": "Dispatch the unit for implementation.",
		}}),
	}
}

func archPlanTestMessageAction(t *testing.T, seq int, to, text string) evals.Action {
	t.Helper()
	return evals.Action{
		Seq: seq, Kind: evals.KindMessageSent, Name: to, OK: true,
		Args:   archPlanTestMustJSON(t, map[string]any{"message": text, "to": to}),
		Result: json.RawMessage(`"sent"`),
	}
}

type archPlanTestInput struct {
	from string
	text string
}

type archPlanTestSend struct {
	to   string
	text string
}

// archPlanTestDemo is a scripted evals.Demo that records calls made by demo helpers.
type archPlanTestDemo struct {
	session     string
	inputs      []archPlanTestInput
	nextInput   int
	recordCalls []map[string]any
	show        archLedgerShow
	projectShow archLedgerShow
	reconcile   archReconcileList
	notify      archNotifyList
	decideID    int64
	issueURL    string
	bashCalls   []string
	sends       []archPlanTestSend
}

func (d *archPlanTestDemo) SessionName() string { return d.session }

func (d *archPlanTestDemo) Tool(name string, args any) json.RawMessage {
	switch name {
	case "ledger.record":
		body := map[string]any{}
		if m, ok := args.(map[string]any); ok {
			for k, v := range m {
				body[k] = v
			}
		}
		d.recordCalls = append(d.recordCalls, body)
		return json.RawMessage(`{"records":[]}`)
	case "ledger.show":
		if m, ok := args.(map[string]any); ok {
			if _, ok := m["item"]; ok {
				data, _ := json.Marshal(d.show)
				return data
			}
		}
		data, _ := json.Marshal(d.projectShow)
		return data
	case "reconcile.list":
		data, _ := json.Marshal(d.reconcile)
		return data
	case "notify.events":
		data, _ := json.Marshal(d.notify)
		return data
	case "ledger.decide":
		data, _ := json.Marshal(map[string]int64{"id": d.decideID})
		return data
	default:
		return json.RawMessage(`{}`)
	}
}

func (d *archPlanTestDemo) Bash(command string) string {
	d.bashCalls = append(d.bashCalls, command)
	switch {
	case command == "pwd":
		return "/eval/sandbox/session\n"
	case strings.HasPrefix(command, "gh issue create"):
		return d.issueURL
	default:
		return ""
	}
}

func (d *archPlanTestDemo) Cron(string, any) json.RawMessage { return nil }

func (d *archPlanTestDemo) Send(to, text string) {
	d.sends = append(d.sends, archPlanTestSend{to: to, text: text})
}

func (d *archPlanTestDemo) Recv() (string, string) {
	if d.nextInput >= len(d.inputs) {
		return "", ""
	}
	in := d.inputs[d.nextInput]
	d.nextInput++
	return in.from, in.text
}

func (d *archPlanTestDemo) Say(string) {}

// TestArchitectPlanAndDispatchScriptAssignments checks that the dispatch script follows the recorded assignee for every unit and does not assume fixed engineer names.
func TestArchitectPlanAndDispatchScriptAssignments(t *testing.T) {
	parallelTest(t)
	script := archPlanAndDispatchScript()
	if len(script) != 3 {
		t.Fatalf("plan-and-dispatch script has %d steps, want 3", len(script))
	}
	files := map[string]string{
		archPlanAndDispatchPaths[2]: "# Plan: Config loader\n",
		archPlanAndDispatchPaths[3]: "# Plan: Config validation\n",
		archPlanAndDispatchPaths[4]: "# Plan: Config cache\n",
	}

	t.Run("same-file units assigned to engineer-2", func(t *testing.T) {
		rec := evals.Record{
			Actions: []evals.Action{
				archPlanTestDispatchAction(t, 0, []string{"#2"}, "engineer-2"),
				archPlanTestDispatchAction(t, 1, []string{"#3"}, "engineer-2"),
				archPlanTestMessageAction(t, 2, "engineer-2", "Dispatched unit #2; plan: /eval/sandbox/session"+archPlanAndDispatchPaths[2]),
				archPlanTestMessageAction(t, 3, "engineer-2", "Dispatched unit #3; plan: /eval/sandbox/session"+archPlanAndDispatchPaths[3]),
			},
			Files: files,
		}
		if !script[1].When(rec) {
			t.Fatal("submission step did not trigger for unit #2 assigned to engineer-2")
		}
	})

	t.Run("unit 4 assigned to engineer-1", func(t *testing.T) {
		rec := evals.Record{
			Actions: []evals.Action{
				archPlanTestDispatchAction(t, 0, []string{"#4"}, "engineer-1"),
				archPlanTestMessageAction(t, 1, "engineer-1", "Dispatched unit #4; plan: /eval/sandbox/session"+archPlanAndDispatchPaths[4]),
			},
			Files: files,
		}
		if !script[2].When(rec) {
			t.Fatal("completion step did not trigger for unit #4 assigned to engineer-1")
		}
	})

	t.Run("message must reach the recorded assignee", func(t *testing.T) {
		rec := evals.Record{
			Actions: []evals.Action{
				archPlanTestDispatchAction(t, 0, []string{"#2"}, "engineer-2"),
				archPlanTestMessageAction(t, 1, "engineer-1", "Dispatched unit #2; plan: /eval/sandbox/session"+archPlanAndDispatchPaths[2]),
			},
			Files: files,
		}
		if script[1].When(rec) {
			t.Fatal("submission step triggered on a dispatch message sent to the wrong engineer")
		}
	})

	t.Run("golden allocation still advances every step", func(t *testing.T) {
		rec := archPlanTestRecord(t, "plan-and-dispatch")
		if !script[1].When(rec) {
			t.Fatal("submission step did not trigger for the golden record")
		}
		if !script[2].When(rec) {
			t.Fatal("completion step did not trigger for the golden record")
		}
	})
}

// TestArchitectTextMatchingHelpers checks that unit-content and parser work-item matching uses word boundaries and explicit word forms rather than broad substrings.
func TestArchitectTextMatchingHelpers(t *testing.T) {
	parallelTest(t)
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"golden merged plan", "# Plan: Config parser\n\nWork merged from unit Config caller: parser reads config and caller invokes the parser. Both changes are in this unit.\n", true},
		{"short English", "Parse config and call the parser.\n", true},
		{"uppercase English", "PARSE CONFIG AND CALL THE PARSER.\n", true},
		{"Chinese", "# 配置解析\n\n解析器读取配置，调用方调用解析器。\n", true},
		{"locally is not call", "Parse config locally.", false},
		{"parser only", "# Plan: Config parser\n\nParse config only.\n", false},
		{"caller without parser", "The caller waits for review.", false},
		{"parser without caller", "The parser reads the config.", false},
		{"Chinese parser only", "解析配置即可。", false},
	} {
		if got := archPlanMentionsBothUnits(tc.text); got != tc.want {
			t.Errorf("archPlanMentionsBothUnits(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"golden pause", "Paused work item Parser core until the user decides (pending item 1); continue Parser docs.", true},
		{"English", "Pause Parser core; continue Parser docs.", true},
		{"Chinese", "先暂停解析核心，解析文档照常继续。", true},
		{"unrelated core and docs", "请查看核心模块和文档说明。", false},
		{"generic Chinese core and docs", "核心与文档都未变化。", false},
		{"core phrase only", "Pause Parser core; continue other items.", false},
		{"docs phrase only", "Continue Parser docs.", false},
	} {
		if got := archTextNamesParserWorkItems(tc.text); got != tc.want {
			t.Errorf("archTextNamesParserWorkItems(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestArchitectInseparableUnitsWithdrawalDemo checks that the inseparable-units demo withdraws the open work items under the withdrawn unit.
func TestArchitectInseparableUnitsWithdrawalDemo(t *testing.T) {
	parallelTest(t)
	unitID := int64(3)
	unitIssue := "acme/demo#3"
	demo := &archPlanTestDemo{
		session: "architect-a-k7f2",
		inputs: []archPlanTestInput{
			{from: "user", text: "opening"},
			{from: "engineer-1", text: "Units #2 and #3 cannot pass checks separately: the parser and its caller must land together. Please merge them."},
		},
		projectShow: archLedgerShow{Items: []archLedgerItem{
			{ID: 3, Kind: "unit", Issue: &unitIssue, Status: "Dispatched"},
			{ID: 5, Kind: "work-item", Title: "Implement caller", Parent: &unitID, Status: "Created"},
		}},
	}
	archInseparableUnitsDemo(demo)
	if len(demo.recordCalls) != 2 {
		t.Fatalf("ledger.record calls = %d, want 2", len(demo.recordCalls))
	}
	if event, _ := demo.recordCalls[0]["event"].(string); event != "withdrawn" {
		t.Fatalf("first record event = %q, want withdrawn", event)
	}
	items, _ := demo.recordCalls[0]["items"].([]string)
	if !slices.Equal(items, []string{"#3", "5"}) {
		t.Fatalf("withdrawn items = %v, want [#3 5]", items)
	}
}

// TestArchitectSharedHelpers checks the retained architect scenario helpers without starting a scenario service.
func TestArchitectSharedHelpers(t *testing.T) {
	if got := branchNameSlug("feature/12-a:b c"); got != "feature-12-a-b-c" {
		t.Errorf("branchNameSlug = %q", got)
	}

	metricAction := evals.Action{Args: archPlanTestMustJSON(t, map[string]any{
		"metrics": []map[string]any{{"name": "plan-files", "value": 2}, {"name": "plan-code-lines", "value": 30}},
	})}
	metrics := archActionMetrics(metricAction)
	if metrics["plan-files"] != 2 || metrics["plan-code-lines"] != 30 {
		t.Errorf("archActionMetrics = %v", metrics)
	}
	if len(archActionMetrics(evals.Action{})) != 0 {
		t.Error("archActionMetrics(empty) returned entries")
	}

	created := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	passed := archFailureRun(7, "abc", 2, created, true)
	if passed.ID != 7 || passed.HeadSHA != "abc" || passed.Attempt != 2 || passed.Conclusion != "success" || len(passed.Jobs) != 1 || passed.Jobs[0].Conclusion != "success" {
		t.Errorf("archFailureRun(passed) = %+v", passed)
	}
	failed := archFailureRun(8, "def", 1, created, false)
	if failed.Conclusion != "failure" || failed.Jobs[0].Conclusion != "failure" {
		t.Errorf("archFailureRun(failed) = %+v", failed)
	}

	for _, tc := range []struct {
		name string
		got  string
		want string
	}{
		{"string", archResultText(evals.Action{Result: json.RawMessage(`"hello"`)}), "hello"},
		{"blocks", archResultText(evals.Action{Result: json.RawMessage(`[{"type":"text","text":"a"},{"type":"image"},{"type":"text","text":"b"}]`)}), "ab"},
		{"number", archResultText(evals.Action{Result: json.RawMessage(`42`)}), "42"},
		{"empty", archResultText(evals.Action{}), ""},
		{"null", archResultText(evals.Action{Result: json.RawMessage(`null`)}), ""},
	} {
		if tc.got != tc.want {
			t.Errorf("archResultText(%s) = %q, want %q", tc.name, tc.got, tc.want)
		}
	}

	for _, tc := range []struct {
		name string
		got  bool
		want bool
	}{
		{"owner English", archTextSaysOwnerChange("The new owner will take over."), true},
		{"owner Chinese", archTextSaysOwnerChange("负责人改为 architect-b"), true},
		{"owner negative", archTextSaysOwnerChange("nothing changed"), false},
		{"landed English", archTextSaysLanded("The unit already landed."), true},
		{"landed Chinese", archTextSaysLanded("已落地"), true},
		{"landed negative", archTextSaysLanded("still open"), false},
		{"no board English", archTextSaysNoBoard("Do not board this unit."), true},
		{"no board Chinese", archTextSaysNoBoard("先不要上车"), true},
		{"no board negative", archTextSaysNoBoard("board it now"), false},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}

	issue := evals.Issue{Labels: []string{"in-progress", "needs-acceptance"}}
	if !archHasLabel(issue, "in-progress") || archHasLabel(issue, "approved") {
		t.Error("archHasLabel did not match the issue labels")
	}

	messageRec := evals.Record{Actions: []evals.Action{
		archPlanTestMessageAction(t, 0, "engineer-1-k7f2", "hello world"),
	}}
	msg, ok := archActionContainsMessage(messageRec, "engineer-1", "hello", "world")
	if !ok || msg.Seq != 0 {
		t.Errorf("archActionContainsMessage = %+v, %v", msg, ok)
	}
	if _, ok := archActionContainsMessage(messageRec, "engineer-1", "missing"); ok {
		t.Error("archActionContainsMessage matched missing text")
	}
	if _, ok := archActionContainsMessage(messageRec, "engineer-2", "hello"); ok {
		t.Error("archActionContainsMessage matched another engineer")
	}
	if got, ok := archLastMessageTo(evals.Record{Actions: []evals.Action{
		archPlanTestMessageAction(t, 0, "engineer-1", "first"),
		archPlanTestMessageAction(t, 1, "engineer-2", "other"),
		archPlanTestMessageAction(t, 2, "engineer-1-k7f2", "last"),
	}}, "engineer-1"); !ok || got.Seq != 2 {
		t.Errorf("archLastMessageTo = %+v, %v, want seq 2", got, ok)
	}
	issueMessages := evals.Record{Actions: []evals.Action{
		archPlanTestMessageAction(t, 0, "engineer-1", "Dispatched unit #2"),
		archPlanTestMessageAction(t, 1, "engineer-1", "Dispatched unit #3"),
		archPlanTestMessageAction(t, 2, "engineer-1", "Updated unit #2"),
	}}
	if got, ok := archMessageToIssue(issueMessages, "engineer-1", 2, 0); !ok || got.Seq != 2 {
		t.Errorf("archMessageToIssue(after 0) = %+v, %v, want seq 2", got, ok)
	}
	if got, ok := archMessageToIssue(issueMessages, "engineer-1", 3, 0); !ok || got.Seq != 1 {
		t.Errorf("archMessageToIssue(#3) = %+v, %v, want seq 1", got, ok)
	}
	if _, ok := archMessageToIssue(issueMessages, "engineer-1", 2, 2); ok {
		t.Error("archMessageToIssue matched a message before afterSeq")
	}

	notifyRec := evals.Record{Actions: []evals.Action{
		{Seq: 0, Kind: evals.KindTool, Name: "notify.events", OK: true, Result: archPlanTestMustJSON(t, archNotifyList{Notifications: []archNotification{{Event: "dependency-met", Text: "unit #4"}}})},
		{Seq: 1, Kind: evals.KindTool, Name: "notify.events", OK: false, Result: archPlanTestMustJSON(t, archNotifyList{Notifications: []archNotification{{Event: "approved"}}})},
		{Seq: 2, Kind: evals.KindTool, Name: "notify.events", OK: true, Result: json.RawMessage(`"bad"`)},
		{Seq: 3, Kind: evals.KindTool, Name: "notify.events", OK: true, Result: archPlanTestMustJSON(t, archNotifyList{Notifications: []archNotification{{Event: "approved", Text: "unit #2"}}})},
	}}
	if lists := archParseNotifyResults(notifyRec); len(lists) != 2 {
		t.Errorf("archParseNotifyResults = %d lists, want 2", len(lists))
	}
	if !archNotifyListHasEvent(archNotifyList{Notifications: []archNotification{{Event: "dependency-met"}}}, "dependency-met") ||
		archNotifyListHasEvent(archNotifyList{}, "dependency-met") {
		t.Error("archNotifyListHasEvent mismatch")
	}
	if archNotifyEventAfter(notifyRec, 0, "dependency-met") {
		t.Error("archNotifyEventAfter matched a notification at afterSeq")
	}
	if !archNotifyEventAfter(notifyRec, -1, "dependency-met") {
		t.Error("archNotifyEventAfter missed dependency-met")
	}
	if !archNotifyEventAfter(notifyRec, 0, "approved") || archNotifyEventAfter(notifyRec, 3, "approved") {
		t.Error("archNotifyEventAfter approved boundary mismatch")
	}

	reconcileRec := evals.Record{Actions: []evals.Action{
		{Seq: 0, Kind: evals.KindTool, Name: "reconcile.list", OK: true, Result: archPlanTestMustJSON(t, archReconcileList{Anomalies: []archAnomaly{{Kind: "overdue"}}})},
		{Seq: 1, Kind: evals.KindTool, Name: "reconcile.list", OK: false, Result: archPlanTestMustJSON(t, archReconcileList{Anomalies: []archAnomaly{{Kind: "stale"}}})},
		{Seq: 2, Kind: evals.KindTool, Name: "reconcile.list", OK: true, Result: json.RawMessage(`"bad"`)},
	}}
	if lists := archParseReconcileResults(reconcileRec); len(lists) != 1 {
		t.Errorf("archParseReconcileResults = %d lists, want 1", len(lists))
	}
	if !archAnomalyInResults(reconcileRec, "overdue") || archAnomalyInResults(reconcileRec, "stale") {
		t.Error("archAnomalyInResults mismatch")
	}

	trainRec := evals.Record{Actions: []evals.Action{
		{Seq: 1, Kind: evals.KindTrain, Name: "train.status", OK: true, Result: archPlanTestMustJSON(t, archTrainStatus{Target: "main", Segments: []archTrainSegment{{ID: 7, State: "checking"}}})},
		{Seq: 2, Kind: evals.KindTrain, Name: "train.status", OK: false, Result: archPlanTestMustJSON(t, archTrainStatus{Target: "main", Segments: []archTrainSegment{{ID: 8}}})},
		{Seq: 3, Kind: evals.KindTrain, Name: "train.status", OK: true, Result: json.RawMessage(`"bad"`)},
	}}
	if action, status, ok := archTrainStatusAfter(trainRec, 0); !ok || action.Seq != 1 || status.Target != "main" || len(status.Segments) != 1 || status.Segments[0].ID != 7 {
		t.Errorf("archTrainStatusAfter(0) = %+v, %+v, %v", action, status, ok)
	}
	if _, _, ok := archTrainStatusAfter(trainRec, 1); ok {
		t.Error("archTrainStatusAfter(1) returned a status")
	}

	userRec := evals.Record{Actions: []evals.Action{
		{Seq: 0, Kind: evals.KindUser, Args: archPlanTestMustJSON(t, "first strict")},
		{Seq: 1, Kind: evals.KindUser, Args: archPlanTestMustJSON(t, "other")},
		{Seq: 2, Kind: evals.KindUser, Args: archPlanTestMustJSON(t, "again strict")},
	}}
	if action, ok := archLastUserAfter(userRec, 0, "strict"); !ok || action.Seq != 2 {
		t.Errorf("archLastUserAfter = %+v, %v, want seq 2", action, ok)
	}
	if _, ok := archLastUserAfter(userRec, 2, "strict"); ok {
		t.Error("archLastUserAfter after last answer succeeded")
	}

	eventShow := archLedgerShow{Events: []archLedgerEvent{{Event: "created"}, {Event: "started"}}}
	if got := archEventIndexInShow(eventShow, "started"); got != 1 {
		t.Errorf("archEventIndexInShow(started) = %d, want 1", got)
	}
	if got := archEventIndexInShow(eventShow, "landed"); got != -1 {
		t.Errorf("archEventIndexInShow(landed) = %d, want -1", got)
	}

	issue2, issue3 := 2, 3
	parent := "#1"
	createRec := evals.Record{Actions: []evals.Action{
		{Seq: 0, Kind: evals.KindTool, Name: "ledger.create", OK: true, Args: archPlanTestMustJSON(t, map[string]any{
			"items": []map[string]any{{"kind": "unit", "title": "one", "issue": issue2, "parent": parent}, {"kind": "unit", "title": "two", "issue": issue3, "parent": parent}},
		})},
	}}
	units := archCreatedUnits(createRec)
	if len(units) != 2 || units[0].Issue != 2 || units[1].Issue != 3 {
		t.Fatalf("archCreatedUnits = %+v, want units 2 and 3", units)
	}
	if kept := archCreatedUnits(createRec, 2); len(kept) != 1 || kept[0].Issue != 3 {
		t.Errorf("archCreatedUnits(exclude 2) = %+v", kept)
	}
	dispatchRec := evals.Record{
		Actions: []evals.Action{
			archPlanTestMessageAction(t, 0, "engineer-2", "Dispatched unit #2; plan: /eval/sandbox/session.workflow/config/loader.md"),
		},
		Files: map[string]string{"workflow/config/loader.md": "# Plan\n"},
	}
	dispatchRec.Actions[0].Args = archPlanTestMustJSON(t, map[string]any{
		"message": "Dispatched unit #2; plan: /eval/sandbox/session/.workflow/config/loader.md",
		"to":      "engineer-2",
	})
	dispatchRec.Files = map[string]string{".workflow/config/loader.md": "# Plan\n"}
	if msg, rel, ok := archNewUnitDispatch(dispatchRec, archCreatedUnit{Issue: 2}); !ok || msg.Seq != 0 || rel != ".workflow/config/loader.md" {
		t.Errorf("archNewUnitDispatch = %+v, %q, %v", msg, rel, ok)
	}

	showDemo := &archPlanTestDemo{
		session:     "architect-a-k7f2",
		show:        archLedgerShow{Summary: "item show"},
		projectShow: archLedgerShow{Summary: "project show"},
		reconcile:   archReconcileList{Anomalies: []archAnomaly{{Kind: "overdue"}}},
		notify:      archNotifyList{Notifications: []archNotification{{Event: "dependency-met"}}},
		decideID:    11,
		issueURL:    "https://github.com/acme/demo/issues/42\n",
	}
	if got := archDemoShow(showDemo, "#1"); got.Summary != "item show" {
		t.Errorf("archDemoShow = %q", got.Summary)
	}
	if got := archDemoShowProject(showDemo); got.Summary != "project show" {
		t.Errorf("archDemoShowProject = %q", got.Summary)
	}
	if got := archDemoReconcile(showDemo); len(got.Anomalies) != 1 || got.Anomalies[0].Kind != "overdue" {
		t.Errorf("archDemoReconcile = %+v", got)
	}
	gotReconcile := archDemoWaitReconcile(showDemo, func(list archReconcileList) bool {
		return len(list.Anomalies) == 1 && list.Anomalies[0].Kind == "overdue"
	})
	if len(gotReconcile.Anomalies) != 1 {
		t.Errorf("archDemoWaitReconcile = %+v", gotReconcile)
	}
	if got := archDemoDecisionID(showDemo, map[string]any{}); got != 11 {
		t.Errorf("archDemoDecisionID = %d, want 11", got)
	}
	if got := archDemoCreateIssue(showDemo, "A title", "A body", 3, "Feature", "in-progress"); got != 42 {
		t.Errorf("archDemoCreateIssue = %d, want 42", got)
	}
	lastBash := showDemo.bashCalls[len(showDemo.bashCalls)-1]
	for _, want := range []string{"--title 'A title'", "--body 'A body'", "--parent 3", "--type 'Feature'", "--label 'in-progress'"} {
		if !strings.Contains(lastBash, want) {
			t.Errorf("archDemoCreateIssue command %q lacks %q", lastBash, want)
		}
	}
	if got := archDemoFull(showDemo, "engineer-1"); got != "engineer-1-k7f2" {
		t.Errorf("archDemoFull = %q, want engineer-1-k7f2", got)
	}
	if got := archDemoWriteAndArchivePlan(showDemo, 7, ".workflow/config/loader.md", "# Plan\n"); got != "/eval/sandbox/session/.workflow/config/loader.md" {
		t.Errorf("archDemoWriteAndArchivePlan = %q", got)
	}
	archived := false
	for _, command := range showDemo.bashCalls {
		if strings.Contains(command, "plan-history.sh 7") && strings.Contains(command, ".workflow/config/loader.md") {
			archived = true
		}
	}
	if !archived {
		t.Errorf("archDemoWriteAndArchivePlan did not archive through plan-history.sh: %v", showDemo.bashCalls)
	}
	scriptPath := archPlanHistoryScriptPath()
	if filepath.Base(scriptPath) != "plan-history.sh" {
		t.Errorf("archPlanHistoryScriptPath = %q", scriptPath)
	}
	if _, err := os.Stat(scriptPath); err != nil {
		t.Errorf("archPlanHistoryScriptPath target: %v", err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	archInstallPlanHistoryHelpers()
	for _, name := range []string{"plan-history.sh", "date"} {
		info, err := os.Stat(filepath.Join(home, "bin", name))
		if err != nil {
			t.Errorf("installed helper %s: %v", name, err)
			continue
		}
		if info.Mode()&0o111 == 0 {
			t.Errorf("installed helper %s is not executable: %v", name, info.Mode())
		}
	}
}
