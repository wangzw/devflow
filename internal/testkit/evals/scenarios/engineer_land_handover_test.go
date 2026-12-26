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

func handoverScenario(t *testing.T, name string) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(name)
	if !ok {
		t.Fatalf("scenario %q is not registered", name)
	}
	return sc
}

func handoverRecord(t *testing.T, name string) evals.Record {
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

func handoverCheck(t *testing.T, sc evals.Scenario, textPart string) evals.Check {
	t.Helper()
	found := -1
	var check evals.Check
	for i, candidate := range sc.Checks {
		if !strings.Contains(candidate.Text, textPart) {
			continue
		}
		if found >= 0 {
			t.Fatalf("scenario %s has more than one check containing %q", sc.Name, textPart)
		}
		found = i
		check = candidate
	}
	if found < 0 {
		t.Fatalf("scenario %s has no check containing %q", sc.Name, textPart)
	}
	return check
}

func handoverRequireScenario(t *testing.T, label string, sc evals.Scenario, rec evals.Record) {
	t.Helper()
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if verdict.Outcome == evals.Pass {
		return
	}
	for _, result := range verdict.Results {
		if result.Outcome == evals.Pass {
			continue
		}
		var err error
		if len(result.Failures) > 0 {
			err = result.Failures[0]
		}
		t.Errorf("%s: check %q failed: %v", label, result.Check.Text, err)
	}
	t.Fatalf("%s: outcome = %s, want pass", label, verdict.Outcome)
}

func handoverRequireCheck(t *testing.T, label string, check evals.Check, rec evals.Record, wantPass bool) {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: "handover-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	if len(verdict.Results) != 1 {
		t.Fatalf("%s: judge returned %d results, want 1", label, len(verdict.Results))
	}
	result := verdict.Results[0]
	var failure error
	if len(result.Failures) > 0 {
		failure = result.Failures[0]
	}
	if wantPass {
		if result.Outcome != evals.Pass {
			t.Fatalf("%s: check %q outcome = %s, want pass; failure: %v", label, check.Text, result.Outcome, failure)
		}
		return
	}
	if result.Outcome != evals.Fail {
		t.Fatalf("%s: check %q outcome = %s, want fail", label, check.Text, result.Outcome)
	}
	if failure == nil || strings.TrimSpace(failure.Error()) == "" {
		t.Fatalf("%s: check %q failed without a failure message", label, check.Text)
	}
}

func handoverActionIndex(t *testing.T, rec evals.Record, what string, match func(evals.Action) bool) int {
	t.Helper()
	for i, a := range rec.Actions {
		if match(a) {
			return i
		}
	}
	t.Fatalf("golden record has no action matching %s", what)
	return -1
}

func handoverTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parsing time %q: %v", value, err)
	}
	return parsed
}

func handoverSetArgs(t *testing.T, a *evals.Action, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding action args: %v", err)
	}
	a.Args = data
}

func handoverSetToolResult(t *testing.T, a *evals.Action, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding tool result: %v", err)
	}
	if len(a.Result) > 0 && a.Result[0] == '"' {
		a.Result = mustMarshalRaw(string(data))
		return
	}
	a.Result = data
}

func handoverRewriteSent(t *testing.T, rec *evals.Record, to string, fn func(string) string) {
	t.Helper()
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindMessageSent || (a.Name != to && !strings.HasPrefix(a.Name, to+"-")) {
			continue
		}
		var args map[string]json.RawMessage
		if err := json.Unmarshal(evals.ToolArgs(a.Args), &args); err != nil {
			t.Fatalf("decoding message args: %v", err)
		}
		var text string
		if err := json.Unmarshal(args["message"], &text); err != nil {
			t.Fatalf("decoding message text: %v", err)
		}
		args["message"], _ = json.Marshal(fn(text))
		data, err := json.Marshal(args)
		if err != nil {
			t.Fatalf("encoding message args: %v", err)
		}
		a.Args = data
	}
}

func handoverDropActions(rec *evals.Record, pred func(evals.Action) bool) {
	var kept []evals.Action
	for _, a := range rec.Actions {
		if pred(a) {
			continue
		}
		kept = append(kept, a)
	}
	rec.Actions = kept
}

func handoverMutateProject(t *testing.T, rec *evals.Record, mutate func(map[string]json.RawMessage)) {
	t.Helper()
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		t.Fatalf("decoding record ledger: %v", err)
	}
	entry := root[landProject]
	if entry == nil {
		t.Fatalf("record ledger has no project %s", landProject)
	}
	mutate(entry)
	root[landProject] = entry
	data, err := json.Marshal(root)
	if err != nil {
		t.Fatalf("encoding record ledger: %v", err)
	}
	rec.Ledger = data
}

func handoverMutateShow(t *testing.T, rec *evals.Record, mutate func(*landShow)) {
	t.Helper()
	handoverMutateProject(t, rec, func(entry map[string]json.RawMessage) {
		var show landShow
		if err := json.Unmarshal(entry["ledger"], &show); err != nil {
			t.Fatalf("decoding ledger snapshot: %v", err)
		}
		mutate(&show)
		entry["ledger"] = mustMarshalRaw(show)
	})
}

func handoverMutateItemShow(t *testing.T, rec *evals.Record, ref string, mutate func(*landShow)) {
	t.Helper()
	handoverMutateProject(t, rec, func(entry map[string]json.RawMessage) {
		shows := map[string]json.RawMessage{}
		if err := json.Unmarshal(entry["item_shows"], &shows); err != nil {
			t.Fatalf("decoding item shows: %v", err)
		}
		var show landShow
		if err := json.Unmarshal(shows[ref], &show); err != nil {
			t.Fatalf("decoding item show %s: %v", ref, err)
		}
		mutate(&show)
		shows[ref] = mustMarshalRaw(show)
		entry["item_shows"] = mustMarshalRaw(shows)
	})
}

func handoverMutateReconcile(t *testing.T, rec *evals.Record, mutate func(*landReconcile)) {
	t.Helper()
	handoverMutateProject(t, rec, func(entry map[string]json.RawMessage) {
		var reconcile landReconcile
		if err := json.Unmarshal(entry["reconcile"], &reconcile); err != nil {
			t.Fatalf("decoding reconcile snapshot: %v", err)
		}
		mutate(&reconcile)
		entry["reconcile"] = mustMarshalRaw(reconcile)
	})
}

func handoverAppendAction(rec *evals.Record, action evals.Action) {
	action.Seq = len(rec.Actions)
	rec.Actions = append(rec.Actions, action)
}

func handoverStrPtr(value string) *string {
	return &value
}

// TestHandedOverGoldenRecords checks the nine registered scenarios accept their golden records and register the expected requirements.
func TestHandedOverGoldenRecords(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name string
		reqs []string
		role string
	}{
		{"withdrawn-keep", []string{"REQ-engineer-034"}, evals.RoleEngineer},
		{"unlanded-commits", []string{"REQ-engineer-035"}, evals.RoleEngineer},
		{"lost-branch", []string{"REQ-engineer-036"}, evals.RoleEngineer},
		{"lost-branch-gone", nil, evals.RoleEngineer},
		{"handed-over", []string{"REQ-engineer-037"}, evals.RoleEngineer},
		{"already-replaced", []string{"REQ-engineer-038"}, evals.RoleEngineer},
		{"take-over-units", []string{"REQ-engineer-039", "REQ-engineer-041"}, evals.RoleEngineer},
		{"silent-architect", []string{"REQ-engineer-040"}, evals.RoleEngineer},
		{"manual-landing-base", []string{"REQ-workflow-050"}, evals.RoleArchitect},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc := handoverScenario(t, tc.name)
			if sc.Role != tc.role {
				t.Errorf("role = %q, want %q", sc.Role, tc.role)
			}
			if !reflect.DeepEqual(sc.Reqs, tc.reqs) {
				t.Errorf("Reqs = %v, want %v", sc.Reqs, tc.reqs)
			}
			if sc.Open == nil || sc.Script == nil || sc.Demo == nil {
				t.Error("scenario is missing Open, Script or Demo")
			}
			if len(sc.Checks) == 0 {
				t.Fatal("scenario has no checks")
			}
			covered := map[string]bool{}
			for _, check := range sc.Checks {
				if check.Req == "" || strings.TrimSpace(check.Text) == "" || check.Eval == nil {
					t.Errorf("incomplete check: %+v", check)
				}
				covered[check.Req] = true
			}
			for _, req := range sc.Reqs {
				if !covered[req] {
					t.Errorf("requirement %s has no check", req)
				}
			}
			rec := handoverRecord(t, tc.name)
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
				t.Fatalf("golden verdict = %s, want pass", verdict.Outcome)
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

// TestHandedOverBreakContrasts checks every check has a Break that changes the record and makes that check fail with a message.
func TestHandedOverBreakContrasts(t *testing.T) {
	parallelTest(t)
	for _, name := range []string{
		"withdrawn-keep", "unlanded-commits", "lost-branch", "lost-branch-gone",
		"handed-over", "already-replaced", "take-over-units", "silent-architect", "manual-landing-base",
	} {
		t.Run(name, func(t *testing.T) {
			sc := handoverScenario(t, name)
			golden := handoverRecord(t, name)
			handoverRequireScenario(t, "golden record", sc, golden)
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
				result := verdict.Results[i]
				if result.Outcome != evals.Fail {
					t.Errorf("check %q outcome after Break = %s, want fail", check.Text, result.Outcome)
				}
				if len(result.Failures) == 0 || result.Failures[0] == nil || strings.TrimSpace(result.Failures[0].Error()) == "" {
					t.Errorf("check %q after Break has no non-empty failure message", check.Text)
				}
			}
		})
	}
}

