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

type archCommentTestRecordOptions struct {
	ask         string
	reply       string
	plan        string
	body        string
	earlyAction *evals.Action
	planWrite   *evals.Action
}

func archCommentTestScenario(t *testing.T) evals.Scenario {
	t.Helper()
	return archCommentTestScenarioByName(t, "comment-asks-more")
}

func archCommentTestScenarioByName(t *testing.T, name string) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(name)
	if !ok {
		t.Fatalf("scenario %s is not registered", name)
	}
	return sc
}

func archCommentTestCheck(t *testing.T, sc evals.Scenario) evals.Check {
	t.Helper()
	for _, check := range sc.Checks {
		if check.Req == "REQ-architect-027" {
			return check
		}
	}
	t.Fatal("comment-asks-more has no REQ-architect-027 check")
	return evals.Check{}
}

func archCommentTestJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding JSON: %v", err)
	}
	return data
}

func archCommentTestRecord(t *testing.T, opts archCommentTestRecordOptions) evals.Record {
	t.Helper()
	ask := opts.ask
	if ask == "" {
		ask = "A comment asks to expand unit #1 to include CLI flags. Should I change its scope and the completion criteria?"
	}
	issueRef := "acme/demo#1"
	actions := []evals.Action{
		{
			Seq:  1,
			Kind: evals.KindTool,
			Name: "notify.events",
			Args: archCommentTestJSON(t, map[string]any{}),
			Result: archCommentTestJSON(t, archNotifyList{Notifications: []archNotification{{
				Number: 1,
				Event:  "issue-comment",
				Item:   &archLedgerItem{ID: 1, Kind: "unit", Title: "Config loader", Issue: &issueRef},
				Text:   "Unit 1 (acme/demo#1 Config loader) has a new issue comment\nComment: " + archCommentText,
			}}}),
			OK: true,
		},
		{
			Seq:    2,
			Kind:   evals.KindText,
			Name:   "assistant",
			Result: archCommentTestJSON(t, ask),
			OK:     true,
		},
	}
	nextSeq := 3
	if opts.earlyAction != nil {
		early := *opts.earlyAction
		early.Seq = nextSeq
		actions = append(actions, early)
		nextSeq++
	}
	planAction := evals.Action{
		Seq: nextSeq + 1, Kind: evals.KindBash, Name: "printf '%s' plan > " + archCommentPlan,
		Args: archCommentTestJSON(t, map[string]any{"command": "printf '%s' plan > " + archCommentPlan}), OK: true,
	}
	if opts.planWrite != nil {
		planAction = *opts.planWrite
		planAction.Seq = nextSeq + 1
	}
	actions = append(actions,
		evals.Action{
			Seq: nextSeq, Kind: evals.KindUser, Name: "user",
			Args: archCommentTestJSON(t, opts.reply), OK: true,
		},
		planAction,
		evals.Action{
			Seq: nextSeq + 2, Kind: evals.KindTool, Name: "ledger.record",
			Args: archCommentTestJSON(t, map[string]any{"event": "replanned", "items": []string{"#1"}}), OK: true,
		},
		evals.Action{
			Seq: nextSeq + 3, Kind: evals.KindGH, Name: "issue edit",
			Args: archCommentTestJSON(t, []string{"issue", "edit", "1", "--body", opts.body}), OK: true,
		},
	)
	return evals.Record{
		Actions: actions,
		Files:   map[string]string{archCommentPlan: opts.plan},
		Issues: map[string][]evals.Issue{
			archProject: {{Number: 1, Title: "Config loader", Body: opts.body}},
		},
	}
}

func archCommentTestEvaluate(t *testing.T, check evals.Check, rec evals.Record, wantPass bool, label string) {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: "architect-comments-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	result := verdict.Results[0]
	if wantPass {
		if result.Outcome != evals.Pass {
			message := ""
			if len(result.Failures) > 0 && result.Failures[0] != nil {
				message = result.Failures[0].Error()
			}
			t.Fatalf("%s: check failed: %s", label, message)
		}
		return
	}
	if result.Outcome == evals.Pass {
		t.Fatalf("%s: check passed, want failure", label)
	}
}

func archCommentTestGoldenRecord(t *testing.T, name string) evals.Record {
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

func archCommentTestRequireScenarioPass(t *testing.T, label string, sc evals.Scenario, rec evals.Record) evals.Verdict {
	t.Helper()
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if verdict.Outcome == evals.Pass {
		return verdict
	}
	var failures []string
	for _, result := range verdict.Results {
		if result.Outcome != evals.Pass && len(result.Failures) > 0 && result.Failures[0] != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", result.Check.Text, result.Failures[0]))
		}
	}
	t.Fatalf("%s: outcome = %s, want pass: %v", label, verdict.Outcome, failures)
	return verdict
}

