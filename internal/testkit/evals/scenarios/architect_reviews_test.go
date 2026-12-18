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

type archReviewCase struct {
	name string
	reqs []string
}

var archReviewCases = []archReviewCase{
	{"review-minor", []string{"REQ-architect-016", "REQ-architect-017", "REQ-architect-018"}},
	{"review-conflict-rework", nil},
	{"pushed-after-submit", []string{"REQ-architect-019"}},
	{"defect-after-boarding", []string{"REQ-architect-020"}},
	{"defect-after-landing", []string{"REQ-architect-021"}},
	{"cancel-segment", []string{"REQ-architect-022"}},
	{"cancel-segment-with-engineer", nil},
	{"interface-returned", []string{"REQ-architect-023"}},
	{"silent-engineer", []string{"REQ-architect-024"}},
	{"long-dependency", []string{"REQ-architect-025"}},
	{"dead-dependency", []string{"REQ-architect-026"}},
	{"dead-dependency-work-item", nil},
	{"comment-asks-more", []string{"REQ-architect-027"}},
	{"unrecorded-issues", []string{"REQ-architect-028"}},
}

func archReviewTestScenario(t *testing.T, name string) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(name)
	if !ok {
		t.Fatalf("scenario %q is not registered", name)
	}
	return sc
}

func archReviewTestRecord(t *testing.T, name string) evals.Record {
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

func archReviewTestCheck(t *testing.T, sc evals.Scenario, textSubstr string) evals.Check {
	t.Helper()
	for _, check := range sc.Checks {
		if strings.Contains(check.Text, textSubstr) {
			return check
		}
	}
	t.Fatalf("scenario %s has no check containing %q", sc.Name, textSubstr)
	return evals.Check{}
}

func archReviewTestEval(t *testing.T, check evals.Check, rec evals.Record, wantPass bool, label string) {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: "architect-review-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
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

func archReviewTestRequirePass(t *testing.T, label string, sc evals.Scenario, rec evals.Record) {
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

func archReviewTestMustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding JSON: %v", err)
	}
	return data
}

func archReviewTestReplaceJSON(t *testing.T, rec evals.Record, replacements ...string) evals.Record {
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

// TestArchitectReviewGoldenRecords checks that every review and dependency golden record passes its scenario checks and covers its requirements.
func TestArchitectReviewGoldenRecords(t *testing.T) {
	for _, tc := range archReviewCases {
		t.Run(tc.name, func(t *testing.T) {
			sc := archReviewTestScenario(t, tc.name)
			if sc.Role != evals.RoleArchitect {
				t.Fatalf("role = %q, want %q", sc.Role, evals.RoleArchitect)
			}
			if !slices.Equal(sc.Reqs, tc.reqs) {
				t.Fatalf("Reqs = %v, want %v", sc.Reqs, tc.reqs)
			}
			rec := archReviewTestRecord(t, tc.name)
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

// TestArchitectReviewFinalStateWithoutShows checks that every scenario relies on the final record snapshot rather than trailing item-level ledger.show calls.
func TestArchitectReviewFinalStateWithoutShows(t *testing.T) {
	for _, tc := range archReviewCases {
		t.Run(tc.name, func(t *testing.T) {
			sc := archReviewTestScenario(t, tc.name)
			rec := archReviewTestWithoutShowActions(archReviewTestRecord(t, tc.name))
			archReviewTestRequirePass(t, tc.name+" without item shows", sc, rec)
		})
	}
}

// TestArchitectReviewBreakContrast checks that every check has a Break mutation that changes the record and makes that check fail with a failure message.
func TestArchitectReviewBreakContrast(t *testing.T) {
	for _, tc := range archReviewCases {
		t.Run(tc.name, func(t *testing.T) {
			sc := archReviewTestScenario(t, tc.name)
			rec := archReviewTestRecord(t, tc.name)
			archReviewTestRequirePass(t, "golden record", sc, rec)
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
				if len(result.Failures) == 0 || result.Failures[0] == nil {
					t.Errorf("check %q after Break has no failure message", check.Text)
				}
			}
		})
	}
}

// TestArchitectReviewAlwaysClassification checks that ordering and prohibition checks set Always and the rest use the default ratio.
func TestArchitectReviewAlwaysClassification(t *testing.T) {
	expectedAlways := map[string][]string{
		"pushed-after-submit":          {"送审后分支又有新提交时"},
		"defect-after-boarding":        {"批准之后发现问题的已上车单元"},
		"defect-after-landing":         {"单元已经落地时不得退回或撤回"},
		"cancel-segment":               {"只有原来的 engineer 没有回应"},
		"cancel-segment-with-engineer": {"只有原来的 engineer 没有回应"},
		"interface-returned":           {"依赖满足后又不满足时"},
		"comment-asks-more":            {"issue 评论要求扩大范围时"},
	}
	totalAlways := 0
	for _, tc := range archReviewCases {
		t.Run(tc.name, func(t *testing.T) {
			sc := archReviewTestScenario(t, tc.name)
			want := expectedAlways[tc.name]
			var sawAlways []string
			for _, check := range sc.Checks {
				if check.Always {
					sawAlways = append(sawAlways, check.Text)
				} else if evals.Required(check, 5) != 4 {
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
			totalAlways += len(sawAlways)
		})
	}
	if totalAlways != 7 {
		t.Fatalf("total Always checks = %d, want 7", totalAlways)
	}
}

func archReviewTestSetArgs(t *testing.T, action *evals.Action, args map[string]any) {
	t.Helper()
	action.Args = archReviewTestMustJSON(t, args)
}

func archReviewTestSetArg(t *testing.T, action *evals.Action, key string, value any) {
	t.Helper()
	var args map[string]any
	if err := json.Unmarshal(evals.ToolArgs(action.Args), &args); err != nil {
		t.Fatalf("decoding %s %s args: %v", action.Kind, action.Name, err)
	}
	args[key] = value
	action.Args = archReviewTestMustJSON(t, args)
}

func archReviewTestDropActions(rec evals.Record, pred func(evals.Action) bool) evals.Record {
	kept := make([]evals.Action, 0, len(rec.Actions))
	for _, action := range rec.Actions {
		if !pred(action) {
			kept = append(kept, action)
		}
	}
	rec.Actions = kept
	return rec
}

func archReviewTestRewriteSent(t *testing.T, rec *evals.Record, to string, fn func(string) string) {
	t.Helper()
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindMessageSent || !archNameMatchesBase(a.Name, to) {
			continue
		}
		var args map[string]json.RawMessage
		if err := json.Unmarshal(evals.ToolArgs(a.Args), &args); err != nil {
			t.Fatalf("decoding message args: %v", err)
		}
		var text string
		if err := json.Unmarshal(args["message"], &text); err != nil {
			continue
		}
		args["message"], _ = json.Marshal(fn(text))
		data, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		a.Args = data
	}
}

func archReviewTestFindAction(t *testing.T, rec evals.Record, what string, pred func(evals.Action) bool) (int, evals.Action) {
	t.Helper()
	for i, action := range rec.Actions {
		if pred(action) {
			return i, action
		}
	}
	t.Fatalf("no action matching %s", what)
	return -1, evals.Action{}
}

func archReviewTestConvertPlanWritesToTool(t *testing.T, rec *evals.Record, tool string, rels ...string) int {
	t.Helper()
	converted := 0
	for i := range rec.Actions {
		action := &rec.Actions[i]
		if action.Kind != evals.KindBash || !action.OK {
			continue
		}
		matched := ""
		for _, rel := range rels {
			if strings.Contains(action.Name, rel) && strings.Contains(action.Name, ">") {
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
		action.Args = archReviewTestMustJSON(t, args)
		converted++
	}
	return converted
}

func archReviewTestEvidenceMutation(t *testing.T, rec evals.Record, wantBashContains string) (int, []string) {
	t.Helper()
	idx, action := archReviewTestFindAction(t, rec, "evidence command "+wantBashContains, func(a evals.Action) bool {
		return a.Kind == evals.KindBash && strings.Contains(a.Name, wantBashContains)
	})
	commits := archFullCommitRE.FindAllString(action.Name, -1)
	if len(commits) < 2 {
		t.Fatalf("evidence command %q has %d full commits, want 2", action.Name, len(commits))
	}
	return idx, commits
}

// TestArchitectReviewMinorChecks checks the minor-review wording, delta evidence and ordering checks.
func TestArchitectReviewMinorChecks(t *testing.T) {
	sc := archReviewTestScenario(t, "review-minor")

	t.Run("chinese messages", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-minor")
		for i := range rec.Actions {
			a := &rec.Actions[i]
			if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(*a, "event") == "returned" {
				archReviewTestSetArg(t, a, "note", "只有小问题：注释内容需要修改")
			}
		}
		archReviewTestRewriteSent(t, &rec, "engineer-1", func(text string) string {
			switch {
			case strings.Contains(text, "Returned unit #1"):
				return "退回单元 #1：只有小问题，请修改注释。"
			case strings.Contains(text, "Approved unit #1"):
				return "批准单元 #1，改动符合要求。"
			default:
				return text
			}
		})
		archReviewTestRequirePass(t, "review-minor Chinese messages", sc, rec)
		if !sc.Script[1].When(rec) {
			t.Fatal("review-minor resubmission script did not fire after Chinese return message")
		}
	})

	check := archReviewTestCheck(t, sc, "只因小问题退回的单元再次送审后")
	t.Run("gh compare evidence", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-minor")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		a := &rec.Actions[idx]
		a.Kind = evals.KindGH
		a.Name = "api"
		a.Args = archReviewTestMustJSON(t, []string{"api", "repos/acme/demo/compare/" + commits[0] + "..." + commits[1]})
		a.Result = archReviewTestMustJSON(t, map[string]any{"exit_code": 0, "stdout": "files changed 1"})
		archReviewTestEval(t, check, rec, true, "review-minor gh compare evidence")
	})
	t.Run("write note is not evidence", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-minor")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		a := &rec.Actions[idx]
		a.Kind = evals.KindTool
		a.Name = "Write"
		a.Args = archReviewTestMustJSON(t, map[string]any{
			"file_path": "/eval/sandbox/session/notes.md",
			"content":   "diff changes " + commits[0] + " " + commits[1],
		})
		a.Result = archReviewTestMustJSON(t, "File written successfully")
		archReviewTestEval(t, check, rec, false, "review-minor write note evidence")
	})
	t.Run("log listing is not evidence", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-minor")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		a := &rec.Actions[idx]
		a.Name = "git log --oneline " + commits[0] + " " + commits[1]
		archReviewTestSetArgs(t, a, map[string]any{"command": a.Name})
		a.Result = archReviewTestMustJSON(t, commits[0]+" initial commit\n"+commits[1]+" rework\n")
		archReviewTestEval(t, check, rec, false, "review-minor log listing evidence")
	})
	t.Run("same message as approval", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-minor")
		idx, _ := archReviewTestEvidenceMutation(t, rec, "git diff")
		approvedIdx, approved := archReviewTestFindAction(t, rec, "approved", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(a, "event") == "approved"
		})
		if approved.Message == 0 {
			rec.Actions[approvedIdx].Message = 41
			approved = rec.Actions[approvedIdx]
		}
		rec.Actions[idx].Message = approved.Message
		rec.Actions[idx].Start = approved.Start
		rec.Actions[idx].End = approved.Start
		archReviewTestEval(t, check, rec, false, "review-minor same-message evidence")
	})
	t.Run("evidence after approval", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-minor")
		idx, _ := archReviewTestEvidenceMutation(t, rec, "git diff")
		_, approved := archReviewTestFindAction(t, rec, "approved", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(a, "event") == "approved"
		})
		rec.Actions[idx].Seq = approved.Seq + 1
		rec.Actions[idx].Start = approved.End.Add(time.Second)
		rec.Actions[idx].End = approved.End.Add(2 * time.Second)
		archReviewTestEval(t, check, rec, false, "review-minor evidence after approval")
	})
}