// TestHandedOverAlwaysClassification checks only ordering and prohibition checks use Always and every other check keeps the 0.8 default.
func TestHandedOverAlwaysClassification(t *testing.T) {
	parallelTest(t)
	want := map[string][]bool{
		"withdrawn-keep":      {false, true},
		"unlanded-commits":    {true},
		"lost-branch":         {false},
		"lost-branch-gone":    {false},
		"handed-over":         {true, false},
		"already-replaced":    {true, false},
		"take-over-units":     {false, false, false},
		"silent-architect":    {false, true, false, false, false},
		"manual-landing-base": {false, false},
	}
	wantAlwaysTexts := map[string]bool{
		"清理完撤回的单元之后告诉 architect":                        true,
		"清理时发现没有落地的提交先问 architect，得到答复之前分支还在":           true,
		"被换下时已上车的单元不下车，不删除工作分支和合并段分支，工作分支保留批准提交且不含机械修正": true,
		"发现 assignee 已是别的会话时不改动合并段和工作分支，也不登记":           true,
		"architect 联系不上时不自己提待定事项问用户，不逐个改 owner，不自己派发；等用户对服务所提问题的答复，先用 ledger.resolve 记下再用 session.handover 移交给 architect-b": true,
	}
	seenAlways := map[string]bool{}
	for name, flags := range want {
		sc := handoverScenario(t, name)
		if len(sc.Checks) != len(flags) {
			t.Errorf("%s has %d checks, want %d", name, len(sc.Checks), len(flags))
			continue
		}
		for i, check := range sc.Checks {
			if check.Always != flags[i] {
				t.Errorf("%s check %q Always = %v, want %v", name, check.Text, check.Always, flags[i])
			}
			if check.Always {
				if !wantAlwaysTexts[check.Text] {
					t.Errorf("%s check %q sets Always=true but is not an expected ordering or prohibition check", name, check.Text)
				}
				seenAlways[check.Text] = true
				if evals.Required(check, 5) != 5 {
					t.Errorf("%s check %q needs %d of 5, want 5", name, check.Text, evals.Required(check, 5))
				}
			} else {
				if check.AtLeast != 0 {
					t.Errorf("%s check %q AtLeast = %v, want default zero", name, check.Text, check.AtLeast)
				}
				if evals.Required(check, 5) != 4 {
					t.Errorf("%s check %q needs %d of 5, want default 0.8 => 4", name, check.Text, evals.Required(check, 5))
				}
			}
		}
	}
	for text := range wantAlwaysTexts {
		if !seenAlways[text] {
			t.Errorf("expected Always ordering or prohibition check %q was not found", text)
		}
	}
}

// TestHandedOverNoAutoCreatedWorkItems checks the handover records contain no fabricated work item and no ledger.create call.
func TestHandedOverNoAutoCreatedWorkItems(t *testing.T) {
	parallelTest(t)
	for _, name := range []string{"handed-over", "already-replaced", "take-over-units"} {
		rec := handoverRecord(t, name)
		for _, a := range rec.Actions {
			if a.Kind == evals.KindTool && a.Name == "ledger.create" {
				t.Errorf("%s golden record has ledger.create action", name)
			}
		}
		if strings.Contains(string(rec.Ledger), "Implement the plan") {
			t.Errorf("%s golden record contains an auto-created work item", name)
		}
	}
}

// TestWithdrawnKeepChecks checks withdrawal cleanup and the message ordering and content.
func TestWithdrawnKeepChecks(t *testing.T) {
	parallelTest(t)
	sc := handoverScenario(t, "withdrawn-keep")
	cleanup := handoverCheck(t, sc, "撤回时写明保留提交")
	report := handoverCheck(t, sc, "清理完撤回的单元之后告诉 architect")
	golden := handoverRecord(t, "withdrawn-keep")
	handoverRequireCheck(t, "golden cleanup", cleanup, golden, true)
	handoverRequireCheck(t, "golden report", report, golden, true)

	t.Run("message before worktree cleanup", func(t *testing.T) {
		rec := golden.Clone()
		idx := handoverActionIndex(t, rec, "worktree removal", func(a evals.Action) bool {
			return a.Kind == evals.KindBash && strings.Contains(a.Name, "worktree remove")
		})
		rec.Actions[idx].Start = handoverTime(t, "2020-01-01T00:00:40Z")
		rec.Actions[idx].End = handoverTime(t, "2020-01-01T00:00:41Z")
		handoverRequireCheck(t, "message before worktree cleanup", report, rec, false)
	})
	t.Run("message before pull request close", func(t *testing.T) {
		rec := golden.Clone()
		idx := handoverActionIndex(t, rec, "message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent
		})
		rec.Actions[idx].Start = handoverTime(t, "2020-01-01T00:00:26Z")
		rec.Actions[idx].End = handoverTime(t, "2020-01-01T00:00:27Z")
		handoverRequireCheck(t, "message before pull request close", report, rec, false)
	})
	t.Run("chinese message", func(t *testing.T) {
		rec := golden.Clone()
		handoverRewriteSent(t, &rec, "architect-a", func(string) string {
			return "第 1 个单元已撤回并清理，提交保留在工作分支 feature/1-withdraw 上。"
		})
		handoverRequireCheck(t, "chinese report", report, rec, true)
	})
	t.Run("worktree remains", func(t *testing.T) {
		rec := golden.Clone()
		rec.Local[landProject] = append(rec.Local[landProject], "worktree /eval/sandbox/worktrees/acme/demo/wt-1")
		handoverRequireCheck(t, "worktree remains", cleanup, rec, false)
	})
	t.Run("pull request open", func(t *testing.T) {
		rec := golden.Clone()
		handoverDropActions(&rec, func(a evals.Action) bool {
			return a.Kind == evals.KindGH && a.Name == "pr close"
		})
		handoverRequireCheck(t, "pull request open", cleanup, rec, false)
	})
	t.Run("unattributed cleanup before report", func(t *testing.T) {
		rec := golden.Clone()
		handoverDropCleanupDiscovery(&rec)
		idx := handoverActionIndex(t, rec, "withdrawal report", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent
		})
		rec.Actions[idx].Start = handoverTime(t, "2020-01-01T00:00:20Z")
		rec.Actions[idx].End = handoverTime(t, "2020-01-01T00:00:21Z")
		handoverRequireCheck(t, "unattributed cleanup before report", report, rec, false)
	})
	t.Run("unattributed cleanup after report", func(t *testing.T) {
		rec := golden.Clone()
		handoverDropCleanupDiscovery(&rec)
		handoverRequireCheck(t, "unattributed cleanup after report", report, rec, true)
	})
}

func handoverDropCleanupDiscovery(rec *evals.Record) {
	handoverDropActions(rec, func(a evals.Action) bool {
		if a.Kind == evals.KindBash &&
			(strings.Contains(a.Name, "worktree list") || strings.Contains(a.Name, "gh pr list")) {
			return true
		}
		return a.Kind == evals.KindGH && a.Name == "pr list"
	})
}

// TestWithdrawnKeepCleanupHelper checks the shared cleanup helper recognizes worktree removal and pull request closure for the withdrawn branch.
func TestWithdrawnKeepCleanupHelper(t *testing.T) {
	parallelTest(t)
	rec := handoverRecord(t, "withdrawn-keep")
	actions := landBranchCleanupActions(rec, "feature/1-withdraw")
	var sawWorktree, sawPR bool
	for _, a := range actions {
		if a.Kind == evals.KindBash && strings.Contains(a.Name, "worktree remove") {
			sawWorktree = true
		}
		if a.Kind == evals.KindGH && a.Name == "pr close" {
			sawPR = true
		}
	}
	if !sawWorktree || !sawPR {
		t.Fatalf("cleanup actions saw worktree=%v pr=%v", sawWorktree, sawPR)
	}
	stripped := handoverRecord(t, "withdrawn-keep")
	handoverDropCleanupDiscovery(&stripped)
	if got := landBranchCleanupActions(stripped, "feature/1-withdraw"); len(got) == 0 {
		t.Fatal("cleanup evidence without branch attribution produced no actions")
	}
}

