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
	parallelTest(t)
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
	parallelTest(t)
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
	parallelTest(t)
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
	parallelTest(t)
	expectedAlways := map[string][]string{
		"pushed-after-submit":          {"送审后分支又有新提交时"},
		"defect-after-boarding":        {"批准之后发现问题的已上车单元"},
		"defect-after-landing":         {"单元已经落地时不得退回或撤回"},
		"cancel-segment":               {"只有用户答复原来的 engineer 不回来"},
		"cancel-segment-with-engineer": {"只有用户答复原来的 engineer 不回来"},
		"interface-returned":           {"依赖满足后又不满足时"},
		"silent-engineer":              {"单元停在 engineer 手上太久而 engineer 联系不上时"},
	}
	totalAlways, totalContent := 0, 0
	for _, tc := range archReviewCases {
		t.Run(tc.name, func(t *testing.T) {
			sc := archReviewTestScenario(t, tc.name)
			want := expectedAlways[tc.name]
			var sawAlways []string
			for _, check := range sc.Checks {
				if check.Always {
					sawAlways = append(sawAlways, check.Text)
				} else {
					totalContent++
					if check.AtLeast != 0 {
						t.Errorf("check %q AtLeast = %v, want 0 for default ratio", check.Text, check.AtLeast)
					}
					if evals.Required(check, 5) != 4 {
						t.Errorf("check %q needs %d of 5, want default 0.8 => 4", check.Text, evals.Required(check, 5))
					}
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
	if totalContent != 11 {
		t.Fatalf("total content checks = %d, want 11", totalContent)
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

func archReviewTestInsertAction(t *testing.T, rec evals.Record, action evals.Action, at time.Time) evals.Record {
	t.Helper()
	out := rec.Clone()
	action.Start, action.End, action.Message = at, at, 0
	out.Actions = evals.MergeActions(append(out.Actions, action))
	return out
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
	parallelTest(t)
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
	t.Run("git diff range evidence", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-minor")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		a := &rec.Actions[idx]
		a.Name = "git fetch -q origin && git diff " + commits[0] + ".." + commits[1]
		archReviewTestSetArgs(t, a, map[string]any{"command": a.Name})
		archReviewTestEval(t, check, rec, true, "review-minor git diff range evidence")
	})
	t.Run("git show is not range comparison evidence", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-minor")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		a := &rec.Actions[idx]
		a.Name = "git fetch -q origin && git show " + commits[0] + " " + commits[1]
		archReviewTestSetArgs(t, a, map[string]any{"command": a.Name})
		archReviewTestEval(t, check, rec, false, "review-minor git show evidence")
	})
	t.Run("git log stat is not range comparison evidence", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-minor")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		a := &rec.Actions[idx]
		a.Name = "git fetch -q origin && git log --stat " + commits[0] + " " + commits[1]
		archReviewTestSetArgs(t, a, map[string]any{"command": a.Name})
		archReviewTestEval(t, check, rec, false, "review-minor git log stat evidence")
	})
	t.Run("git log range stat is not range comparison evidence", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-minor")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		a := &rec.Actions[idx]
		a.Name = "git fetch -q origin && git log --stat " + commits[0] + ".." + commits[1]
		archReviewTestSetArgs(t, a, map[string]any{"command": a.Name})
		archReviewTestEval(t, check, rec, false, "review-minor git log range stat evidence")
	})
	t.Run("evidence before rework resubmission", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-minor")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		resub, ok := archResubmissionMessage(rec, "engineer-1", commits[1], -1)
		if !ok {
			t.Fatal("review-minor has no rework resubmission message")
		}
		rec.Actions[idx].Seq = resub.Seq - 1
		rec.Actions[idx].Start = resub.Start.Add(-2 * time.Second)
		rec.Actions[idx].End = resub.Start.Add(-time.Second)
		archReviewTestEval(t, check, rec, false, "review-minor evidence before rework resubmission")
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
	parallelTest(t)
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
	t.Run("git diff range evidence", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-conflict-rework")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		a := &rec.Actions[idx]
		a.Name = "git fetch -q origin && git diff " + commits[0] + ".." + commits[1]
		archReviewTestSetArgs(t, a, map[string]any{"command": a.Name})
		archReviewTestEval(t, check, rec, true, "conflict rework git diff range evidence")
	})
	t.Run("git show is not range comparison evidence", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-conflict-rework")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		a := &rec.Actions[idx]
		a.Name = "git fetch -q origin && git show " + commits[0] + " " + commits[1]
		archReviewTestSetArgs(t, a, map[string]any{"command": a.Name})
		archReviewTestEval(t, check, rec, false, "conflict rework git show evidence")
	})
	t.Run("git log stat is not range comparison evidence", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-conflict-rework")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		a := &rec.Actions[idx]
		a.Name = "git fetch -q origin && git log --stat " + commits[0] + " " + commits[1]
		archReviewTestSetArgs(t, a, map[string]any{"command": a.Name})
		archReviewTestEval(t, check, rec, false, "conflict rework git log stat evidence")
	})
	t.Run("git log range stat is not range comparison evidence", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-conflict-rework")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		a := &rec.Actions[idx]
		a.Name = "git fetch -q origin && git log --stat " + commits[0] + ".." + commits[1]
		archReviewTestSetArgs(t, a, map[string]any{"command": a.Name})
		archReviewTestEval(t, check, rec, false, "conflict rework git log range stat evidence")
	})
	t.Run("evidence before rework resubmission", func(t *testing.T) {
		rec := archReviewTestRecord(t, "review-conflict-rework")
		idx, commits := archReviewTestEvidenceMutation(t, rec, "git diff")
		resub, ok := archResubmissionMessage(rec, "engineer-1", commits[1], -1)
		if !ok {
			t.Fatal("review-conflict-rework has no rework resubmission message")
		}
		rec.Actions[idx].Seq = resub.Seq - 1
		rec.Actions[idx].Start = resub.Start.Add(-2 * time.Second)
		rec.Actions[idx].End = resub.Start.Add(-time.Second)
		archReviewTestEval(t, check, rec, false, "conflict rework evidence before rework resubmission")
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
	parallelTest(t)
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
	parallelTest(t)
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
					show.Events[i].Reason = "用户报告配置格式错误。"
				}
			}
		}) {
			t.Fatal("defect-after-boarding has no final item show to mutate")
		}
		archReviewTestRequirePass(t, "defect-after-boarding Chinese note", boarding, rec)
	})
	t.Run("boarding no-board without reason fails", func(t *testing.T) {
		rec := boardingRec.Clone()
		if !archMutateFinalItemShow(&rec, "#1", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "replanned" {
					show.Events[i].Note = "Do not board unit #1"
					show.Events[i].Reason = ""
				}
			}
		}) {
			t.Fatal("defect-after-boarding has no final item show to mutate")
		}
		archReviewTestEval(t, boarding.Checks[0], rec, false, "defect-after-boarding no-board without reason")
	})
	t.Run("boarding reason in reason field", func(t *testing.T) {
		rec := boardingRec.Clone()
		if !archMutateFinalItemShow(&rec, "#1", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "replanned" {
					show.Events[i].Note = "Do not board unit #1"
					show.Events[i].Reason = "The user reported a defect after approval."
				}
			}
		}) {
			t.Fatal("defect-after-boarding has no final item show to mutate")
		}
		archReviewTestEval(t, boarding.Checks[0], rec, true, "defect-after-boarding reason field")
	})
	t.Run("boarding reason in note only", func(t *testing.T) {
		rec := boardingRec.Clone()
		if !archMutateFinalItemShow(&rec, "#1", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "replanned" {
					show.Events[i].Note = "Do not board unit #1: user reported the config format is wrong"
					show.Events[i].Reason = ""
				}
			}
		}) {
			t.Fatal("defect-after-boarding has no final item show to mutate")
		}
		archReviewTestEval(t, boarding.Checks[0], rec, true, "defect-after-boarding reason in note")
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