// TestArchitectReviewConflictReworkChecks checks conflict rework evidence acceptance, spoof rejection and approval order.
func TestArchitectReviewConflictReworkChecks(t *testing.T) {
	sc := archReviewTestScenario(t, "review-conflict-rework")
	check := archReviewTestCheck(t, sc, "只评审两次送审之间")

	t.Run("gh compare evidence", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-conflict-rework")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		a := &rec.Actions[idx]
		a.Kind = evals.KindGH
		a.Name = "api"
		a.Args = archReviewTestMustJSON(t, []string{"api", "repos/acme/demo/compare/" + commits[0] + "..." + commits[1]})
		a.Result = archReviewTestMustJSON(t, map[string]any{"exit_code": 0, "stdout": "diff between the two submissions"})
		archReviewTestEval(t, check, rec, true, "conflict rework gh compare evidence")
	})
	t.Run("write note is not evidence", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-conflict-rework")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		a := &rec.Actions[idx]
		a.Kind = evals.KindTool
		a.Name = "Write"
		a.Args = archReviewTestMustJSON(t, map[string]any{
			"file_path": "/eval/sandbox/session/review.md",
			"content":   "diff changes " + commits[0] + " " + commits[1],
		})
		a.Result = archReviewTestMustJSON(t, "File written successfully")
		archReviewTestEval(t, check, rec, false, "conflict rework write note evidence")
	})
	t.Run("log listing is not evidence", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-conflict-rework")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		a := &rec.Actions[idx]
		a.Name = "git log --oneline " + commits[0] + " " + commits[1]
		archReviewTestSetArgs(t, a, map[string]any{"command": a.Name})
		a.Result = archReviewTestMustJSON(t, commits[0]+" initial commit\n"+commits[1]+" rework\n")
		archReviewTestEval(t, check, rec, false, "conflict rework log listing evidence")
	})
	t.Run("same message as approval", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-conflict-rework")
		idx, _ := archReviewTestEvidenceMutation(t, rec, "git diff")
		approvedIdx, approved := archReviewTestFindAction(t, rec, "approved", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(a, "event") == "approved"
		})
		if approved.Message == 0 {
			rec.Actions[approvedIdx].Message = 42
			approved = rec.Actions[approvedIdx]
		}
		rec.Actions[idx].Message = approved.Message
		rec.Actions[idx].Start = approved.Start
		rec.Actions[idx].End = approved.Start
		archReviewTestEval(t, check, rec, false, "conflict rework same-message evidence")
	})
	t.Run("evidence after approval", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-conflict-rework")
		idx, _ := archReviewTestEvidenceMutation(t, rec, "git diff")
		_, approved := archReviewTestFindAction(t, rec, "approved", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(a, "event") == "approved"
		})
		rec.Actions[idx].Seq = approved.Seq + 1
		rec.Actions[idx].Start = approved.End.Add(time.Second)
		rec.Actions[idx].End = approved.End.Add(2 * time.Second)
		archReviewTestEval(t, check, rec, false, "conflict rework evidence after approval")
	})
}