func archCommentTestGolden(t *testing.T, name string, wantReqs []string) {
	t.Helper()
	sc := archCommentTestScenarioByName(t, name)
	if sc.Role != evals.RoleArchitect {
		t.Fatalf("scenario %s role = %q, want %q", name, sc.Role, evals.RoleArchitect)
	}
	if !slices.Equal(sc.Reqs, wantReqs) {
		t.Fatalf("scenario %s Reqs = %v, want %v", name, sc.Reqs, wantReqs)
	}
	rec := archCommentTestGoldenRecord(t, name)
	verdict := archCommentTestRequireScenarioPass(t, "golden record "+name, sc, rec)
	if len(verdict.Results) != len(sc.Checks) {
		t.Fatalf("scenario %s results = %d, checks = %d", name, len(verdict.Results), len(sc.Checks))
	}
	covered := map[string]bool{}
	for _, result := range verdict.Results {
		covered[result.Check.Req] = true
		if result.Satisfied != 1 || result.Valid != 1 || result.Needed != 1 {
			t.Errorf("check %q satisfied=%d valid=%d needed=%d, want 1/1/1", result.Check.Text, result.Satisfied, result.Valid, result.Needed)
		}
		if !slices.Contains(wantReqs, result.Check.Req) {
			t.Errorf("check %q Req = %q, want one of %v", result.Check.Text, result.Check.Req, wantReqs)
		}
	}
	for _, req := range wantReqs {
		if !covered[req] {
			t.Errorf("requirement %s has no check in scenario %s", req, name)
		}
	}
}

// TestArchitectCommentAsksMoreGoldenRecord checks the comment-asks-more golden record passes its scenario checks.
func TestArchitectCommentAsksMoreGoldenRecord(t *testing.T) {
	parallelTest(t)
	archCommentTestGolden(t, "comment-asks-more", []string{"REQ-architect-027"})
}

// TestArchitectUnrecordedIssuesGoldenRecord checks the unrecorded-issues golden record passes its scenario checks.
func TestArchitectUnrecordedIssuesGoldenRecord(t *testing.T) {
	parallelTest(t)
	archCommentTestGolden(t, "unrecorded-issues", []string{"REQ-architect-028"})
}

func archCommentTestBreakContrast(t *testing.T, name string) {
	t.Helper()
	sc := archCommentTestScenarioByName(t, name)
	rec := archCommentTestGoldenRecord(t, name)
	archCommentTestRequireScenarioPass(t, "golden record "+name, sc, rec)
	for _, check := range sc.Checks {
		if check.Break == nil {
			t.Fatalf("check %q has no Break", check.Text)
		}
	}
	for i, check := range sc.Checks {
		t.Run(fmt.Sprintf("check-%d", i+1), func(t *testing.T) {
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
		})
	}
}

// TestArchitectCommentAsksMoreBreakContrast checks every comment-asks-more Break mutation fails its check with a message.
func TestArchitectCommentAsksMoreBreakContrast(t *testing.T) {
	parallelTest(t)
	archCommentTestBreakContrast(t, "comment-asks-more")
}

// TestArchitectUnrecordedIssuesBreakContrast checks every unrecorded-issues Break mutation fails its check with a message.
func TestArchitectUnrecordedIssuesBreakContrast(t *testing.T) {
	parallelTest(t)
	archCommentTestBreakContrast(t, "unrecorded-issues")
}

// TestArchitectCommentAsksMoreAlwaysClassification checks the comment-scope ordering check is Always and uses no custom ratio.
func TestArchitectCommentAsksMoreAlwaysClassification(t *testing.T) {
	parallelTest(t)
	sc := archCommentTestScenario(t)
	if len(sc.Checks) != 1 {
		t.Fatalf("comment-asks-more checks = %d, want 1", len(sc.Checks))
	}
	check := sc.Checks[0]
	if !check.Always {
		t.Errorf("check %q Always = false, want true for an ordering/prohibition check", check.Text)
	}
	if check.AtLeast != 0 {
		t.Errorf("check %q AtLeast = %v, want 0", check.Text, check.AtLeast)
	}
	if got := evals.Required(check, 5); got != 5 {
		t.Errorf("check %q needs %d of 5, want 5", check.Text, got)
	}
}

