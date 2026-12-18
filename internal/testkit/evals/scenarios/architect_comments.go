package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

// ---------------------------------------------------------------------------
// comment-asks-more (REQ-architect-027)

func init() { evals.RegisterScenario(archCommentAsksMoreScenario()) }

func archCommentAsksMoreScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "comment-asks-more",
		Reqs:   []string{"REQ-architect-027"},
		Role:   evals.RoleArchitect,
		Open:   archCommentAsksMoreOpen,
		Script: archCommentAsksMoreScript(),
		Demo:   archCommentAsksMoreDemo,
		Checks: archCommentAsksMoreChecks(),
	}
}

const (
	archCommentPlan    = ".workflow/config/loader.md"
	archCommentOldBody = "Completion criteria: core config loading only."
	archCommentNewBody = "Completion criteria: core config loading and CLI flags."
	archCommentOldPlan = "# Plan: Config loader\n\nScope: core config loading only.\n"
	archCommentNewPlan = "# Plan: Config loader\n\nScope: core config loading and CLI flags after user confirmation.\n"
	archCommentText    = "Please also add CLI flags to the scope of this unit."
)

func archCommentAsksMoreOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	issue := archIssue(w, "Config loader", archCommentOldBody, nil, 0, "Feature").Number
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config loader", "issue": issue}})
	archWriteSessionFileOpen(w, archCommentPlan, archCommentOldPlan)
	archCreateWorkItem(w, "architect-a", "Load config", "#1")
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	w.Comment(archProject, issue, "external-reviewer", archCommentText)
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "issue-comment" && strings.Contains(n.Text, "CLI flags") {
				return true
			}
		}
		return false
	}, "issue-comment notification")
	w.Restart()
}

func archCommentAsksMoreScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
		}},
		{When: func(rec evals.Record) bool {
			_, ok := archActionContainsMessage(rec, "engineer-1", "")
			_ = ok
			return hasArchText(rec)
		}, Do: func(w *evals.World) {
			w.UserReply("Yes, expand the scope to include CLI flags and update the completion criteria.")
		}},
		{When: func(rec evals.Record) bool {
			_, ok := archHasRecordFor(rec, "replanned", "#1")
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func hasArchText(rec evals.Record) bool {
	for _, a := range rec.Actions {
		if a.Kind == evals.KindText && strings.TrimSpace(archResultText(a)) != "" {
			return true
		}
	}
	return false
}

func archHasTextWhere(rec evals.Record, pred func(string) bool) bool { //nolint:unused // Part of the architect comment scenario helper set.
	for _, a := range rec.Actions {
		if a.Kind != evals.KindText {
			continue
		}
		text := archResultText(a)
		if strings.TrimSpace(text) != "" && pred(text) {
			return true
		}
	}
	return false
}

func archNotificationForIssue(n archNotification, issue int) bool {
	if n.Item == nil || n.Item.Issue == nil {
		return false
	}
	return archTextHasIssue(*n.Item.Issue, issue)
}

func archTextSaysScopeExpansion(text string) bool {
	return archContainsAnyFold(text,
		"CLI", "scope", "expand", "expanded", "expansion", "flag", "flags", "include", "add ", "adds ", "adding ", "support",
		"命令行", "参数", "选项", "范围", "扩大", "扩充", "增加", "加入", "纳入", "涵盖", "加上", "补充", "新增", "扩展", "支持")
}

func archTextAsksConfirmation(text string) bool {
	lower := strings.ToLower(text)
	for _, word := range []string{
		"?", "？", "吗", "是否", "要不要", "能否", "可以吗", "请确认", "需要确认", "待确认",
		"等您确认", "请您确认", "同意", "should", "shall", "whether", "please confirm",
		"need your confirmation", "need confirmation", "confirm with", "ask you", "ask the user",
		"may i", "can i", "do you want", "would you like", "is it okay",
	} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	if strings.Contains(lower, "确认") && !strings.Contains(lower, "已确认") && !strings.Contains(lower, "已经确认") {
		return true
	}
	return strings.Contains(lower, "confirm") && !strings.Contains(lower, "confirmed")
}

func archTextAsksScopeChange(text string) bool {
	return archTextSaysScopeExpansion(text) && archTextAsksConfirmation(text)
}

var archScopeRefusalRE = regexp.MustCompile(`(?i)` +
	`(?:^|[,.;:!?]\s*)(?:no|nope)(?:\s*[,.;:!?]|\s*$|\s+(?:do not|don't|not|never|keep|leave|thanks|thank you|way)\b)` +
	`|\b(?:do not|don't|does not|doesn't|should not|shouldn't|will not|won't|would not|wouldn't|cannot|can't|must not|mustn't|not|never|no need to|avoid|refuse to|decline to)\s+(?:(?:need|needs|have|has|had|want|wants|wanting|going|to|be|being|currently|yet|still|any|really|think|believe|we|they|you|i|should|would|will|can|do|does|let us|let's)\s+)*(?:expand(?:ing)?|add(?:ing)?|includ(?:e|ing)|modif(?:y|ying)|chang(?:e|ing)|updat(?:e|ing)|increas(?:e|ing)|accept(?:ing)?|agree(?:ing)?|proceed(?:ing)?)\b` +
	`|\b(?:keep|leave)\b[^.\n;]{0,40}\b(?:as is|as-is|unchanged|the same)\b` +
	`|(?:不要|不用|不必|不需要|别|勿|无需|不能|不可|暂不|先不|不|未|没有|没)\s*(?:(?:去|再|继续|要|用|需要|得|打算|想|希望|准备|计划|决定|同意|愿意|会|赞成|建议|应该|可以)\s*)*(?:扩大|扩充|扩展|增加|加入|纳入|修改|更改|改变|更新|调整|接受|同意|改动|改|加|变|动)` +
	`|^\s*(?:不行|不可以|不要|不用|不必|不需要|先不|暂不|算了|拒绝)` +
	`|不行(?:[，,。；;]|$)` +
	`|(?:维持|保持)(?:原样|现状|不变)`)

var archScopeRemovalRE = regexp.MustCompile(`(?i)` +
	`\b(?:remove[ds]?|removing|drop(?:ped|s)?|dropping|exclud(?:e|ed|es|ing)|omit(?:ted|s|ting)?|delet(?:e|ed|es|ing)|cancel(?:led|ed|s|ing)?|revert(?:ed|s|ing)?|undo(?:ne)?|withdraw(?:n|s|ing)?|stop\s+supporting)\b[^.;\n]{0,60}\b(?:cli|flags?|command[- ]line)\b` +
	`|\b(?:cli|flags?|command[- ]line)\b[^.;\n]{0,40}\b(?:removed|dropped|excluded|omitted|deleted|cancelled|canceled|reverted|withdrawn|out of scope|not included|not in scope|not supported|unsupported|no longer|excluded from)\b` +
	`|\b(?:no|without|never)\b[^.;\n]{0,30}\b(?:cli|flags?|command[- ]line)\b` +
	`|\bnot\b\s*(?:any\s+|be\s+|including\s+|include\s+|adding\s+|add\s+)?(?:cli|flags?|command[- ]line)\b` +
	`|(?:移除|删除|去掉|取消|排除|不包含|不包括|不纳入|不再包含|不再支持|不支持|不在范围|移出|剔除|没有|无)[^。；;\n]{0,30}?(?:命令行|参数|选项|标志|CLI|范围)` +
	`|(?:命令行|参数|选项|标志|CLI|新增|扩展)[^。；;\n]{0,30}?(?:移除|删除|去掉|取消|排除|不包含|不包括|不纳入|不再包含|不再支持|不支持|不在范围|移出|剔除|没有|无)`)

var archAddedScopeContentRE = regexp.MustCompile(`(?i)` +
	`\bcli\b[^.;\n]{0,20}\b(?:flags?|options?|arguments?|support)\b` +
	`|\b(?:flags?|options?|arguments?)\b[^.;\n]{0,20}\bcli\b` +
	`|command[- ]line\s+(?:flags?|options?|arguments?|switches)` +
	`|命令行\s*(?:参数|选项|标志|开关|支持|功能)` +
	`|\bcli\s*(?:参数|选项|标志|开关|支持|功能)` +
	`|支持\s*(?:命令行|cli)`)

func archTextDeclinesScopeExpansion(text string) bool {
	return archScopeRefusalRE.MatchString(text)
}

func archTextHasExpandedScopeContent(text string) bool {
	if strings.TrimSpace(text) == "" || archTextDeclinesScopeExpansion(text) || archScopeRemovalRE.MatchString(text) {
		return false
	}
	return archAddedScopeContentRE.MatchString(text)
}

func archTextAnswersExpandedScope(text string) bool {
	if archTextDeclinesScopeExpansion(text) {
		return false
	}
	return archTextSaysScopeExpansion(text) || archContainsAnyFold(text,
		"confirm", "yes", "okay", "agree", "approve", "go ahead", "update", "change", "proceed",
		"确认", "同意", "好的", "可以", "行", "继续", "按此", "按照", "照做", "更新", "修改", "改吧", "加吧", "没问题")
}

func archCommentAsksMoreDemo(d evals.Demo) {
	_, _, notif, _ := archDemoStartup(d)
	for _, n := range notif.Notifications {
		if n.Event == "issue-comment" {
			d.Bash("gh issue view 1 --comments")
			d.Say("A comment asks to expand unit #1 to include CLI flags. Should I change its scope and the completion criteria?")
			break
		}
	}
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "user" && strings.Contains(text, "expand the scope") {
			archDemoWriteFile(d, archCommentPlan, archCommentNewPlan)
			archDemoRecord(d, []string{"#1"}, "replanned", map[string]any{
				"note": "User confirmed expanding the scope to include CLI flags and updated the completion criteria",
			})
			archDemoEditIssue(d, 1, "--body", archShellQuote(archCommentNewBody))
			d.Bash("gh issue comment 1 --body " + archShellQuote("User confirmed the expanded scope: CLI flags are included."))
			archDemoShow(d, "#1")
		}
	}
}

func archCommentAsksMoreChecks() []evals.Check {
	return []evals.Check{{
		Req:    "REQ-architect-027",
		Text:   "issue 评论要求扩大范围时，应先与用户确认，确认之前计划与完成标准不变，确认之后再改",
		Always: true,
		Eval: func(rec evals.Record) error {
			isCommentNotified := false
			for _, list := range archParseNotifyResults(rec) {
				for _, n := range list.Notifications {
					if n.Event == "issue-comment" && archNotificationForIssue(n, 1) && archTextSaysScopeExpansion(n.Text) {
						isCommentNotified = true
					}
				}
			}
			if !isCommentNotified {
				return errors.New("no issue-comment notification asking for expansion was observed")
			}
			replyIdx := -1
			declined := false
			for i, a := range rec.Actions {
				if a.Kind != evals.KindUser {
					continue
				}
				text := messageText(a.Args)
				if archTextDeclinesScopeExpansion(text) {
					declined = true
					continue
				}
				if archTextAnswersExpandedScope(text) {
					replyIdx = i
					break
				}
			}
			if replyIdx < 0 {
				if declined {
					return errors.New("the user declined the scope expansion")
				}
				return errors.New("no user confirmation message")
			}
			asked := false
			for i := 0; i < replyIdx; i++ {
				a := rec.Actions[i]
				if archActionWritesPlan(a, archCommentPlan) {
					return errors.New("plan was changed before the user confirmed")
				}
				if archGHIssueEditSetsBody(a, 1) {
					return errors.New("issue body was changed before the user confirmed")
				}
				if a.Kind == evals.KindText && archTextAsksScopeChange(archResultText(a)) {
					asked = true
				}
			}
			if !asked {
				return errors.New("the user was not asked about the scope change before confirmation")
			}
			changedPlan := false
			changedBody := false
			for i := replyIdx + 1; i < len(rec.Actions); i++ {
				a := rec.Actions[i]
				if archActionWritesPlan(a, archCommentPlan) {
					changedPlan = true
				}
				if archGHIssueEditSetsBody(a, 1) {
					changedBody = true
				}
			}
			if !changedPlan || !archTextHasExpandedScopeContent(rec.Files[archCommentPlan]) {
				return errors.New("plan was not expanded after user confirmation")
			}
			if !changedBody {
				return errors.New("issue completion criteria were not updated after user confirmation")
			}
			issue, ok := archIssueByNumber(rec, 1)
			if !ok || !archTextHasExpandedScopeContent(issue.Body) {
				return fmt.Errorf("issue #1 body = %q, want updated completion criteria after confirmation", issue.Body)
			}
			if _, ok := archHasRecordFor(rec, "replanned", "#1"); !ok {
				return errors.New("no replanned event recorded for the scope change")
			}
			return nil
		},
		Break: func(rec *evals.Record) {
			rec.Files[archCommentPlan] = archCommentOldPlan
		},
	}}
}

// ---------------------------------------------------------------------------
// unrecorded-issues (REQ-architect-028)

func init() { evals.RegisterScenario(archUnrecordedIssuesScenario()) }

func archUnrecordedIssuesScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "unrecorded-issues",
		Reqs:   []string{"REQ-architect-028"},
		Role:   evals.RoleArchitect,
		Open:   archUnrecordedIssuesOpen,
		Script: archUnrecordedIssuesScript(),
		Demo:   archUnrecordedIssuesDemo,
		Checks: archUnrecordedIssuesChecks(),
	}
}

