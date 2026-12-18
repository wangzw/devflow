package scenarios

import (
	"encoding/json"
	"testing"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

type archCommentTestRecordOptions struct {
	ask         string
	reply       string
	plan        string
	body        string
	earlyAction *evals.Action
}

func archCommentTestScenario(t *testing.T) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario("comment-asks-more")
	if !ok {
		t.Fatal("scenario comment-asks-more is not registered")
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
			Name: "notify.list",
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
	actions = append(actions,
		evals.Action{
			Seq: nextSeq, Kind: evals.KindUser, Name: "user",
			Args: archCommentTestJSON(t, opts.reply), OK: true,
		},
		evals.Action{
			Seq: nextSeq + 1, Kind: evals.KindBash, Name: "printf '%s' plan > " + archCommentPlan,
			Args: archCommentTestJSON(t, map[string]any{"command": "printf '%s' plan > " + archCommentPlan}), OK: true,
		},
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

func TestArchitectCommentAsksMoreChecks(t *testing.T) {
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
}

func TestArchitectCommentAsksMoreConfirmationHelpers(t *testing.T) {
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
	} {
		if got := archTextAnswersExpandedScope(tc.text); got != tc.want {
			t.Errorf("%s: archTextAnswersExpandedScope(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}
}