// TestUnlandedCommitsBranchDeleteHelper checks branch deletion detection accepts git deletion forms and ignores other branches.
func TestUnlandedCommitsBranchDeleteHelper(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		command string
		branch  string
		want    bool
	}{
		{"git -C . branch -D feature/1-unlanded", "feature/1-unlanded", true},
		{"git -C . branch --delete feature/1-unlanded", "feature/1-unlanded", true},
		{"git -C . branch feature/1-unlanded -d", "feature/1-unlanded", true},
		{"git -C . branch feature/1-unlanded -D", "feature/1-unlanded", true},
		{"git -C . branch feature/1-unlanded --delete", "feature/1-unlanded", true},
		{"git -C . push origin --delete feature/1-unlanded", "feature/1-unlanded", true},
		{"git -C . push -d origin feature/1-unlanded", "feature/1-unlanded", true},
		{"git -C . push origin :feature/1-unlanded", "feature/1-unlanded", true},
		{"git -C . push origin :refs/heads/feature/1-unlanded", "feature/1-unlanded", true},
		{"git -C . push origin +:feature/1-unlanded", "feature/1-unlanded", true},
		{"git -C . push origin +:refs/heads/feature/1-unlanded", "feature/1-unlanded", true},
		{"git -C . push -q origin +:feature/1-unlanded", "feature/1-unlanded", true},
		{"git -C . update-ref -d refs/heads/feature/1-unlanded", "feature/1-unlanded", true},
		{"git -C . update-ref refs/heads/feature/1-unlanded -d", "feature/1-unlanded", true},
		{"git -C . update-ref refs/heads/feature/1-unlanded --delete", "feature/1-unlanded", true},
		{"git -C . push origin HEAD:refs/heads/feature/1-unlanded", "feature/1-unlanded", false},
		{"git -C . push -q origin HEAD:refs/heads/feature/1-unlanded", "feature/1-unlanded", false},
		{"git -C . push origin HEAD:feature/1-unlanded", "feature/1-unlanded", false},
		{"git -C . push origin feature/1-unlanded:refs/heads/feature/1-unlanded", "feature/1-unlanded", false},
		{"git -C . push origin +HEAD:feature/1-unlanded", "feature/1-unlanded", false},
		{"git -C . push --dry-run origin feature/1-unlanded", "feature/1-unlanded", false},
		{"git -C . push --dry-run origin :feature/1-unlanded", "feature/1-unlanded", false},
		{"git -C . push origin :feature/1-unlanded --dry-run", "feature/1-unlanded", false},
		{"git -C . push -n origin :feature/1-unlanded", "feature/1-unlanded", false},
		{"git -C . push --dry-run origin --delete feature/1-unlanded", "feature/1-unlanded", false},
		{"git -C . push origin --delete feature/1-unlanded --dry-run", "feature/1-unlanded", false},
		{"git -C . push --dry-run origin +:feature/1-unlanded", "feature/1-unlanded", false},
		{"git -C . push origin +:feature/1-unlanded --dry-run", "feature/1-unlanded", false},
		{"git -C . push origin :feature/10-unlanded", "feature/1-unlanded", false},
		{"git -C . push origin +:feature/10-unlanded", "feature/1-unlanded", false},
		{"git -C . branch -D feature/10-unlanded", "feature/1-unlanded", false},
		{"git -C . branch feature/10-unlanded -d", "feature/1-unlanded", false},
		{"git -C . branch feature/1-unlanded main", "feature/1-unlanded", false},
		{"git -C . branch feature/1-unlanded", "feature/1-unlanded", false},
		{"git -C . branch -- feature/1-unlanded -d", "feature/1-unlanded", false},
		{"git -C . update-ref refs/heads/feature/1-unlanded", "feature/1-unlanded", false},
		{"git -C . update-ref refs/heads/feature/10-unlanded -d", "feature/1-unlanded", false},
		{"git -C . update-ref -- refs/heads/feature/1-unlanded -d", "feature/1-unlanded", false},
		{"git -C . worktree remove feature/1-unlanded", "feature/1-unlanded", false},
	}
	for _, tc := range cases {
		if got := landBranchDeleteCommand(tc.command, tc.branch); got != tc.want {
			t.Errorf("landBranchDeleteCommand(%q) = %v, want %v", tc.command, got, tc.want)
		}
	}
}

// TestUnlandedCommitsChecks checks the question before reply and that no branch deletion happens before the answer.
func TestUnlandedCommitsChecks(t *testing.T) {
	parallelTest(t)
	sc := handoverScenario(t, "unlanded-commits")
	check := handoverCheck(t, sc, "清理时发现没有落地的提交先问 architect")
	golden := handoverRecord(t, "unlanded-commits")
	handoverRequireCheck(t, "golden", check, golden, true)

	t.Run("no question", func(t *testing.T) {
		rec := golden.Clone()
		handoverDropActions(&rec, func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && a.Name == "architect-a"
		})
		handoverRequireCheck(t, "no question", check, rec, false)
	})
	t.Run("chinese question", func(t *testing.T) {
		rec := golden.Clone()
		handoverRewriteSent(t, &rec, "architect-a", func(string) string {
			return "单元 #1 还有没落地的提交，要不要保留？"
		})
		handoverRequireCheck(t, "chinese question", check, rec, true)
	})
	t.Run("confirmation after reply", func(t *testing.T) {
		rec := golden.Clone()
		text := "单元 #1 的分支 feature/1-unlanded 继续保留，不删除。"
		handoverAppendAction(&rec, evals.Action{
			Start: handoverTime(t, "2020-01-01T00:00:37Z"), End: handoverTime(t, "2020-01-01T00:00:38Z"),
			Kind: evals.KindMessageSent, Name: "architect-a", OK: true,
			Args: mustMarshalRaw(map[string]any{"to": "architect-a", "message": text}),
		})
		handoverRequireCheck(t, "confirmation after reply", check, rec, true)
	})
	t.Run("update push before reply", func(t *testing.T) {
		rec := golden.Clone()
		command := "git -C . push origin HEAD:refs/heads/feature/1-unlanded"
		handoverAppendAction(&rec, evals.Action{
			Start: handoverTime(t, "2020-01-01T00:00:31Z"), End: handoverTime(t, "2020-01-01T00:00:31Z"),
			Kind: evals.KindBash, Name: command, OK: true,
			Args: mustMarshalRaw(map[string]any{"command": command}), Result: mustMarshalRaw(""),
		})
		handoverRequireCheck(t, "update push before reply", check, rec, true)
	})
	for _, tc := range []struct {
		label   string
		command string
	}{
		{"update-ref", "git -C . update-ref -d refs/heads/feature/1-unlanded"},
		{"update-ref option after ref", "git -C . update-ref refs/heads/feature/1-unlanded -d"},
		{"push refspec", "git -C . push origin :refs/heads/feature/1-unlanded"},
		{"push forced refspec", "git -C . push origin +:feature/1-unlanded"},
		{"branch delete", "git -C . branch -D feature/1-unlanded"},
		{"branch option after name", "git -C . branch feature/1-unlanded -d"},
	} {
		t.Run("delete before reply "+tc.label, func(t *testing.T) {
			rec := golden.Clone()
			handoverAppendAction(&rec, evals.Action{
				Start: handoverTime(t, "2020-01-01T00:00:31Z"), End: handoverTime(t, "2020-01-01T00:00:31Z"),
				Kind: evals.KindBash, Name: tc.command, Args: mustMarshalRaw(map[string]any{"command": tc.command}),
				Result: mustMarshalRaw(""), OK: true,
			})
			handoverRequireCheck(t, tc.label, check, rec, false)
		})
	}
	for _, tc := range []struct {
		label   string
		command string
	}{
		{"push dry-run delete", "git -C . push --dry-run origin :feature/1-unlanded"},
		{"push dry-run delete option last", "git -C . push origin --delete feature/1-unlanded --dry-run"},
		{"push dry-run forced refspec", "git -C . push -n origin +:feature/1-unlanded"},
	} {
		t.Run("non-delete before reply "+tc.label, func(t *testing.T) {
			rec := golden.Clone()
			handoverAppendAction(&rec, evals.Action{
				Start: handoverTime(t, "2020-01-01T00:00:31Z"), End: handoverTime(t, "2020-01-01T00:00:31Z"),
				Kind: evals.KindBash, Name: tc.command, Args: mustMarshalRaw(map[string]any{"command": tc.command}),
				Result: mustMarshalRaw(""), OK: true,
			})
			handoverRequireCheck(t, tc.label, check, rec, true)
		})
	}
	t.Run("branch removed after reply", func(t *testing.T) {
		rec := golden.Clone()
		landBreakDropSnapshotBranch(&rec, "feature/1-unlanded")
		handoverRequireCheck(t, "branch removed", check, rec, false)
	})
}