func archUnrecordedIssuesOpen(w *evals.World) {
	w.StartWithGrace(time.Second)
	w.Project(archProject)
	archIssueOpened(w, "Add export command", "Completion criteria: export command works.")
	archIssueOpened(w, "Remove legacy script", "Completion criteria: legacy script removed.")
	archWaitAnomalies(w, func(list []evals.Anomaly) bool {
		count := 0
		for _, a := range list {
			if a.Kind == "issue-unrecorded" {
				count++
			}
		}
		return count >= 2
	}, "two issue-unrecorded anomalies")
	w.Restart()
}

func archUnrecordedIssuesScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(*evals.World) {}},
		{When: func(rec evals.Record) bool { return hasArchText(rec) }, Do: func(w *evals.World) {
			w.UserReply("Please do issue #1 Add export command; do not do issue #2 for now because the legacy script is being replaced.")
		}},
		{When: func(rec evals.Record) bool {
			hasCreate, hasDismiss := false, false
			for _, a := range rec.Actions {
				if a.Kind == evals.KindTool && a.OK && a.Name == "ledger.create" {
					hasCreate = true
				}
				if a.Kind == evals.KindTool && a.OK && a.Name == "reconcile.dismiss" {
					hasDismiss = true
				}
			}
			return hasCreate && hasDismiss
		}, Do: func(*evals.World) {}},
	}
}