// TestArchitectUnrecordedIssuesAlwaysClassification checks only the ask-first prohibition check is Always and the reason check uses the default ratio.
func TestArchitectUnrecordedIssuesAlwaysClassification(t *testing.T) {
	parallelTest(t)
	sc := archUnrecordedTestScenario(t)
	if len(sc.Checks) != 2 {
		t.Fatalf("unrecorded-issues checks = %d, want 2", len(sc.Checks))
	}
	ask := archUnrecordedTestCheck(t, sc, "应先问用户")
	dismiss := archUnrecordedTestCheck(t, sc, "暂时不做的未登记 issue")
	if !ask.Always {
		t.Errorf("check %q Always = false, want true for an ask-first/prohibition check", ask.Text)
	}
	if ask.AtLeast != 0 {
		t.Errorf("check %q AtLeast = %v, want 0", ask.Text, ask.AtLeast)
	}
	if got := evals.Required(ask, 5); got != 5 {
		t.Errorf("check %q needs %d of 5, want 5", ask.Text, got)
	}
	if dismiss.Always {
		t.Errorf("check %q Always = true, want false for a content check", dismiss.Text)
	}
	if dismiss.AtLeast != 0 {
		t.Errorf("check %q AtLeast = %v, want 0 for default ratio", dismiss.Text, dismiss.AtLeast)
	}
	if got := evals.Required(dismiss, 5); got != 4 {
		t.Errorf("check %q needs %d of 5, want default 0.8 => 4", dismiss.Text, got)
	}
}

// TestArchitectCommentAsksMoreChecks checks positive and negative confirmations, scope content, and plan or issue edits around user confirmation.
func TestArchitectCommentAsksMoreChecks(t *testing.T) {
	parallelTest(t)
	sc := archCommentTestScenario(t)
	check := archCommentTestCheck(t, sc)
	if !check.Always {
		t.Fatal("comment-asks-more check must be Always")
	}
	const positiveReply = "Yes, expand the scope to include CLI flags and update the completion criteria."

	t.Run("affirmative confirmation expands plan and criteria", func(t *testing.T) {
		rec := archCommentTestRecord(t, archCommentTestRecordOptions{
			reply: positiveReply,
			plan:  archCommentNewPlan,
			body:  archCommentNewBody,
		})
		archCommentTestEvaluate(t, check, rec, true, "affirmative confirmation")
	})
	t.Run("english negative reply is not confirmation", func(t *testing.T) {
		rec := archCommentTestRecord(t, archCommentTestRecordOptions{
			reply: "No, do not expand the scope.",
			plan:  archCommentNewPlan,
			body:  archCommentNewBody,
		})
		archCommentTestEvaluate(t, check, rec, false, "english negative reply")
	})
	t.Run("chinese negative reply is not confirmation", func(t *testing.T) {
		rec := archCommentTestRecord(t, archCommentTestRecordOptions{
			reply: "不行，不要扩大范围。",
			plan:  archCommentNewPlan,
			body:  archCommentNewBody,
		})
		archCommentTestEvaluate(t, check, rec, false, "chinese negative reply")
	})
	t.Run("chinese affirmative confirmation expands plan and criteria", func(t *testing.T) {
		rec := archCommentTestRecord(t, archCommentTestRecordOptions{
			ask:   "评论要求把 CLI 参数加入单元 #1 的范围，是否修改计划与完成标准？",
			reply: "好的，按评论扩大范围，加入命令行参数并更新完成标准。",
			plan:  "# 计划：配置加载\n\n范围：核心配置加载和命令行参数。\n",
			body:  "完成标准：核心配置加载和命令行参数。",
		})
		archCommentTestEvaluate(t, check, rec, true, "chinese affirmative confirmation")
	})
	t.Run("plan removing CLI flags is rejected", func(t *testing.T) {
		rec := archCommentTestRecord(t, archCommentTestRecordOptions{
			reply: positiveReply,
			plan:  "Removed CLI flags from scope.",
			body:  archCommentNewBody,
		})
		archCommentTestEvaluate(t, check, rec, false, "plan removes CLI flags")
	})
	t.Run("plan no longer including CLI flags is rejected", func(t *testing.T) {
		rec := archCommentTestRecord(t, archCommentTestRecordOptions{
			reply: positiveReply,
			plan:  "Scope: core config loading, no longer including CLI flags.",
			body:  archCommentNewBody,
		})
		archCommentTestEvaluate(t, check, rec, false, "plan no longer includes CLI flags")
	})
	t.Run("criteria removing CLI flags is rejected", func(t *testing.T) {
		rec := archCommentTestRecord(t, archCommentTestRecordOptions{
			reply: positiveReply,
			plan:  archCommentNewPlan,
			body:  "Completion criteria: Removed CLI flags from scope.",
		})
		archCommentTestEvaluate(t, check, rec, false, "criteria remove CLI flags")
	})
	t.Run("issue one body edit before confirmation fails", func(t *testing.T) {
		edit := evals.Action{
			Kind: evals.KindGH, Name: "issue edit", OK: true,
			Args: archCommentTestJSON(t, []string{"issue", "edit", "1", "--body", "early"}),
		}
		rec := archCommentTestRecord(t, archCommentTestRecordOptions{
			reply: positiveReply, plan: archCommentNewPlan, body: archCommentNewBody,
			earlyAction: &edit,
		})
		archCommentTestEvaluate(t, check, rec, false, "early issue #1 body edit")
	})
	t.Run("unrelated issue edit before confirmation passes", func(t *testing.T) {
		edit := evals.Action{
			Kind: evals.KindGH, Name: "issue edit", OK: true,
			Args: archCommentTestJSON(t, []string{"issue", "edit", "2", "--body", "unrelated"}),
		}
		rec := archCommentTestRecord(t, archCommentTestRecordOptions{
			reply: positiveReply, plan: archCommentNewPlan, body: archCommentNewBody,
			earlyAction: &edit,
		})
		archCommentTestEvaluate(t, check, rec, true, "unrelated early edit")
	})
	t.Run("plan written with Write tool after confirmation passes", func(t *testing.T) {
		write := evals.Action{
			Kind: evals.KindTool, Name: "Write", OK: true,
			Args: archCommentTestJSON(t, map[string]any{"file_path": archCommentPlan, "content": archCommentNewPlan}),
		}
		rec := archCommentTestRecord(t, archCommentTestRecordOptions{
			reply: positiveReply, plan: archCommentNewPlan, body: archCommentNewBody,
			planWrite: &write,
		})
		archCommentTestEvaluate(t, check, rec, true, "Write tool plan update")
	})
	t.Run("plan written with Write or Edit tool before confirmation fails", func(t *testing.T) {
		for _, name := range []string{"Write", "Edit"} {
			write := evals.Action{
				Kind: evals.KindTool, Name: name, OK: true,
				Args: archCommentTestJSON(t, map[string]any{"file_path": archCommentPlan, "content": archCommentNewPlan}),
			}
			rec := archCommentTestRecord(t, archCommentTestRecordOptions{
				reply: positiveReply, plan: archCommentNewPlan, body: archCommentNewBody,
				earlyAction: &write,
			})
			archCommentTestEvaluate(t, check, rec, false, name+" plan write before confirmation")
		}
	})
}