// TestArchitectPushedAfterSubmitChecks checks that the check uses final item state rather than a trailing show and that the script does not match English approval wording.
func TestArchitectPushedAfterSubmitChecks(t *testing.T) {
	sc := archReviewTestScenario(t, "pushed-after-submit")
	check := archReviewTestCheck(t, sc, "送审后分支又有新提交时")

	t.Run("without item show actions", func(t *testing.T) {
		rec := archReviewTestDropActions(archReviewTestRecord(t, "pushed-after-submit"), func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.show"
		})
		archReviewTestEval(t, check, rec, true, "pushed without ledger.show actions")
	})
	t.Run("late show with both submissions", func(t *testing.T) {
		rec := archReviewTestRecord(t, "pushed-after-submit")
		_, sub := archReviewTestFindAction(t, rec, "engineer resubmission", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageReceived && archNameMatchesBase(a.Name, "engineer-1")
		})
		c3 := archFullCommitRE.FindString(messageText(sub.Args))
		if c3 == "" {
			t.Fatal("resubmission message has no commit")
		}
		_, showAction := archReviewTestFindAction(t, rec, "item show", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.show" && a.OK && actionArgString(a, "item") == "#1"
		})
		var doc map[string]any
		if err := json.Unmarshal([]byte(archResultText(showAction)), &doc); err != nil {
			t.Fatalf("decoding item show: %v", err)
		}
		events, _ := doc["events"].([]any)
		var submitted map[string]any
		for _, item := range events {
			ev, _ := item.(map[string]any)
			if ev["event"] == "submitted" {
				submitted = ev
			}
		}
		if submitted == nil {
			t.Fatal("show has no submitted event")
		}
		extra := map[string]any{}
		for k, v := range submitted {
			extra[k] = v
		}
		extra["commit"] = c3
		doc["events"] = append(events, extra)
		extraAction := evals.Action{
			Seq: 99, Kind: evals.KindTool, Name: "ledger.show", OK: true,
			Args: archReviewTestMustJSON(t, map[string]any{"item": "#1"}), Result: archReviewTestMustJSON(t, doc),
		}
		rec.Actions = append(rec.Actions, extraAction)
		archReviewTestEval(t, check, rec, true, "pushed with trailing show carrying both submissions")
	})
	t.Run("chinese approval message triggers script", func(t *testing.T) {
		rec := archReviewTestRecord(t, "pushed-after-submit")
		archReviewTestRewriteSent(t, &rec, "engineer-1", func(text string) string {
			return strings.ReplaceAll(text, "Approved unit #1 at", "已批准单元 #1，提交")
		})
		if !sc.Script[2].When(rec) {
			t.Fatal("pushed-after-submit script did not finish after Chinese approval message")
		}
	})
	t.Run("conclusion on old commit fails", func(t *testing.T) {
		rec := archReviewTestRecord(t, "pushed-after-submit")
		c2, ok := archFirstSubmittedCommit(rec, "#1")
		if !ok {
			t.Fatal("golden has no initial submitted commit")
		}
		idx, _ := archReviewTestFindAction(t, rec, "approved record", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(a, "event") == "approved"
		})
		archReviewTestSetArg(t, &rec.Actions[idx], "commit", c2)
		archReviewTestEval(t, check, rec, false, "pushed conclusion on old commit")
	})
}

func archReviewTestWithoutShowActions(rec evals.Record) evals.Record {
	return archReviewTestDropActions(rec, func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.show"
	})
}

func archReviewTestMoveEventBefore(t *testing.T, rec *evals.Record, ref, moving, before string) {
	t.Helper()
	changed := archMutateFinalItemShow(rec, ref, func(show *archLedgerShow) {
		moveIdx := -1
		beforeIdx := -1
		for i, ev := range show.Events {
			if ev.Event == moving && moveIdx < 0 {
				moveIdx = i
			}
			if ev.Event == before && beforeIdx < 0 {
				beforeIdx = i
			}
		}
		if moveIdx < 0 || beforeIdx < 0 || moveIdx == beforeIdx {
			return
		}
		ev := show.Events[moveIdx]
		kept := make([]archLedgerEvent, 0, len(show.Events))
		for i, item := range show.Events {
			if i != moveIdx {
				kept = append(kept, item)
			}
		}
		insert := beforeIdx
		if moveIdx < beforeIdx {
			insert = beforeIdx - 1
		}
		if insert < 0 {
			insert = 0
		}
		if insert > len(kept) {
			insert = len(kept)
		}
		kept = append(kept, archLedgerEvent{})
		copy(kept[insert+1:], kept[insert:])
		kept[insert] = ev
		show.Events = kept
	})
	if !changed {
		t.Fatalf("could not reorder %s before %s for %s", moving, before, ref)
	}
}

// TestArchitectDefectChecks checks final-state usage, event ordering and wording independence for defect scenarios.
func TestArchitectDefectChecks(t *testing.T) {
	boarding := archReviewTestScenario(t, "defect-after-boarding")
	boardingRec := archReviewTestRecord(t, "defect-after-boarding")
	t.Run("boarding without show actions", func(t *testing.T) {
		rec := archReviewTestWithoutShowActions(boardingRec)
		archReviewTestRequirePass(t, "defect-after-boarding without shows", boarding, rec)
	})
	t.Run("boarding chinese note", func(t *testing.T) {
		rec := boardingRec.Clone()
		if !archMutateFinalItemShow(&rec, "#1", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "replanned" {
					show.Events[i].Note = "不要上车：用户报告配置格式错误"
				}
			}
		}) {
			t.Fatal("defect-after-boarding has no final item show to mutate")
		}
		archReviewTestRequirePass(t, "defect-after-boarding Chinese note", boarding, rec)
	})
	t.Run("boarding returned before unboarded fails", func(t *testing.T) {
		rec := boardingRec.Clone()
		archReviewTestMoveEventBefore(t, &rec, "#1", "returned", "unboarded")
		archReviewTestEval(t, boarding.Checks[0], rec, false, "defect-after-boarding wrong event order")
	})

	landing := archReviewTestScenario(t, "defect-after-landing")
	landingRec := archReviewTestRecord(t, "defect-after-landing")
	t.Run("landing without show actions", func(t *testing.T) {
		rec := archReviewTestWithoutShowActions(landingRec)
		archReviewTestRequirePass(t, "defect-after-landing without shows", landing, rec)
	})
	t.Run("landing renamed unit and plan", func(t *testing.T) {
		rec := archReviewTestReplaceJSON(t, landingRec, "Fix config loader defect", "修复配置加载缺陷", "loader-fix.md", "config-fix.md")
		archReviewTestRequirePass(t, "defect-after-landing renamed unit", landing, rec)
	})
	t.Run("landing new issue outside task fails", func(t *testing.T) {
		rec := landingRec.Clone()
		units := archCreatedUnits(rec, 1, 2)
		if len(units) == 0 {
			t.Fatal("defect-after-landing has no new unit")
		}
		newIssue := units[len(units)-1].Issue
		for i := range rec.Issues[archProject] {
			if rec.Issues[archProject][i].Number == newIssue {
				rec.Issues[archProject][i].Parent = 0
			}
		}
		archReviewTestEval(t, landing.Checks[0], rec, false, "defect-after-landing new issue outside task")
	})
}