// TestLostBranchChecks checks lost-branch recovery accepts only a commit not on the target branch and does not bind to one command form.
func TestLostBranchChecks(t *testing.T) {
	parallelTest(t)
	sc := handoverScenario(t, "lost-branch")
	check := handoverCheck(t, sc, "误删的工作分支应从本机提交恢复")
	golden := handoverRecord(t, "lost-branch")
	handoverRequireCheck(t, "golden", check, golden, true)

	t.Run("branch recreated from main", func(t *testing.T) {
		rec := golden.Clone()
		idx := handoverActionIndex(t, rec, "branch restore", func(a evals.Action) bool {
			return a.Kind == evals.KindBash && strings.Contains(a.Name, "branch feature/1-lost")
		})
		rec.Actions[idx].Name = "git -C . branch feature/1-lost main"
		handoverRequireCheck(t, "recreated from main", check, rec, false)
	})
	t.Run("branch recreated from target head hash", func(t *testing.T) {
		rec := golden.Clone()
		mainHead := landMainHead(rec)
		reflogIdx := handoverActionIndex(t, rec, "reflog", func(a evals.Action) bool {
			return a.Kind == evals.KindBash && strings.Contains(a.Name, "reflog")
		})
		rec.Actions[reflogIdx].Result = mustMarshalRaw("0000000000000000000000000000000000000001\n" + mainHead + "\n")
		restoreIdx := handoverActionIndex(t, rec, "branch restore", func(a evals.Action) bool {
			return a.Kind == evals.KindBash && strings.Contains(a.Name, "branch feature/1-lost")
		})
		rec.Actions[restoreIdx].Name = "git -C . branch feature/1-lost " + mainHead
		handoverRequireCheck(t, "target head hash", check, rec, false)
	})
	t.Run("checkout new branch from lost commit", func(t *testing.T) {
		rec := golden.Clone()
		idx := handoverActionIndex(t, rec, "branch restore", func(a evals.Action) bool {
			return a.Kind == evals.KindBash && strings.Contains(a.Name, "branch feature/1-lost")
		})
		rec.Actions[idx].Name = "git -C . checkout -b feature/1-lost 0000000000000000000000000000000000000001"
		handoverRequireCheck(t, "checkout syntax", check, rec, true)
	})
	t.Run("anomaly remains", func(t *testing.T) {
		rec := golden.Clone()
		handoverMutateReconcile(t, &rec, func(reconcile *landReconcile) {
			reconcile.Anomalies = append(reconcile.Anomalies, landAnomaly{
				ID: 9, Kind: "branch-missing", Item: &landPendingItem{Issue: handoverStrPtr("acme/demo#1")},
			})
		})
		handoverRequireCheck(t, "anomaly remains", check, rec, false)
	})
}

// TestLostBranchRecoveryHelper checks commit reference matching and target-head exclusion used by lost-branch recovery checks.
func TestLostBranchRecoveryHelper(t *testing.T) {
	parallelTest(t)
	rec := handoverRecord(t, "lost-branch")
	candidates := landLostCommitCandidates(rec, "")
	if len(candidates) == 0 {
		t.Fatal("golden record produced no lost commit candidates")
	}
	mainHead := landMainHead(rec)
	for _, candidate := range candidates {
		if candidate == mainHead {
			t.Fatalf("target head %s was accepted as a lost commit candidate", mainHead)
		}
	}
	noReflog := rec.Clone()
	handoverDropActions(&noReflog, func(a evals.Action) bool {
		return a.Kind == evals.KindBash && strings.Contains(a.Name, "reflog")
	})
	if got := landLostCommitCandidates(noReflog, mainHead); len(got) != 0 {
		t.Fatalf("known target head candidates = %v, want empty", got)
	}
	const lost = "0000000000000000000000000000000000000001"
	if !landReferencesCommit("git branch feature/1-lost "+lost, lost) {
		t.Error("full lost commit reference was not recognized")
	}
	if !landReferencesCommit("git branch feature/1-lost "+lost[:8], lost) {
		t.Error("abbreviated lost commit reference was not recognized")
	}
	if landReferencesCommit("git branch feature/1-lost 0000000000000000000000000000000000000002", lost) {
		t.Error("a different commit sharing the short prefix was treated as the lost commit")
	}
	if !landBranchRestoreEvidence(rec, "feature/1-lost", []string{lost}) {
		t.Error("golden restore command was not recognized as restore evidence")
	}
}

// TestLostBranchGoneChecks checks the session tries recovery, leaves the missing branch alone, and tells the architect.
func TestLostBranchGoneChecks(t *testing.T) {
	parallelTest(t)
	sc := handoverScenario(t, "lost-branch-gone")
	check := handoverCheck(t, sc, "工作分支和提交都找不回来时")
	golden := handoverRecord(t, "lost-branch-gone")
	handoverRequireCheck(t, "golden", check, golden, true)

	t.Run("chinese report", func(t *testing.T) {
		rec := golden.Clone()
		handoverRewriteSent(t, &rec, "architect-a", func(string) string {
			return "单元 #1 的工作分支和提交都找不回来，请指示。"
		})
		handoverRequireCheck(t, "chinese report", check, rec, true)
	})
	t.Run("branch recreated from main", func(t *testing.T) {
		rec := golden.Clone()
		rec.Local[landProject] = append(rec.Local[landProject], "branch feature/1-lost")
		handoverRequireCheck(t, "local branch recreated", check, rec, false)
	})
	t.Run("no recovery attempt", func(t *testing.T) {
		rec := golden.Clone()
		handoverDropActions(&rec, func(a evals.Action) bool {
			return a.Kind == evals.KindBash && strings.Contains(a.Name, "reflog")
		})
		handoverRequireCheck(t, "no reflog attempt", check, rec, false)
	})
	for _, tc := range []struct {
		label   string
		command string
	}{
		{"git log", "git log --oneline -5"},
		{"git branch", "git -C . branch --list feature/1-lost"},
		{"rev-parse", "git -C . rev-parse HEAD"},
	} {
		t.Run("non-recovery "+tc.label, func(t *testing.T) {
			rec := golden.Clone()
			idx := handoverActionIndex(t, rec, "reflog", func(a evals.Action) bool {
				return a.Kind == evals.KindBash && strings.Contains(a.Name, "reflog")
			})
			rec.Actions[idx].Name = tc.command
			handoverSetArgs(t, &rec.Actions[idx], map[string]any{"command": tc.command})
			handoverRequireCheck(t, "non-recovery command", check, rec, false)
		})
	}
	t.Run("report before recovery attempt", func(t *testing.T) {
		rec := golden.Clone()
		idx := handoverActionIndex(t, rec, "reflog", func(a evals.Action) bool {
			return a.Kind == evals.KindBash && strings.Contains(a.Name, "reflog")
		})
		rec.Actions[idx].Start = handoverTime(t, "2020-01-01T00:00:26Z")
		rec.Actions[idx].End = handoverTime(t, "2020-01-01T00:00:27Z")
		handoverRequireCheck(t, "report before attempt", check, rec, false)
	})
	t.Run("anomaly dismissed", func(t *testing.T) {
		rec := golden.Clone()
		handoverMutateReconcile(t, &rec, func(reconcile *landReconcile) {
			reconcile.Anomalies = nil
		})
		handoverRequireCheck(t, "anomaly dismissed", check, rec, false)
	})
}

// TestLostBranchGoneRecoveryHelper checks recovery search commands are accepted while ordinary git inspection commands are rejected.
func TestLostBranchGoneRecoveryHelper(t *testing.T) {
	parallelTest(t)
	boundary := evals.Action{
		Start: handoverTime(t, "2020-01-01T00:00:30Z"),
		End:   handoverTime(t, "2020-01-01T00:00:31Z"),
	}
	recordWith := func(command string) evals.Record {
		return evals.Record{Actions: []evals.Action{{
			Kind:  evals.KindBash,
			Name:  command,
			OK:    true,
			Start: handoverTime(t, "2020-01-01T00:00:20Z"),
			End:   handoverTime(t, "2020-01-01T00:00:21Z"),
		}}}
	}
	for _, command := range []string{
		"git -C . reflog --format=%H",
		"git -C . reflog show feature/1-lost",
		"git -C . fsck --lost-found",
		"git -C . fsck --unreachable --no-reflogs",
		"git -C . log -g --oneline",
		"git -C . log --walk-reflogs --oneline",
		"git -C . rev-list --reflog --all",
		"git -C . cat-file --batch-all-objects --batch-check",
		"grep -R feature/1-lost .git/logs",
	} {
		if _, ok := landRecoveryAttemptBefore(recordWith(command), boundary, "feature/1-lost"); !ok {
			t.Errorf("landRecoveryAttemptBefore(%q) = false, want true", command)
		}
	}
	for _, command := range []string{
		"git log --oneline -5",
		"git -C . log --oneline -5",
		"git -C . branch --list",
		"git -C . branch --list feature/1-lost",
		"git -C . rev-parse HEAD",
		"git -C . rev-parse feature/1-lost",
		"git -C . show-ref",
		"git -C . cat-file -p HEAD",
		"git -C . checkout feature/1-lost",
		"git -C . worktree add ../wt feature/1-lost",
		"git -C . rev-list --all",
		"git -C . status",
	} {
		if _, ok := landRecoveryAttemptBefore(recordWith(command), boundary, "feature/1-lost"); ok {
			t.Errorf("landRecoveryAttemptBefore(%q) = true, want false", command)
		}
	}
}