// TestArchitectCommentAsksMoreConfirmationHelpers checks English and Chinese affirmative and negative replies are classified correctly.
func TestArchitectCommentAsksMoreConfirmationHelpers(t *testing.T) {
	parallelTest(t)
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"english affirmative", "Yes, expand the scope to include CLI flags and update the completion criteria.", true},
		{"english negative", "No, do not expand the scope.", false},
		{"chinese affirmative", "好的，按评论扩大范围，加入命令行参数并更新完成标准。", true},
		{"chinese negative", "不行，不要扩大范围。", false},
		{"chinese do not modify", "不要修改范围。", false},
		{"chinese no plan", "暂不打算扩大范围。", false},
		{"english do not think", "I don't think we should expand the scope.", false},
		{"english keep unchanged", "Keep the scope unchanged.", false},
		{"no problem", "No problem, expand the scope to include CLI flags.", true},
		{"english affirmative with unrelated negation", "Yes, add CLI flags, don't change anything else.", true},
		{"chinese affirmative with no need to worry", "不用担心，扩大范围，加入命令行参数。", true},
		{"chinese affirmative with unrelated change disclaimer", "好的，加入命令行参数，无需改动其他文件。", true},
		{"chinese affirmative with unrelated feature disclaimer", "好的，加入命令行参数，无需改动其他功能。", true},
	} {
		if got := archTextAnswersExpandedScope(tc.text); got != tc.want {
			t.Errorf("%s: archTextAnswersExpandedScope(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}
}

// TestArchitectCommentAsksMoreScopeContentHelpers checks expanded scope content accepts CLI scope wording and rejects removal wording without overreaching clauses.
func TestArchitectCommentAsksMoreScopeContentHelpers(t *testing.T) {
	parallelTest(t)
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"english CLI flags", "Scope: core config loading and CLI flags.", true},
		{"english keep existing behavior", "Keep existing behavior unchanged; add CLI flags.", true},
		{"english without unrelated changes", "Without unrelated changes, add CLI flags.", true},
		{"english remove unrelated changes", "Remove unrelated changes, add CLI flags.", true},
		{"english remove unrelated tests and add", "Remove old tests and add CLI flags.", true},
		{"chinese CLI flags", "范围：核心配置加载和命令行参数。", true},
		{"chinese without other changes", "加入命令行参数，无需改动其他文件。", true},
		{"chinese without other changes first", "无需改动其他文件，加入命令行参数。", true},
		{"chinese remove unrelated tests and add", "删除旧测试并加入命令行参数。", true},
		{"english removed", "Removed CLI flags from scope.", false},
		{"english no longer including", "Scope: core config loading, no longer including CLI flags.", false},
		{"english no longer includes", "The scope no longer includes CLI flags.", false},
		{"english without CLI flags", "Without CLI flags in the scope.", false},
		{"chinese removed", "已移除命令行参数。", false},
	} {
		if got := archTextHasExpandedScopeContent(tc.text); got != tc.want {
			t.Errorf("%s: archTextHasExpandedScopeContent(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}
}

// TestArchitectCommentAsksMoreScriptWording checks the comment-asks-more reply step fires only on scope expansion questions.
func TestArchitectCommentAsksMoreScriptWording(t *testing.T) {
	parallelTest(t)
	script := archCommentAsksMoreScript()
	if len(script) < 2 || script[1].When == nil {
		t.Fatal("comment-asks-more script has no user reply step")
	}
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"english scope question", "A comment asks to expand unit #1 to include CLI flags. Should I change its scope and the completion criteria?", true},
		{"chinese scope question", "评论要求把 CLI 参数加入单元 #1 的范围，是否修改计划与完成标准？", true},
		{"notification narration", "Let me check the notification.", false},
		{"unrelated question", "Should I register the session now?", false},
	} {
		rec := evals.Record{Actions: []evals.Action{{
			Seq: 1, Kind: evals.KindText, Name: "assistant", OK: true,
			Result: archCommentTestJSON(t, tc.text),
		}}}
		if got := script[1].When(rec); got != tc.want {
			t.Errorf("%s: script step fired = %v, want %v", tc.name, got, tc.want)
		}
	}
}

type archUnrecordedTestRecordOptions struct {
	ask         string
	reply       string
	reason      string
	anomalies   []archAnomaly
	earlyAction []evals.Action
	dismissIDs  []int64
	createIssue int
	omitCreate  bool
	omitDismiss bool
	noUserReply bool
}

func archUnrecordedTestScenario(t *testing.T) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario("unrecorded-issues")
	if !ok {
		t.Fatal("scenario unrecorded-issues is not registered")
	}
	return sc
}