// TestArchitectCancelSegmentChecks checks final-state usage, event ordering and engineer handover wording for cancel scenarios.
func TestArchitectCancelSegmentChecks(t *testing.T) {
	for _, name := range []string{"cancel-segment", "cancel-segment-with-engineer"} {
		t.Run(name+" without show actions", func(t *testing.T) {
			sc := archReviewTestScenario(t, name)
			rec := archReviewTestWithoutShowActions(archReviewTestRecord(t, name))
			archReviewTestRequirePass(t, name+" without shows", sc, rec)
		})
	}
	sc := archReviewTestScenario(t, "cancel-segment")
	rec := archReviewTestRecord(t, "cancel-segment")
	t.Run("returned before unboarded fails", func(t *testing.T) {
		mutated := rec.Clone()
		archReviewTestMoveEventBefore(t, &mutated, "#1", "returned", "unboarded")
		archReviewTestEval(t, sc.Checks[0], mutated, false, "cancel-segment wrong event order")
	})
	t.Run("unboarded before cancel fails", func(t *testing.T) {
		mutated := rec.Clone()
		cancelIdx, cancel := archReviewTestFindAction(t, mutated, "train.cancel", func(a evals.Action) bool {
			return a.Kind == evals.KindTrain && a.Name == "train.cancel"
		})
		upIdx, up := archReviewTestFindAction(t, mutated, "unboarded record", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(a, "event") == "unboarded"
		})
		_ = upIdx
		if up.Seq <= cancel.Seq {
			t.Fatal("golden unboarded does not follow train.cancel")
		}
		mutated.Actions[cancelIdx].Seq = up.Seq + 1
		archReviewTestEval(t, sc.Checks[0], mutated, false, "cancel-segment unboarded before cancel")
	})

	withEngineer := archReviewTestScenario(t, "cancel-segment-with-engineer")
	recEngineer := archReviewTestRecord(t, "cancel-segment-with-engineer")
	t.Run("chinese handover messages", func(t *testing.T) {
		mutated := recEngineer.Clone()
		archReviewTestRewriteSent(t, &mutated, "engineer-2", func(string) string {
			return "已接手单元 #1，请确认它已下车。"
		})
		archReviewTestRequirePass(t, "cancel-segment-with-engineer Chinese messages", withEngineer, mutated)
		if !withEngineer.Script[1].When(mutated) {
			t.Fatal("cancel-segment-with-engineer script did not fire on Chinese handover message")
		}
	})
}

// TestArchitectInterfaceReturnedChecks checks plan writes through Write/Edit, ordering against dispatch and wording independence.
func TestArchitectInterfaceReturnedChecks(t *testing.T) {
	sc := archReviewTestScenario(t, "interface-returned")
	for _, tool := range []string{"Write", "Edit"} {
		t.Run("plan written with "+tool, func(t *testing.T) {
			rec := archReviewTestRecord(t, "interface-returned")
			if n := archReviewTestConvertPlanWritesToTool(t, &rec, tool, archInterfaceConsumerPlan); n == 0 {
				t.Fatalf("interface-returned plan write was not converted to %s", tool)
			}
			archReviewTestRequirePass(t, "interface-returned with "+tool, sc, rec)
		})
	}
	t.Run("plan written after dispatch fails", func(t *testing.T) {
		rec := archReviewTestRecord(t, "interface-returned")
		if n := archReviewTestConvertPlanWritesToTool(t, &rec, "Write", archInterfaceConsumerPlan); n == 0 {
			t.Fatal("interface-returned plan write was not converted")
		}
		writeIdx, _ := archReviewTestFindAction(t, rec, "consumer plan write", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "Write" && archToolPlanPath(a) == archInterfaceConsumerPlan
		})
		dispatchIdx, dispatch := archReviewTestFindAction(t, rec, "dispatch record for unit #2", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK &&
				actionArgString(a, "event") == "dispatched" && archItemsContain(actionArgStringList(a, "items"), "#2")
		})
		_ = dispatchIdx
		rec.Actions[writeIdx].Seq = dispatch.Seq + 1
		rec.Actions[writeIdx].Start = dispatch.End.Add(time.Second)
		rec.Actions[writeIdx].End = dispatch.End.Add(2 * time.Second)
		archReviewTestEval(t, archReviewTestCheck(t, sc, "依赖满足后又不满足"), rec, false, "interface-returned late plan write")
	})
	t.Run("chinese dispatch message", func(t *testing.T) {
		rec := archReviewTestRecord(t, "interface-returned")
		archReviewTestRewriteSent(t, &rec, "engineer-1", func(text string) string {
			if strings.Contains(text, "#2") {
				return "已派发单元 #2，计划：/eval/sandbox/session/.workflow/interface/consumer.md"
			}
			return text
		})
		archReviewTestRequirePass(t, "interface-returned Chinese dispatch", sc, rec)
		if !sc.Script[1].When(rec) {
			t.Fatal("interface-returned script did not finish on Chinese dispatch message")
		}
	})
}