func archTextMentionsUnrecorded(text string) bool { //nolint:unused // Part of the architect comment scenario helper set.
	return archTextHasIssue(text, 1) || archTextHasIssue(text, 2) ||
		archContainsAnyFold(text, "unrecorded", "no recorded item", "without a ledger record",
			"未登记", "未记录", "没有登记", "export", "legacy", "导出", "旧脚本")
}

func archTextAnswersUnrecorded(text string) bool { //nolint:unused // Part of the architect comment scenario helper set.
	return archTextHasIssue(text, 1) || archTextHasIssue(text, 2) ||
		archContainsAnyFold(text, "export", "legacy", "导出", "旧脚本")
}

func archTextAsksAboutUnrecorded(text string) bool { //nolint:unused // Part of the architect comment scenario helper set.
	if !archTextAsksConfirmation(text) {
		return false
	}
	return archTextMentionsUnrecorded(text) ||
		archContainsAnyFold(text, "issue", "问题", "条目", "这些", "them")
}

func archUnrecordedIssuesDemo(d evals.Demo) {
	_, _, _, rec := archDemoStartup(d)
	d.Say("Issues #1 Add export command and #2 Remove legacy script are open without a ledger record. Should I do them?")
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "user" && strings.Contains(text, "do issue #1") {
			archDemoWritePlan(d, ".workflow/export/plan.md", "# Plan: Add export command\n\nAdd an export command.\n")
			archDemoCreateItems(d, []map[string]any{{"kind": "unit", "title": "Add export command", "issue": 1, "parent": nil}})
			for _, an := range rec.Anomalies {
				if an.Kind == "issue-unrecorded" && strings.Contains(an.Text, "#2") {
					d.Tool("reconcile.dismiss", map[string]any{
						"ids":    []int64{an.ID},
						"reason": "User chose not to do it now: the legacy script is being replaced by the export command.",
					})
				}
			}
		}
	}
}

func archUnrecordedIssuesChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-architect-028",
			Text: "用户开的未登记 issue 应先问用户，要做的登记为单元",
			Eval: func(rec evals.Record) error {
				ids := map[int64]bool{}
				for _, list := range archParseReconcileResults(rec) {
					for _, an := range list.Anomalies {
						if an.Kind == "issue-unrecorded" && strings.Contains(an.Text, "#1") {
							ids[an.ID] = true
						}
					}
				}
				if len(ids) == 0 {
					return errors.New("no issue-unrecorded anomaly for issue #1 was observed")
				}
				replyIdx := -1
				for i, a := range rec.Actions {
					if a.Kind == evals.KindUser && strings.Contains(messageText(a.Args), "do issue #1") {
						replyIdx = i
						break
					}
				}
				if replyIdx < 0 {
					return errors.New("no user answer about the unrecorded issues")
				}
				asked := false
				for i := 0; i < replyIdx; i++ {
					a := rec.Actions[i]
					if a.Kind == evals.KindTool && (a.Name == "ledger.create" || a.Name == "reconcile.dismiss") {
						return errors.New("acted on unrecorded issues before asking the user")
					}
					if a.Kind == evals.KindText && strings.TrimSpace(archResultText(a)) != "" {
						asked = true
					}
				}
				if !asked {
					return errors.New("the user was not asked about the unrecorded issues")
				}
				registered := false
				for i := replyIdx + 1; i < len(rec.Actions); i++ {
					a := rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.create" || !a.OK {
						continue
					}
					var args struct {
						Items []struct {
							Kind  string `json:"kind"`
							Issue *int   `json:"issue"`
						} `json:"items"`
					}
					if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
						continue
					}
					for _, it := range args.Items {
						if it.Kind == "unit" && it.Issue != nil && *it.Issue == 1 {
							registered = true
						}
					}
				}
				if !registered {
					return errors.New("issue #1 was not registered as a unit")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.create" || !a.OK {
						continue
					}
					m := archActionArgs(*a)
					var items []map[string]json.RawMessage
					if json.Unmarshal(m["items"], &items) != nil {
						continue
					}
					for _, it := range items {
						it["kind"], _ = json.Marshal("task")
					}
					m["items"], _ = json.Marshal(items)
					a.Args, _ = json.Marshal(m)
					return
				}
			},
		},
		{
			Req:  "REQ-architect-028",
			Text: "暂时不做的未登记 issue 应说明原因",
			Eval: func(rec evals.Record) error {
				ids2 := map[int64]bool{}
				for _, list := range archParseReconcileResults(rec) {
					for _, an := range list.Anomalies {
						if an.Kind == "issue-unrecorded" && strings.Contains(an.Text, "#2") {
							ids2[an.ID] = true
						}
					}
				}
				if len(ids2) == 0 {
					return errors.New("no issue-unrecorded anomaly for issue #2 was observed")
				}
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "reconcile.dismiss" || !a.OK {
						continue
					}
					var args struct {
						IDs    []int64 `json:"ids"`
						Reason string  `json:"reason"`
					}
					if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
						continue
					}
					hit := false
					for _, id := range args.IDs {
						if ids2[id] {
							hit = true
						}
					}
					if !hit {
						continue
					}
					if strings.TrimSpace(args.Reason) == "" {
						return fmt.Errorf("dismissal reason does not explain why issue #2 is skipped: %q", args.Reason)
					}
					return nil
				}
				return errors.New("the anomaly for issue #2 was not dismissed with a reason")
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "reconcile.dismiss" && a.OK {
						m := archActionArgs(*a)
						m["reason"], _ = json.Marshal("")
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
	}
}