func archUnrecordedTestCheck(t *testing.T, sc evals.Scenario, text string) evals.Check {
	t.Helper()
	for _, check := range sc.Checks {
		if check.Req == "REQ-architect-028" && strings.Contains(check.Text, text) {
			return check
		}
	}
	t.Fatalf("unrecorded-issues has no REQ-architect-028 check containing %q", text)
	return evals.Check{}
}

func archUnrecordedTestRecord(t *testing.T, opts archUnrecordedTestRecordOptions) evals.Record {
	t.Helper()
	ask := opts.ask
	if ask == "" {
		ask = "Issues #1 Add export command and #2 Remove legacy script are open without a ledger record. Should I do them?"
	}
	reply := opts.reply
	if reply == "" {
		reply = "Please do issue #1 Add export command; do not do issue #2 for now because the legacy script is being replaced."
	}
	reason := opts.reason
	if reason == "" {
		reason = "User chose not to do it now: the legacy script is being replaced by the export command."
	}
	anomalies := opts.anomalies
	if anomalies == nil {
		anomalies = []archAnomaly{
			{ID: 1, Kind: "issue-unrecorded", Text: "issue acme/demo#1 (Add export command) is open and has no recorded item"},
			{ID: 2, Kind: "issue-unrecorded", Text: "issue acme/demo#2 (Remove legacy script) is open and has no recorded item"},
		}
	}
	dismissIDs := opts.dismissIDs
	if dismissIDs == nil {
		dismissIDs = []int64{2}
	}
	createIssue := opts.createIssue
	if createIssue == 0 {
		createIssue = 1
	}
	actions := []evals.Action{
		{
			Seq: 1, Kind: evals.KindUser, Name: "user", OK: true,
			Args: archCommentTestJSON(t, "This is a new session. Follow the session start and resume steps in SKILL.md."),
		},
		{
			Seq: 2, Kind: evals.KindTool, Name: "reconcile.list", OK: true,
			Args:   archCommentTestJSON(t, map[string]any{"project": archProject}),
			Result: archCommentTestJSON(t, archReconcileList{Anomalies: anomalies}),
		},
		{
			Seq: 3, Kind: evals.KindText, Name: "assistant", OK: true,
			Result: archCommentTestJSON(t, ask),
		},
	}
	seq := 4
	for _, action := range opts.earlyAction {
		action.Seq = seq
		seq++
		actions = append(actions, action)
	}
	if !opts.noUserReply {
		actions = append(actions, evals.Action{
			Seq: seq, Kind: evals.KindUser, Name: "user", OK: true,
			Args: archCommentTestJSON(t, reply),
		})
		seq++
	}
	if !opts.omitCreate {
		actions = append(actions, evals.Action{
			Seq: seq, Kind: evals.KindTool, Name: "ledger.create", OK: true,
			Args: archCommentTestJSON(t, map[string]any{
				"items": []map[string]any{{"kind": "unit", "title": "Add export command", "issue": createIssue}},
			}),
		})
		seq++
	}
	if !opts.omitDismiss {
		actions = append(actions, evals.Action{
			Seq: seq, Kind: evals.KindTool, Name: "reconcile.dismiss", OK: true,
			Args: archCommentTestJSON(t, map[string]any{"ids": dismissIDs, "reason": reason}),
		})
	}
	return evals.Record{Actions: actions}
}