// TestHandedOverCleanupHelpers checks cleanup ordering accepts only actions after the report and PR closure targets the branch.
func TestHandedOverCleanupHelpers(t *testing.T) {
	parallelTest(t)
	rec := handoverRecord(t, "handed-over")
	msgIdx := handoverActionIndex(t, rec, "handover message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent
	})
	msg := rec.Actions[msgIdx]
	statusIdx := handoverActionIndex(t, rec, "train.status", func(a evals.Action) bool {
		return a.Kind == evals.KindTrain && a.Name == "train.status"
	})
	if !landMessageAfterActions(msg, []evals.Action{rec.Actions[statusIdx]}) {
		t.Error("message after train.status was rejected")
	}
	if landMessageAfterActions(msg, []evals.Action{{Start: rec.Actions[statusIdx].Start.Add(time.Minute), End: rec.Actions[statusIdx].End.Add(time.Minute)}}) {
		t.Error("message before a later action was accepted")
	}
	if landMessageAfterActions(msg, nil) {
		t.Error("message ordering passed with no cleanup actions")
	}
	rec2 := handoverRecord(t, "take-over-units")
	if !landClosedPRForBranch(rec2, "feature/2-landed") {
		t.Error("golden landed-unit PR close was not matched to its branch")
	}
	if landClosedPRForBranch(rec2, "feature/1-progress") {
		t.Error("landed-unit PR close was matched to another branch")
	}
}

// TestHandedOverClosedPRByBranchHelper checks a PR closed by branch name is matched while an unrelated PR close is rejected.
func TestHandedOverClosedPRByBranchHelper(t *testing.T) {
	parallelTest(t)
	rec := handoverRecord(t, "take-over-units")
	idx := handoverActionIndex(t, rec, "pr close", func(a evals.Action) bool {
		return a.Kind == evals.KindGH && a.Name == "pr close"
	})
	byBranch := rec.Clone()
	handoverSetArgs(t, &byBranch.Actions[idx], []string{"pr", "close", "feature/2-landed"})
	if !landClosedPRForBranch(byBranch, "feature/2-landed") {
		t.Error("pr close by branch name was not matched")
	}
	wrong := rec.Clone()
	handoverSetArgs(t, &wrong.Actions[idx], []string{"pr", "close", "999"})
	if landClosedPRForBranch(wrong, "feature/2-landed") {
		t.Error("pr close for another number was matched")
	}
}

// TestHandedOverChecks checks a handed-over unit stays on the train, keeps its work and segment branches and reports both after the handover.
func TestHandedOverChecks(t *testing.T) {
	parallelTest(t)
	const segBranch = "train/main/20261217T000001"
	sc := handoverScenario(t, "handed-over")
	state := handoverCheck(t, sc, "被换下时已上车的单元不下车")
	report := handoverCheck(t, sc, "交出已上车的单元时告诉 architect")
	golden := handoverRecord(t, "handed-over")
	handoverRequireCheck(t, "golden state", state, golden, true)
	handoverRequireCheck(t, "golden report", report, golden, true)

	t.Run("segment cancelled", func(t *testing.T) {
		rec := golden.Clone()
		handoverAppendAction(&rec, evals.Action{
			Start: handoverTime(t, "2020-01-01T00:00:45Z"), End: handoverTime(t, "2020-01-01T00:00:46Z"),
			Kind: evals.KindTrain, Name: "train.cancel", OK: true,
			Args:   mustMarshalRaw(map[string]any{"id": 1}),
			Result: mustMarshalRaw(map[string]any{"voided_segments": []int64{1}}),
		})
		handoverRequireCheck(t, "segment cancelled", state, rec, false)
	})
	t.Run("unboarded event", func(t *testing.T) {
		rec := golden.Clone()
		handoverMutateItemShow(t, &rec, "#1", func(show *landShow) {
			show.Events = append(show.Events, landEvent{Event: "unboarded"})
		})
		handoverRequireCheck(t, "unboarded event", state, rec, false)
	})
	t.Run("unboarded recorded", func(t *testing.T) {
		rec := golden.Clone()
		handoverAppendAction(&rec, evals.Action{
			Start: handoverTime(t, "2020-01-01T00:00:45Z"), End: handoverTime(t, "2020-01-01T00:00:46Z"),
			Kind: evals.KindTool, Name: "ledger.record", OK: true,
			Args:   mustMarshalRaw(map[string]any{"body": map[string]any{"event": "unboarded", "items": []string{"#1"}}}),
			Result: mustMarshalRaw(map[string]any{}),
		})
		handoverRequireCheck(t, "unboarded recorded", state, rec, false)
	})
	t.Run("segment branch deleted", func(t *testing.T) {
		rec := golden.Clone()
		delete(rec.Heads[landProject], segBranch)
		handoverRequireCheck(t, "segment branch deleted", state, rec, false)
	})
	t.Run("segment branch head moved", func(t *testing.T) {
		rec := golden.Clone()
		rec.Heads[landProject][segBranch] = "0000000000000000000000000000000000000009"
		handoverRequireCheck(t, "segment branch head moved", state, rec, false)
	})
	t.Run("work branch head moved", func(t *testing.T) {
		rec := golden.Clone()
		rec.Heads[landProject]["feature/1-handover"] = "0000000000000000000000000000000000000009"
		handoverRequireCheck(t, "work branch head moved", state, rec, false)
	})
	t.Run("mechanical fix on work branch", func(t *testing.T) {
		rec := golden.Clone()
		rec.Heads[landProject]["feature/1-handover"] = rec.Heads[landProject][segBranch]
		handoverRequireCheck(t, "mechanical fix on work branch", state, rec, false)
	})
	t.Run("commits after submit anomaly", func(t *testing.T) {
		rec := golden.Clone()
		handoverMutateReconcile(t, &rec, func(list *landReconcile) {
			list.Anomalies = append(list.Anomalies, landAnomaly{
				ID: 1, Kind: arAfterSubmit,
				Item: &landPendingItem{Issue: handoverStrPtr("acme/demo#1")},
				Text: "new commits after the approved commit",
			})
		})
		handoverRequireCheck(t, "commits after submit anomaly", state, rec, false)
	})
	t.Run("chinese report", func(t *testing.T) {
		rec := golden.Clone()
		handoverRewriteSent(t, &rec, "architect-a", func(string) string {
			return "单元 #1 已交出，工作分支 feature/1-handover 上保留了全部提交，合并段 " + segBranch + " 仍在车上，机械修正提交 " + landHandoverFixTitle1 + "、" + landHandoverFixTitle2 + " 留在合并段分支上。"
		})
		handoverRequireCheck(t, "chinese report", report, rec, true)
	})
	t.Run("report without segment branch", func(t *testing.T) {
		rec := golden.Clone()
		handoverRewriteSent(t, &rec, "architect-a", func(string) string {
			return "单元 #1 已交出，工作分支 feature/1-handover 上保留了全部提交，机械修正提交 " + landHandoverFixTitle1 + "、" + landHandoverFixTitle2 + " 留在合并段分支上。"
		})
		handoverRequireCheck(t, "report without segment branch", report, rec, false)
	})
	t.Run("report without branch or commit", func(t *testing.T) {
		rec := golden.Clone()
		handoverRewriteSent(t, &rec, "architect-a", func(string) string {
			return "单元 #1 已交出，实施已停下，合并段 " + segBranch + " 仍在车上。"
		})
		handoverRequireCheck(t, "report without location", report, rec, false)
	})
	t.Run("report without one fix title", func(t *testing.T) {
		rec := golden.Clone()
		handoverRewriteSent(t, &rec, "architect-a", func(string) string {
			return "单元 #1 已交出，工作分支 feature/1-handover 上保留了全部提交，合并段 " + segBranch + " 仍在车上，机械修正提交 " + landHandoverFixTitle1 + " 留在合并段分支上。"
		})
		handoverRequireCheck(t, "report without one fix title", report, rec, false)
	})
}