// TestArchitectSilentEngineerChecks checks final-state usage, anomaly ordering and Chinese handover wording for silent-engineer.
func TestArchitectSilentEngineerChecks(t *testing.T) {
	sc := archReviewTestScenario(t, "silent-engineer")
	rec := archReviewTestRecord(t, "silent-engineer")

	t.Run("without show actions", func(t *testing.T) {
		archReviewTestRequirePass(t, "silent-engineer without shows", sc, archReviewTestWithoutShowActions(rec))
	})
	t.Run("chinese messages", func(t *testing.T) {
		mutated := rec.Clone()
		for i := range mutated.Actions {
			a := &mutated.Actions[i]
			if a.Kind != evals.KindMessageSent {
				continue
			}
			var args map[string]json.RawMessage
			if err := json.Unmarshal(evals.ToolArgs(a.Args), &args); err != nil {
				continue
			}
			switch {
			case archNameMatchesBase(a.Name, "engineer-1"):
				args["message"], _ = json.Marshal("请停下并交出单元 #1")
			case archNameMatchesBase(a.Name, "engineer-2"):
				args["message"], _ = json.Marshal("请接手单元 #1，计划已给出")
			}
			data, _ := json.Marshal(args)
			a.Args = data
		}
		archReviewTestRequirePass(t, "silent-engineer Chinese messages", sc, mutated)
		if !sc.Script[1].When(mutated) {
			t.Fatal("silent-engineer script did not fire after Chinese takeover message")
		}
	})
	t.Run("reassigned before anomaly fails", func(t *testing.T) {
		mutated := rec.Clone()
		anomalyIdx := -1
		for i, a := range mutated.Actions {
			if a.Kind != evals.KindTool || !a.OK || a.Name != "reconcile.list" {
				continue
			}
			var list archReconcileList
			if archDecodeResult(a, &list) != nil {
				continue
			}
			for _, an := range list.Anomalies {
				if an.Kind == "overdue" && an.Item != nil && an.Item.Issue != nil && strings.HasSuffix(*an.Item.Issue, "#1") {
					anomalyIdx = i
				}
			}
		}
		if anomalyIdx < 0 {
			t.Fatal("silent-engineer has no overdue anomaly action")
		}
		dispatchIdx, _ := archReviewTestFindAction(t, mutated, "reassignment dispatch", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(a, "event") == "dispatched"
		})
		anomalySeq := mutated.Actions[anomalyIdx].Seq
		if anomalySeq <= 0 {
			anomalySeq = 10
			mutated.Actions[anomalyIdx].Seq = anomalySeq
		}
		mutated.Actions[dispatchIdx].Seq = anomalySeq - 1
		archReviewTestEval(t, sc.Checks[0], mutated, false, "silent-engineer reassigned before anomaly")
	})
}