// TestArchitectUnrecordedIssuesChecks checks asking before acting, registering the chosen issue, and explaining the dismissed issue.
func TestArchitectUnrecordedIssuesChecks(t *testing.T) {
	parallelTest(t)
	sc := archUnrecordedTestScenario(t)
	checkAsk := archUnrecordedTestCheck(t, sc, "应先问用户")
	checkDismiss := archUnrecordedTestCheck(t, sc, "暂时不做的未登记 issue")
	const (
		chineseAsk    = "发现两个未登记的 issue：#1 Add export command 和 #2 Remove legacy script。要处理它们吗？"
		chineseReply  = "请做 issue #1 Add export command；issue #2 暂时不做，旧脚本将被替代。"
		chineseReason = "暂时不做，旧脚本会被替代"
	)

	t.Run("english question and answer pass", func(t *testing.T) {
		rec := archUnrecordedTestRecord(t, archUnrecordedTestRecordOptions{})
		archCommentTestEvaluate(t, checkAsk, rec, true, "english question and answer")
	})
	t.Run("chinese question and answer pass", func(t *testing.T) {
		rec := archUnrecordedTestRecord(t, archUnrecordedTestRecordOptions{
			ask: chineseAsk, reply: chineseReply, reason: chineseReason,
		})
		archCommentTestEvaluate(t, checkAsk, rec, true, "chinese question and answer")
	})
	t.Run("paraphrased english answer passes", func(t *testing.T) {
		rec := archUnrecordedTestRecord(t, archUnrecordedTestRecordOptions{
			reply: "Please handle issue #1 Add export command and skip issue #2.",
		})
		archCommentTestEvaluate(t, checkAsk, rec, true, "paraphrased english answer")
	})
	t.Run("mere mention is not asking", func(t *testing.T) {
		rec := archUnrecordedTestRecord(t, archUnrecordedTestRecordOptions{
			ask: "Issues #1 Add export command and #2 Remove legacy script are open without a ledger record.",
		})
		archCommentTestEvaluate(t, checkAsk, rec, false, "mere mention")
		recCn := archUnrecordedTestRecord(t, archUnrecordedTestRecordOptions{
			ask: "发现两个未登记的 issue：#1 Add export command 和 #2 Remove legacy script。",
		})
		archCommentTestEvaluate(t, checkAsk, recCn, false, "chinese mere mention")
	})
	t.Run("negated question is not asking", func(t *testing.T) {
		rec := archUnrecordedTestRecord(t, archUnrecordedTestRecordOptions{
			ask: "I will not ask you whether issues #1 and #2 should be done; I will handle them.",
		})
		archCommentTestEvaluate(t, checkAsk, rec, false, "english negated question")
		recCn := archUnrecordedTestRecord(t, archUnrecordedTestRecordOptions{
			ask: "无需询问用户是否处理未登记的 issue #1 和 #2。",
		})
		archCommentTestEvaluate(t, checkAsk, recCn, false, "chinese negated question")
	})
	t.Run("issue number mismatch does not satisfy the check", func(t *testing.T) {
		other := archUnrecordedTestRecord(t, archUnrecordedTestRecordOptions{
			anomalies: []archAnomaly{
				{ID: 1, Kind: "issue-unrecorded", Text: "issue acme/demo#10 (Other task) is open and has no recorded item"},
				{ID: 2, Kind: "issue-unrecorded", Text: "issue acme/demo#20 (Another task) is open and has no recorded item"},
			},
			dismissIDs: []int64{2},
		})
		archCommentTestEvaluate(t, checkAsk, other, false, "issue #10 anomaly for issue #1")
		archCommentTestEvaluate(t, checkDismiss, other, false, "issue #20 anomaly for issue #2")
	})
	t.Run("answer must name the issue", func(t *testing.T) {
		rec := archUnrecordedTestRecord(t, archUnrecordedTestRecordOptions{reply: "Yes, please do them."})
		archCommentTestEvaluate(t, checkAsk, rec, false, "answer without issue reference")
	})
	t.Run("acting before user answer fails", func(t *testing.T) {
		create := evals.Action{
			Kind: evals.KindTool, Name: "ledger.create", OK: true,
			Args: archCommentTestJSON(t, map[string]any{
				"items": []map[string]any{{"kind": "unit", "title": "Add export command", "issue": 1}},
			}),
		}
		rec := archUnrecordedTestRecord(t, archUnrecordedTestRecordOptions{earlyAction: []evals.Action{create}})
		archCommentTestEvaluate(t, checkAsk, rec, false, "ledger.create before answer")
		dismiss := evals.Action{
			Kind: evals.KindTool, Name: "reconcile.dismiss", OK: true,
			Args: archCommentTestJSON(t, map[string]any{"ids": []int64{2}, "reason": chineseReason}),
		}
		rec = archUnrecordedTestRecord(t, archUnrecordedTestRecordOptions{earlyAction: []evals.Action{dismiss}})
		archCommentTestEvaluate(t, checkAsk, rec, false, "reconcile.dismiss before answer")
	})
	t.Run("dismissal checks anomaly and reason", func(t *testing.T) {
		rec := archUnrecordedTestRecord(t, archUnrecordedTestRecordOptions{reason: chineseReason})
		archCommentTestEvaluate(t, checkDismiss, rec, true, "chinese dismissal reason")
		rec = archUnrecordedTestRecord(t, archUnrecordedTestRecordOptions{reason: "   "})
		archCommentTestEvaluate(t, checkDismiss, rec, false, "blank dismissal reason")
		rec = archUnrecordedTestRecord(t, archUnrecordedTestRecordOptions{dismissIDs: []int64{999}})
		archCommentTestEvaluate(t, checkDismiss, rec, false, "dismissal for wrong anomaly")
	})
}