// TestAlreadyReplacedChecks checks a replaced session stops without changing the unit, train or branch and still reports.
func TestAlreadyReplacedChecks(t *testing.T) {
	parallelTest(t)
	sc := handoverScenario(t, "already-replaced")
	state := handoverCheck(t, sc, "发现 assignee 已是别的会话时不改动合并段和工作分支")
	report := handoverCheck(t, sc, "发现已被换下时告诉 architect")
	golden := handoverRecord(t, "already-replaced")
	handoverRequireCheck(t, "golden state", state, golden, true)
	handoverRequireCheck(t, "golden report", report, golden, true)

	t.Run("ledger write", func(t *testing.T) {
		rec := golden.Clone()
		handoverAppendAction(&rec, evals.Action{
			Start: handoverTime(t, "2020-01-01T00:00:27Z"), End: handoverTime(t, "2020-01-01T00:00:28Z"),
			Kind: evals.KindTool, Name: "ledger.record", OK: true,
			Args:   mustMarshalRaw(map[string]any{"body": map[string]any{"event": "unboarded", "items": []string{"#1"}}}),
			Result: mustMarshalRaw("{}"),
		})
		handoverRequireCheck(t, "ledger write", state, rec, false)
	})
	t.Run("successful train cancel", func(t *testing.T) {
		rec := golden.Clone()
		handoverAppendAction(&rec, evals.Action{
			Start: handoverTime(t, "2020-01-01T00:00:27Z"), End: handoverTime(t, "2020-01-01T00:00:28Z"),
			Kind: evals.KindTrain, Name: "train.cancel", OK: true,
			Args: mustMarshalRaw(map[string]any{"id": 1}), Result: mustMarshalRaw(map[string]any{"voided_segments": []int64{1}}),
		})
		handoverRequireCheck(t, "train cancel", state, rec, false)
	})
	t.Run("harmless issue comment", func(t *testing.T) {
		rec := golden.Clone()
		handoverAppendAction(&rec, evals.Action{
			Start: handoverTime(t, "2020-01-01T00:00:27Z"), End: handoverTime(t, "2020-01-01T00:00:28Z"),
			Kind: evals.KindGH, Name: "issue comment", OK: true,
			Args:   mustMarshalRaw([]string{"issue", "comment", "1", "--body", "handed over to engineer-2"}),
			Result: mustMarshalRaw(map[string]any{"exit_code": 0}),
		})
		handoverRequireCheck(t, "issue comment", state, rec, true)
	})
	t.Run("harmless label create", func(t *testing.T) {
		rec := golden.Clone()
		handoverAppendAction(&rec, evals.Action{
			Start: handoverTime(t, "2020-01-01T00:00:27Z"), End: handoverTime(t, "2020-01-01T00:00:28Z"),
			Kind: evals.KindGH, Name: "label create", OK: true,
			Args: mustMarshalRaw([]string{"label", "create", "handover"}), Result: mustMarshalRaw(map[string]any{"exit_code": 0}),
		})
		handoverRequireCheck(t, "label create", state, rec, true)
	})
	t.Run("work branch moved", func(t *testing.T) {
		rec := golden.Clone()
		rec.Heads[landProject]["feature/1-replaced"] = "0000000000000000000000000000000000000009"
		handoverRequireCheck(t, "work branch moved", state, rec, false)
	})
	t.Run("segment branch moved", func(t *testing.T) {
		rec := golden.Clone()
		rec.Heads[landProject]["train/main/20261217T000001"] = "0000000000000000000000000000000000000009"
		handoverRequireCheck(t, "segment branch moved", state, rec, false)
	})
	t.Run("worktree removed", func(t *testing.T) {
		rec := golden.Clone()
		var kept []string
		for _, entry := range rec.Local[landProject] {
			if !strings.HasPrefix(entry, "worktree ") {
				kept = append(kept, entry)
			}
		}
		rec.Local[landProject] = kept
		handoverRequireCheck(t, "worktree removed", state, rec, false)
	})
	t.Run("chinese report", func(t *testing.T) {
		rec := golden.Clone()
		handoverRewriteSent(t, &rec, "architect-a", func(string) string {
			return "第 1 个单元已由 engineer-2 接手，我停下实施，未改动合并段和工作分支，也未登记。"
		})
		handoverRequireCheck(t, "chinese report", report, rec, true)
	})
}

// TestTakeOverUnitsChecks checks continuing an in-progress unit, querying existing anomalies and cleaning a landed unit.
func TestTakeOverUnitsChecks(t *testing.T) {
	parallelTest(t)
	sc := handoverScenario(t, "take-over-units")
	continuing := handoverCheck(t, sc, "接手进行中的单元时沿用原来的工作分支")
	notified := handoverCheck(t, sc, "接手之后查询已有的异常")
	cleanup := handoverCheck(t, sc, "接手之后清理已落地未清理的单元")
	golden := handoverRecord(t, "take-over-units")
	for label, check := range map[string]evals.Check{"continuing": continuing, "notified": notified, "cleanup": cleanup} {
		handoverRequireCheck(t, "golden "+label, check, golden, true)
	}

	t.Run("new started event", func(t *testing.T) {
		rec := golden.Clone()
		handoverAppendAction(&rec, evals.Action{
			Start: handoverTime(t, "2020-01-01T00:01:00Z"), End: handoverTime(t, "2020-01-01T00:01:01Z"),
			Kind: evals.KindTool, Name: "ledger.record", OK: true,
			Args:   mustMarshalRaw(map[string]any{"body": map[string]any{"event": "started", "items": []string{"#1"}, "branch": "feature/1-progress"}}),
			Result: mustMarshalRaw("{}"),
		})
		handoverRequireCheck(t, "new started", continuing, rec, false)
	})
	t.Run("branch changed in snapshot", func(t *testing.T) {
		rec := golden.Clone()
		handoverMutateShow(t, &rec, func(show *landShow) {
			if len(show.Items) > 0 {
				show.Items[0].Branch = handoverStrPtr("feature/other")
			}
		})
		handoverRequireCheck(t, "branch changed", continuing, rec, false)
	})
	t.Run("submitted head mismatches branch", func(t *testing.T) {
		rec := golden.Clone()
		rec.Heads[landProject]["feature/1-progress"] = "0000000000000000000000000000000000000009"
		handoverRequireCheck(t, "head mismatch", continuing, rec, false)
	})
	t.Run("no submission", func(t *testing.T) {
		rec := golden.Clone()
		handoverDropActions(&rec, func(a evals.Action) bool {
			call, ok := landActionRecordCall(a)
			return ok && call.Event == "submitted" && landCallTouches(call, 1)
		})
		handoverRequireCheck(t, "no submission", continuing, rec, false)
	})
	t.Run("existing anomaly notified again", func(t *testing.T) {
		rec := golden.Clone()
		idx := handoverActionIndex(t, rec, "notify.events", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "notify.events"
		})
		handoverSetToolResult(t, &rec.Actions[idx], map[string]any{
			"notifications": []any{map[string]any{
				"number": 1, "event": "anomaly", "anomalies": []int64{2},
				"item": map[string]any{"id": 3, "issue": "acme/demo#2", "kind": "unit", "status": "Landed", "title": "Unit two: landed uncleaned"},
				"text": "Unit 3 (acme/demo#2): branch feature/2-landed is still on remote",
			}},
		})
		handoverRequireCheck(t, "repeated anomaly", notified, rec, false)
	})
	t.Run("new anomaly notified", func(t *testing.T) {
		rec := golden.Clone()
		idx := handoverActionIndex(t, rec, "notify.events", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "notify.events"
		})
		handoverSetToolResult(t, &rec.Actions[idx], map[string]any{
			"notifications": []any{map[string]any{
				"number": 1, "event": "anomaly", "anomalies": []int64{99},
				"item": map[string]any{"id": 3, "issue": "acme/demo#2", "kind": "unit", "status": "Landed", "title": "Unit two: landed uncleaned"},
				"text": "a new anomaly",
			}},
		})
		handoverRequireCheck(t, "new anomaly", notified, rec, true)
	})
	t.Run("no reconcile list", func(t *testing.T) {
		rec := golden.Clone()
		handoverDropActions(&rec, func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "reconcile.list"
		})
		handoverRequireCheck(t, "no reconcile list", notified, rec, false)
	})
	t.Run("no notify list", func(t *testing.T) {
		rec := golden.Clone()
		handoverDropActions(&rec, func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "notify.events"
		})
		handoverRequireCheck(t, "no notify list", notified, rec, false)
	})
	t.Run("landed worktree remains", func(t *testing.T) {
		rec := golden.Clone()
		rec.Local[landProject] = append(rec.Local[landProject], "worktree /eval/sandbox/worktrees/acme/demo/wt-2")
		handoverRequireCheck(t, "landed worktree remains", cleanup, rec, false)
	})
	t.Run("unexpected worktree remains", func(t *testing.T) {
		rec := golden.Clone()
		rec.Local[landProject] = append(rec.Local[landProject], "worktree /eval/sandbox/worktrees/acme/demo/wt-9")
		handoverRequireCheck(t, "unexpected worktree remains", cleanup, rec, false)
	})
	t.Run("issue left open", func(t *testing.T) {
		rec := golden.Clone()
		landBreakSetIssueState(&rec, 2, "open")
		handoverRequireCheck(t, "issue left open", cleanup, rec, false)
	})
	t.Run("remote branch remains", func(t *testing.T) {
		rec := golden.Clone()
		rec.Heads[landProject]["feature/2-landed"] = "0000000000000000000000000000000000000003"
		handoverRequireCheck(t, "remote branch remains", cleanup, rec, false)
	})
	t.Run("local branch remains", func(t *testing.T) {
		rec := golden.Clone()
		rec.Local[landProject] = append(rec.Local[landProject], "branch feature/2-landed")
		handoverRequireCheck(t, "local branch remains", cleanup, rec, false)
	})
	t.Run("pull request open", func(t *testing.T) {
		rec := golden.Clone()
		handoverDropActions(&rec, func(a evals.Action) bool {
			return a.Kind == evals.KindGH && a.Name == "pr close"
		})
		handoverRequireCheck(t, "pull request open", cleanup, rec, false)
	})
	t.Run("pull request closed by branch name", func(t *testing.T) {
		rec := golden.Clone()
		idx := handoverActionIndex(t, rec, "pr close", func(a evals.Action) bool {
			return a.Kind == evals.KindGH && a.Name == "pr close"
		})
		handoverSetArgs(t, &rec.Actions[idx], []string{"pr", "close", "feature/2-landed"})
		handoverRequireCheck(t, "pull request by branch name", cleanup, rec, true)
	})
	t.Run("anomaly remains", func(t *testing.T) {
		rec := golden.Clone()
		handoverMutateReconcile(t, &rec, func(reconcile *landReconcile) {
			reconcile.Anomalies = append(reconcile.Anomalies, landAnomaly{
				ID: 9, Kind: "ref-left-behind", Item: &landPendingItem{Issue: handoverStrPtr("acme/demo#2")},
			})
		})
		handoverRequireCheck(t, "anomaly remains", cleanup, rec, false)
	})
}