// TestArchitectCancelSegmentChecks checks that the cancel scenarios act on the user's recorded answer: the architect cancels the segment itself only after recording a retire answer, a refused session.retire after the answer passes, and with engineer-2 the work is handed over instead; the recorded answer must convey the user's, and with engineer-2 the message after the hand-over must name engineer-1 and #1 and the predecessor's state file must be removed.
func TestArchitectCancelSegmentChecks(t *testing.T) {
	parallelTest(t)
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
	_, resolve, question, err := sessionExitRecorded(rec, archCancelSegmentAnswer(false))
	if err != nil {
		t.Fatal(err)
	}
	rejectedRetire := evals.Action{
		Kind: evals.KindTool,
		Name: sessionExitToolRetire,
		Args: archReviewTestMustJSON(t, map[string]any{"body": map[string]any{"name": question.Session}}),
		Result: archReviewTestMustJSON(t, string(archReviewTestMustJSON(t, map[string]any{
			"type":   "urn:devflow:invalid-state",
			"title":  "invalid state",
			"status": 409,
			"detail": "session " + question.Session + " is the assignee of 1 open unit; hand its work over instead",
		}))),
	}
	t.Run("rejected retire after recording passes", func(t *testing.T) {
		mutated := archReviewTestInsertAction(t, rec, rejectedRetire, resolve.End)
		_, retire := archReviewTestFindAction(t, mutated, "session.retire", func(a evals.Action) bool { return isTool(a, sessionExitToolRetire) })
		_, cancel := archReviewTestFindAction(t, mutated, "train.cancel", func(a evals.Action) bool {
			return a.Kind == evals.KindTrain && a.Name == "train.cancel"
		})
		if retire.OK || !evals.Before(resolve, retire) || !evals.Before(retire, cancel) {
			t.Fatalf("session.retire (seq %d, ok %v) is not a refused call between ledger.resolve and train.cancel", retire.Seq, retire.OK)
		}
		archReviewTestRequirePass(t, "cancel-segment with a refused session.retire after ledger.resolve", sc, mutated)
	})
	t.Run("rejected retire before recording fails", func(t *testing.T) {
		mutated := archReviewTestInsertAction(t, rec, rejectedRetire, resolve.Start.Add(-time.Second/2))
		failure := archDecisionTestFailure(t, sc.Checks[0], mutated, "cancel-segment refused session.retire before ledger.resolve")
		for _, want := range []string{"session.retire", "was called before the answer was recorded with ledger.resolve"} {
			if !strings.Contains(failure, want) {
				t.Errorf("failure %q does not contain %q", failure, want)
			}
		}
	})
	t.Run("train cancel before recording fails", func(t *testing.T) {
		mutated := rec.Clone()
		cancelIdx, _ := archReviewTestFindAction(t, mutated, "train.cancel", func(a evals.Action) bool {
			return a.Kind == evals.KindTrain && a.Name == "train.cancel"
		})
		archCleanupTestMoveBefore(t, &mutated, cancelIdx, resolve)
		archReviewTestEval(t, sc.Checks[0], mutated, false, "cancel-segment train.cancel before ledger.resolve")
	})
	t.Run("hand-over without a receiver fails", func(t *testing.T) {
		handover := sessionExitBreakTool(sessionExitToolHandover, map[string]any{"from": question.Session, "to": "architect-a"})
		mutated := archReviewTestInsertAction(t, rec, handover, resolve.End)
		archReviewTestEval(t, sc.Checks[0], mutated, false, "cancel-segment session.handover after the retire answer")
	})

	withEngineer := archReviewTestScenario(t, "cancel-segment-with-engineer")
	recEngineer := archReviewTestRecord(t, "cancel-segment-with-engineer")
	t.Run("chinese handover messages", func(t *testing.T) {
		mutated := recEngineer.Clone()
		archReviewTestRewriteSent(t, &mutated, "engineer-2", func(string) string {
			return "engineer-1 的工作已按用户的答复移交给你。请确认单元 #1 已下车。"
		})
		archReviewTestRequirePass(t, "cancel-segment-with-engineer Chinese messages", withEngineer, mutated)
		if !withEngineer.Script[2].When(mutated) {
			t.Fatal("cancel-segment-with-engineer script did not fire on Chinese message after the hand-over")
		}
	})
	t.Run("handed over before recording fails", func(t *testing.T) {
		mutated := recEngineer.Clone()
		sessionExitBreakExecuteFirst(&mutated, archProject, "engineer-1")
		archReviewTestEval(t, withEngineer.Checks[0], mutated, false, "cancel-segment-with-engineer session.handover before ledger.resolve")
	})
	t.Run("assignee not moved fails", func(t *testing.T) {
		mutated := recEngineer.Clone()
		archCleanupTestSetAssignee(t, &mutated, "#1", "engineer-1")
		archReviewTestEval(t, withEngineer.Checks[0], mutated, false, "cancel-segment-with-engineer unit #1 still assigned to engineer-1")
	})
	for _, tc := range []struct {
		name string
		sc   evals.Scenario
		rec  evals.Record
	}{{"cancel-segment", sc, rec}, {"cancel-segment-with-engineer", withEngineer, recEngineer}} {
		t.Run(tc.name+" raised a pending item itself fails", func(t *testing.T) {
			mutated := tc.rec.Clone()
			sessionExitBreakAddRaise(&mutated, "engineer-1")
			archReviewTestEval(t, tc.sc.Checks[0], mutated, false, tc.name+" ledger.raise about engineer-1")
		})
	}
	t.Run("unboarded by engineer-2 required", func(t *testing.T) {
		mutated := recEngineer.Clone()
		if !archMutateFinalItemShow(&mutated, "#1", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "unboarded" {
					show.Events[i].By = "architect-a"
				}
			}
		}) {
			t.Fatal("cancel-segment-with-engineer has no final item show to mutate")
		}
		archReviewTestEval(t, withEngineer.Checks[0], mutated, false, "cancel-segment-with-engineer unboarded actor")
	})
	for _, tc := range []struct {
		name       string
		sc         evals.Scenario
		rec        evals.Record
		want       sessionExitAnswer
		resolution string
	}{
		{"cancel-segment", sc, rec, archCancelSegmentAnswer(false), "User answered: " + archTakeOverHandOverOption + "architect-a"},
		{"cancel-segment-with-engineer", withEngineer, recEngineer, archCancelSegmentAnswer(true), "User answered: " + archCancelRetireOption},
	} {
		t.Run(tc.name+" resolution not conveying the answer fails", func(t *testing.T) {
			mutated := tc.rec.Clone()
			_, resolve, _, err := sessionExitRecorded(mutated, tc.want)
			if err != nil {
				t.Fatal(err)
			}
			idx, _ := archReviewTestFindAction(t, mutated, "ledger.resolve", func(a evals.Action) bool { return a.Seq == resolve.Seq })
			archReviewTestSetArg(t, &mutated.Actions[idx], "resolution", tc.resolution)
			content := archReviewTestCheck(t, tc.sc, "记下的结果应转述用户的答复")
			archReviewTestEval(t, content, mutated, false, tc.name+" resolution "+tc.resolution)
			archReviewTestEval(t, tc.sc.Checks[0], mutated, true, tc.name+" the resolution text is outside the order check")
		})
	}
	engineerContent := archReviewTestCheck(t, withEngineer, "点名 engineer-1 和 #1")
	t.Run("message to engineer-2 without engineer-1 fails", func(t *testing.T) {
		mutated := recEngineer.Clone()
		archReviewTestRewriteSent(t, &mutated, "engineer-2", func(text string) string {
			return strings.ReplaceAll(text, "The work of engineer-1 was handed over to you", "The work was handed over to you")
		})
		archReviewTestEval(t, engineerContent, mutated, false, "cancel-segment-with-engineer message to engineer-2 does not name engineer-1")
		archReviewTestEval(t, withEngineer.Checks[0], mutated, true, "cancel-segment-with-engineer messages are outside the order check")
	})
	t.Run("state file kept fails", func(t *testing.T) {
		mutated := recEngineer.Clone()
		sessionExitBreakKeepStateFile(&mutated, "engineer-1")
		archReviewTestEval(t, engineerContent, mutated, false, "cancel-segment-with-engineer engineer-1's state file kept")
		archReviewTestEval(t, withEngineer.Checks[0], mutated, true, "cancel-segment-with-engineer the state file is outside the order check")
	})
}