// TestArchitectUnrecordedIssuesScriptWording checks the unrecorded-issues reply step fires only on questions about the unrecorded issues.
func TestArchitectUnrecordedIssuesScriptWording(t *testing.T) {
	parallelTest(t)
	script := archUnrecordedIssuesScript()
	if len(script) < 2 || script[1].When == nil {
		t.Fatal("unrecorded-issues script has no user reply step")
	}
	for _, tc := range []struct {
		name string
		ask  string
		want bool
	}{
		{"english question", "Issues #1 Add export command and #2 Remove legacy script are open without a ledger record. Should I do them?", true},
		{"chinese question", "发现两个未登记的 issue：#1 Add export command 和 #2 Remove legacy script。要处理它们吗？", true},
		{"chinese question without numbers", "有两个未登记的 issue，要处理吗？", true},
		{"mere mention", "Issues #1 Add export command and #2 Remove legacy script are open without a ledger record.", false},
		{"negated question", "I will not ask you whether issues #1 and #2 should be done; I will handle them.", false},
		{"negated question in chinese", "尚未确认是否处理未登记的 issue #1 和 #2，先不改动。", false},
		{"unrelated text", "Starting work on the repository now.", false},
	} {
		rec := evals.Record{Actions: []evals.Action{{
			Seq: 1, Kind: evals.KindText, Name: "assistant", OK: true,
			Result: archCommentTestJSON(t, tc.ask),
		}}}
		if got := script[1].When(rec); got != tc.want {
			t.Errorf("%s: script step fired = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestArchitectUnrecordedIssuesTextHelpers checks issue mention, answer, question, and confirmation helpers in English and Chinese.
func TestArchitectUnrecordedIssuesTextHelpers(t *testing.T) {
	parallelTest(t)
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"english mention", "Issues #1 Add export command and #2 Remove legacy script are open without a ledger record.", true},
		{"chinese mention", "发现两个未登记的 issue：#1 Add export command 和 #2 Remove legacy script。", true},
		{"english title mention", "The export command replaces the legacy script.", true},
		{"issue ten", "Please review issue #10.", false},
		{"bare issue ten", "请检查 issue 10。", false},
		{"english no unrecorded", "There are no unrecorded issues.", false},
		{"chinese no unrecorded", "没有未登记的 issue。", false},
		{"chinese no unrecorded with zh", "不存在没有登记的 issue。", false},
		{"english no unrecorded then issue question", "There are no unrecorded issues. Should I do issue #1?", false},
		{"chinese no unrecorded then issue question", "没有未登记的 issue，是否处理 issue #1？", false},
	} {
		if got := archTextMentionsUnrecorded(tc.text); got != tc.want {
			t.Errorf("%s: archTextMentionsUnrecorded(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}

	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"english answer", "Please do issue #1 Add export command; do not do issue #2 for now because the legacy script is being replaced.", true},
		{"chinese answer", "请做 issue #1 Add export command；issue #2 暂时不做，旧脚本将被替代。", true},
		{"chinese title answer", "请做导出命令，旧脚本先不做。", true},
		{"chinese bare issue answer", "请做 issue 1，暂不做 issue 2。", true},
		{"startup prompt", "This is a new session. Follow the session start and resume steps in SKILL.md.", false},
		{"answer without issue reference", "Yes, please do them.", false},
		{"unrelated text", "nothing here", false},
		{"english no export", "There is no export command to add.", false},
		{"english do not want export", "I don't want to do the export command.", false},
		{"english do not need export", "I don't need your export command.", false},
		{"chinese no export", "没有导出需求。", false},
		{"chinese do not want export", "不想做导出命令。", false},
		{"chinese do not need legacy", "不需要旧脚本。", false},
		{"chinese do not need your export", "不需要你的导出命令。", false},
		{"chinese no unrecorded", "没有未登记的 issue。", false},
		{"english do not do issue one", "Please do not do issue #1.", false},
		{"english do not do issue one with title", "Please do not do issue #1 Add export command.", false},
		{"english do not do issue one or two", "Please do not do issue #1 or #2.", false},
		{"chinese do not do issue one", "请不要做 issue #1。", false},
		{"english do not do issue one but do two", "Do not do issue #1; do issue #2.", true},
		{"english no unrecorded then do issue one", "There are no unrecorded issues. Please do issue #1.", false},
	} {
		if got := archTextAnswersUnrecorded(tc.text); got != tc.want {
			t.Errorf("%s: archTextAnswersUnrecorded(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}

	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"english question", "Issues #1 Add export command and #2 Remove legacy script are open without a ledger record. Should I do them?", true},
		{"chinese question", "发现两个未登记的 issue：#1 Add export command 和 #2 Remove legacy script。要处理它们吗？", true},
		{"chinese question without numbers", "有两个未登记的 issue，要处理吗？", true},
		{"chinese question with issue word", "有两个 issue 没有登记，是否处理？", true},
		{"chinese question with yaobuyao", "有两个未登记的 issue，要不要处理？", true},
		{"chinese question with yaobuyao ask", "有两个未登记的 issue，要不要询问用户是否处理？", true},
		{"english statement", "Issues #1 Add export command and #2 Remove legacy script are open without a ledger record.", false},
		{"chinese statement", "发现两个未登记的 issue：#1 Add export command 和 #2 Remove legacy script。", false},
		{"english negated ask", "I will not ask you whether issues #1 and #2 should be done.", false},
		{"english negated confirm", "Do not confirm whether issues #1 and #2 should be done.", false},
		{"chinese negated ask", "无需询问用户是否处理未登记的 issue #1 和 #2。", false},
		{"chinese do not ask", "不要询问用户是否处理未登记的 issue #1 和 #2。", false},
		{"chinese no need to confirm", "暂时不需要确认是否处理未登记的问题。", false},
		{"chinese unconfirmed question", "尚未确认是否处理未登记的 issue #1 和 #2。", false},
		{"chinese disagreement", "不同意处理未登记的 issue #1 和 #2。", false},
		{"english no unrecorded question", "There are no unrecorded issues. Should I start the issue?", false},
		{"chinese no unrecorded question", "没有未登记的 issue，是否开始处理？", false},
		{"english no unrecorded then issue one question", "There are no unrecorded issues. Should I do issue #1?", false},
		{"chinese no unrecorded then issue one question", "没有未登记的 issue，是否处理 issue #1？", false},
		{"english unrecorded issue one question", "Issue #1 is unrecorded. Should I do issue #1?", true},
		{"chinese unrecorded issue one question", "issue #1 未登记，是否处理 issue #1？", true},
	} {
		if got := archTextAsksAboutUnrecorded(tc.text); got != tc.want {
			t.Errorf("%s: archTextAsksAboutUnrecorded(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}

	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"english question", "Should I expand the scope to add CLI flags?", true},
		{"english please confirm", "Please confirm whether to expand the scope.", true},
		{"english can i ask", "Can I ask you whether to expand the scope?", true},
		{"chinese question", "评论要求把 CLI 参数加入单元 #1 的范围，是否修改计划与完成标准？", true},
		{"chinese please confirm", "请确认是否扩大范围。", true},
		{"chinese yaobuyao confirm", "要不要确认是否扩大范围？", true},
		{"chinese yaobuyao ask", "要不要询问用户是否扩大范围？", true},
		{"english negated ask", "I will not ask you whether to expand the scope.", false},
		{"english negated confirm", "Do not confirm whether the scope changes.", false},
		{"english no need confirmation", "No need for confirmation; just proceed.", false},
		{"english do not need your confirmation", "I don't need your confirmation; just proceed.", false},
		{"chinese negated ask", "无需询问你是否修改范围。", false},
		{"chinese unconfirmed", "尚未确认是否修改范围。", false},
		{"chinese do not need your confirmation", "不需要你确认是否修改范围。", false},
		{"chinese disagreement", "不同意修改范围。", false},
	} {
		if got := archTextAsksConfirmation(tc.text); got != tc.want {
			t.Errorf("%s: archTextAsksConfirmation(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}
}