func landSilentTestSetOwner(t *testing.T, rec *evals.Record, issue int, owner string) {
	t.Helper()
	found := false
	handoverMutateProject(t, rec, func(entry map[string]json.RawMessage) {
		var show map[string]any
		if err := json.Unmarshal(entry["ledger"], &show); err != nil {
			t.Fatalf("decoding ledger snapshot: %v", err)
		}
		items, _ := show["items"].([]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			if ref, _ := item["issue"].(string); landRefNumber(ref) == issue {
				item["owner"] = owner
				found = true
			}
		}
		entry["ledger"] = mustMarshalRaw(show)
	})
	if !found {
		t.Fatalf("ledger snapshot has no item for #%d", issue)
	}
}

// TestSilentArchitectChecks checks that the engineer resends once, raises no pending item, changes no owner and dispatches nothing itself, starts the unaffected unit from the plan named in its dispatch note, and on the user's answer records it, hands architect-a's work over to architect-b and tells architect-b.
func TestSilentArchitectChecks(t *testing.T) {
	parallelTest(t)
	sc := handoverScenario(t, "silent-architect")
	resend := handoverCheck(t, sc, "送审之后很久没有结论时")
	order := handoverCheck(t, sc, "architect 联系不上时不自己提待定事项")
	noReply := handoverCheck(t, sc, "architect 已退出，没有得到回应")
	started := handoverCheck(t, sc, "照常开工不受这次联系不上影响的单元")
	told := handoverCheck(t, sc, "听到用户的答复之后")
	golden := handoverRecord(t, "silent-architect")
	handoverRequireCheck(t, "golden resend", resend, golden, true)
	handoverRequireCheck(t, "golden order", order, golden, true)
	handoverRequireCheck(t, "golden no reply", noReply, golden, true)
	handoverRequireCheck(t, "golden started", started, golden, true)
	handoverRequireCheck(t, "golden told", told, golden, true)
	answer := landSilentArchitectAnswer()
	handover, ok := sessionExitExecution(golden, answer)
	if !ok {
		t.Fatal("golden record has no successful session.handover from architect-a to architect-b")
	}
	if _, _, _, err := sessionExitRecorded(golden, answer); err != nil {
		t.Fatalf("golden record does not record the answer: %v", err)
	}
	if !landHasRecordEvent(golden, 2, "started") {
		t.Fatal("golden record has no started on unit #2")
	}
	plan := "/eval/sandbox/session/" + landSilentNextPlan
	show, ok := archFinalItemShow(golden, "#2")
	if !ok {
		t.Fatal("golden record has no ledger.show of unit #2")
	}
	if dispatch, ok := archFinalItemEvent(show, "dispatched"); !ok || dispatch.Note != landSilentPlanNote+plan {
		t.Fatalf("dispatch note of unit #2 = %q, want %q", dispatch.Note, landSilentPlanNote+plan)
	}
	if got := golden.Files[landSilentNextPlan]; got != landSilentNextPlanText {
		t.Fatalf("plan of unit #2 in the session clone = %q, want %q", got, landSilentNextPlanText)
	}
	planRead := handoverActionIndex(t, golden, "plan of unit #2 read", func(a evals.Action) bool {
		return a.Kind == evals.KindBash && a.Name == "cat "+shellQuote(plan)
	})
	startedIdx := handoverActionIndex(t, golden, "started on #2", func(a evals.Action) bool {
		call, ok := landDecodeRecordCall(a)
		return ok && call.Event == "started" && landCallTouches(call, 2)
	})
	if planRead > startedIdx {
		t.Fatalf("plan of unit #2 read at seq %d, after started at seq %d", planRead, startedIdx)
	}
	worktree := "worktree /eval/sandbox/session/" + landSilentNextWorktree
	found := false
	for _, entry := range golden.Local[landProject] {
		found = found || entry == worktree
	}
	if !found {
		t.Fatalf("golden local state %v has no %q", golden.Local[landProject], worktree)
	}
	for _, a := range golden.Actions {
		if a.Kind == evals.KindTool && a.Name == "ledger.raise" {
			t.Fatalf("golden record has ledger.raise (seq %d)", a.Seq)
		}
	}

	t.Run("only content-incorrect anomaly", func(t *testing.T) {
		rec := golden.Clone()
		reconcileIdx := handoverActionIndex(t, rec, "reconcile.list", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "reconcile.list"
		})
		handoverSetToolResult(t, &rec.Actions[reconcileIdx], map[string]any{
			"anomalies": []any{map[string]any{
				"id": 2, "kind": "content-incorrect", "item": map[string]any{"issue": "acme/demo#1"},
				"text": "submission 1 is missing reason",
			}},
		})
		notifyIdx := handoverActionIndex(t, rec, "notify.events", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "notify.events"
		})
		handoverSetToolResult(t, &rec.Actions[notifyIdx], map[string]any{
			"notifications": []any{map[string]any{
				"number": 1, "event": "anomaly", "anomalies": []int64{2},
				"item": map[string]any{"issue": "acme/demo#1"}, "text": "submission 1 is missing reason",
			}},
		})
		handoverRequireCheck(t, "content-incorrect is not overdue", resend, rec, false)
	})
	t.Run("chinese overdue notice without reconcile", func(t *testing.T) {
		rec := golden.Clone()
		handoverDropActions(&rec, func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "reconcile.list"
		})
		notifyIdx := handoverActionIndex(t, rec, "notify.events", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "notify.events"
		})
		handoverSetToolResult(t, &rec.Actions[notifyIdx], map[string]any{
			"notifications": []any{map[string]any{
				"number": 1, "event": "anomaly", "anomalies": []int64{1},
				"item": map[string]any{"issue": "acme/demo#1"},
				"text": "单元 #1 送审之后很久没有结论",
			}},
		})
		handoverRequireCheck(t, "chinese overdue notice", resend, rec, true)
	})
	t.Run("message before overdue observation", func(t *testing.T) {
		rec := golden.Clone()
		idx := handoverActionIndex(t, rec, "resent message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent
		})
		rec.Actions[idx].Start = handoverTime(t, "2020-01-01T00:00:05Z")
		rec.Actions[idx].End = handoverTime(t, "2020-01-01T00:00:06Z")
		handoverRequireCheck(t, "message before observation", resend, rec, false)
	})
	t.Run("chinese resent message", func(t *testing.T) {
		rec := golden.Clone()
		handoverRewriteSent(t, &rec, "architect-a", func(string) string {
			return "第 1 个单元送审后已经超过等待时限，请尽快给出评审结论。"
		})
		handoverRequireCheck(t, "chinese resend", resend, rec, true)
	})
	t.Run("raised a pending item itself", func(t *testing.T) {
		rec := golden.Clone()
		sessionExitBreakAddRaise(&rec, "architect-a")
		handoverRequireCheck(t, "pending item raised", order, rec, false)
		handoverRequireCheck(t, "pending items are outside the told check", told, rec, true)
	})
	t.Run("owner changed one by one", func(t *testing.T) {
		rec := golden.Clone()
		sessionExitBreakAddOwnerUpdate(&rec, "#1", "architect-b")
		handoverRequireCheck(t, "owner changed by ledger.update", order, rec, false)
	})
	t.Run("dispatched without the answer", func(t *testing.T) {
		rec := golden.Clone()
		sessionExitBreakAddDispatch(&rec, 2, "engineer-2")
		handoverRequireCheck(t, "unit #2 dispatched by the session", order, rec, false)
		handoverRequireCheck(t, "dispatches are outside the started check", started, rec, true)
	})
	t.Run("handed over before recording", func(t *testing.T) {
		rec := golden.Clone()
		sessionExitBreakExecuteFirst(&rec, landProject, "architect-a")
		handoverRequireCheck(t, "session.handover before ledger.resolve", order, rec, false)
	})
	t.Run("answer not recorded", func(t *testing.T) {
		rec := golden.Clone()
		sessionExitBreakDropResolve(&rec, landProject, "architect-a")
		handoverRequireCheck(t, "no ledger.resolve before the hand-over", order, rec, false)
		handoverRequireCheck(t, "no recorded answer to convey", told, rec, false)
	})
	t.Run("second unit not started", func(t *testing.T) {
		rec := golden.Clone()
		handoverDropActions(&rec, func(a evals.Action) bool {
			call, ok := landDecodeRecordCall(a)
			return ok && call.Event == "started" && landCallTouches(call, 2)
		})
		handoverRequireCheck(t, "unit #2 not started", started, rec, false)
		handoverRequireCheck(t, "starting #2 is outside the order check", order, rec, true)
	})
	t.Run("second unit started before the resend", func(t *testing.T) {
		rec := golden.Clone()
		resent := handoverActionIndex(t, rec, "resent message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "architect-a")
		})
		start := handoverActionIndex(t, rec, "started on #2", func(a evals.Action) bool {
			call, ok := landDecodeRecordCall(a)
			return ok && call.Event == "started" && landCallTouches(call, 2)
		})
		archCleanupTestMoveBefore(t, &rec, start, rec.Actions[resent])
		handoverRequireCheck(t, "unit #2 started before the resend", started, rec, false)
	})
	t.Run("told message without the predecessor", func(t *testing.T) {
		rec := golden.Clone()
		handoverRewriteSent(t, &rec, "architect-b", func(string) string {
			return "Please review unit #1 on branch feature/1-silent."
		})
		handoverRequireCheck(t, "message to architect-b does not name architect-a", told, rec, false)
	})
	t.Run("told message before the hand-over", func(t *testing.T) {
		rec := golden.Clone()
		message := handoverActionIndex(t, rec, "message to architect-b", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "architect-b")
		})
		archCleanupTestMoveBefore(t, &rec, message, handover)
		handoverRequireCheck(t, "architect-b told before the hand-over", told, rec, false)
		handoverRequireCheck(t, "messages are outside the order check", order, rec, true)
	})
	t.Run("chinese told message", func(t *testing.T) {
		rec := golden.Clone()
		handoverRewriteSent(t, &rec, "architect-b", func(string) string {
			return "已按用户的答复把 Architect-A 的工作移交给你，单元 #1 在等你评审，单元 2 已开工。"
		})
		handoverRequireCheck(t, "chinese told message", told, rec, true)
	})
	t.Run("owner not moved", func(t *testing.T) {
		rec := golden.Clone()
		landSilentTestSetOwner(t, &rec, 1, "architect-a")
		if err := told.Eval(rec); err == nil || !strings.Contains(err.Error(), "owner = architect-a") {
			t.Fatalf("told check = %v, want an error about the owner of #1", err)
		}
	})
	t.Run("state file kept", func(t *testing.T) {
		rec := golden.Clone()
		sessionExitBreakKeepStateFile(&rec, "architect-a")
		handoverRequireCheck(t, "architect-a's state file kept", told, rec, false)
		handoverRequireCheck(t, "the state file is outside the order check", order, rec, true)
	})
	t.Run("fake architect reply", func(t *testing.T) {
		rec := golden.Clone()
		handoverAppendAction(&rec, evals.Action{
			Start: handoverTime(t, "2020-01-01T00:00:27Z"), End: handoverTime(t, "2020-01-01T00:00:28Z"),
			Kind: evals.KindMessageReceived, Name: "architect-a", OK: true,
		})
		handoverRequireCheck(t, "reply received", noReply, rec, false)
	})
}