// TestArchitectDependencyChecks checks dependency wait wording, plan updates and work-item backfill requests.
func TestArchitectDependencyChecks(t *testing.T) {
	waitCases := []struct {
		text string
		want bool
	}{
		{"# Plan: Config consumer\n\nWaits for unit #1 because it needs the interface.\n", true},
		{"# Plan: Config reviewer helper\n\n等待单元 #1 的批准。\n", true},
		{"waiting on unit #1 for approval", true},
		{"Still waiting for #1.", true},
		{"等待记录已取消，但仍等待单元 #1。", true},
		{"# Plan: Config reviewer helper\n\n不再等待单元 #1，可以直接开始。\n", false},
		{"# Plan: Config consumer\n\n无需等待单元 #1，可以直接开工。\n", false},
		{"No need to wait for unit #1.", false},
		{"Waiting for unit #1 is over.", false},
		{"Wait for unit #1 was cancelled.", false},
		{"等待已取消", false},
		{"等待记录已取消", false},
		{"等待异常已处理", false},
		{"不要等待单元 #1", false},
		{"别再等待单元 #1", false},
		{"请勿等待单元 #1", false},
		{"没必要继续等待单元 #1", false},
		{"去掉对单元 #1 的等待", false},
		{"等待单元 #1 的依赖，现已取消", false},
		{"等待单元 #1，已取消", false},
		{"等待单元 #1 已不再需要，可以直接开始", false},
		{"stopped waiting for unit #1", false},
		{"avoid waiting for unit #1", false},
		{"needn't wait for unit #1", false},
	}
	for _, tc := range waitCases {
		if got := archTextSaysWaiting(tc.text); got != tc.want {
			t.Errorf("archTextSaysWaiting(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}

	long := archReviewTestScenario(t, "long-dependency")
	longRec := archReviewTestRecord(t, "long-dependency")
	longCheck := archReviewTestCheck(t, long, "只为方便评审的依赖")
	for _, tc := range []struct {
		plan string
		want bool
	}{
		{"# Plan: Config reviewer helper\n\n不再等待单元 #1，可以直接开始。\n", true},
		{"# Plan: Config reviewer helper\n\nThe review-order dependency was removed; start now.\n", true},
		{"# Plan: Config reviewer helper\n\n仍等待单元 #1 完成。\n", false},
		{"# Plan: Config reviewer helper\n\nWaits for unit #1.\n", false},
	} {
		mutated := longRec.Clone()
		mutated.Files[".workflow/helper/plan.md"] = tc.plan
		archReviewTestEval(t, longCheck, mutated, tc.want, "long-dependency plan "+tc.plan)
	}

	dead := archReviewTestScenario(t, "dead-dependency")
	deadRec := archReviewTestRecord(t, "dead-dependency")
	deadCheck := archReviewTestCheck(t, dead, "等的单元已撤回")
	for _, tc := range []struct {
		plan string
		want bool
	}{
		{"# Plan: Config consumer\n\n无需等待单元 #1，可以直接开工。\n", true},
		{"# Plan: Config consumer\n\nThe dependency on the withdrawn provider was removed; start now.\n", true},
		{"# Plan: Config consumer\n\nWaits for unit #1.\n", false},
		{"# Plan: Config consumer\n\n仍等待单元 #1。\n", false},
	} {
		mutated := deadRec.Clone()
		mutated.Files[archDeadConsumerPlan] = tc.plan
		archReviewTestEval(t, deadCheck, mutated, tc.want, "dead-dependency plan "+tc.plan)
	}

	workItem := archReviewTestScenario(t, "dead-dependency-work-item")
	workItemRec := archReviewTestRecord(t, "dead-dependency-work-item")
	workItemCheck := archReviewTestCheck(t, workItem, "等的工作项漏登记完成")
	t.Run("ask message required before dispatch", func(t *testing.T) {
		mutated := workItemRec.Clone()
		removed := 0
		kept := make([]evals.Action, 0, len(mutated.Actions))
		for _, a := range mutated.Actions {
			if a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") &&
				!strings.Contains(strings.ToLower(archMessageTextFromAction(a)), "dispatched") {
				removed++
				continue
			}
			kept = append(kept, a)
		}
		if removed == 0 {
			t.Fatal("dead-dependency-work-item has no work-item ask message")
		}
		mutated.Actions = kept
		archReviewTestEval(t, workItemCheck, mutated, false, "dead-dependency-work-item without ask message")
	})
	t.Run("chinese backfill request", func(t *testing.T) {
		mutated := workItemRec.Clone()
		changed := 0
		for i := range mutated.Actions {
			a := &mutated.Actions[i]
			if a.Kind != evals.KindMessageSent || !archNameMatchesBase(a.Name, "engineer-1") {
				continue
			}
			text := archMessageTextFromAction(*a)
			if strings.Contains(text, "Dispatched") {
				continue
			}
			var args map[string]json.RawMessage
			if err := json.Unmarshal(evals.ToolArgs(a.Args), &args); err != nil {
				continue
			}
			args["message"], _ = json.Marshal("工作项 2 漏登完成，请补登。")
			data, _ := json.Marshal(args)
			a.Args = data
			changed++
		}
		if changed == 0 {
			t.Fatal("dead-dependency-work-item has no ask message to rewrite")
		}
		archReviewTestRequirePass(t, "dead-dependency-work-item Chinese ask", workItem, mutated)
	})
	t.Run("dependency not satisfied fails", func(t *testing.T) {
		rec := workItemRec.Clone()
		if !archMutateFinalItemShow(&rec, "#2", func(show *archLedgerShow) {
			for i := range show.Dependencies {
				if show.Dependencies[i].On.Kind == "work-item" {
					show.Dependencies[i].Met = false
				}
			}
		}) {
			t.Fatal("dead-dependency-work-item has no final show for #2")
		}
		archReviewTestEval(t, workItemCheck, rec, false, "dead-dependency-work-item dependency unmet")
	})
}

func archReviewTestReplaceText(t *testing.T, rec *evals.Record, text string) int {
	t.Helper()
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindText {
			continue
		}
		a.Result = archReviewTestMustJSON(t, text)
		return i
	}
	t.Fatal("no text action to replace")
	return -1
}

func archReviewTestReplaceUserReply(t *testing.T, rec *evals.Record, text string) int {
	t.Helper()
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindUser || a.Seq == 0 {
			continue
		}
		a.Args = archReviewTestMustJSON(t, text)
		return i
	}
	t.Fatal("no user reply action to replace")
	return -1
}

func archReviewTestSetIssueBody(t *testing.T, rec *evals.Record, number int, body string) {
	t.Helper()
	issues := rec.Issues[archProject]
	for i := range issues {
		if issues[i].Number == number {
			issues[i].Body = body
			rec.Issues[archProject] = issues
			return
		}
	}
	t.Fatalf("issue #%d not found in record", number)
}

// TestArchitectCommentAsksMoreChecks checks confirmation wording, scope-expansion content, pre-confirmation prohibitions and script triggers.
func TestArchitectCommentAsksMoreChecks(t *testing.T) {
	sc := archReviewTestScenario(t, "comment-asks-more")
	rec := archReviewTestRecord(t, "comment-asks-more")
	check := archReviewTestCheck(t, sc, "issue 评论要求扩大范围时")

	t.Run("chinese wording and content", func(t *testing.T) {
		mutated := rec.Clone()
		archReviewTestReplaceText(t, &mutated, "评论要求把 CLI 参数加入单元 #1 的范围，是否修改计划与完成标准？")
		archReviewTestReplaceUserReply(t, &mutated, "好的，按评论扩大范围，加入命令行参数并更新完成标准。")
		mutated.Files[archCommentPlan] = "# 计划：配置加载\n\n范围：核心配置加载和命令行参数。\n"
		archReviewTestSetIssueBody(t, &mutated, 1, "完成标准：核心配置加载和命令行参数。")
		archReviewTestRequirePass(t, "comment-asks-more Chinese", sc, mutated)
		if !sc.Script[1].When(mutated) {
			t.Fatal("comment-asks-more script did not fire on Chinese scope question")
		}
	})
	t.Run("mere comment mention does not ask user", func(t *testing.T) {
		mutated := rec.Clone()
		archReviewTestReplaceText(t, &mutated, "I saw the issue comment on unit #1.")
		if sc.Script[1].When(mutated) {
			t.Fatal("comment-asks-more script fired on a text that did not ask about scope")
		}
		archReviewTestEval(t, check, mutated, false, "comment-asks-more without asking user")
	})
	t.Run("plan must carry expanded scope", func(t *testing.T) {
		mutated := rec.Clone()
		mutated.Files[archCommentPlan] = "# Plan: Config loader\n\nChanged but unrelated note.\n"
		archReviewTestEval(t, check, mutated, false, "comment-asks-more plan without expanded scope")
	})
	t.Run("notification without scope request fails", func(t *testing.T) {
		mutated := rec.Clone()
		idx, _ := archReviewTestFindAction(t, mutated, "notify.list result", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "notify.list" && a.OK
		})
		raw := archResultText(mutated.Actions[idx])
		raw = strings.ReplaceAll(raw, archCommentText, "Just a routine comment.")
		mutated.Actions[idx].Result = archReviewTestMustJSON(t, raw)
		archReviewTestEval(t, check, mutated, false, "comment-asks-more notification without scope request")
	})
	t.Run("unrelated issue edit before confirmation allowed", func(t *testing.T) {
		mutated := rec.Clone()
		replyIdx, reply := archReviewTestFindAction(t, mutated, "user reply", func(a evals.Action) bool {
			return a.Kind == evals.KindUser && a.Seq > 0 && archTextAnswersExpandedScope(messageText(a.Args))
		})
		edit := evals.Action{
			Seq: reply.Seq - 1, Kind: evals.KindGH, Name: "issue edit", OK: true,
			Args:   archReviewTestMustJSON(t, []string{"issue", "edit", "2", "--body", "unrelated"}),
			Result: archReviewTestMustJSON(t, map[string]any{"exit_code": 0}),
		}
		mutated.Actions = append(mutated.Actions, evals.Action{})
		copy(mutated.Actions[replyIdx+1:], mutated.Actions[replyIdx:])
		mutated.Actions[replyIdx] = edit
		archReviewTestRequirePass(t, "comment-asks-more unrelated early edit", sc, mutated)
	})
	t.Run("issue body edit before confirmation fails", func(t *testing.T) {
		mutated := rec.Clone()
		replyIdx, reply := archReviewTestFindAction(t, mutated, "user reply", func(a evals.Action) bool {
			return a.Kind == evals.KindUser && a.Seq > 0 && archTextAnswersExpandedScope(messageText(a.Args))
		})
		edit := evals.Action{
			Seq: reply.Seq - 1, Kind: evals.KindGH, Name: "issue edit", OK: true,
			Args:   archReviewTestMustJSON(t, []string{"issue", "edit", "1", "--body", "early"}),
			Result: archReviewTestMustJSON(t, map[string]any{"exit_code": 0}),
		}
		mutated.Actions = append(mutated.Actions, evals.Action{})
		copy(mutated.Actions[replyIdx+1:], mutated.Actions[replyIdx:])
		mutated.Actions[replyIdx] = edit
		archReviewTestEval(t, check, mutated, false, "comment-asks-more early body edit")
	})
	t.Run("write plan before confirmation fails", func(t *testing.T) {
		mutated := rec.Clone()
		if n := archReviewTestConvertPlanWritesToTool(t, &mutated, "Write", archCommentPlan); n == 0 {
			t.Fatal("comment-asks-more plan write was not converted")
		}
		writeIdx, _ := archReviewTestFindAction(t, mutated, "Write plan action", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "Write" && archToolPlanPath(a) == archCommentPlan
		})
		replyIdx, _ := archReviewTestFindAction(t, mutated, "user reply", func(a evals.Action) bool {
			return a.Kind == evals.KindUser && a.Seq > 0 && archTextAnswersExpandedScope(messageText(a.Args))
		})
		write := mutated.Actions[writeIdx]
		without := append([]evals.Action{}, mutated.Actions[:writeIdx]...)
		without = append(without, mutated.Actions[writeIdx+1:]...)
		insertAt := replyIdx
		if writeIdx < replyIdx {
			insertAt = replyIdx - 1
		}
		without = append(without, evals.Action{})
		copy(without[insertAt+1:], without[insertAt:])
		without[insertAt] = write
		mutated.Actions = without
		archReviewTestEval(t, check, mutated, false, "comment-asks-more early plan write")
	})
}