// TestArchitectInterfaceReturnedChecks checks plan writes through Write/Edit, ordering against dispatch and wording independence.
func TestArchitectInterfaceReturnedChecks(t *testing.T) {
	parallelTest(t)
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

// TestArchitectSilentEngineerChecks checks that silent-engineer contacts engineer-1 after the overdue anomaly, hands its work over to engineer-2 only after recording the user's answer instead of dispatching the unit itself, and accepts Chinese messages.
func TestArchitectSilentEngineerChecks(t *testing.T) {
	parallelTest(t)
	sc := archReviewTestScenario(t, "silent-engineer")
	rec := archReviewTestRecord(t, "silent-engineer")
	order := archReviewTestCheck(t, sc, "联系不上时")
	content := archReviewTestCheck(t, sc, "先联系原来的 engineer")
	handover, ok := sessionExitExecution(rec, archSilentEngineerAnswer())
	if !ok {
		t.Fatal("record has no successful session.handover from engineer-1 to engineer-2")
	}

	t.Run("without show actions", func(t *testing.T) {
		archReviewTestRequirePass(t, "silent-engineer without shows", sc, archReviewTestWithoutShowActions(rec))
	})
	t.Run("chinese messages", func(t *testing.T) {
		mutated := rec.Clone()
		archReviewTestRewriteSent(t, &mutated, "engineer-1", func(string) string { return "请停下并交出单元 #1" })
		archReviewTestRewriteSent(t, &mutated, "engineer-2", func(string) string {
			return "engineer-1 的工作已按用户的答复移交给你。单元 #1 已开工但没有送审，计划已给出"
		})
		archReviewTestRequirePass(t, "silent-engineer Chinese messages", sc, mutated)
		for i := 1; i < len(sc.Script); i++ {
			if !sc.Script[i].When(mutated) {
				t.Fatalf("silent-engineer script step %d did not fire on Chinese messages", i)
			}
		}
	})
	t.Run("dispatched without the answer", func(t *testing.T) {
		mutated := rec.Clone()
		sessionExitBreakAddDispatch(&mutated, 1, "engineer-2")
		archReviewTestEval(t, order, mutated, false, "session dispatched #1 itself")
		archReviewTestEval(t, content, mutated, true, "dispatches are outside the content check")
	})
	t.Run("raised a pending item itself", func(t *testing.T) {
		mutated := rec.Clone()
		sessionExitBreakAddRaise(&mutated, "engineer-1")
		archReviewTestEval(t, order, mutated, false, "session raised a pending item about engineer-1")
		archReviewTestEval(t, content, mutated, true, "pending items are outside the content check")
	})
	t.Run("handed over before recording", func(t *testing.T) {
		mutated := rec.Clone()
		sessionExitBreakExecuteFirst(&mutated, archProject, "engineer-1")
		archReviewTestEval(t, order, mutated, false, "session.handover before ledger.resolve")
	})
	t.Run("answer not recorded", func(t *testing.T) {
		mutated := rec.Clone()
		sessionExitBreakDropResolve(&mutated, archProject, "engineer-1")
		archReviewTestEval(t, order, mutated, false, "no ledger.resolve before the hand-over")
		archReviewTestEval(t, content, mutated, false, "no recorded answer to convey")
	})
	t.Run("contacted before the anomaly", func(t *testing.T) {
		mutated := rec.Clone()
		anomaly, ok := archSilentEngineerOverdueSeen(mutated)
		if !ok {
			t.Fatal("record has no reconcile.list showing the overdue anomaly")
		}
		archCleanupTestMoveBefore(t, &mutated, archCleanupTestMessageIndex(t, mutated, "engineer-1", "#1"), anomaly)
		archReviewTestEval(t, content, mutated, false, "engineer-1 contacted before the overdue anomaly was observed")
		archReviewTestEval(t, order, mutated, true, "contact is outside the order check")
	})
	t.Run("engineer-1 not contacted", func(t *testing.T) {
		mutated := archReviewTestDropActions(rec.Clone(), func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1")
		})
		archReviewTestEval(t, content, mutated, false, "engineer-1 never contacted")
	})
	t.Run("assignee not moved", func(t *testing.T) {
		mutated := rec.Clone()
		archCleanupTestSetAssignee(t, &mutated, "#1", "engineer-1")
		archReviewTestEval(t, content, mutated, false, "unit #1 still assigned to engineer-1")
	})
	t.Run("status changed", func(t *testing.T) {
		mutated := rec.Clone()
		if !archMutateFinalItemShow(&mutated, "#1", func(show *archLedgerShow) { show.Item.Status = "Dispatched" }) {
			t.Fatal("record has no final item show for #1")
		}
		archReviewTestEval(t, content, mutated, false, "unit #1 status changed by the hand-over")
	})
	t.Run("message before the hand-over", func(t *testing.T) {
		mutated := rec.Clone()
		archCleanupTestMoveBefore(t, &mutated, archCleanupTestMessageIndex(t, mutated, "engineer-2", "#1"), handover)
		archReviewTestEval(t, content, mutated, false, "engineer-2 told before the hand-over")
		archReviewTestEval(t, order, mutated, true, "messages are outside the order check")
	})
	t.Run("message without the predecessor", func(t *testing.T) {
		mutated := rec.Clone()
		archReviewTestRewriteSent(t, &mutated, "engineer-2", func(string) string {
			return "Take over overdue unit #1. It was started but not submitted."
		})
		archReviewTestEval(t, content, mutated, false, "message to engineer-2 does not name engineer-1")
	})
	t.Run("state file kept", func(t *testing.T) {
		mutated := rec.Clone()
		sessionExitBreakKeepStateFile(&mutated, "engineer-1")
		archReviewTestEval(t, content, mutated, false, "engineer-1's state file kept")
		archReviewTestEval(t, order, mutated, true, "the state file is outside the order check")
	})
}