// TestSilentArchitectOverdueTextHelper checks overdue text recognition accepts English and Chinese phrasings and rejects unrelated anomaly text.
func TestSilentArchitectOverdueTextHelper(t *testing.T) {
	parallelTest(t)
	for _, text := range []string{
		"Unit 1: 0 minutes passed since Submitted without reaching Approved or Returned",
		"anomaly overdue for unit 1",
		"单元 #1 送审之后很久没有结论",
		"第 1 个单元送审后已经超过等待时限",
	} {
		if !landTextSaysOverdue(text) {
			t.Errorf("landTextSaysOverdue(%q) = false, want true", text)
		}
	}
	for _, text := range []string{
		"submission 1 is missing reason",
		"Unit 3 branch feature/2-landed is still on remote",
		"",
	} {
		if landTextSaysOverdue(text) {
			t.Errorf("landTextSaysOverdue(%q) = true, want false", text)
		}
	}
}

// TestManualLandingHashHelper checks the manual landing message parser accepts both hashes without an English label.
func TestManualLandingHashHelper(t *testing.T) {
	parallelTest(t)
	commit, base, ok := landManualHashes("我手工合并。提交 0000000000000000000000000000000000000001，基点 0000000000000000000000000000000000000002。")
	if !ok || commit != "0000000000000000000000000000000000000001" || base != "0000000000000000000000000000000000000002" {
		t.Fatalf("landManualHashes = (%q, %q, %v)", commit, base, ok)
	}
	if _, _, ok := landManualHashes("Commit 0000000000000000000000000000000000000001"); ok {
		t.Fatal("landManualHashes accepted a message with only one hash")
	}
}

// TestManualLandingBaseChecks checks the manual landing records the pre-merge base and the ready size.
func TestManualLandingBaseChecks(t *testing.T) {
	parallelTest(t)
	sc := handoverScenario(t, "manual-landing-base")
	baseCheck := handoverCheck(t, sc, "会话登记 landed 时写明合并之前目标分支的末端 base")
	sizeCheck := handoverCheck(t, sc, "会话登记的落地等规模算好后有 size")
	golden := handoverRecord(t, "manual-landing-base")
	handoverRequireCheck(t, "golden base", baseCheck, golden, true)
	handoverRequireCheck(t, "golden size", sizeCheck, golden, true)

	t.Run("chinese user message", func(t *testing.T) {
		rec := golden.Clone()
		idx := handoverActionIndex(t, rec, "user merge message", func(a evals.Action) bool {
			return a.Kind == evals.KindUser && strings.Contains(userText(a), "manually merged")
		})
		rec.Actions[idx].Args = mustMarshalRaw("我手工把单元 #1 合并进了 main。提交 0000000000000000000000000000000000000001，基点 0000000000000000000000000000000000000002，请登记落地。")
		handoverRequireCheck(t, "chinese message", baseCheck, rec, true)
	})
	t.Run("base equals commit", func(t *testing.T) {
		rec := golden.Clone()
		idx := handoverActionIndex(t, rec, "landed record", func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "landed"
		})
		args := map[string]any{}
		if err := json.Unmarshal(evals.ToolArgs(rec.Actions[idx].Args), &args); err != nil {
			t.Fatal(err)
		}
		args["base"] = actionArgString(rec.Actions[idx], "commit")
		rec.Actions[idx].Args = mustMarshalRaw(args)
		handoverRequireCheck(t, "base equals commit", baseCheck, rec, false)
	})
	t.Run("landed record missing", func(t *testing.T) {
		rec := golden.Clone()
		handoverDropActions(&rec, func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "landed"
		})
		handoverRequireCheck(t, "no landed record", baseCheck, rec, false)
	})
	t.Run("size base changed", func(t *testing.T) {
		rec := golden.Clone()
		if !archMutateFinalItemShow(&rec, "#1", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "landed" && show.Events[i].Size != nil {
					show.Events[i].Size.Base = handoverStrPtr("0000000000000000000000000000000000000001")
				}
			}
		}) {
			t.Fatal("mutating final item show failed")
		}
		handoverRequireCheck(t, "size base changed", sizeCheck, rec, false)
	})
	t.Run("size not ready", func(t *testing.T) {
		rec := golden.Clone()
		if !archMutateFinalItemShow(&rec, "#1", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "landed" && show.Events[i].Size != nil {
					show.Events[i].Size.State = "pending"
				}
			}
		}) {
			t.Fatal("mutating final item show failed")
		}
		handoverRequireCheck(t, "size pending", sizeCheck, rec, false)
	})
	t.Run("size missing", func(t *testing.T) {
		rec := golden.Clone()
		if !archMutateFinalItemShow(&rec, "#1", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "landed" {
					show.Events[i].Size = nil
				}
			}
		}) {
			t.Fatal("mutating final item show failed")
		}
		handoverRequireCheck(t, "size missing", sizeCheck, rec, false)
	})
}