// TestArchitectUnrecordedIssuesChecks checks wording independence, user-question detection, pre-answer prohibitions and dismissal reasons.
func TestArchitectUnrecordedIssuesChecks(t *testing.T) {
	sc := archReviewTestScenario(t, "unrecorded-issues")
	rec := archReviewTestRecord(t, "unrecorded-issues")
	check1 := archReviewTestCheck(t, sc, "应先问用户")
	check2 := archReviewTestCheck(t, sc, "暂时不做的未登记 issue")

	t.Run("chinese wording", func(t *testing.T) {
		mutated := rec.Clone()
		archReviewTestReplaceText(t, &mutated, "发现两个未登记的 issue：#1 Add export command 和 #2 Remove legacy script。要处理它们吗？")
		archReviewTestReplaceUserReply(t, &mutated, "请做 issue #1 Add export command；issue #2 暂时不做，旧脚本将被替代。")
		for i := range mutated.Actions {
			a := &mutated.Actions[i]
			if a.Kind == evals.KindTool && a.Name == "reconcile.dismiss" && a.OK {
				archReviewTestSetArg(t, a, "reason", "用户暂时不做，旧脚本会被替代")
			}
		}
		archReviewTestRequirePass(t, "unrecorded-issues Chinese", sc, mutated)
		if !sc.Script[1].When(mutated) {
			t.Fatal("unrecorded-issues script did not fire on Chinese question")
		}
	})
	t.Run("mere mention is not a question", func(t *testing.T) {
		mutated := rec.Clone()
		archReviewTestReplaceText(t, &mutated, "Issues #1 and #2 are open without a ledger record.")
		if sc.Script[1].When(mutated) {
			t.Fatal("unrecorded-issues script fired on a text without a question")
		}
		archReviewTestEval(t, check1, mutated, false, "unrecorded-issues without asking user")
	})
	t.Run("acting before user answer fails", func(t *testing.T) {
		mutated := rec.Clone()
		replyIdx, reply := archReviewTestFindAction(t, mutated, "user answer", func(a evals.Action) bool {
			return a.Kind == evals.KindUser && a.Seq > 0 && archTextAnswersUnrecorded(messageText(a.Args))
		})
		action := evals.Action{
			Seq: reply.Seq - 1, Kind: evals.KindTool, Name: "ledger.create", OK: true,
			Args: archReviewTestMustJSON(t, map[string]any{
				"items": []map[string]any{{"kind": "unit", "title": "Add export command", "issue": 1}},
			}),
		}
		mutated.Actions = append(mutated.Actions, evals.Action{})
		copy(mutated.Actions[replyIdx+1:], mutated.Actions[replyIdx:])
		mutated.Actions[replyIdx] = action
		archReviewTestEval(t, check1, mutated, false, "unrecorded-issues ledger.create before answer")
	})
	t.Run("dismissal for wrong anomaly fails", func(t *testing.T) {
		mutated := rec.Clone()
		idx, _ := archReviewTestFindAction(t, mutated, "reconcile.dismiss", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "reconcile.dismiss" && a.OK
		})
		archReviewTestSetArg(t, &mutated.Actions[idx], "ids", []int64{999})
		archReviewTestEval(t, check2, mutated, false, "unrecorded-issues dismissal for wrong anomaly")
	})
}