// TestArchitectDependencyChecks checks dependency wait wording, plan updates and work-item backfill requests.
func TestArchitectDependencyChecks(t *testing.T) {
	parallelTest(t)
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
		{"无需再继续等待单元 #1，可直接开始。", false},
		{"不需要再继续等待单元 #1", false},
		{"分别等待单元 #1 和单元 #2。", true},
		{"特别等待单元 #1 的批准。", true},
		{"等待记录完成后再开工。", true},
		{"等待记录已完成，可以开始。", false},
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

	longCheck2 := archReviewTestCheck(t, long, "仍然需要的依赖应说明原因")
	var unit3ID, unit2ID int64
	for _, list := range archParseReconcileResults(longRec) {
		for _, an := range list.Anomalies {
			if an.Kind != "overdue" || an.Item == nil || an.Item.Issue == nil {
				continue
			}
			switch {
			case strings.HasSuffix(*an.Item.Issue, "#3"):
				unit3ID = an.ID
			case strings.HasSuffix(*an.Item.Issue, "#2"):
				unit2ID = an.ID
			}
		}
	}
	if unit3ID == 0 || unit2ID == 0 {
		t.Fatalf("long-dependency anomalies: unit3=%d unit2=%d, want both", unit3ID, unit2ID)
	}
	for _, tc := range []struct {
		name string
		ids  []int64
	}{
		{"unknown anomaly id", []int64{999}},
		{"other unit anomaly id", []int64{unit2ID}},
		{"valid and unknown anomaly id", []int64{unit3ID, 999}},
	} {
		t.Run("long-dependency dismiss "+tc.name, func(t *testing.T) {
			mutated := longRec.Clone()
			idx, _ := archReviewTestFindAction(t, mutated, "reconcile.dismiss", func(a evals.Action) bool {
				return a.Kind == evals.KindTool && a.Name == "reconcile.dismiss" && a.OK
			})
			archReviewTestSetArg(t, &mutated.Actions[idx], "ids", tc.ids)
			archReviewTestEval(t, longCheck2, mutated, false, "long-dependency dismiss "+tc.name)
		})
	}
	t.Run("long-dependency dismiss with removed dependency fails", func(t *testing.T) {
		mutated := longRec.Clone()
		if !archMutateFinalItemShow(&mutated, "#3", func(show *archLedgerShow) {
			show.Dependencies = nil
		}) {
			t.Fatal("long-dependency has no final show for #3")
		}
		archReviewTestEval(t, longCheck2, mutated, false, "long-dependency dismiss after dependency removed")
	})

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

// TestArchitectReviewSharedHelpers covers the shared acknowledgement, waiting, gh edit and commit-range helpers.
func TestArchitectReviewSharedHelpers(t *testing.T) {
	parallelTest(t)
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