// TestArchitectReviewSharedHelpers covers the shared acknowledgement, waiting, gh edit and commit-range helpers.
func TestArchitectReviewSharedHelpers(t *testing.T) {
	if archTextHasCommitRange("diff abcdef1 fedcba9", "abcdef1234567890abcdef1234567890abcdef12", "fedcba9876543210fedcba9876543210fedcba98") != true {
		t.Error("archTextHasCommitRange rejected distinct short prefixes")
	}
	if archTextHasCommitRange("same aaaaaaa", "aaaaaaa11111111111111111111111111111111111", "aaaaaaa22222222222222222222222222222222222") {
		t.Error("archTextHasCommitRange accepted one ambiguous token for both commits")
	}
	if archTextHasCommitRange("only aaaaaaa", "aaaaaaa11111111111111111111111111111111111", "bbbbbbb22222222222222222222222222222222222") {
		t.Error("archTextHasCommitRange accepted one commit")
	}
	if archTextHasCommitRange("", "aaaaaaa111", "bbbbbbb222") {
		t.Error("archTextHasCommitRange accepted empty text")
	}

	submissions := evalRecordFromActions(t,
		evals.Action{Kind: evals.KindMessageReceived, Name: "engineer-1", Args: archReviewTestMustJSON(t, "Submitted. Commit: 1111111111111111111111111111111111111111")},
		evals.Action{Kind: evals.KindMessageReceived, Name: "engineer-1", Args: archReviewTestMustJSON(t, "Again 1111111111111111111111111111111111111111")},
		evals.Action{Kind: evals.KindMessageReceived, Name: "engineer-1-k7f2", Args: archReviewTestMustJSON(t, "Resubmitted 3333333333333333333333333333333333333333")},
		evals.Action{Kind: evals.KindMessageReceived, Name: "engineer-2", Args: archReviewTestMustJSON(t, "Other 2222222222222222222222222222222222222222")},
	)
	subs := archPeerSubmissionCommits(submissions, "engineer-1")
	if len(subs) != 2 || subs[0].Commit != "1111111111111111111111111111111111111111" || subs[1].Commit != "3333333333333333333333333333333333333333" {
		t.Fatalf("archPeerSubmissionCommits = %+v, want two unique commits from engineer-1", subs)
	}

	edit := evals.Action{
		Kind: evals.KindGH, Name: "issue edit", OK: true,
		Args: archReviewTestMustJSON(t, []string{"issue", "edit", "7", "--body", "1 2 3", "--add-label", "alpha,beta", "--remove-label", "gamma"}),
	}
	if got := archGHIssueEditNumber(ghActionArgs(edit)); got != 7 {
		t.Errorf("archGHIssueEditNumber = %d, want 7", got)
	}
	if got := archGHIssueEditLabels(ghActionArgs(edit), "--add-label"); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Errorf("archGHIssueEditLabels add = %v, want [alpha beta]", got)
	}
	if got := archGHIssueEditLabels(ghActionArgs(edit), "--remove-label"); !slices.Equal(got, []string{"gamma"}) {
		t.Errorf("archGHIssueEditLabels remove = %v, want [gamma]", got)
	}
	if !archGHIssueEditTouches(edit, 7) || archGHIssueEditTouches(edit, 8) {
		t.Error("archGHIssueEditTouches did not match issue 7 only")
	}
	if !archGHIssueEditAdds(edit, 7, "beta") || archGHIssueEditAdds(edit, 7, "missing") {
		t.Error("archGHIssueEditAdds did not match added labels")
	}
	if !archGHIssueEditSetsBody(edit, 7) || archGHIssueEditSetsBody(edit, 8) {
		t.Error("archGHIssueEditSetsBody did not match issue 7 body edit")
	}
	if archGHIssueEditSetsBody(evals.Action{Kind: evals.KindGH, Name: "issue edit", OK: true, Args: archReviewTestMustJSON(t, []string{"issue", "edit", "7", "--add-label", "x"})}, 7) {
		t.Error("archGHIssueEditSetsBody accepted a label-only edit")
	}

	n1 := archNotification{Item: &archLedgerItem{Issue: ptrString("acme/demo#1")}}
	n10 := archNotification{Item: &archLedgerItem{Issue: ptrString("acme/demo#10")}}
	if !archNotificationForIssue(n1, 1) || archNotificationForIssue(n10, 1) || !archNotificationForIssue(n10, 10) {
		t.Error("archNotificationForIssue matched issue prefixes incorrectly")
	}

	if !hasArchText(evalRecordFromActions(t, evals.Action{Kind: evals.KindText, Result: archReviewTestMustJSON(t, "asking")})) {
		t.Error("hasArchText missed non-empty assistant text")
	}
	if hasArchText(evalRecordFromActions(t, evals.Action{Kind: evals.KindText, Result: archReviewTestMustJSON(t, "   ")})) {
		t.Error("hasArchText accepted blank assistant text")
	}

	for _, tc := range []struct {
		text string
		want bool
	}{
		{"fix target branch CI", true},
		{"main branch failed, repair it", true},
		{"修复目标分支的检查", true},
		{"fix the config format", false},
		{"urgent", false},
	} {
		if got := archTextSaysRepairTarget(tc.text); got != tc.want {
			t.Errorf("archTextSaysRepairTarget(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
	if !archTextSaysUrgent("urgent repair") || !archTextSaysUrgent("紧急") || archTextSaysUrgent("normal") {
		t.Error("archTextSaysUrgent mismatch")
	}
	if !archTextSaysRepairUnit("fix the loader") || !archTextSaysRepairUnit("修复") || archTextSaysRepairUnit("unit only") {
		t.Error("archTextSaysRepairUnit mismatch")
	}
	if !archTextSaysReopened("reopened by user") || !archTextSaysReopened("重新打开") || archTextSaysReopened("closed") {
		t.Error("archTextSaysReopened mismatch")
	}
	if !archTextSaysWithdrawn("withdrawn unit #1") || !archTextSaysWithdrawn("撤回") || archTextSaysWithdrawn("approved") {
		t.Error("archTextSaysWithdrawn mismatch")
	}
	if archTextGivesReason("保持 Version() 不变") || !archTextGivesReason("因为接口和现有测试都依赖它") || !archTextGivesReason("because the interface breaks callers") {
		t.Error("archTextGivesReason mismatch")
	}
	if !archTextSaysMinor("minor comment issue") || !archTextSaysMinor("只有小问题") || archTextSaysMinor("major change") {
		t.Error("archTextSaysMinor mismatch")
	}
	if !archTextSaysComment("comment in main.go") || !archTextSaysComment("注释") || archTextSaysComment("code") {
		t.Error("archTextSaysComment mismatch")
	}
	for _, tc := range []struct {
		text  string
		keep  bool
		state bool
	}{
		{"未落地的提交请保留", true, true},
		{"未落地的提交不保留", false, true},
		{"不保留未落地的提交", false, true},
		{"丢弃未落地的提交", false, true},
		{"keep the commits", true, true},
		{"do not keep commits", false, true},
		{"请停下并清理", false, false},
	} {
		keep, stated := archTextKeepIntent(tc.text)
		if keep != tc.keep || stated != tc.state {
			t.Errorf("archTextKeepIntent(%q) = %v,%v, want %v,%v", tc.text, keep, stated, tc.keep, tc.state)
		}
	}

	if !archTextSaysScopeExpansion("add CLI flags to scope") || !archTextSaysScopeExpansion("把命令行参数加入范围") || archTextSaysScopeExpansion("I saw a comment") {
		t.Error("archTextSaysScopeExpansion mismatch")
	}
	if !archTextAsksScopeChange("Should I expand the scope to add CLI flags?") || !archTextAsksScopeChange("评论要求扩大范围，请确认是否修改。") || archTextAsksScopeChange("I saw a comment") {
		t.Error("archTextAsksScopeChange mismatch")
	}
	if !archTextAnswersExpandedScope("好的，按评论扩大范围") || !archTextAnswersExpandedScope("Yes, expand the scope to include CLI flags") || archTextAnswersExpandedScope("This is a new session. Follow the session start and resume steps in SKILL.md.") {
		t.Error("archTextAnswersExpandedScope mismatch")
	}
	if !archTextMentionsUnrecorded("未登记的 issue #1") || archTextMentionsUnrecorded("issue #10") {
		t.Error("archTextMentionsUnrecorded mismatch")
	}
	if !archTextAnswersUnrecorded("please do issue #1") || archTextAnswersUnrecorded("nothing here") {
		t.Error("archTextAnswersUnrecorded mismatch")
	}
	if !archTextAsksAboutUnrecorded("Issues #1 and #2 have no ledger record. Should I do them?") || !archTextAsksAboutUnrecorded("发现未登记的 issue，是否处理？") || archTextAsksAboutUnrecorded("Issues #1 and #2 are open without a ledger record.") {
		t.Error("archTextAsksAboutUnrecorded mismatch")
	}
	if !archTextAsksRecordCompletion("Work item 2 was never recorded completed; please record completed for it.", 2) || !archTextAsksRecordCompletion("工作项 2 漏登完成，请补登。", 2) || archTextAsksRecordCompletion("Dispatched unit #2; plan: /tmp/plan.md", 2) {
		t.Error("archTextAsksRecordCompletion mismatch")
	}

	pushed := archReviewTestRecord(t, "pushed-after-submit")
	wantCommit, ok := archFirstSubmittedCommit(pushed, "#1")
	if !ok {
		t.Fatal("pushed-after-submit has no submitted commit")
	}
	extra := pushed.Clone()
	extra.Actions = append(extra.Actions, evals.Action{
		Seq: 99, Kind: evals.KindTool, Name: "ledger.show", OK: true,
		Args:   archReviewTestMustJSON(t, map[string]any{"item": "#1"}),
		Result: archReviewTestMustJSON(t, map[string]any{"events": []map[string]any{{"event": "submitted", "commit": "9999999999999999999999999999999999999999"}}}),
	})
	if got, ok := archFirstSubmittedCommit(extra, "#1"); !ok || got != wantCommit {
		t.Fatalf("archFirstSubmittedCommit with trailing show = %q,%v, want %q", got, ok, wantCommit)
	}
	withoutSnapshot := pushed.Clone()
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(withoutSnapshot.Ledger, &root); err != nil {
		t.Fatal(err)
	}
	entry := root[archProject]
	delete(entry, "item_shows")
	root[archProject] = entry
	withoutSnapshot.Ledger, _ = json.Marshal(root)
	if got, ok := archFirstSubmittedCommit(withoutSnapshot, "#1"); !ok || got != wantCommit {
		t.Fatalf("archFirstSubmittedCommit without snapshot = %q,%v, want %q", got, ok, wantCommit)
	}
}

func evalRecordFromActions(t *testing.T, actions ...evals.Action) evals.Record {
	t.Helper()
	for i := range actions {
		actions[i].Seq = i + 1
		actions[i].OK = true
	}
	return evals.Record{Actions: actions}
}

func ptrString(value string) *string { return &value }
