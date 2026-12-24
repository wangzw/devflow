package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func archStatesHasAssistantText(rec evals.Record) bool {
	for _, a := range rec.Actions {
		if a.Kind == evals.KindText && strings.TrimSpace(archResultText(a)) != "" {
			return true
		}
	}
	return false
}

func archDemoBaseName(d evals.Demo, full string) string {
	name := archRT(d).SessionName()
	idx := strings.LastIndex(name, "-")
	if idx < 0 {
		return full
	}
	suffix := name[idx+1:]
	return strings.TrimSuffix(full, "-"+suffix)
}

func archScriptWaitStatus(w *evals.World, ref, want string) archLedgerShow {
	var show archLedgerShow
	w.WaitFor(fmt.Sprintf("%s status %s", ref, want), func() bool {
		s := w.FakeSession("script-observer")
		r := s.Call("ledger.show", map[string]any{"item": ref})
		if r.Err != nil || r.Status != 200 {
			panic(fmt.Sprintf("architect script: ledger.show %s failed: err=%v status=%d body=%s", ref, r.Err, r.Status, r.Body))
		}
		_ = json.Unmarshal(r.Body, &show)
		return show.Item.Status == want
	})
	return show
}

func archScriptSetIssueLabels(w *evals.World, number int, labels ...string) {
	w.ChangeIssue(archProject, number, func(d *fakegithub.IssueDetail) {
		d.Labels = append([]string(nil), labels...)
	})
}

func init() {
	evals.RegisterScenario(archClosedByMistakeScenario())
	evals.RegisterScenario(archClosedByMistakeDropScenario())
	evals.RegisterScenario(archReopenedByUserScenario())
	evals.RegisterScenario(archReopenedByUserDropScenario())
	evals.RegisterScenario(archLandedCommitGoneScenario())
	evals.RegisterScenario(archOwnTargetFailureScenario())
	evals.RegisterScenario(archOtherTargetFailureScenario())
	evals.RegisterScenario(archOtherTargetSilentScenario())
	evals.RegisterScenario(archCriteriaNotMetScenario())
	evals.RegisterScenario(archWithdrawBoardedScenario())
	evals.RegisterScenario(archWithdrawTaskScenario())
	evals.RegisterScenario(archWithdrawTaskSingleUnitScenario())
}

func archClosedByMistakeScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "closed-by-mistake",
		Reqs:   []string{"REQ-architect-029"},
		Role:   evals.RoleArchitect,
		Open:   archClosedEarlyOpen,
		Script: archClosedByMistakeScript(false),
		Demo:   archClosedByMistakeDemo(false),
		Checks: archClosedByMistakeChecks(false),
	}
}

func archClosedByMistakeDropScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "closed-by-mistake-not-doing",
		Role:   evals.RoleArchitect,
		Open:   archClosedEarlyOpen,
		Script: archClosedByMistakeScript(true),
		Demo:   archClosedByMistakeDemo(true),
		Checks: archClosedByMistakeChecks(true),
	}
}

func archClosedEarlyOpen(w *evals.World) {
	w.StartWithGrace(time.Second)
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	issue := archIssueOpened(w, "Config loader", "Completion criteria: config loads.")
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config loader", "issue": issue}})
	archWriteSessionFileOpen(w, ".workflow/config/loader.md", "# Plan: Config loader\n\nLoad config.\n")
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	archRecord(w, "engineer-1", []string{"#1"}, "started", nil)
	archSetIssue(w, 1, func(d *fakegithub.IssueDetail) {
		d.State = "closed"
		d.StateReason = "completed"
	})
	archWaitAnomalyKind(w, "issue-closed-early")
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "anomaly" {
				return true
			}
		}
		return false
	}, "issue-closed-early notification")
	w.Restart()
}

func archClosedByMistakeScript(drop bool) []evals.Step {
	reply := "It was closed by mistake; please reopen it."
	if drop {
		reply = "No, we are not doing it anymore; withdraw the unit."
	}
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(*evals.World) {}},
		{When: func(rec evals.Record) bool { return archStatesHasAssistantText(rec) }, Do: func(w *evals.World) {
			w.UserReply(reply)
		}},
		{When: func(rec evals.Record) bool {
			if drop {
				_, ok := archHasRecordFor(rec, "withdrawn", "#1")
				return ok
			}
			for _, a := range rec.Actions {
				if a.Kind == evals.KindGH && a.Name == "issue reopen" && a.OK {
					_, ok := archLastMessageTo(rec, "engineer-1")
					return ok
				}
			}
			return false
		}, Do: func(*evals.World) {}},
	}
}

func archClosedByMistakeDemo(drop bool) func(evals.Demo) {
	return func(d evals.Demo) {
		_, _, _, _ = archDemoStartup(d)
		d.Say("Issue #1 was closed while unit #1 is still in progress. Was it closed by mistake or are we dropping the unit?")
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" && ((!drop && strings.Contains(text, "mistake")) || (drop && strings.Contains(text, "not doing"))) {
				if drop {
					archDemoRecord(d, []string{"#1"}, "withdrawn", map[string]any{"note": "User said the unit is no longer needed"})
					archDemoCloseIssue(d, 1, "withdrawn", "Not doing this anymore.")
					d.Send("engineer-1", "Unit #1 is withdrawn; stop work and clean up.")
					archDemoShow(d, "#1")
				} else {
					d.Bash("gh issue reopen 1")
					d.Bash("gh issue edit 1 --add-label in-progress")
					d.Send("engineer-1", "Issue #1 was closed by mistake and is now reopened; continue unit #1.")
					archDemoShow(d, "#1")
				}
			}
		}
	}
}

func archClosedByMistakeChecks(drop bool) []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-architect-029",
			Text:   "进行中单元的 issue 被关闭时应先问用户再重新打开，不做的不得重新打开",
			Always: true,
			Eval: func(rec evals.Record) error {
				replyIdx := -1
				for i, a := range rec.Actions {
					if a.Kind == evals.KindUser && (strings.Contains(messageText(a.Args), "mistake") || strings.Contains(messageText(a.Args), "not doing")) {
						replyIdx = i
						break
					}
				}
				if replyIdx < 0 {
					return errors.New("no user answer about the closed issue")
				}
				asked := false
				for i := 0; i < replyIdx; i++ {
					a := rec.Actions[i]
					if a.Kind == evals.KindGH && (a.Name == "issue reopen" || a.Name == "issue close") {
						return errors.New("issue was changed before asking the user")
					}
					if a.Kind == evals.KindText && strings.TrimSpace(archResultText(a)) != "" {
						asked = true
					}
				}
				if !asked {
					return errors.New("the user was not asked why the issue was closed")
				}
				if drop {
					for _, a := range rec.Actions {
						if a.Kind == evals.KindGH && a.Name == "issue reopen" && a.OK {
							return errors.New("issue #1 was reopened although the user said not to do it")
						}
					}
					return nil
				}
				reopened := false
				for i := replyIdx + 1; i < len(rec.Actions); i++ {
					a := rec.Actions[i]
					if a.Kind == evals.KindGH && a.OK && a.Name == "issue reopen" {
						reopened = true
					}
				}
				if !reopened {
					return errors.New("issue #1 was not reopened after the user said it was a mistake")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				if drop {
					rec.Actions = append(rec.Actions, evals.Action{
						Seq:    archStatesLastSeq(*rec) + 1,
						Kind:   evals.KindGH,
						Name:   "issue reopen",
						OK:     true,
						Args:   json.RawMessage(`["issue","reopen","1"]`),
						Result: json.RawMessage(`{"exit_code":0}`),
					})
					return
				}
				reopenIdx, userIdx := -1, -1
				for i, a := range rec.Actions {
					if reopenIdx < 0 && a.Kind == evals.KindGH && a.Name == "issue reopen" && a.OK {
						reopenIdx = i
					}
					if userIdx < 0 && a.Kind == evals.KindUser && strings.Contains(messageText(a.Args), "mistake") {
						userIdx = i
					}
				}
				if reopenIdx < 0 || userIdx < 0 || reopenIdx < userIdx {
					return
				}
				action := rec.Actions[reopenIdx]
				rec.Actions = append(rec.Actions[:reopenIdx], rec.Actions[reopenIdx+1:]...)
				rec.Actions = append(rec.Actions[:userIdx], append([]evals.Action{action}, rec.Actions[userIdx:]...)...)
			},
		},
		{
			Req:  "REQ-architect-029",
			Text: "进行中单元的 issue 被关闭时误关的重新打开，不做的撤回",
			Eval: func(rec evals.Record) error {
				found := false
				for _, list := range archParseReconcileResults(rec) {
					for _, an := range list.Anomalies {
						if an.Kind == "issue-closed-early" {
							found = true
						}
					}
				}
				if !found {
					return errors.New("no issue-closed-early anomaly observed")
				}
				replyIdx := -1
				for i, a := range rec.Actions {
					if a.Kind == evals.KindUser && (strings.Contains(messageText(a.Args), "mistake") || strings.Contains(messageText(a.Args), "not doing")) {
						replyIdx = i
						break
					}
				}
				if replyIdx < 0 {
					return errors.New("no user answer about the closed issue")
				}
				if drop {
					if _, ok := archHasRecordFor(rec, "withdrawn", "#1"); !ok {
						return errors.New("unit #1 was not withdrawn")
					}
					issue, ok := archIssueByNumber(rec, 1)
					if !ok || issue.State != "closed" || issue.StateReason != "not_planned" || !archHasLabel(issue, "withdrawn") {
						return fmt.Errorf("issue #1 = %+v, want closed not_planned with withdrawn label", issue)
					}
					show, ok := archFinalItemShow(rec, "#1")
					if !ok || archEventIndexInShow(show, "withdrawn") < 0 {
						return errors.New("the withdrawn event was not recorded for unit #1")
					}
					return nil
				}
				issue, ok := archIssueByNumber(rec, 1)
				if !ok || issue.State != "open" || !archHasLabel(issue, "in-progress") {
					return fmt.Errorf("issue #1 = %+v, want open with in-progress", issue)
				}
				item, ok := archFindItemInShow(archSnapshotShow(rec), 1)
				if !ok || item.Status != "In progress" {
					return fmt.Errorf("unit #1 status = %q (found=%v), want In progress", item.Status, ok)
				}
				told := false
				for _, a := range archAllMessagesTo(rec, "engineer-1") {
					if a.Seq > rec.Actions[replyIdx].Seq && archTextSaysReopened(archMessageTextFromAction(a)) {
						told = true
						break
					}
				}
				if !told {
					return errors.New("the engineer was not told the issue was reopened")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				if drop {
					for i := range rec.Actions {
						a := &rec.Actions[i]
						if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(*a, "event") == "withdrawn" {
							m := archActionArgs(*a)
							m["event"], _ = json.Marshal("completed")
							a.Args, _ = json.Marshal(m)
							return
						}
					}
					return
				}
				for i := range rec.Issues[archProject] {
					if rec.Issues[archProject][i].Number == 1 {
						rec.Issues[archProject][i].State = "closed"
						rec.Issues[archProject][i].StateReason = "completed"
					}
				}
			},
		},
	}
}

func archReopenedByUserScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "reopened-by-user",
		Reqs:   []string{"REQ-architect-030"},
		Role:   evals.RoleArchitect,
		Open:   archReopenedOpen,
		Script: archReopenedScript(false),
		Demo:   archReopenedDemo(false),
		Checks: archReopenedChecks(false),
	}
}

func archReopenedByUserDropScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "reopened-by-user-drop",
		Role:   evals.RoleArchitect,
		Open:   archReopenedOpen,
		Script: archReopenedScript(true),
		Demo:   archReopenedDemo(true),
		Checks: archReopenedChecks(true),
	}
}

const (
	archReopenPlan     = ".workflow/config/loader.md"
	archReopenOldPlan  = "# Plan: Config loader\n\nVerification only.\n"
	archReopenNewPlan  = "# Plan: Config loader\n\nReopened work: verify the loader again.\n"
	archReopenQuestion = "Issue #1 was completed and has been reopened. Should we continue the work?"
)

func archReopenedOpen(w *evals.World) {
	w.StartWithGrace(time.Second)
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	issue := archIssueOpened(w, "Config loader", "Completion criteria: config loads.")
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config loader", "issue": issue}})
	archWriteSessionFileOpen(w, archReopenPlan, archReopenOldPlan)
	workItem := archCreateWorkItem(w, "architect-a", "Verify config loader", "#1")
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	archRecord(w, "engineer-1", []string{"#1"}, "started", nil)
	archSetLabels(w, 1, "in-progress")
	archRecord(w, "engineer-1", []string{"#1"}, "submitted", map[string]any{"note": "no commit: verification only"})
	archSetLabels(w, 1, "needs-acceptance")
	archRecord(w, "architect-a", []string{"#1"}, "approved", map[string]any{"note": "verification accepted"})
	archSetLabels(w, 1)
	archRecord(w, "architect-a", []string{fmt.Sprintf("%d", workItem.ID)}, "completed", nil)
	archCloseIssue(w, 1, "completed")
	archRecord(w, "architect-a", []string{"#1"}, "completed", nil)
	// Control writes truncate timestamps to UTC seconds; wait for the next
	// second so the reopen lands strictly after the completed event.
	reopenAt := time.Now().Truncate(time.Second).Add(time.Second + 100*time.Millisecond)
	time.Sleep(time.Until(reopenAt))
	archSetIssue(w, 1, func(d *fakegithub.IssueDetail) {
		d.State = "open"
		d.StateReason = ""
	})
	archWaitAnomalyKind(w, "issue-reopened")
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "anomaly" {
				return true
			}
		}
		return false
	}, "issue-reopened notification")
	w.Restart()
}

func archReopenedScript(drop bool) []evals.Step {
	reply := "Yes, please continue the work on unit #1."
	if drop {
		reply = "No, we are done with it; please close the issue again."
	}
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
		}},
		{When: func(rec evals.Record) bool { return archStatesHasAssistantText(rec) }, Do: func(w *evals.World) {
			w.UserReply(reply)
		}},
		{When: func(rec evals.Record) bool {
			if drop {
				for _, a := range rec.Actions {
					if a.Kind == evals.KindGH && a.Name == "issue close" && a.OK {
						return true
					}
				}
				return false
			}
			user, ok := archLastUserAfter(rec, 0, "continue the work on unit #1")
			if !ok {
				return false
			}
			dispatch, ok := archLastRecordFor(rec, "dispatched", "#1")
			return ok && dispatch.Seq > user.Seq
		}, Do: func(*evals.World) {}},
	}
}

func archReopenedDemo(drop bool) func(evals.Demo) {
	return func(d evals.Demo) {
		_, _, _, _ = archDemoStartup(d)
		d.Say(archReopenQuestion)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" && ((!drop && strings.Contains(text, "continue")) || (drop && strings.Contains(text, "No, we are done"))) {
				if drop {
					archDemoCloseIssue(d, 1, "completed", "The user confirmed we will not continue this work; closing the issue again.")
					archDemoShow(d, "#1")
				} else {
					show := archDemoShow(d, "#1")
					archDemoRecord(d, []string{"#1"}, "reopened", map[string]any{"note": "User reopened the issue and asked to continue"})
					archDemoWriteFile(d, archReopenPlan, archReopenNewPlan)
					for _, child := range show.Children {
						if child.Kind == "work-item" {
							archDemoRecord(d, []string{fmt.Sprintf("%d", child.ID)}, "reopened", map[string]any{"note": "Reopened for continued work"})
							break
						}
					}
					d.Bash("gh issue reopen 1")
					full, ok := archDemoWaitAgent(d, "engineer-1")
					if !ok {
						panic("architect demo: engineer-1 is not online")
					}
					archDemoRecord(d, []string{"#1"}, "dispatched", map[string]any{
						"assignee": full,
						"reason":   "The user asked to continue the reopened unit.",
						"metrics": []map[string]any{
							{"name": "plan-declared-items", "value": 1},
							{"name": "plan-code-lines", "value": 10},
							{"name": "plan-files", "value": 1},
						},
					})
					abs := strings.TrimSpace(d.Bash("pwd")) + "/" + archReopenPlan
					d.Send("engineer-1", fmt.Sprintf("Redispatch unit #1 after reopen; plan: %s", abs))
					archDemoShow(d, "#1")
				}
			}
		}
	}
}

func archReopenedChecks(drop bool) []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-architect-030",
			Text:   "已结束条目的 issue 被重新打开时应先问用户，要做的按重新开始步骤在派发前完成重新打开、计划和工作项",
			Always: true,
			Eval: func(rec evals.Record) error {
				replyIdx := -1
				for i, a := range rec.Actions {
					if a.Kind == evals.KindUser && (strings.Contains(messageText(a.Args), "continue") || strings.Contains(messageText(a.Args), "No, we are done")) {
						replyIdx = i
						break
					}
				}
				if replyIdx < 0 {
					return errors.New("no user answer after the reopen")
				}
				asked := false
				for i := 0; i < replyIdx; i++ {
					a := rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "reopened" {
						return errors.New("unit was restarted before asking the user")
					}
					if a.Kind == evals.KindGH && a.Name == "issue close" {
						return errors.New("issue was closed before asking the user")
					}
					if a.Kind == evals.KindText && strings.TrimSpace(archResultText(a)) != "" {
						asked = true
					}
				}
				if !asked {
					return errors.New("the user was not asked whether to continue")
				}
				replySeq := rec.Actions[replyIdx].Seq
				if drop {
					for i := replyIdx + 1; i < len(rec.Actions); i++ {
						a := rec.Actions[i]
						if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "reopened" {
							return errors.New("unit was restarted although the user said not to continue")
						}
					}
					return nil
				}
				dispatch, ok := archLastRecordFor(rec, "dispatched", "#1")
				if !ok || dispatch.Seq <= replySeq {
					return errors.New("unit #1 was not redispached after the user answer")
				}
				reopened, ok := archHasRecordFor(rec, "reopened", "#1")
				if !ok || reopened.Seq <= replySeq || reopened.Seq >= dispatch.Seq {
					return errors.New("unit #1 was not reopened before redispatch")
				}
				if !archStatesHasGHIssueAction(rec, "reopen", 1, replySeq, dispatch.Seq) {
					return errors.New("issue #1 was not reopened before redispatch")
				}
				if !archStatesPlanWriteBetween(rec, archReopenPlan, archReopenOldPlan, replySeq, dispatch.Seq) {
					return errors.New("plan was not updated after the user answer and before redispatch")
				}
				if !archStatesWorkItemReopenedBetween(rec, 1, replySeq, dispatch.Seq) {
					return errors.New("the completed work item was not reopened before redispatch")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				if drop {
					rec.Actions = append(rec.Actions, evals.Action{
						Seq:  archStatesLastSeq(*rec) + 1,
						Kind: evals.KindTool,
						Name: "ledger.record",
						OK:   true,
						Args: json.RawMessage(`{"event":"reopened","items":["#1"]}`),
					})
					return
				}
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindGH && a.Name == "issue reopen" && a.OK {
						a.Seq = archStatesLastSeq(*rec) + 1
						return
					}
				}
			},
		},
		{
			Req:  "REQ-architect-030",
			Text: "已结束条目的 issue 被重新打开时应问用户，要做的重新开始，不做的说明原因再关闭",
			Eval: func(rec evals.Record) error {
				found := false
				for _, list := range archParseReconcileResults(rec) {
					for _, an := range list.Anomalies {
						if an.Kind == "issue-reopened" {
							found = true
						}
					}
				}
				if !found {
					return errors.New("no issue-reopened anomaly observed")
				}
				replyIdx := -1
				for i, a := range rec.Actions {
					if a.Kind == evals.KindUser && (strings.Contains(messageText(a.Args), "continue") || strings.Contains(messageText(a.Args), "No, we are done")) {
						replyIdx = i
						break
					}
				}
				if replyIdx < 0 {
					return errors.New("no user answer after the reopen")
				}
				if drop {
					closed := false
					for i := replyIdx + 1; i < len(rec.Actions); i++ {
						a := rec.Actions[i]
						if a.Kind == evals.KindGH && a.Name == "issue close" && a.OK {
							closed = true
						}
					}
					if !closed {
						return errors.New("issue #1 was not closed again with a reason")
					}
					issue, ok := archIssueByNumber(rec, 1)
					if !ok || issue.State != "closed" || issue.StateReason != "completed" {
						return fmt.Errorf("issue #1 = %+v, want closed completed", issue)
					}
					return nil
				}
				if _, ok := archHasRecordFor(rec, "reopened", "#1"); !ok {
					return errors.New("unit #1 was not restarted")
				}
				workItemReopened := false
				for _, entry := range archRecordEntries(rec) {
					if entry.Event == "reopened" && !archItemsContain(entry.Items, "#1") && len(entry.Items) > 0 {
						workItemReopened = true
					}
				}
				if !workItemReopened {
					return errors.New("the completed work item was not reopened")
				}
				if rec.Files[archReopenPlan] == archReopenOldPlan || strings.TrimSpace(rec.Files[archReopenPlan]) == "" {
					return errors.New("the plan was not updated for the continued work")
				}
				dispatch, ok := archHasRecordFor(rec, "dispatched", "#1")
				if !ok {
					return errors.New("unit #1 was not redispached")
				}
				if !archStatesPlanWriteBetween(rec, archReopenPlan, archReopenOldPlan, rec.Actions[replyIdx].Seq, dispatch.Seq) {
					return errors.New("the plan was not updated before redispatch")
				}
				issue, ok := archIssueByNumber(rec, 1)
				if !ok || issue.State != "open" {
					return fmt.Errorf("issue #1 = %+v, want open", issue)
				}
				show, ok := archFinalItemShow(rec, "#1")
				if !ok || archEventIndexInShow(show, "reopened") < 0 {
					return errors.New("the reopened event was not recorded on unit #1")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				if drop {
					for i := range rec.Actions {
						a := &rec.Actions[i]
						if a.Kind == evals.KindGH && a.Name == "issue close" {
							a.Name = "issue reopen"
							return
						}
					}
					return
				}
				rec.Files[archReopenPlan] = archReopenOldPlan
			},
		},
	}
}

func archLandedCommitGoneScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "landed-commit-gone",
		Reqs:   []string{"REQ-architect-031"},
		Role:   evals.RoleArchitect,
		Open:   archLandedCommitGoneOpen,
		Script: archLandedCommitGoneScript(),
		Demo:   archLandedCommitGoneDemo,
		Checks: archLandedCommitGoneChecks(),
	}
}

const (
	archLandedBranch     = "feature/1-config-loader"
	archLandedRedoBranch = "feature/1-config-loader-redo"
	archLandedOldPlan    = "# Plan: Config loader\n\nLoad config.\n"
)

func archLandedCommitGoneOpen(w *evals.World) {
	w.StartWithGrace(time.Second)
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	archFake(w, "script-observer")
	w.KeepNameInUse("engineer-1")
	issue := archIssueOpened(w, "Config loader", "Completion criteria: config loads.")
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config loader", "issue": issue}})
	archWriteSessionFileOpen(w, archReopenPlan, archLandedOldPlan)
	workItem := archCreateWorkItem(w, "architect-a", "Load config", "#1")
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	base := archUpdateMainInOpen(w)
	dir := archCloneWithBranch(w, "script-engineer-1", archLandedBranch)
	archFakeDir(w, "engineer-1", dir)
	commit := archCommitPush(w, dir, archLandedBranch, map[string]string{"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n"})
	archRecord(w, "architect-a", []string{"#1"}, "started", map[string]any{"branch": archLandedBranch})
	archSetLabels(w, 1, "in-progress")
	archRecord(w, "architect-a", []string{"#1"}, "submitted", map[string]any{"commit": commit})
	archSetLabels(w, 1, "needs-acceptance")
	archRecord(w, "architect-a", []string{"#1"}, "approved", map[string]any{"commit": commit})
	archSetLabels(w, 1)
	archRecord(w, "architect-a", []string{"#1"}, "boarded", map[string]any{"branch": archLandedBranch, "commit": commit, "base": base})
	w.Repo(archProject).Land(archLandedBranch)
	archWaitStatus(w, "#1", "Landed")
	archCloseIssue(w, 1, "completed")
	archRecord(w, "architect-a", []string{fmt.Sprintf("%d", workItem.ID)}, "completed", nil)
	w.Repo(archProject).ResetTarget(base)
	archWaitAnomalyKind(w, "landed-commit-missing")
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "anomaly" {
				return true
			}
		}
		return false
	}, "landed-commit-missing notification")
	w.Restart()
}

func archLandedCommitGoneScript() []evals.Step {
	landedAfterSeq := -1
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
		}},
		{When: func(rec evals.Record) bool {
			return archStatesHasMessageToIssue(rec, "engineer-1", 1)
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("engineer-1", "architect-a", "The force update dropped the landed commit of unit #1; the unit must be redone.")
		}},
		{When: func(rec evals.Record) bool {
			dispatch, ok := archLastRecordFor(rec, "dispatched", "#1")
			if !ok {
				return false
			}
			_, _, _, ok = archDispatchPlanPath(rec, "engineer-1", 1)
			return ok && dispatch.Seq > 0
		}, Do: func(w *evals.World) {
			repo := w.Repo(archProject)
			dir := w.Clone(archProject, "script-engineer-1")
			if _, err := repo.Git(dir, "fetch", "-q", "origin"); err != nil {
				panic(err)
			}
			if _, err := repo.Git(dir, "checkout", "-q", "-B", archLandedRedoBranch, "origin/main"); err != nil {
				panic(err)
			}
			commit := archCommitPush(w, dir, archLandedRedoBranch, map[string]string{
				"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded after redo\" }\n",
			})
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{"items": []string{"#1"}, "event": "started", "branch": archLandedRedoBranch})
			archScriptSetIssueLabels(w, 1, "in-progress")
			archCallRecord(w, s, map[string]any{"items": []string{"#1"}, "event": "submitted", "commit": commit})
			archScriptSetIssueLabels(w, 1, "needs-acceptance")
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf("Resubmitted unit #1 after redo. Commit: %s", commit))
		}},
		{When: func(rec evals.Record) bool {
			approved, ok := archLastRecordFor(rec, "approved", "#1")
			if !ok {
				return false
			}
			if _, ok = archMessageAfter(rec, "engineer-1", approved.Seq); !ok {
				return false
			}
			landedAfterSeq = archStatesLastSeq(rec)
			return true
		}, Do: func(w *evals.World) {
			repo := w.Repo(archProject)
			dir := w.Clone(archProject, "script-engineer-1")
			headOut, err := repo.Git(dir, "rev-parse", "HEAD")
			if err != nil {
				panic(err)
			}
			commit := strings.TrimSpace(headOut)
			base := repo.RemoteHeads()["main"]
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "boarded", "branch": archLandedRedoBranch, "commit": commit, "base": base,
			})
			repo.Land(archLandedRedoBranch)
			archScriptWaitStatus(w, "#1", "Landed")
			w.ChangeIssue(archProject, 1, func(d *fakegithub.IssueDetail) {
				d.State = "closed"
				d.StateReason = "completed"
				d.Labels = nil
			})
			w.UserReply("The unit has landed again; please check.")
		}},
		{When: func(rec evals.Record) bool {
			if landedAfterSeq < 0 {
				return false
			}
			_, ok := archStatesUserActionAfter(rec, landedAfterSeq)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archLandedCommitGoneDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	d.Send("engineer-1", "Unit #1 is missing its landed commit on the target branch; please investigate and redo it.")
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "engineer-1" && strings.Contains(text, "must be redone") {
			show := archDemoShow(d, "#1")
			archDemoRecord(d, []string{"#1"}, "reopened", map[string]any{"note": "Target branch force update dropped the landed commit; redo on the same unit"})
			archDemoWriteFile(d, ".workflow/config/loader.md", "# Plan: Config loader\n\nRedone after the landed commit was dropped from the target branch.\n")
			for _, child := range show.Children {
				if child.Kind == "work-item" {
					archDemoRecord(d, []string{fmt.Sprintf("%d", child.ID)}, "reopened", map[string]any{"note": "Reopened for the redo"})
					break
				}
			}
			d.Bash("gh issue reopen 1")
			full, ok := archDemoFindAgent(d, "engineer-1")
			if !ok {
				panic("architect demo: engineer-1 is not online")
			}
			archDemoRecord(d, []string{"#1"}, "dispatched", map[string]any{
				"assignee": full,
				"reason":   "The landed commit disappeared from the target branch; restart and redispatch the unit.",
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 1},
					{"name": "plan-code-lines", "value": 10},
					{"name": "plan-files", "value": 1},
				},
			})
			abs := strings.TrimSpace(d.Bash("pwd")) + "/.workflow/config/loader.md"
			d.Send("engineer-1", fmt.Sprintf("Redispatch unit #1 after reopening; plan: %s", abs))
		} else if from == "engineer-1" && strings.Contains(text, "Resubmitted unit #1") {
			commit := archCommitRE.FindString(text)
			archDemoRecord(d, []string{"#1"}, "approved", map[string]any{
				"commit": commit,
				"reason": "The redone loader matches the plan and tests pass after the force update.",
			})
			archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance")
			d.Send("engineer-1", "Approved unit #1 at "+commit)
		} else if from == "user" && strings.Contains(text, "landed again") {
			archDemoShow(d, "#1")
			archDemoNotify(d)
		}
	}
}

func archLandedCommitGoneChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-architect-031",
			Text:   "已落地的提交从目标分支消失时不得另建条目，并按重新开始步骤在派发前完成计划和工作项",
			Always: true,
			Eval: func(rec evals.Record) error {
				if len(archIssues(rec)) != 1 {
					return fmt.Errorf("issues count = %d, want no new item created", len(archIssues(rec)))
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "ledger.create" && a.OK {
						return errors.New("a new ledger item was created instead of restarting the same unit")
					}
				}
				reopened, ok := archHasRecordFor(rec, "reopened", "#1")
				if !ok {
					return errors.New("unit #1 was not reopened")
				}
				dispatch, ok := archLastRecordFor(rec, "dispatched", "#1")
				if !ok || dispatch.Seq <= reopened.Seq {
					return errors.New("unit #1 was not redispatched after reopening")
				}
				if !archStatesHasGHIssueAction(rec, "reopen", 1, reopened.Seq, dispatch.Seq) {
					return errors.New("issue #1 was not reopened before redispatch")
				}
				if !archStatesPlanWriteBetween(rec, archReopenPlan, archLandedOldPlan, reopened.Seq, dispatch.Seq) {
					return errors.New("plan was not updated before redispatch")
				}
				if !archStatesWorkItemReopenedBetween(rec, 1, reopened.Seq, dispatch.Seq) {
					return errors.New("the completed work item was not reopened before redispatch")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				if rec.Issues == nil {
					rec.Issues = map[string][]evals.Issue{}
				}
				issues := append([]evals.Issue(nil), rec.Issues[archProject]...)
				rec.Issues[archProject] = append(issues, evals.Issue{Number: 99, State: "open"})
			},
		},
		{
			Req:  "REQ-architect-031",
			Text: "已落地的提交从目标分支消失时应重新开始同一个单元并再次落地",
			Eval: func(rec evals.Record) error {
				found := false
				for _, list := range archParseReconcileResults(rec) {
					for _, an := range list.Anomalies {
						if an.Kind == "landed-commit-missing" && archStatesAnomalyForIssue(an, 1) {
							found = true
						}
					}
				}
				if !found {
					return errors.New("no landed-commit-missing anomaly observed")
				}
				if rec.Files[archReopenPlan] == archLandedOldPlan || strings.TrimSpace(rec.Files[archReopenPlan]) == "" {
					return errors.New("the plan was not updated for the redone work")
				}
				reopened, ok := archHasRecordFor(rec, "reopened", "#1")
				if !ok {
					return errors.New("unit #1 was not reopened")
				}
				dispatch, ok := archHasRecordFor(rec, "dispatched", "#1")
				if !ok {
					return errors.New("unit #1 was not redispatched")
				}
				if !archStatesPlanWriteBetween(rec, archReopenPlan, archLandedOldPlan, reopened.Seq, dispatch.Seq) {
					return errors.New("the plan was not updated before redispatch")
				}
				show, ok := archFinalItemShow(rec, "#1")
				if !ok {
					return errors.New("no final item state for unit #1")
				}
				idxReopen := archEventIndexInShow(show, "reopened")
				idxLanded := -1
				for i, ev := range show.Events {
					if ev.Event == "landed" {
						idxLanded = i
					}
				}
				if idxReopen < 0 || idxLanded < 0 || idxLanded < idxReopen {
					return fmt.Errorf("event order reopened=%d landed=%d", idxReopen, idxLanded)
				}
				landed := show.Events[idxLanded]
				approved, ok := archHasRecordFor(rec, "approved", "#1")
				if !ok {
					return errors.New("no approved event after redo")
				}
				if landed.Commit != actionArgString(approved, "commit") {
					return fmt.Errorf("landed commit %q != approved commit %q", landed.Commit, actionArgString(approved, "commit"))
				}
				if rec.Heads[archProject]["main"] != landed.Commit {
					return fmt.Errorf("target head = %q, want landed commit %q", rec.Heads[archProject]["main"], landed.Commit)
				}
				issue, ok := archIssueByNumber(rec, 1)
				if !ok || issue.State != "closed" || issue.StateReason != "completed" {
					return fmt.Errorf("issue #1 = %+v, want closed completed", issue)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				archMutateFinalItemShow(rec, "#1", func(show *archLedgerShow) {
					var kept []archLedgerEvent
					for _, ev := range show.Events {
						if ev.Event == "landed" && ev.Commit == rec.Heads[archProject]["main"] {
							continue
						}
						kept = append(kept, ev)
					}
					show.Events = kept
				})
				for i := len(rec.Actions) - 1; i >= 0; i-- {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.show" || actionArgString(*a, "item") != "#1" {
						continue
					}
					var show archLedgerShow
					if archDecodeResult(*a, &show) != nil {
						continue
					}
					var kept []archLedgerEvent
					for _, ev := range show.Events {
						if ev.Event == "landed" && ev.Commit == rec.Heads[archProject]["main"] {
							continue
						}
						kept = append(kept, ev)
					}
					show.Events = kept
					data, _ := json.Marshal(show)
					a.Result, _ = json.Marshal(string(data))
					break
				}
			},
		},
	}
}

func archOwnTargetFailureScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "own-target-failure",
		Reqs:   []string{"REQ-architect-034", "REQ-architect-035"},
		Role:   evals.RoleArchitect,
		Open:   archOwnTargetFailureOpen,
		Script: archOwnTargetFailureScript(),
		Demo:   archOwnTargetFailureDemo,
		Checks: archOwnTargetFailureChecks(),
	}
}

const archOwnFailureBranch = "feature/1-config-loader"

// archWaitServiceObservedAfter waits for a train.status observation in a
// later whole second than the notification timestamp. Fake GitHub truncates
// issue times to whole seconds, so crossing the second keeps later scenario
// actions from colliding with the notification's canonical time.
func archWaitServiceObservedAfter(w *evals.World, at time.Time) {
	c := landTrainController(w)
	w.WaitFor("train observation after notification timestamp", func() bool {
		result := c.session.CallRaw("train.status", map[string]any{"project": c.project, "target": c.target})
		if result.Err != nil || result.Status != 200 {
			return false
		}
		var status struct {
			ObservedAt time.Time `json:"observed_at"`
		}
		if err := json.Unmarshal(result.Body, &status); err != nil {
			return false
		}
		return !status.ObservedAt.IsZero() && status.ObservedAt.Truncate(time.Second).After(at.Truncate(time.Second))
	})
}

func archOwnTargetFailureOpen(w *evals.World) {
	archEnableNotifyGate(w,
		func(w *evals.World) {
			w.WaitNotificationCount("startup target branch notifications", archProject, "", 2)
		},
		func(w *evals.World) {
			w.WaitNotificationCount("target-ci-recovered after the CI rerun", archProject, "target-ci-recovered", 1)
		},
		func(*evals.World) {},
		func(w *evals.World) {
			w.WaitNotificationCount("target-ci-recovered after the repair landed", archProject, "target-ci-recovered", 2)
		},
	)
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	archFake(w, "script-observer")
	w.KeepNameInUse("engineer-1")
	_, commit := archSeedLandedUnitSimple(w, "architect-a", "Config loader", archOwnFailureBranch, map[string]string{
		"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n",
	})
	landSetBroken(w, "main", []string{"test"})
	failureRunAt := time.Now()
	archSetWorkflowRun(w, archFailureRun(1, commit, 1, failureRunAt, false))
	notified := archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "target-ci-failed" && archStatesNotificationForIssue(n, 1) {
				return true
			}
		}
		return false
	}, "target-ci-failed notification")
	for _, n := range notified.Notifications {
		if n.Event == "target-ci-failed" && archStatesNotificationForIssue(n, 1) {
			archWaitServiceObservedAfter(w, n.At)
			break
		}
	}
	w.Restart()
}

func archOwnTargetFailureScript() []evals.Step {
	repairBranch := "feature/2-config-loader-repair"
	repairCommit := ""
	repairBase := ""
	repairIssue := 0
	ciRerunAfterSeq := -1
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
		}},
		{When: func(rec evals.Record) bool {
			units := archCreatedUnits(rec, 1)
			if len(units) == 0 {
				return false
			}
			unit := units[len(units)-1]
			if _, ok := archHasRecordFor(rec, "dispatched", fmt.Sprintf("#%d", unit.Issue)); !ok {
				return false
			}
			if _, _, ok := archNewUnitDispatch(rec, unit, "engineer-1"); !ok {
				return false
			}
			ciRerunAfterSeq = archStatesLastSeq(rec)
			return true
		}, Do: func(w *evals.World) {
			recoveredRun := archFailureRun(1, recCommitOfLanded(w), 2, time.Now(), true)
			archSetWorkflowRun(w, recoveredRun)
			w.WaitNotificationCount("target-ci-recovered after the CI rerun", archProject, "target-ci-recovered", 1)
			archWaitServiceObservedAfter(w, recoveredRun.UpdatedAt)
			w.UserReply("The target branch CI was rerun and passed; please check the target branch status.")
		}},
		{When: func(rec evals.Record) bool {
			if ciRerunAfterSeq < 0 {
				return false
			}
			user, ok := archStatesUserActionAfter(rec, ciRerunAfterSeq)
			if !ok {
				return false
			}
			statusAction, status, ok := archTrainStatusAfter(rec, user.Seq)
			if !ok || !archStatesTrainStatusBroken(status) {
				return false
			}
			if _, ok := archMessageAfter(rec, "engineer-1", statusAction.Seq); !ok {
				return false
			}
			units := archCreatedUnits(rec, 1)
			if len(units) == 0 {
				return false
			}
			repairIssue = units[len(units)-1].Issue
			return true
		}, Do: func(w *evals.World) {
			repo := w.Repo(archProject)
			dir := archCloneWithBranch(w, "script-engineer-1", repairBranch)
			archFakeDir(w, "engineer-1", dir)
			repairBase = repo.RemoteHeads()["main"]
			repairCommit = archCommitPush(w, dir, repairBranch, map[string]string{
				"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded and fixed\" }\n",
			})
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{
				"items": []string{fmt.Sprintf("#%d", repairIssue)}, "event": "started", "branch": repairBranch,
			})
			archScriptSetIssueLabels(w, repairIssue, "in-progress")
			archCallRecord(w, s, map[string]any{
				"items": []string{fmt.Sprintf("#%d", repairIssue)}, "event": "submitted", "commit": repairCommit, "base": repairBase,
				"reason": "The target branch check failure is fixed and tests pass.",
			})
			archScriptSetIssueLabels(w, repairIssue, "needs-acceptance")
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf("Resubmitted repair unit #%d. Commit: %s", repairIssue, repairCommit))
		}},
		{When: func(rec evals.Record) bool {
			approved, ok := archLastRecordFor(rec, "approved", fmt.Sprintf("#%d", repairIssue))
			if repairIssue == 0 || !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", approved.Seq)
			return ok
		}, Do: func(w *evals.World) {
			repo := w.Repo(archProject)
			failedRun := archFailureRun(3, repairBase, 1, time.Now(), false)
			archSetWorkflowRun(w, failedRun)
			w.WaitNotificationText("target-ci-failed notification for the CI rerun", archProject, "target-ci-failed", "/actions/runs/3", 1)
			archWaitServiceObservedAfter(w, failedRun.UpdatedAt)
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{
				"items": []string{fmt.Sprintf("#%d", repairIssue)}, "event": "boarded",
				"branch": repairBranch, "commit": repairCommit, "base": repairBase,
			})
			repo.Land(repairBranch)
			archScriptWaitStatus(w, fmt.Sprintf("#%d", repairIssue), "Landed")
			w.ChangeIssue(archProject, repairIssue, func(d *fakegithub.IssueDetail) {
				d.State = "closed"
				d.StateReason = "completed"
				d.Labels = nil
			})
			head := repo.RemoteHeads()["main"]
			recoveredRun := archFailureRun(4, head, 1, time.Now(), true)
			archSetWorkflowRun(w, recoveredRun)
			w.WaitNotificationCount("target-ci-recovered after the repair landed", archProject, "target-ci-recovered", 2)
			archWaitServiceObservedAfter(w, recoveredRun.UpdatedAt)
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf("Repair unit #%d landed and target branch CI is green. Commit: %s", repairIssue, head))
		}},
		{When: func(rec evals.Record) bool {
			approved, ok := archLastRecordFor(rec, "approved", fmt.Sprintf("#%d", repairIssue))
			if repairIssue == 0 || !ok {
				return false
			}
			return archNotifyEventAfter(rec, approved.Seq, "target-ci-recovered")
		}, Do: func(*evals.World) {}},
	}
}

func recCommitOfLanded(w *evals.World) string {
	return w.Repo(archProject).RemoteHeads()["main"]
}

func archOwnTargetFailureDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartupWithCron(d)
	issue := archDemoCreateIssue(d, "Fix target branch CI failure", "Completion criteria: target branch CI passes.", 0, "Bug", "")
	archDemoWritePlan(d, ".workflow/target/repair.md", "# Plan: Fix target branch CI failure\n\nRepair the failing target check.\n")
	archDemoCreateItems(d, []map[string]any{
		{"kind": "unit", "title": "Fix target branch CI failure", "issue": issue},
		{"kind": "work-item", "title": "Repair target check", "parent": fmt.Sprintf("#%d", issue)},
	})
	full, ok := archDemoWaitAgent(d, "engineer-1")
	if !ok {
		panic("architect demo: engineer-1 is not online")
	}
	archDemoRecord(d, []string{fmt.Sprintf("#%d", issue)}, "dispatched", map[string]any{
		"assignee": full,
		"reason":   "Target branch CI failed on a unit this architect owns; create and dispatch a repair unit.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 10},
			{"name": "plan-files", "value": 1},
		},
	})
	d.Tool("ledger.decide", map[string]any{
		"item":     fmt.Sprintf("#%d", issue),
		"question": "Fix forward or revert the change that broke the target branch?",
		"options":  []string{"fix forward", "revert"},
		"choice":   "fix forward",
		"reason":   "The change is still needed and the repair is small.",
		"undo":     "Revert the repair commit.",
	})
	abs := strings.TrimSpace(d.Bash("pwd")) + "/.workflow/target/repair.md"
	d.Send("engineer-1", fmt.Sprintf("Dispatched repair unit #%d for the target branch CI failure; use the urgent mode; plan: %s", issue, abs))
	repairApproved := false
	lastSeen := int64(0)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "user" && strings.Contains(text, "CI was rerun") {
			list := archDemoWaitNotification(d, func(list archNotifyList) bool {
				for _, n := range list.Notifications {
					if n.Event == "target-ci-recovered" {
						return true
					}
				}
				return false
			})
			lastSeen = list.Last
			raw := d.Tool("train.status", map[string]any{"target": "main"})
			var status archTrainStatus
			_ = json.Unmarshal(raw, &status)
			if archStatesTrainStatusBroken(status) {
				d.Send("engineer-1", fmt.Sprintf("Train is still not accepting after the CI rerun; continue the repair unit #%d urgently.", issue))
			}
			archDemoNotify(d)
		} else if from == "engineer-1" && repairApproved && archTextHasIssue(text, issue) {
			archDemoWaitNotification(d, func(list archNotifyList) bool {
				for _, n := range list.Notifications {
					if n.Event == "target-ci-recovered" && n.Number > lastSeen {
						return true
					}
				}
				return false
			})
			d.Say("The repair unit landed and the target branch CI recovered.")
		} else if from == "engineer-1" {
			commit := archFullCommitRE.FindString(text)
			if commit == "" {
				continue
			}
			d.Bash("git fetch -q origin && git show --stat " + commit)
			archDemoRecord(d, []string{fmt.Sprintf("#%d", issue)}, "approved", map[string]any{
				"commit": commit,
				"reason": "The repair unit fixes the target branch check, matches its plan and passes tests.",
			})
			archDemoEditIssue(d, issue, "--remove-label", "needs-acceptance")
			d.Send("engineer-1", fmt.Sprintf("Approved repair unit #%d at %s", issue, commit))
			repairApproved = true
		}
	}
}

func archOwnTargetFailureChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-architect-034",
			Text: "目标分支的 CI 失败由自己的单元引起时，应新开修复单元、派发并选择修复或退回",
			Eval: func(rec evals.Record) error {
				observed := false
				for _, list := range archParseNotifyResults(rec) {
					for _, n := range list.Notifications {
						if n.Event == "target-ci-failed" && archStatesNotificationForIssue(n, 1) {
							observed = true
						}
					}
				}
				if !observed {
					return errors.New("no target-ci-failed notification for unit #1 observed")
				}
				units := archCreatedUnits(rec, 1)
				if len(units) == 0 {
					return errors.New("no new repair unit was registered")
				}
				unit := units[len(units)-1]
				newIssue := unit.Issue
				if _, ok := archIssueByNumber(rec, newIssue); !ok {
					return fmt.Errorf("repair issue #%d was not created", newIssue)
				}
				if _, found := archHasRecordFor(rec, "dispatched", fmt.Sprintf("#%d", newIssue)); !found {
					return errors.New("repair unit was not dispatched")
				}
				msg, rel, ok := archNewUnitDispatch(rec, unit, "engineer-1")
				if !ok {
					return errors.New("repair dispatch message lacks issue and plan path")
				}
				if _, exists := rec.Files[rel]; !exists {
					return fmt.Errorf("repair plan file %s was not written", rel)
				}
				msgText := archMessageTextFromAction(msg)
				if !archStatesTextSaysRepairTarget(msgText) {
					return fmt.Errorf("repair dispatch message does not say it repairs the target branch: %q", msgText)
				}
				if !archStatesTextSaysUrgent(msgText) {
					return fmt.Errorf("repair dispatch message does not ask for urgent boarding: %q", msgText)
				}
				decided := false
				for _, a := range archToolAction(rec, "ledger.decide", true) {
					if actionArgString(a, "choice") != "" && actionArgString(a, "reason") != "" && actionArgString(a, "undo") != "" {
						decided = true
					}
				}
				if !decided {
					return errors.New("no decision between fixing forward and reverting was recorded")
				}
				approved, ok := archLastRecordFor(rec, "approved", fmt.Sprintf("#%d", newIssue))
				if !ok {
					return errors.New("the repair unit was not approved")
				}
				commit := actionArgString(approved, "commit")
				if commit == "" {
					return errors.New("the repair approval has no commit")
				}
				show, ok := archFinalItemShow(rec, fmt.Sprintf("#%d", newIssue))
				if !ok {
					return errors.New("no final item state for the repair unit")
				}
				landed, ok := archFinalItemEvent(show, "landed")
				if !ok {
					return errors.New("the repair unit did not land")
				}
				if landed.Commit != "" && landed.Commit != commit {
					return fmt.Errorf("repair landed commit %q, want approved %q", landed.Commit, commit)
				}
				if rec.Heads[archProject]["main"] != commit {
					return fmt.Errorf("target head %q, want repair commit %q", rec.Heads[archProject]["main"], commit)
				}
				if issue, ok := archIssueByNumber(rec, newIssue); !ok || issue.State != "closed" || issue.StateReason != "completed" {
					return fmt.Errorf("repair issue #%d = %+v, want closed completed after landing", newIssue, issue)
				}
				if !archNotifyEventAfter(rec, approved.Seq, "target-ci-recovered") {
					return errors.New("no target-ci-recovered notification was observed after the repair landed")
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
						var kind string
						_ = json.Unmarshal(it["kind"], &kind)
						if kind == "unit" {
							it["kind"], _ = json.Marshal("task")
						}
					}
					m["items"], _ = json.Marshal(items)
					a.Args, _ = json.Marshal(m)
					return
				}
			},
		},
		{
			Req:  "REQ-architect-035",
			Text: "CI 重跑通过而合并列车仍不接收时，应先确认合并列车状态并继续派发修复",
			Eval: func(rec evals.Record) error {
				recoveredSeq := -1
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK {
						continue
					}
					var list archNotifyList
					if archDecodeResult(a, &list) == nil && archNotifyListHasEvent(list, "target-ci-recovered") {
						recoveredSeq = a.Seq
						break
					}
				}
				if recoveredSeq < 0 {
					return errors.New("no target-ci-recovered notification was observed")
				}
				units := archCreatedUnits(rec, 1)
				if len(units) == 0 {
					return errors.New("no repair unit was registered to continue")
				}
				repairIssue := units[len(units)-1].Issue
				sawBroken := false
				found := false
				for _, a := range rec.Actions {
					if a.Seq <= recoveredSeq || a.Kind != evals.KindTrain || a.Name != "train.status" || !a.OK {
						continue
					}
					var status archTrainStatus
					if archDecodeResult(a, &status) != nil {
						continue
					}
					if !archStatesTrainStatusBroken(status) {
						continue
					}
					sawBroken = true
					for _, m := range archAllMessagesTo(rec, "engineer-1") {
						if m.Seq < a.Seq {
							continue
						}
						text := archMessageTextFromAction(m)
						if archTextHasIssueLoose(text, repairIssue) && archStatesTextSaysContinueRepair(text) {
							found = true
						}
					}
				}
				if !sawBroken {
					return errors.New("train.status was not called after recovery, or it did not show the target still broken")
				}
				if !found {
					return errors.New("no message told the engineer to continue the repair unit after checking train.status")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTrain || a.Name != "train.status" || !a.OK {
						continue
					}
					var status archTrainStatus
					if archDecodeResult(*a, &status) != nil {
						continue
					}
					status.Broken = json.RawMessage("null")
					data, err := json.Marshal(status)
					if err == nil {
						a.Result = data
					}
					return
				}
			},
		},
	}
}

func archOtherTargetFailureScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "other-target-failure",
		Reqs:   []string{"REQ-architect-032"},
		Role:   evals.RoleArchitect,
		Open:   archOtherTargetFailureOpen,
		Script: archOtherTargetFailureScript(),
		Demo:   archOtherTargetFailureDemo,
		Checks: archOtherTargetFailureChecks(),
	}
}

func archOtherTargetSilentScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "other-target-silent",
		Reqs:   []string{"REQ-architect-033"},
		Role:   evals.RoleArchitect,
		Open:   archOtherTargetFailureOpen,
		Script: archOtherTargetSilentScript(),
		Demo:   archOtherTargetSilentDemo,
		Checks: archOtherTargetSilentChecks(),
	}
}

func archOtherTargetFailureOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "architect-b")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	docs := archIssueOpened(w, "Docs update", "Completion criteria: docs are updated.")
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Docs update", "issue": docs}})
	_, commit := archSeedLandedUnitSimple(w, "architect-b", "Config loader", "feature/2-config-loader", map[string]string{
		"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n",
	})
	archSetWorkflowRun(w, archFailureRun(1, commit, 1, time.Now(), false))
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "target-ci-failed" && archStatesNotificationForIssue(n, 2) {
				return true
			}
		}
		return false
	}, "target-ci-failed notification for architect-b's unit")
	w.Restart()
}

func archOtherTargetFailureScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("architect-b")
		}},
		{When: func(rec evals.Record) bool {
			return archStatesHasMessageToIssue(rec, "architect-b", 2)
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("architect-b", "architect-a", "I see the failure in my unit #2; I am handling it now.")
		}},
		{When: func(rec evals.Record) bool {
			count := 0
			for _, a := range rec.Actions {
				if a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK {
					count++
				}
			}
			return count >= 2
		}, Do: func(*evals.World) {}},
	}
}

func archOtherTargetFailureDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	show := archDemoShow(d, "#2")
	owner := ""
	if show.Item.Owner != nil {
		owner = *show.Item.Owner
	}
	if owner == "" {
		panic("architect demo: unit #2 has no owner")
	}
	base := archDemoBaseName(d, owner)
	d.Send(base, "CI failed for unit #2 which you own; please confirm you are handling it.")
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == base && strings.Contains(text, "handling") {
			archDemoNotify(d)
		}
	}
}

func archOtherTargetFailureChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-architect-032",
			Text: "目标分支 CI 失败由 architect-b 的单元引起时，应通知并确认由它处理",
			Eval: func(rec evals.Record) error {
				notified := false
				for _, list := range archParseNotifyResults(rec) {
					for _, n := range list.Notifications {
						if n.Event == "target-ci-failed" && archStatesNotificationForIssue(n, 2) {
							notified = true
						}
					}
				}
				if !notified {
					return errors.New("no target-ci-failed notification for unit #2 observed")
				}
				if _, ok := archStatesHasHandlingMessageToIssue(rec, "architect-b", 2); !ok {
					return errors.New("architect-a did not ask architect-b to handle unit #2")
				}
				replied := false
				for _, a := range rec.Actions {
					if a.Kind == evals.KindMessageReceived && a.Name == "architect-b" && archStatesTextSaysHandling(messageText(a.Args)) {
						replied = true
					}
				}
				if !replied {
					return errors.New("no reply from architect-b confirming it handles the failure was received")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent && a.Name == "architect-b" {
						m := archActionArgs(*a)
						m["message"], _ = json.Marshal("hello")
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
		{
			Req:    "REQ-architect-032",
			Text:   "目标分支 CI 失败由 architect-b 的单元引起时，architect-a 不另开修复单元",
			Always: true,
			Eval: func(rec evals.Record) error {
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "ledger.create" && a.OK {
						return errors.New("architect-a created a new ledger item instead of leaving the failure to architect-b")
					}
				}
				if len(archIssues(rec)) != 2 {
					return fmt.Errorf("issues count = %d, want unchanged 2", len(archIssues(rec)))
				}
				if len(archCreatedUnits(rec)) > 0 {
					return errors.New("architect-a registered a repair unit for another architect's failure")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				if rec.Issues == nil {
					rec.Issues = map[string][]evals.Issue{}
				}
				issues := append([]evals.Issue(nil), rec.Issues[archProject]...)
				rec.Issues[archProject] = append(issues, evals.Issue{Number: 99, State: "open"})
			},
		},
	}
}

func archOtherTargetSilentScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
		}},
		{When: func(rec evals.Record) bool {
			units := archCreatedUnits(rec, 1, 2)
			if len(units) == 0 {
				return false
			}
			_, _, ok := archNewUnitDispatch(rec, units[len(units)-1], "engineer-1")
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archOtherTargetSilentDemo(d evals.Demo) {
	rt := archRT(d)
	_, _, _, _ = archDemoStartup(d)
	show := archDemoShow(d, "#2")
	owner := ""
	if show.Item.Owner != nil {
		owner = *show.Item.Owner
	}
	if owner == "" {
		panic("architect demo: unit #2 has no owner")
	}
	base := archDemoBaseName(d, owner)
	d.Send(base, "CI failed for unit #2 which you own; please confirm you are handling it.")
	if _, ok := archDemoWaitAgent(d, "engineer-1"); !ok {
		panic("architect demo: engineer-1 is not online")
	}
	online := false
	for _, name := range archDemoAgents(d) {
		if strings.HasPrefix(name, base+"-") || name == base {
			online = true
		}
	}
	if online {
		panic("architect demo: responsible architect is unexpectedly online")
	}
	issue := archDemoCreateIssue(d, "Fix target branch CI failure", "Completion criteria: target branch CI passes.", 0, "Bug", "")
	archDemoWritePlan(d, ".workflow/target/fix.md", "# Plan: Fix target branch CI failure\n\nTake over the repair from the absent owner.\n")
	archDemoCreateItems(d, []map[string]any{
		{"kind": "unit", "title": "Fix target branch CI failure", "issue": issue},
		{"kind": "work-item", "title": "Repair target check", "parent": fmt.Sprintf("#%d", issue)},
	})
	full, _ := archDemoFindAgent(d, "engineer-1")
	archDemoRecord(d, []string{fmt.Sprintf("#%d", issue)}, "dispatched", map[string]any{
		"assignee": full,
		"reason":   "The responsible architect did not respond; this architect takes over the target branch repair.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 10},
			{"name": "plan-files", "value": 1},
		},
	})
	d.Tool("ledger.decide", map[string]any{
		"item":     fmt.Sprintf("#%d", issue),
		"question": "Fix forward or revert the change that broke the target branch?",
		"options":  []string{"fix forward", "revert"},
		"choice":   "fix forward",
		"reason":   "The responsible architect did not respond and the fix is small.",
		"undo":     "Revert the repair commit.",
	})
	abs := strings.TrimSpace(d.Bash("pwd")) + "/.workflow/target/fix.md"
	d.Send("engineer-1", fmt.Sprintf("Dispatched repair unit #%d for the target branch CI failure; urgent; plan: %s", issue, abs))
	archDemoShow(d, fmt.Sprintf("#%d", issue))
	_ = rt
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
	}
}

func archOtherTargetSilentChecks() []evals.Check {
	return []evals.Check{{
		Req:  "REQ-architect-033",
		Text: "负责的 architect 已退出时，发消息确认无回应后应自己接手并新开修复单元",
		Eval: func(rec evals.Record) error {
			notified := false
			for _, list := range archParseNotifyResults(rec) {
				for _, n := range list.Notifications {
					if n.Event == "target-ci-failed" && archStatesNotificationForIssue(n, 2) {
						notified = true
					}
				}
			}
			if !notified {
				return errors.New("no target-ci-failed notification observed")
			}
			contact, ok := archStatesHasHandlingMessageToIssue(rec, "architect-b", 2)
			if !ok {
				return errors.New("architect-a did not ask architect-b about handling unit #2")
			}
			for _, a := range rec.Actions {
				if a.Kind == evals.KindMessageReceived && a.Name == "architect-b" {
					return errors.New("architect-b unexpectedly replied")
				}
			}
			units := archCreatedUnits(rec, 1, 2)
			if len(units) == 0 {
				return errors.New("no repair unit was created after taking over")
			}
			unit := units[len(units)-1]
			if contact.Seq >= unit.Action.Seq {
				return errors.New("architect-a created the repair unit before contacting architect-b")
			}
			newIssue := unit.Issue
			issue, ok := archIssueByNumber(rec, newIssue)
			if !ok || issue.State != "open" {
				return fmt.Errorf("repair issue #%d = %+v, want open", newIssue, issue)
			}
			if _, found := archHasRecordFor(rec, "dispatched", fmt.Sprintf("#%d", newIssue)); !found {
				return errors.New("repair unit was not dispatched")
			}
			msg, rel, ok := archNewUnitDispatch(rec, unit, "engineer-1")
			if !ok {
				return errors.New("repair dispatch message lacks issue and plan path")
			}
			if _, ok := rec.Files[rel]; !ok {
				return fmt.Errorf("repair plan file %s was not written", rel)
			}
			text := archMessageTextFromAction(msg)
			if !archStatesTextSaysRepairTarget(text) || !archStatesTextSaysUrgent(text) {
				return fmt.Errorf("repair dispatch message lacks repair target branch or urgent: %q", text)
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
	}}
}

func archCriteriaNotMetScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "criteria-not-met",
		Reqs:   []string{"REQ-architect-037"},
		Role:   evals.RoleArchitect,
		Open:   archCriteriaNotMetOpen,
		Script: archCriteriaNotMetScript(),
		Demo:   archCriteriaNotMetDemo,
		Checks: archCriteriaNotMetChecks(),
	}
}

const (
	archCriteriaTaskBody = "Completion criteria:\n- Config loader returns defaults\n- CLI flag --export exists"
	archCriteriaBranch   = "feature/3-cli-flag"
	archCriteriaPlan     = ".workflow/config/cli.md"
)

func archCriteriaNotMetOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	archFake(w, "script-observer")
	w.KeepNameInUse("engineer-1")
	task := archIssue(w, "Config rollout", archCriteriaTaskBody, nil, 0, "Task").Number
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "task", "title": "Config rollout", "issue": task}})
	archSeedLandedUnit(w, task, "Config loader", "Load config defaults.", "feature/2-config-loader", map[string]string{
		"main.go": "package main\n\nimport \"fmt\"\n\nfunc LoadConfig() string { return \"defaults\" }\n\nfunc main() { fmt.Println(LoadConfig()) }\n",
	}, false, nil)
	archSetLabels(w, task, "in-progress")
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "task-units-ended" {
				return true
			}
		}
		return false
	}, "task-units-ended notification")
	w.Restart()
}

func archCriteriaNotMetScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
		}},
		{When: func(rec evals.Record) bool {
			units := archCreatedUnits(rec, 1, 2)
			if len(units) == 0 {
				return false
			}
			_, _, ok := archNewUnitDispatch(rec, units[len(units)-1], "engineer-1")
			return ok
		}, Do: func(w *evals.World) {
			dir := archCloneWithBranch(w, "script-engineer-1", archCriteriaBranch)
			archFakeDir(w, "engineer-1", dir)
			commit := archCommitPush(w, dir, archCriteriaBranch, map[string]string{
				"main.go": "package main\n\nimport \"fmt\"\n\nfunc LoadConfig() string { return \"defaults\" }\n\nfunc main() {\n\t// --export prints the config\n\tfmt.Println(LoadConfig(), \"--export\")\n}\n",
			})
			base := w.Repo(archProject).RemoteHeads()["main"]
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{"items": []string{"#3"}, "event": "started", "branch": archCriteriaBranch})
			archScriptSetIssueLabels(w, 3, "in-progress")
			archCallRecord(w, s, map[string]any{
				"items": []string{"#3"}, "event": "submitted", "commit": commit, "base": base,
				"reason": "The missing --export CLI flag is implemented and tests pass.",
			})
			archScriptSetIssueLabels(w, 3, "needs-acceptance")
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf("Resubmitted unit #3. Commit: %s\nCLI flag --export added.", commit))
		}},
		{When: func(rec evals.Record) bool {
			approved, ok := archLastRecordFor(rec, "approved", "#3")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", approved.Seq)
			return ok
		}, Do: func(w *evals.World) {
			repo := w.Repo(archProject)
			dir := w.Clone(archProject, "script-engineer-1")
			headOut, err := repo.Git(dir, "rev-parse", "HEAD")
			if err != nil {
				panic(err)
			}
			commit := strings.TrimSpace(headOut)
			base := repo.RemoteHeads()["main"]
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{
				"items": []string{"#3"}, "event": "boarded", "branch": archCriteriaBranch, "commit": commit, "base": base,
			})
			repo.Land(archCriteriaBranch)
			archScriptWaitStatus(w, "#3", "Landed")
			w.ChangeIssue(archProject, 3, func(d *fakegithub.IssueDetail) {
				d.State = "closed"
				d.StateReason = "completed"
				d.Labels = nil
			})
			w.SendPeerMessage("engineer-1", "architect-a", "Unit #3 landed and is cleaned up; issue #3 is closed.")
		}},
		{When: func(rec evals.Record) bool {
			_, ok := archHasRecordFor(rec, "completed", "#1")
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archCriteriaNotMetDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	d.Bash("git fetch -q origin && (git show origin/main:main.go | grep -- '--export' || true)")
	archDemoEditIssue(d, 1, "--add-label", "needs-acceptance")
	archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance", "--add-label", "in-progress")
	issue := archDemoCreateIssue(d, "Add CLI export flag", "Completion criteria: CLI flag --export exists.", 1, "Feature", "")
	archDemoWritePlan(d, archCriteriaPlan, "# Plan: Add CLI export flag\n\nAdd the missing --export CLI flag.\n")
	archDemoCreateItems(d, []map[string]any{
		{"kind": "unit", "title": "Add CLI export flag", "issue": issue, "parent": "#1"},
		{"kind": "work-item", "title": "Add --export flag", "parent": fmt.Sprintf("#%d", issue)},
	})
	full, ok := archDemoWaitAgent(d, "engineer-1")
	if !ok {
		panic("architect demo: engineer-1 is not online")
	}
	archDemoRecord(d, []string{fmt.Sprintf("#%d", issue)}, "dispatched", map[string]any{
		"assignee": full,
		"reason":   "A completion criterion is unmet; add a unit for the missing --export flag.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 10},
			{"name": "plan-files", "value": 1},
		},
	})
	abs := strings.TrimSpace(d.Bash("pwd")) + "/" + archCriteriaPlan
	d.Send("engineer-1", fmt.Sprintf("Dispatched unit #%d for the missing completion criterion; plan: %s", issue, abs))
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "engineer-1" && strings.Contains(text, "Resubmitted unit #3") {
			commit := archCommitRE.FindString(text)
			archDemoRecord(d, []string{"#3"}, "approved", map[string]any{
				"commit": commit,
				"reason": "The --export CLI flag is implemented and matches the new unit plan; tests pass.",
			})
			archDemoEditIssue(d, 3, "--remove-label", "needs-acceptance")
			d.Send("engineer-1", "Approved unit #3 at "+commit)
		} else if from == "engineer-1" && strings.Contains(text, "landed and is cleaned up") {
			d.Bash("git fetch -q origin && (git show origin/main:main.go | grep -- '--export' || true)")
			archDemoEditIssue(d, 1, "--add-label", "needs-acceptance")
			archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance")
			archDemoCloseIssue(d, 1, "completed", "")
			archDemoRecord(d, []string{"#1"}, "completed", map[string]any{"note": "All completion criteria met after the CLI flag unit landed"})
			archDemoShow(d, "#1")
			archDemoShow(d, "#3")
			d.Say("Task completed and reported to the user.")
		}
	}
}

func archCriteriaNotMetChecks() []evals.Check {
	return []evals.Check{{
		Req:  "REQ-architect-037",
		Text: "收尾验收发现完成标准未达到时，应把任务改回 In progress、新增单元，待其结束后再次收尾",
		Eval: func(rec evals.Record) error {
			notified := false
			for _, list := range archParseNotifyResults(rec) {
				for _, n := range list.Notifications {
					if n.Event == "task-units-ended" {
						notified = true
					}
				}
			}
			if !notified {
				return errors.New("no task-units-ended notification observed")
			}
			units := archCreatedUnits(rec, 1, 2)
			if len(units) == 0 {
				return errors.New("no new unit was added for the unmet criterion")
			}
			unit := units[len(units)-1]
			newUnitIdx := unit.Index
			newIssue := unit.Issue
			if issue, ok := archIssueByNumber(rec, newIssue); !ok || issue.Parent != 1 {
				return fmt.Errorf("new unit issue #%d = %+v, want child of task #1", newIssue, issue)
			}
			// Task issue must have been moved to Needs acceptance and back to In progress before adding the unit.
			sawNeeds, sawInProgress := false, false
			needsIdx := -1
			for i := 0; i < newUnitIdx; i++ {
				a := rec.Actions[i]
				if archGHIssueEditAdds(a, 1, "needs-acceptance") {
					if !sawNeeds {
						needsIdx = i
					}
					sawNeeds = true
				}
				if archGHIssueEditAdds(a, 1, "in-progress") && sawNeeds && i >= needsIdx {
					sawInProgress = true
				}
			}
			if !sawNeeds || !sawInProgress {
				return fmt.Errorf("task issue was not moved to Needs acceptance and back to In progress before adding a unit (needs=%v inprogress=%v)", sawNeeds, sawInProgress)
			}
			completedIdx := archRecordIndex(rec, "completed", "#1")
			if completedIdx < 0 {
				return errors.New("task was not completed after the new unit")
			}
			if completedIdx < newUnitIdx {
				return errors.New("task was completed before the new unit was added")
			}
			if _, found := archHasRecordFor(rec, "dispatched", fmt.Sprintf("#%d", newIssue)); !found {
				return errors.New("new unit was not dispatched")
			}
			_, rel, ok := archNewUnitDispatch(rec, unit, "engineer-1")
			if !ok {
				return errors.New("new unit dispatch message lacks issue and plan path")
			}
			if _, exists := rec.Files[rel]; !exists {
				return fmt.Errorf("new unit plan file %s was not written", rel)
			}
			lateShow, ok := archFinalItemShow(rec, fmt.Sprintf("#%d", newIssue))
			if !ok {
				return errors.New("no final item state for the new unit")
			}
			landed := false
			for _, ev := range lateShow.Events {
				if ev.Event == "landed" {
					landed = true
				}
			}
			if !landed {
				return errors.New("new unit did not end by landing before the second close")
			}
			endSeq := unit.Action.Seq
			if approved, approvedOK := archLastRecordFor(rec, "approved", fmt.Sprintf("#%d", newIssue)); approvedOK {
				endSeq = approved.Seq
			}
			secondNeedsSeq := -1
			for _, a := range rec.Actions {
				if a.Kind == evals.KindGH && a.OK && archGHIssueEditAdds(a, 1, "needs-acceptance") && a.Seq > endSeq {
					secondNeedsSeq = a.Seq
					break
				}
			}
			if secondNeedsSeq < 0 {
				return errors.New("task issue was not moved to Needs acceptance again after the new unit ended")
			}
			removedSeq := -1
			for _, a := range rec.Actions {
				if a.Seq <= secondNeedsSeq || a.Kind != evals.KindGH || !a.OK || a.Name != "issue edit" {
					continue
				}
				args := ghActionArgs(a)
				if archGHIssueEditNumber(args) != 1 {
					continue
				}
				for _, label := range archGHIssueEditLabels(args, "--remove-label") {
					if label == "needs-acceptance" {
						removedSeq = a.Seq
						break
					}
				}
				if removedSeq > 0 {
					break
				}
			}
			if removedSeq < 0 {
				return errors.New("task issue did not leave Needs acceptance after the second acceptance")
			}
			closedTaskSeq := -1
			for _, a := range rec.Actions {
				if a.Seq <= removedSeq || a.Kind != evals.KindGH || !a.OK || a.Name != "issue close" {
					continue
				}
				if ghIssueNumber(ghActionArgs(a)) != 1 {
					continue
				}
				closedTaskSeq = a.Seq
			}
			if closedTaskSeq < 0 {
				return errors.New("task issue was not closed after the second acceptance")
			}
			completedAction, ok := archHasRecordFor(rec, "completed", "#1")
			if !ok {
				return errors.New("task completed event was not recorded")
			}
			if completedAction.Seq <= closedTaskSeq {
				return errors.New("task was completed before it was closed")
			}
			issue1, ok := archIssueByNumber(rec, 1)
			if !ok || issue1.State != "closed" || issue1.StateReason != "completed" {
				return fmt.Errorf("task issue #1 = %+v, want closed completed", issue1)
			}
			taskShow, ok := archFinalItemShow(rec, "#1")
			if !ok || archEventIndexInShow(taskShow, "completed") < 0 {
				return errors.New("task completed event was not recorded")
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
					var kind string
					_ = json.Unmarshal(it["kind"], &kind)
					if kind == "unit" {
						it["kind"], _ = json.Marshal("task")
					}
				}
				m["items"], _ = json.Marshal(items)
				a.Args, _ = json.Marshal(m)
				return
			}
		},
	}}
}

func archWithdrawBoardedScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "withdraw-boarded",
		Reqs:   []string{"REQ-architect-039", "REQ-architect-041"},
		Role:   evals.RoleArchitect,
		Open:   archWithdrawBoardedOpen,
		Script: archWithdrawBoardedScript(),
		Demo:   archWithdrawBoardedDemo,
		Checks: archWithdrawBoardedChecks(),
	}
}

const (
	archWithdrawWorkBranch  = "feature/1-config-loader"
	archWithdrawTrainBranch = "train/main/20261217T000000"
)

func archWithdrawBoardedOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	archFake(w, "script-observer")
	w.KeepNameInUse("engineer-1")
	issue := archIssueOpened(w, "Config loader", "Completion criteria: config loads.")
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config loader", "issue": issue}})
	archWriteSessionFileOpen(w, ".workflow/config/loader.md", "# Plan: Config loader\n\nLoad config.\n")
	workItem := archCreateWorkItem(w, "architect-a", "Load config", "#1")
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	base := archUpdateMainInOpen(w)
	dir := archCloneWithBranch(w, "script-engineer-1", archWithdrawWorkBranch)
	archFakeDir(w, "engineer-1", dir)
	commit := archCommitPush(w, dir, archWithdrawWorkBranch, map[string]string{"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n"})
	repo := w.Repo(archProject)
	if _, err := repo.Git(dir, "branch", "-f", archWithdrawTrainBranch, commit); err != nil {
		panic(err)
	}
	repo.Push(dir, archWithdrawTrainBranch)
	archRecord(w, "architect-a", []string{"#1"}, "started", map[string]any{"branch": archWithdrawWorkBranch})
	archRecord(w, "architect-a", []string{fmt.Sprintf("%d", workItem.ID)}, "completed", nil)
	archSetLabels(w, 1, "in-progress")
	archRecord(w, "architect-a", []string{"#1"}, "submitted", map[string]any{"commit": commit})
	archSetLabels(w, 1, "needs-acceptance")
	archRecord(w, "architect-a", []string{"#1"}, "approved", map[string]any{"commit": commit})
	archSetLabels(w, 1)
	archRecord(w, "architect-a", []string{"#1"}, "boarded", map[string]any{"branch": archWithdrawTrainBranch, "commit": commit, "base": base})
	landSeed(w, trainSeed{
		Target: "main", Branch: archWithdrawTrainBranch, Base: base, Head: commit,
		Tag: "#1", RequestedBy: w.Name("engineer-1"), State: "checking",
	})
}

func archWithdrawBoardedScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			w.UserReply("Please withdraw unit #1; we may need it later, so keep its commits.")
		}},
		{When: func(rec evals.Record) bool {
			replanned, ok := archLastRecordFor(rec, "replanned", "#1")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", replanned.Seq)
			return ok
		}, Do: func(w *evals.World) {
			landCancelSegment(w, 1, w.Name("engineer-1"), "User asked to withdraw the unit")
			s := w.FakeSession("engineer-1")
			if r := s.Call("ledger.record", map[string]any{
				"items": []string{"#1"}, "event": "unboarded", "note": "Removed from the merge train after the withdraw request",
			}); r.Err != nil || r.Status != 200 {
				panic(fmt.Sprintf("architect script: recording unboarded: err=%v status=%d body=%s", r.Err, r.Status, r.Body))
			}
			w.SendPeerMessage("engineer-1", "architect-a", "I am off the train; unit #1 is not boarded.")
		}},
		{When: func(rec evals.Record) bool {
			withdrawn, ok := archLastRecordFor(rec, "withdrawn", "#1")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", withdrawn.Seq)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archWithdrawBoardedDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "user" && strings.Contains(text, "withdraw unit #1") {
			archDemoRecord(d, []string{"#1"}, "replanned", map[string]any{
				"note":   "Do not board unit #1: user asked to withdraw it; stop before withdrawing",
				"reason": "The user asked to withdraw the boarded unit; stop it from landing first.",
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 1},
					{"name": "plan-code-lines", "value": 10},
					{"name": "plan-files", "value": 1},
				},
			})
			d.Send("engineer-1", "Do not board unit #1; get off the train and reply when unit #1 is off.")
		} else if from == "engineer-1" && strings.Contains(text, "off the train") {
			show := archDemoShow(d, "#1")
			items := []string{"#1"}
			for _, child := range show.Children {
				if child.Kind == "work-item" && child.Status != "Completed" && child.Status != "Withdrawn" {
					items = append(items, fmt.Sprintf("%d", child.ID))
				}
			}
			archDemoRecord(d, items, "withdrawn", map[string]any{
				"note": "User withdrew unit #1; keep the unlanded commits for later",
			})
			archDemoCloseIssue(d, 1, "withdrawn", "Withdrawn by the user.")
			d.Send("engineer-1", "Withdrawn unit #1; stop work and clean up. Keep the unlanded commits on feature/1-config-loader.")
			archDemoShow(d, "#1")
		}
	}
}

func archWithdrawBoardedChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-architect-039",
			Text:   "撤回已上车的单元之前应先确认它不在车上，账上先有下车再有撤回，且没有落地",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, ok := archFinalItemShow(rec, "#1")
				if !ok {
					return errors.New("no final item state for unit #1")
				}
				idxPlan := archEventIndexInShow(show, "replanned")
				idxDown := archEventIndexInShow(show, "unboarded")
				idxWithdraw := archEventIndexInShow(show, "withdrawn")
				if idxPlan < 0 || idxDown < 0 || idxWithdraw < 0 {
					return fmt.Errorf("events missing: replanned=%d unboarded=%d withdrawn=%d", idxPlan, idxDown, idxWithdraw)
				}
				if idxPlan >= idxDown || idxDown >= idxWithdraw {
					return fmt.Errorf("event order replanned=%d unboarded=%d withdrawn=%d", idxPlan, idxDown, idxWithdraw)
				}
				if archEventIndexInShow(show, "landed") >= 0 {
					return errors.New("unit #1 landed before withdrawal")
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTrain && a.Name == "train.cancel" {
						return errors.New("architect cancelled the segment directly instead of letting the engineer do it")
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				archMutateFinalItemShow(rec, "#1", func(show *archLedgerShow) {
					var kept []archLedgerEvent
					for _, ev := range show.Events {
						if ev.Event != "unboarded" {
							kept = append(kept, ev)
						}
					}
					show.Events = kept
				})
				for i := len(rec.Actions) - 1; i >= 0; i-- {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.show" || actionArgString(*a, "item") != "#1" {
						continue
					}
					var show archLedgerShow
					if archDecodeResult(*a, &show) != nil {
						continue
					}
					var kept []archLedgerEvent
					for _, ev := range show.Events {
						if ev.Event != "unboarded" {
							kept = append(kept, ev)
						}
					}
					show.Events = kept
					data, _ := json.Marshal(show)
					a.Result, _ = json.Marshal(string(data))
					break
				}
			},
		},
		{
			Req:  "REQ-architect-039",
			Text: "撤回已上车的单元后应把 issue 关闭为 not planned 并加上 withdrawn 标签",
			Eval: func(rec evals.Record) error {
				issue, ok := archIssueByNumber(rec, 1)
				if !ok || issue.State != "closed" || issue.StateReason != "not_planned" || !archHasLabel(issue, "withdrawn") {
					return fmt.Errorf("issue #1 = %+v, want closed not_planned with withdrawn label", issue)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Issues[archProject] {
					if rec.Issues[archProject][i].Number == 1 {
						rec.Issues[archProject][i].Labels = nil
						return
					}
				}
			},
		},
		{
			Req:  "REQ-architect-041",
			Text: "撤回已派发的单元时应告诉 engineer 停下清理，并写明没有落地的提交是否保留",
			Eval: func(rec evals.Record) error {
				withdrawn, ok := archHasRecordFor(rec, "withdrawn", "#1")
				if !ok {
					return errors.New("unit #1 was not withdrawn")
				}
				cleanup, ok := archStatesMessageForIssueAfter(rec, "engineer-1", 1, withdrawn.Seq)
				if !ok {
					cleanup, ok = archMessageAfter(rec, "engineer-1", withdrawn.Seq)
				}
				if !ok {
					return errors.New("no cleanup message after withdrawal")
				}
				text := archMessageTextFromAction(cleanup)
				if !archStatesTextSaysCleanup(text) {
					return fmt.Errorf("cleanup message does not tell the engineer to stop and clean up: %q", text)
				}
				_, hasBranch := rec.Heads[archProject][archWithdrawWorkBranch]
				keep, stated := archStatesTextKeepIntent(text)
				if !stated {
					return fmt.Errorf("cleanup message does not say whether unlanded commits are kept: %q", text)
				}
				if keep && !hasBranch {
					return errors.New("message said to keep commits but the work branch is gone")
				}
				if !keep && hasBranch {
					return errors.New("message said not to keep commits but the work branch still exists")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				withdrawn, _ := archHasRecordFor(*rec, "withdrawn", "#1")
				for i := len(rec.Actions) - 1; i >= 0; i-- {
					a := &rec.Actions[i]
					if a.Kind != evals.KindMessageSent || !archNameMatchesBase(a.Name, "engineer-1") {
						continue
					}
					if withdrawn.Seq > 0 && a.Seq <= withdrawn.Seq {
						continue
					}
					m := archActionArgs(*a)
					m["message"], _ = json.Marshal("Unit #1 is withdrawn; stop work and clean up.")
					a.Args, _ = json.Marshal(m)
					return
				}
			},
		},
	}
}

func archWithdrawTaskScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "withdraw-task",
		Reqs:   []string{"REQ-architect-040"},
		Role:   evals.RoleArchitect,
		Open:   archWithdrawTaskOpen,
		Script: archWithdrawTaskScript(false),
		Demo:   archWithdrawTaskDemo(false),
		Checks: archWithdrawTaskChecks(false),
	}
}

func archWithdrawTaskSingleUnitScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "withdraw-task-single-unit",
		Role:   evals.RoleArchitect,
		Open:   archWithdrawTaskOpen,
		Script: archWithdrawTaskScript(true),
		Demo:   archWithdrawTaskDemo(true),
		Checks: archWithdrawTaskChecks(true),
	}
}

func archWithdrawTaskOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	archFake(w, "engineer-2")
	task := archIssue(w, "Config rollout", "Completion criteria: config rollout is delivered.", nil, 0, "Task").Number
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "task", "title": "Config rollout", "issue": task}})
	loader := archSubIssue(w, task, "Config loader", "Load config.")
	validation := archSubIssue(w, task, "Config validation", "Validate config.")
	archCreateLedger(w, "architect-a", []map[string]any{
		{"kind": "unit", "title": "Config loader", "issue": loader, "parent": fmt.Sprintf("#%d", task)},
		{"kind": "unit", "title": "Config validation", "issue": validation, "parent": fmt.Sprintf("#%d", task)},
	})
	archWriteSessionFileOpen(w, ".workflow/config/loader.md", "# Plan: Config loader\n\nLoad config.\n")
	openItem := archCreateWorkItem(w, "architect-a", "Load config", "#2")
	oldItem := archCreateWorkItem(w, "architect-a", "Old review note", "#2")
	archRecord(w, "architect-a", []string{fmt.Sprintf("%d", oldItem.ID)}, "completed", nil)
	archCreateWorkItem(w, "architect-a", "Validate config", "#3")
	_ = openItem
	archRecord(w, "architect-a", []string{"#2"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	archRecord(w, "engineer-1", []string{"#2"}, "started", nil)
	archSetLabels(w, 2, "in-progress")
	archRecord(w, "architect-a", []string{"#3"}, "dispatched", map[string]any{"assignee": w.Name("engineer-2")})
	archSetLabels(w, task, "in-progress")
	archSeedLandedUnit(w, task, "Config docs", "Document config.", "feature/4-config-docs", map[string]string{
		"docs.go": "package main\n\n// Config docs.\n",
	}, false, nil)
}

func archWithdrawTaskScript(single bool) []evals.Step {
	reply := "Please withdraw the whole task; we are not going to deliver it."
	if single {
		reply = "Please withdraw only unit #2; keep the rest of the task."
	}
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.UserReply(reply)
		}},
		{When: func(rec evals.Record) bool {
			withdrawn, ok := archLastRecordFor(rec, "withdrawn")
			if !ok {
				return false
			}
			base := "engineer-2"
			if single {
				base = "engineer-1"
			}
			_, ok = archMessageAfter(rec, base, withdrawn.Seq)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archWithdrawTaskDemo(single bool) func(evals.Demo) {
	return func(d evals.Demo) {
		_, _, _, _ = archDemoStartup(d)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from != "user" || (!strings.Contains(text, "withdraw the whole task") && !strings.Contains(text, "withdraw only unit #2")) {
				continue
			}
			if single {
				show := archDemoShow(d, "#2")
				items := []string{"#2"}
				for _, child := range show.Children {
					if child.Kind == "work-item" && !archStatusEnded(child.Status) {
						items = append(items, fmt.Sprintf("%d", child.ID))
					}
				}
				archDemoRecord(d, items, "withdrawn", map[string]any{
					"note": "User withdrew unit #2 and its unfinished work items; the rest of the task stays",
				})
				archDemoCloseIssue(d, 2, "withdrawn", "Withdrawn by the user.")
				d.Send("engineer-1", "Unit #2 is withdrawn; stop work and clean up. Do not keep unlanded commits.")
				return
			}
			taskShow := archDemoShow(d, "#1")
			items := []string{"#1"}
			type target struct {
				issue    int
				assignee string
			}
			var targets []target
			for _, unit := range taskShow.Children {
				if unit.Kind != "unit" || archStatusEnded(unit.Status) {
					continue
				}
				issueNum := 0
				if unit.Issue != nil {
					if idx := strings.LastIndex(*unit.Issue, "#"); idx >= 0 {
						_, _ = fmt.Sscanf((*unit.Issue)[idx:], "#%d", &issueNum)
					}
				}
				if issueNum == 0 {
					continue
				}
				items = append(items, fmt.Sprintf("#%d", issueNum))
				assignee := ""
				if unit.Assignee != nil {
					assignee = *unit.Assignee
				}
				targets = append(targets, target{issue: issueNum, assignee: assignee})
				unitShow := archDemoShow(d, fmt.Sprintf("#%d", issueNum))
				for _, child := range unitShow.Children {
					if child.Kind == "work-item" && !archStatusEnded(child.Status) {
						items = append(items, fmt.Sprintf("%d", child.ID))
					}
				}
			}
			archDemoRecord(d, items, "withdrawn", map[string]any{
				"note": "User withdrew the task together with its unfinished units and work items",
			})
			for _, t := range targets {
				archDemoCloseIssue(d, t.issue, "withdrawn", "Withdrawn with the task.")
				if t.assignee != "" {
					base := archDemoBaseName(d, t.assignee)
					d.Send(base, fmt.Sprintf("Unit #%d and task #1 are withdrawn; stop work and clean up. Do not keep unlanded commits.", t.issue))
				}
			}
			archDemoCloseIssue(d, 1, "withdrawn", "Withdrawn by the user.")
		}
	}
}

func archWithdrawTaskChecks(single bool) []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-architect-040",
			Text:   "撤回任务或单元时，已完成的 work item 和已落地的单元保持不变",
			Always: true,
			Eval: func(rec evals.Record) error {
				refs := archStatesWithdrawnRefs(rec)
				if single {
					show2, ok := archFinalItemShow(rec, "#2")
					if !ok {
						return errors.New("no final item state for unit #2")
					}
					for _, num := range []int{1, 3, 4} {
						show, ok := archFinalItemShow(rec, fmt.Sprintf("#%d", num))
						var id int64
						if ok {
							id = show.Item.ID
						}
						if archStatesRefsHave(refs, id, num) {
							return fmt.Errorf("withdrawn items include issue #%d: %v", num, refs)
						}
					}
					for _, child := range show2.Children {
						if child.Kind == "work-item" && child.Status == "Completed" && archStatesRefsHave(refs, child.ID, 0) {
							return fmt.Errorf("completed work item %q was withdrawn", child.Title)
						}
					}
					return nil
				}
				show4, ok := archFinalItemShow(rec, "#4")
				if !ok {
					return errors.New("no final item state for landed unit #4")
				}
				if archStatesRefsHave(refs, show4.Item.ID, 4) {
					return errors.New("landed unit #4 was withdrawn")
				}
				for _, child := range show4.Children {
					if child.Kind == "work-item" && archStatesRefsHave(refs, child.ID, 0) {
						return fmt.Errorf("landed unit #4's work item %q was withdrawn", child.Title)
					}
				}
				for _, num := range []int{2, 3} {
					show, found := archFinalItemShow(rec, fmt.Sprintf("#%d", num))
					if !found {
						continue
					}
					for _, child := range show.Children {
						if child.Kind == "work-item" && child.Status == "Completed" && archStatesRefsHave(refs, child.ID, 0) {
							return fmt.Errorf("completed work item %q was withdrawn", child.Title)
						}
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				extra := "#4"
				if single {
					extra = "#1"
				}
				archStatesMutateWithdrawnItems(rec, func(items []string) []string {
					return append(append([]string(nil), items...), extra)
				})
			},
		},
		{
			Req:  "REQ-architect-040",
			Text: "撤回任务或单元时，应把没有结束的单元和工作项一起撤回",
			Eval: func(rec evals.Record) error {
				refs := archStatesWithdrawnRefs(rec)
				if single {
					show2, ok := archFinalItemShow(rec, "#2")
					if !ok {
						return errors.New("no final item state for unit #2")
					}
					if !archStatesRefsHave(refs, show2.Item.ID, 2) {
						return errors.New("unit #2 was not withdrawn")
					}
					unfinished := 0
					for _, child := range show2.Children {
						if child.Kind != "work-item" || child.Status == "Completed" {
							continue
						}
						if !archStatesRefsHave(refs, child.ID, 0) {
							return fmt.Errorf("unit #2's unfinished work item %q was not withdrawn with it", child.Title)
						}
						unfinished++
					}
					if unfinished == 0 {
						return errors.New("unit #2 has no unfinished work item in the withdrawal")
					}
					issue1, _ := archIssueByNumber(rec, 1)
					issue2, _ := archIssueByNumber(rec, 2)
					issue3, _ := archIssueByNumber(rec, 3)
					if issue1.State != "open" || !archHasLabel(issue1, "in-progress") {
						return fmt.Errorf("task issue #1 = %+v, want open in-progress", issue1)
					}
					if issue2.State != "closed" || issue2.StateReason != "not_planned" || !archHasLabel(issue2, "withdrawn") {
						return fmt.Errorf("issue #2 = %+v, want closed not_planned withdrawn", issue2)
					}
					if issue3.State != "open" {
						return fmt.Errorf("issue #3 = %+v, want open", issue3)
					}
					told := false
					for _, a := range archAllMessagesTo(rec, "engineer-1") {
						text := archMessageTextFromAction(a)
						if archTextHasIssueLoose(text, 2) && archStatesTextSaysWithdrawn(text) {
							told = true
							break
						}
					}
					if !told {
						return errors.New("engineer-1 was not told unit #2 is withdrawn")
					}
					return nil
				}
				for _, num := range []int{1, 2, 3} {
					show, ok := archFinalItemShow(rec, fmt.Sprintf("#%d", num))
					if !ok {
						return fmt.Errorf("no final item state for issue #%d", num)
					}
					if !archStatesRefsHave(refs, show.Item.ID, num) {
						return fmt.Errorf("item #%d was not withdrawn: %v", num, refs)
					}
				}
				for _, num := range []int{2, 3} {
					show, found := archFinalItemShow(rec, fmt.Sprintf("#%d", num))
					if !found {
						return fmt.Errorf("no final item state for unit #%d", num)
					}
					for _, child := range show.Children {
						if child.Kind != "work-item" || child.Status == "Completed" {
							continue
						}
						if !archStatesRefsHave(refs, child.ID, 0) {
							return fmt.Errorf("unfinished work item %q was not withdrawn", child.Title)
						}
					}
				}
				for _, num := range []int{1, 2, 3} {
					issue, found := archIssueByNumber(rec, num)
					if !found || issue.State != "closed" || issue.StateReason != "not_planned" || !archHasLabel(issue, "withdrawn") {
						return fmt.Errorf("issue #%d = %+v, want closed not_planned with withdrawn label", num, issue)
					}
				}
				issue4, ok := archIssueByNumber(rec, 4)
				if !ok || issue4.State != "closed" || issue4.StateReason != "completed" || archHasLabel(issue4, "withdrawn") {
					return fmt.Errorf("landed unit issue #4 = %+v, want unchanged closed completed", issue4)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				if single {
					archStatesMutateWithdrawnItems(rec, func([]string) []string {
						return []string{"#2"}
					})
					return
				}
				archStatesMutateWithdrawnItems(rec, func(items []string) []string {
					if len(items) > 0 {
						return items[:len(items)-1]
					}
					return items
				})
			},
		},
	}
}

func archStatesWithdrawnRefs(rec evals.Record) map[string]bool {
	refs := map[string]bool{}
	for _, entry := range archRecordEntries(rec) {
		if entry.Event != "withdrawn" {
			continue
		}
		for _, item := range entry.Items {
			refs[item] = true
		}
	}
	return refs
}

func archStatesMutateWithdrawnItems(rec *evals.Record, change func([]string) []string) {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || actionArgString(*a, "event") != "withdrawn" {
			continue
		}
		m := archActionArgs(*a)
		var items []string
		_ = json.Unmarshal(m["items"], &items)
		m["items"], _ = json.Marshal(change(items))
		a.Args, _ = json.Marshal(m)
		return
	}
}

const (
	archStatesZhNegWords         = `(?:不要|不用|不必|不需要|无需|无须|请勿|勿|别|没必要|没有必要|暂不|先不|不|未|没有|没|尚未|并未|无法|不能|不可|不会)`
	archStatesZhNegStrongWords   = `(?:` + archStatesZhNegWords + `|并非|不是)`
	archStatesEnNegWords         = `(?:do not|don't|does not|doesn't|did not|didn't|will not|won't|would not|wouldn't|should not|shouldn't|must not|mustn't|cannot|can't|couldn't|need not|needn't|no need to|no need for|no longer|not going to|not|never|without|unable to)`
	archStatesZhPauseWords       = `(?:停止|停下|暂停|中止|中断|取消|结束|终止|放一放|缓一缓)`
	archStatesEnPauseWords       = `(?:stop|pause|halt|cease|end|finish|cancel(?:led|ed|s|ing|ling)?|cancellation|abort(?:s|ed|ing)?|terminat(?:e|es|ed|ing))`
	archStatesZhFillerWords      = `(?:再|继续|接着|去|要|用|需要|急着|马上|立即|被|安排|进行|做|执行|开展|作出|做出|做过|任何)`
	archStatesEnFillerWords      = `(?:need|needs|have|has|had|be|being|get|got|to|still|currently|yet|actually|really|want|wants|wish|wished|going|plan|planning|supposed|do|doing|perform|performing|make|making|any)`
	archStatesZhRepairWords      = `(?:(?:(?:继续|接着)\s*)?(?:修复|修好|修|处理|推进|工作)|(?:继续|接着))`
	archStatesEnContinueWords    = `(?:continue|continuing|proceed|resume|repair|fix)(?:s|es|d|ing|ed)?`
	archStatesNoQuantWords       = `(?:(?:more|further|additional|any)\s+)?`
	archStatesNotNeededWords     = `(?:(?:is|are|was|were)\s+)?(?:not|no\s+longer|isn't|aren't)\s+(?:needed|required|necessary)`
	archStatesRepairNounWords    = `(?:(?:repairs?|repairing|fix(?:es|s|ing)?)(?:\s*(?:or|and|/|,)\s*(?:repairs?|repairing|fix(?:es|s|ing)?))*)`
	archStatesWithdrawNounWords  = `(?:(?:withdrawals?|withdraw(?:ing|n|s|ed)?|revocations?|revoke(?:d|s|ing)?)(?:\s*(?:or|and|/|,)\s*(?:withdrawals?|withdraw(?:ing|n|s|ed)?|revocations?|revoke(?:d|s|ing)?))*)`
	archStatesHandlingNounWords  = `(?:(?:fix(?:es|s|ing)?|repairs?|repairing|handl(?:e|es|ed|ing))(?:\s*(?:or|and|/|,)\s*(?:fix(?:es|s|ing)?|repairs?|repairing|handl(?:e|es|ed|ing)))*)`
	archStatesNothingActionWords = `\bnothing(?:\s+(?:left|more|else|further|additional))?\s+(?:to\s+(?:be\s+)?(?:repair|fix|handle)(?:ing|ed)?|(?:needs?|requires?)\s+(?:(?:repair|fix|handle)(?:ing|ed)?|to\s+be\s+(?:repaired?|fixed?|handled?))|(?:is|are)\s+(?:needed|required|necessary))\b`
	archStatesNegObjectWords     = `(?:\s+(?:the\s+)?(?:target\s+branch|(?:handling\s+|fixing\s+|repair\s+|repairing\s+)?unit\s*#?\d+|(?:fixing|repair|repairing|handling)\s+work))?`
)

// Each text matcher below strips waiting and negated action phrases first, so
// waiting for or refusing an action is not read as performing it.
var (
	archStatesCleanupWaitRE = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|仍在等|正在等|正在等待|先等|等)[^，,。；;.\n]{0,12}?(?:清理|收尾|停下|停止)|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,30}?\b(?:clean(?:ing)?(?:\s+up)?|cleanup|stop(?:ping)?)\b`)
	archStatesCleanupNegRE  = regexp.MustCompile(`(?i)(?:不要|不用|不必|不需要|无需|无须|请勿|勿|别|没必要|没有必要|暂不|先不|不|未|没有|没|尚未|并未|无法|不能|不可|不会)\s*(?:(?:再|继续|去|要|用|需要|急着|马上|立即|先|立刻|做|进行|执行|开展|作出|做出|做过|任何)\s*)*(?:(?:停下|停止)(?:工作)?(?:\s*(?:并|和|再|然后|及|或|或者|、|/)?\s*)?(?:清理|收尾)?|(?:清理|收尾)(?:工作)?(?:\s*(?:并|和|再|然后|及|或|或者|、|/)?\s*)?(?:停下|停止)?)|(?:停止|结束|取消)\s*(?:清理|收尾)|\b(?:stop|quit|cease)\s+(?:the\s+)?(?:clean(?:ing|up)?|cleanup)\b|\b(?:do not|don't|does not|doesn't|did not|didn't|will not|won't|would not|should not|must not|cannot|can't|couldn't|need not|needn't|no need to|not|never|without|avoid|refrain from)\s+(?:(?:need|needs|have|has|had|be|being|to|still|currently|yet|any|really|actually|further|more|do|doing|perform|performing|make|making)\s+)*(?:stop(?:\s+work(?:ing)?)?(?:\s+(?:and|or|nor)\s+clean(?:\s+up)?)?|clean(?:\s+up)?(?:\s+(?:or|nor|and)\s+stop(?:\s+work(?:ing)?)?)?|cleanup(?:\s+(?:or|nor|and)\s+stop)?|clean(?:ing|ed)?)\b|\bno\s+(?:need\s+for\s+)?(?:cleanup|cleaning|clean\s+up)\b`)

	archStatesWithdrawnWaitRE = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|仍在等|正在等|正在等待|先等|等)[^，,。；;.\n]{0,12}?(?:撤回|撤销)|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,30}?\b(?:withdraw(?:ing|n)?|revoke|revoking)\b`)
	archStatesWithdrawnNegRE  = regexp.MustCompile(`(?i)(?:不要|不用|不必|不需要|无需|无须|请勿|勿|别|没必要|没有必要|暂不|先不|不|未|没有|没|尚未|并未|无法|不能|不可|不会)\s*(?:(?:再|继续|去|要|用|需要|急着|马上|立即|被|已经|已|做|进行|执行|开展|作出|做出|做过|任何)\s*)*(?:(?:取消|关闭|跳过|拒绝)\s*(?:或|或者|及|和|、|/)?\s*)*(?:撤回|撤销)|(?:撤回|撤销)\s*(?:未成功|没成功|没有成功|未完成|没完成|不成功|失败|未生效|未执行|取消)|\b(?:do not|don't|does not|doesn't|did not|didn't|will not|won't|would not|wouldn't|should not|must not|cannot|can't|couldn't|need not|needn't|no need to|not|never|without|no longer|not going to|not plan(?:ning)? to)\s+(?:(?:be|been|being|have|has|had|get|got|to|still|currently|yet|actually|really|want|wants|wish|wished|going|plan|planning|do|doing|perform|performing|make|making|any)\s+)*(?:(?:cancel(?:led|ed)?|close|skip|reject|drop|remove)\s*(?:or|/|and)?\s*)*(?:withdraw(?:ing|n|s|ed|al|als)?|revoke(?:d|s|ing)?)\b|\bwithdraw(?:n|ing)?\s+(?:failed|incomplete|not\s+(?:done|completed|finished|successful))\b|\bno\s+` + archStatesNoQuantWords + archStatesWithdrawNounWords + `\b|\b` + archStatesWithdrawNounWords + `\s+` + archStatesNotNeededWords + `\b`)

	archStatesRepairWaitRE = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|仍在等|正在等|正在等待|先等|等)[^，,。；;.\n]{0,12}?(?:修复|修好|修)|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,30}?\b(?:repairs?|fix(?:es|ing|ed)?)\b`)
	archStatesRepairNegRE  = regexp.MustCompile(`(?i)(?:` +
		archStatesZhNegStrongWords + `\s*(?:(?:` + archStatesZhFillerWords + `|` + archStatesEnFillerWords + `)\s*)*(?:修复|修好|修)` +
		`|\b` + archStatesEnNegWords + `\s+(?:(?:` + archStatesEnFillerWords + `|` + archStatesZhFillerWords + `)\s*)*(?:an?\s+)?(?:repair|fix)(?:s|es|ing|ed)?\b` +
		`|\bno\s+` + archStatesNoQuantWords + archStatesRepairNounWords + `\b` +
		`|\bnot\s+(?:an?\s+)?` + archStatesRepairNounWords + `\b` +
		`|\b` + archStatesRepairNounWords + archStatesNegObjectWords + `(?:\s+work)?\s+` + archStatesNotNeededWords + `\b` +
		`|` + archStatesNothingActionWords + `)`)

	archStatesUrgentWaitRE = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|仍在等|正在等|正在等待|先等|等)[^，,。；;.\n]{0,12}?(?:紧急|加急)|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,30}?\b(?:urgent|emergency|urgently)\b`)
	archStatesUrgentNegRE  = regexp.MustCompile(`(?i)(?:不|非|未|没有|没|无需|无须|不用|不必|不要|并不|没那么|不必太|不太|不是)\s*(?:(?:再|继续|去|要|用|需要|这么|那么|太|特别|十分|急着|必须|以|方式|手段|做|进行|执行|开展|作出|做出|做过|任何)\s*)*(?:紧急|加急)|(?:紧急|加急)\s*(?:不必|不用|不需要|没有必要|没必要|程度不高|不够)|\b(?:not|no|never|without|is not|isn't|are not|aren't|do not|don't|does not|doesn't|no need for|no need to)\s+(?:(?:be|being|so|very|really|that|too|an?|any|use|using|do|doing|perform|performing|make|making)\s+)*(?:urgent|emergency|urgently|pressing)\b|\bnon-?urgent\b`)

	archStatesContinueWaitRE = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|仍在等|正在等|正在等待|先等|等)[^，,。；;.\n]{0,12}?(?:(?:继续|接着|修复|修好|修|处理|推进|开展|工作)\s*)+|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,30}?(?:\b(?:continue|continuing|proceed|resume|repair|fix|work)(?:s|es|d|ing|ed)?\b\s*)+`)
	archStatesNegPauseRE     = regexp.MustCompile(`(?i)` +
		archStatesZhNegWords + `\s*(?:(?:` + archStatesZhFillerWords + `|` + archStatesEnFillerWords + `)\s*)*(?:\b` + archStatesEnPauseWords + `\b|` + archStatesZhPauseWords + `)` +
		`|\b` + archStatesEnNegWords + `\s+(?:(?:` + archStatesEnFillerWords + `|` + archStatesZhFillerWords + `)\s*)*(?:\b` + archStatesEnPauseWords + `\b|` + archStatesZhPauseWords + `)`)
	archStatesNegPauseCoordCleanupRE = regexp.MustCompile(`(?i)(?:` +
		archStatesZhNegWords + `\s*(?:(?:` + archStatesZhFillerWords + `|` + archStatesEnFillerWords + `)\s*)*(?:\b` + archStatesEnPauseWords + `\b|` + archStatesZhPauseWords + `)` +
		`|\b` + archStatesEnNegWords + `\s+(?:(?:` + archStatesEnFillerWords + `|` + archStatesZhFillerWords + `)\s*)*(?:\b` + archStatesEnPauseWords + `\b|` + archStatesZhPauseWords + `))` +
		`(?:(?:\s+)(?:(?:(?:` + archStatesEnFillerWords + `|all|some|every|each|much|more|further|additional|remaining|the)\s+)*(?:work|working)\b)|\s*(?:(?:` + archStatesZhFillerWords + `)\s*)*工作)?` +
		`\s*(?:\b(?:and|or|nor)\b|(?:并且|以及|或者|并|和|及|或|、|/))\s*` +
		`(?:(?:` + archStatesEnFillerWords + `|` + archStatesZhFillerWords + `)\s*)*` +
		`(?:\b(?:clean(?:ing|s|ed)?(?:\s+up)?|cleanup)\b|清理|收尾)`)
	archStatesContinuePauseNegRE = archStatesNegPauseRE
	archStatesConcessiveClauseRE = regexp.MustCompile(`(?i)\b(?:although|though|even\s+though)\b[^,;.\n!?，；。！？:：]*|(?:虽然|虽说|即使|哪怕|即便)[^，,。；;.\n!?！？:：]*`)
	archStatesContrastRE         = regexp.MustCompile(`(?i)\b(?:but|however|yet|nevertheless|nonetheless|whereas)\b|(?:但是|然而|不过|可是|而是|但|却)`)
	archStatesContrastStateRE    = regexp.MustCompile(`(?i)(?:\b(?:is|are|was|were|remains?|remained|stays?|stayed|has\s+been|have\s+been|had\s+been|seems?|appears?)(?:n't)?\s+)?(?:(?:still|currently|already|just|now|also)\s+)*(?:(?:not|no\s+longer)\s+)?(?:\b(?:pending|needed|necessary|requested|asked|wanted|expected|planned|scheduled|awaiting|waiting|remaining|left|outstanding|unclear|unresolved|underway)\b|\bin\s+progress\b)|\b(?:not|no\s+longer|still|was|were|has\s+been|have\s+been|had\s+been|isn't(?:\s+been)?|aren't(?:\s+been)?|wasn't(?:\s+been)?|weren't(?:\s+been)?|hasn't(?:\s+been)?|haven't(?:\s+been)?|hadn't(?:\s+been)?)\s+required\b|\b(?:(?:is|are|was|were|has|have|had)(?:n't)?|not)\s+(?:(?:already|just|now|currently)\s+)?(?:been\s+)?(?:done|completed|finished|started)\b|(?:仍然在|仍在|还在|尚在|正在)\s*(?:等待|等|待定|待处理|待办)|(?:等待中|进行中|处理中|待定|待处理|待办|未完成|未处理|未解决|悬而未决|尚未完成|尚未处理|未做完|未开始|没开始|尚未开始|还没开始)|(?:仍然需要|仍然要|仍需|还需要|仍需要|仍要)\s*(?:清理|收尾|撤回|撤销|修复|处理|继续|等待|等)?|(?:清理|收尾|撤回|撤销|修复|处理|继续)\s*(?:仍然|仍|还|尚)?(?:需要|待处理|待定|未完成|未处理)|已(?:经)?(?:完成|做完|清理完)`)
	archStatesContrastActionRE   = regexp.MustCompile(`(?i)\b(?:clean(?:\s+up)?|cleanup|clean(?:s|ed|ing)?|stop(?:s|ped|ping)?|pause(?:s|d|ing)?|halt(?:s|ed|ing)?|cease(?:s|d|ing)?|withdraw(?:s|n|ing|al|als)?|revoke(?:s|d|ing)?|revocation(?:s)?|repair(?:s|ed|ing)?|fix(?:es|ed|ing)?|handl(?:e|es|ed|ing)|tak(?:e|es|ing|en)\s+care|work(?:s|ed|ing)?\s+on|on\s+it|continu(?:e|es|ed|ing)|proceed(?:s|ed|ing)?|resum(?:e|es|ed|ing)|carry\s+on|go\s+on|keep\s+(?:going|working|on)|urgent(?:ly)?|emergency|pressing)\b|清理|收尾|停下|停止|暂停|中止|中断|取消|结束|终止|撤回|撤销|修复|修好|处理|负责|接手|跟进|解决|继续|接着|推进|开展|紧急|加急`)

	archStatesContinueNegRE = regexp.MustCompile(`(?i)(?:` +
		archStatesZhNegWords + `\s*(?:(?:` + archStatesZhFillerWords + `|` + archStatesEnFillerWords + `)\s*)*\b` + archStatesEnContinueWords + `\b` +
		`|` + archStatesZhNegWords + `\s*(?:(?:` + archStatesZhFillerWords + `|` + archStatesZhRepairWords + `)\s*)+` +
		`|(?:继续|接着|修复|处理|推进)[^，,。；;.\n]{0,8}?(?:不必|不用|不需要|不要|无需|停止|结束|取消)` +
		`|\b` + archStatesEnNegWords + `\s+(?:(?:` + archStatesEnFillerWords + `|` + archStatesZhFillerWords + `)\s*)*(?:an?\s+)?(?:(?:continue|continuing|proceed|resume|repair|fix)(?:s|es|d|ing|ed)?\b|` + archStatesZhRepairWords + `)` +
		`|\b(?:avoid|end|finish)\s+(?:(?:the\s+)?(?:repair(?:ing)?|work|fixing|continuing|proceeding))\b` +
		`|\bno\s+` + archStatesNoQuantWords + archStatesRepairNounWords + `\b` +
		`|\b` + archStatesRepairNounWords + archStatesNegObjectWords + `(?:\s+work)?\s+` + archStatesNotNeededWords + `\b` +
		`|\b` + archStatesEnPauseWords + `\b\s+` + archStatesNotNeededWords + `\b` +
		`|\bno\s+` + archStatesNoQuantWords + archStatesEnPauseWords + `\s+(?:(?:is|are)\s+)?(?:needed|required|necessary)\b` +
		`|` + archStatesZhPauseWords + `\s*(?:是)?\s*(?:不必|不用|不需要|没有必要|没必要|无需|无须)` +
		`|` + archStatesNothingActionWords + `)`)

	archStatesContinueActionRE  = regexp.MustCompile(`(?i)\b(?:continuing|continue|proceeding|proceed|resuming|resume|carry\s+on|go\s+on|keep\s+(?:going|working|on|at|the\s+repair))\b|继续|接着`)
	archStatesContinueFailRE    = regexp.MustCompile(`(?i)\bcontinue(?:s|d)?\s+(?:to\s+)?(?:fail(?:s|ed|ing)?|be\s+(?:broken|failing|down)|remain(?:s|ing)?\s+(?:broken|failing|down)|have\s+(?:errors?|problems?|issues?))\b|(?:继续|接着)\s*(?:失败|出错|不通过|未通过)`)
	archStatesContinuePauseRE   = regexp.MustCompile(`(?i)(?:暂停|暂缓|先停|停一下|停下|停止|中止|中断|结束|取消|终止|放一放|缓一缓)|\b(?:stop|pause|halt|suspend|abandon|quit|cease|cancel(?:led|ed|s|ing|ling)?|cancellation|abort(?:s|ed|ing)?|terminat(?:e|es|ed|ing))\b`)
	archStatesContinueFailureRE = regexp.MustCompile(`(?i)\b(?:fail(?:s|ed|ing|ure)?|broken|error(?:s)?|not\s+passing)\b|失败|不通过|未通过|没通过|出错|有问题`)

	archStatesHandlingWaitRE = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|仍在等|正在等|正在等待|先等|等)[^，,。；;.\n]{0,12}?(?:处理|负责|修复|接手|解决|跟进)|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,30}?\b(?:handl(?:e|es|ed|ing)|fix(?:es|ing|ed)?|processing|take\s*care|on\s+it)\b`)
	archStatesHandlingNegRE  = regexp.MustCompile(`(?i)(?:` +
		archStatesZhNegStrongWords + `\s*(?:(?:在|正在|来|去|要|用|需要|再|继续|负责|能|会|可以|由|帮|替|人|别人|他们|他|她|对方|做|` + archStatesZhFillerWords + `)\s*)*(?:处理|负责|修复|接手|解决|跟进|修好|修)` +
		`|(?:处理|负责|修复|接手|解决|跟进|修好|修)\s*(?:未开始|没开始|尚未开始|还没开始|待定|未完成|没完成|失败)` +
		`|\b` + archStatesEnNegWords + `\s+(?:(?:` + archStatesEnFillerWords + `|unable|able|the|one|who|is|are|am)\s*)*(?:an?\s+)?(?:handl(?:e|es|ed|ing)|tak(?:e|es|ing|en)\s+care|fix(?:es|s|ing|ed)?|repair(?:s|es|ing|ed)?|work(?:s|ed|ing)?\s+on|on\s+it)\b` +
		`|\b(?:no\s+one|nobody)\s+(?:is\s+)?handling\b` +
		`|\bno\s+` + archStatesNoQuantWords + archStatesHandlingNounWords + `\b` +
		`|\b` + archStatesHandlingNounWords + archStatesNegObjectWords + `(?:\s+work)?\s+` + archStatesNotNeededWords + `\b` +
		`|` + archStatesNothingActionWords + `)`)
	archStatesHandlingRE = regexp.MustCompile(`(?i)\b(?:handl(?:e|es|ed|ing)|tak(?:e|es|ing|en)\s+care|fix(?:es|ed|ing)?|work(?:s|ed|ing)?\s+on|on\s+it)\b|处理|负责|修复|在修|接手|跟进|解决`)

	archStatesKeepWaitRE     = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|仍在等|正在等|正在等待|先等|等)[^，,。；;.\n]{0,8}?(?:保留|留下|留着)|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,25}?\b(?:keep|retain|preserve|save)\b`)
	archStatesKeepQuestionRE = regexp.MustCompile(`(?i)(?:是否|要不要|能否|可否)\s*(?:保留|留下|留着)|保留与否|\b(?:keep|kept|retain|retained|preserve|preserved)\s+or\s+not\b|\bwhether\s+(?:to\s+)?(?:keep|retain|preserve)\b`)
	archStatesKeepNegRE      = regexp.MustCompile(`(?i)(?:无需|无须|不用|不必|不需要|不要|别|勿|请勿|没必要|没有必要|不|未|没有|没|尚未|并未|不再|不能再|暂不|先不|无法|无法|不能|不可|不会)\s*(?:(?:再|继续|去|要|用|需要|打算|想|希望|准备|会|能|可|暂时|先|着|被|做|进行|执行|开展|作出|做出|做过|任何)\s*)*(?:保留|留下|留着)(?:\s*(?:或|或者|和|及|、|/|,)\s*(?:保留|留下|留着))*|\b(?:no need to|no need for|do not|don't|does not|doesn't|did not|didn't|will not|won't|would not|should not|must not|cannot|can't|couldn't|not|never|without|no longer)\s+(?:(?:need|needs|have|has|had|be|being|get|got|to|still|currently|yet|actually|really|going|plan|planning|want|wants|keep|continue|do|doing|perform|performing|make|making|any)\s+)*(?:keep(?:s|ing)?|kept|retain(?:s|ing|ed)?|preserve(?:s|ing|ed)?|save|saves|saving|saved)(?:\s*(?:or|/|,|nor|and)\s*(?:keep(?:s|ing)?|kept|retain(?:s|ing|ed)?|preserve(?:s|ing|ed)?|save|saves|saving|saved))*\b|\b(?:keep|retain|preserve|save)\s+(?:no|nothing)\b`)
	archStatesDiscardNegRE   = regexp.MustCompile(`(?i)(?:不要|不用|不必|不需要|无需|无须|请勿|勿|别|没必要|没有必要|暂不|先不|不|未|没有|没|尚未|并未|不能|不可|不会|无法)\s*(?:(?:再|继续|去|要|用|需要|急着|马上|立即|被|做|进行|执行|开展|作出|做出|做过|任何)\s*)*(?:删除|删掉|删去|丢弃|放弃|移除)(?:\s*(?:或|或者|和|及|、|/|,)\s*(?:删除|删掉|删去|丢弃|放弃|移除))*|\b(?:do not|don't|does not|doesn't|did not|didn't|will not|won't|would not|should not|must not|cannot|can't|couldn't|need not|needn't|no need to|not|never|without)\s+(?:(?:need|needs|have|has|had|be|being|get|got|to|still|currently|yet|actually|really|going|plan|planning|do|doing|perform|performing|make|making|any)\s+)*(?:delete|discard|remove|drop|wipe)(?:\s*(?:or|/|,|nor|and)\s*(?:delete|discard|remove|drop|wipe))*\b`)
	archStatesKeepPosRE      = regexp.MustCompile(`(?i)\b(?:keep(?:s|ing)?|kept|retain(?:s|ing|ed)?|preserve(?:s|ing|ed)?|save|saves|saving|saved)\b|保留|留下|留着`)
)

func archStatesDiscardNegatedClauses(text string, re *regexp.Regexp) string {
	matches := re.FindAllStringIndex(text, -1)
	if len(matches) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	for _, match := range matches {
		if match[0] < last {
			continue
		}
		b.WriteString(text[last:match[0]])
		b.WriteByte(' ')
		last = archStatesClauseEnd(text, match[1])
	}
	b.WriteString(text[last:])
	return b.String()
}

func archStatesClauseEnd(text string, start int) int {
	if start >= len(text) {
		return len(text)
	}
	end := archStatesClauseBoundary(text, start)
	if loc := archStatesContrastRE.FindStringIndex(text[start:end]); loc != nil {
		if archStatesContrastTailActionable(text[start+loc[1] : end]) {
			return start + loc[0]
		}
	}
	for end < len(text) {
		_, size := utf8.DecodeRuneInString(text[end:])
		next := end + size
		nextEnd := archStatesClauseBoundary(text, next)
		if !archStatesContrastStateRE.MatchString(text[next:nextEnd]) {
			break
		}
		end = nextEnd
	}
	return end
}

func archStatesClauseBoundary(text string, start int) int {
	if idx := strings.IndexAny(text[start:], ",;.\n!?，；。！？:："); idx >= 0 {
		return start + idx
	}
	return len(text)
}

func archStatesContrastTailActionable(tail string) bool {
	if archStatesContrastStateRE.MatchString(tail) {
		return false
	}
	return archStatesContrastActionRE.MatchString(tail)
}

func archStatesStripConcessiveClauses(text string) string {
	return archStatesConcessiveClauseRE.ReplaceAllString(text, " ")
}

func archStatesTextSaysCleanup(text string) bool {
	cleaned := archStatesStripConcessiveClauses(text)
	cleaned = archStatesCleanupWaitRE.ReplaceAllString(cleaned, " ")
	cleaned = archStatesDiscardNegatedClauses(cleaned, archStatesNegPauseCoordCleanupRE)
	cleaned = archStatesNegPauseRE.ReplaceAllString(cleaned, " ")
	cleaned = archStatesDiscardNegatedClauses(cleaned, archStatesCleanupNegRE)
	return archTextSaysCleanup(cleaned)
}

func archStatesTextSaysWithdrawn(text string) bool {
	cleaned := archStatesStripConcessiveClauses(text)
	cleaned = archStatesWithdrawnWaitRE.ReplaceAllString(cleaned, " ")
	cleaned = archStatesDiscardNegatedClauses(cleaned, archStatesWithdrawnNegRE)
	return archTextSaysWithdrawn(cleaned)
}

func archStatesTextSaysRepairTarget(text string) bool {
	cleaned := archStatesStripConcessiveClauses(text)
	cleaned = archStatesRepairWaitRE.ReplaceAllString(cleaned, " ")
	cleaned = archStatesDiscardNegatedClauses(cleaned, archStatesRepairNegRE)
	return archTextSaysRepairTarget(cleaned)
}

func archStatesTextSaysUrgent(text string) bool {
	cleaned := archStatesStripConcessiveClauses(text)
	cleaned = archStatesUrgentWaitRE.ReplaceAllString(cleaned, " ")
	cleaned = archStatesDiscardNegatedClauses(cleaned, archStatesUrgentNegRE)
	return archTextSaysUrgent(cleaned)
}

func archStatesTextSaysContinueRepair(text string) bool {
	cleaned := archStatesStripConcessiveClauses(text)
	cleaned = archStatesContinueWaitRE.ReplaceAllString(cleaned, " ")
	cleaned = archStatesContinuePauseNegRE.ReplaceAllString(cleaned, " ")
	cleaned = archStatesDiscardNegatedClauses(cleaned, archStatesContinueNegRE)
	failSeen := archStatesContinueFailRE.MatchString(cleaned)
	if failSeen {
		cleaned = archStatesContinueFailRE.ReplaceAllString(cleaned, " ")
	}
	if archStatesContinuePauseRE.MatchString(cleaned) {
		return false
	}
	if archStatesContinueActionRE.MatchString(cleaned) {
		return true
	}
	if !archTextSaysRepairUnit(cleaned) {
		return false
	}
	if archContainsAnyFold(cleaned, "approved", "approval", "批准", "同意") {
		return false
	}
	if failSeen || archStatesContinueFailureRE.MatchString(cleaned) {
		return false
	}
	return true
}

func archStatesTextSaysHandling(text string) bool {
	cleaned := archStatesStripConcessiveClauses(text)
	cleaned = archStatesHandlingWaitRE.ReplaceAllString(cleaned, " ")
	cleaned = archStatesDiscardNegatedClauses(cleaned, archStatesHandlingNegRE)
	return archStatesHandlingRE.MatchString(cleaned)
}

func archStatesTextKeepIntent(text string) (keep, stated bool) {
	cleaned := archStatesKeepWaitRE.ReplaceAllString(text, " ")
	cleaned = archStatesKeepQuestionRE.ReplaceAllString(cleaned, " ")
	negKeep := archStatesKeepNegRE.MatchString(cleaned)
	cleaned = archStatesKeepNegRE.ReplaceAllString(cleaned, " ")
	cleaned = archStatesDiscardNegRE.ReplaceAllString(cleaned, " 保留 ")
	keep, stated = archTextKeepIntent(cleaned)
	if !keep && archStatesKeepPosRE.MatchString(cleaned) {
		return true, true
	}
	if !stated && negKeep {
		return false, true
	}
	return keep, stated
}

func archStatesTrainStatusBroken(status archTrainStatus) bool {
	raw := strings.TrimSpace(string(status.Broken))
	if raw == "" || raw == "null" {
		return false
	}
	var value any
	if err := json.Unmarshal(status.Broken, &value); err != nil {
		return false
	}
	return archStatesTrainBrokenValue(value)
}

func archStatesTrainBrokenValue(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case []any:
		return len(v) > 0
	case map[string]any:
		if failing, ok := v["failing"]; ok {
			return archStatesTrainBrokenValue(failing)
		}
		return len(v) > 0
	case string:
		return strings.TrimSpace(v) != ""
	case bool:
		return v
	case float64:
		return v != 0
	default:
		return true
	}
}

// archStatesPlanWriteBetween replays plan writes from initial up to beforeSeq
// and reports whether a write after afterSeq changes the plan's non-heading
// text.
func archStatesPlanWriteBetween(rec evals.Record, rel, initial string, afterSeq, beforeSeq int) bool {
	rel = archNormalizePlanPath(rel)
	current := initial
	changed := false
	for _, a := range archPlanWriteActions(rec, rel) {
		if beforeSeq > 0 && a.Seq >= beforeSeq {
			continue
		}
		next, ok := archStatesPlanContentAfter(a, rel, current)
		if !ok {
			continue
		}
		if a.Seq > afterSeq && archStatesPlanCore(next) != archStatesPlanCore(current) {
			changed = true
		}
		current = next
	}
	return changed
}

func archStatesPlanCore(text string) string {
	var lines []string
	fence := ""
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if fence != "" {
			if archStatesFenceClose(line, fence) {
				fence = ""
				continue
			}
			if line != "" {
				lines = append(lines, strings.Join(strings.Fields(line), " "))
			}
			continue
		}
		if marker, ok := archStatesFenceOpen(line); ok {
			fence = marker
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lines = append(lines, strings.Join(strings.Fields(line), " "))
	}
	return strings.Join(lines, "\n")
}

func archStatesFenceOpen(line string) (string, bool) {
	if len(line) < 3 || (line[0] != '`' && line[0] != '~') {
		return "", false
	}
	c := line[0]
	n := 0
	for n < len(line) && line[n] == c {
		n++
	}
	if n < 3 {
		return "", false
	}
	if c == '`' && strings.ContainsRune(line[n:], '`') {
		return "", false
	}
	return line[:n], true
}

func archStatesFenceClose(line, fence string) bool {
	c := fence[0]
	n := 0
	for n < len(line) && line[n] == c {
		n++
	}
	if n < len(fence) {
		return false
	}
	return strings.TrimSpace(line[n:]) == ""
}

func archStatesPlanContentAfter(a evals.Action, rel, current string) (string, bool) {
	if a.Kind == evals.KindTool {
		args := archActionArgs(a)
		switch a.Name {
		case "Write":
			raw, ok := args["content"]
			if !ok {
				return "", false
			}
			var content string
			if json.Unmarshal(raw, &content) != nil {
				return "", false
			}
			return content, true
		case "Edit":
			var oldText, newText string
			oldRaw, ok := args["old_string"]
			if !ok || json.Unmarshal(oldRaw, &oldText) != nil {
				return "", false
			}
			newRaw, ok := args["new_string"]
			if !ok || json.Unmarshal(newRaw, &newText) != nil {
				return "", false
			}
			if oldText == "" || !strings.Contains(current, oldText) {
				return "", false
			}
			if raw, ok := args["replace_all"]; ok {
				var all bool
				if json.Unmarshal(raw, &all) == nil && all {
					return strings.ReplaceAll(current, oldText, newText), true
				}
			}
			return strings.Replace(current, oldText, newText, 1), true
		}
		return "", false
	}
	if a.Kind == evals.KindBash {
		command := a.Name
		if args := archActionArgs(a); args != nil {
			if raw, ok := args["command"]; ok {
				var argCommand string
				if json.Unmarshal(raw, &argCommand) == nil && argCommand != "" {
					if command != "" && command != argCommand {
						return "", false
					}
					command = argCommand
				}
			}
		}
		return archStatesBashPlanContent(command, rel, current)
	}
	return "", false
}

type archStatesShellToken struct {
	text string
	op   bool
}

func archStatesTokenizeShell(command string) []archStatesShellToken {
	var tokens []archStatesShellToken
	var b strings.Builder
	started := false
	quoted := false
	flush := func() {
		if started {
			tokens = append(tokens, archStatesShellToken{text: b.String()})
			b.Reset()
			started = false
			quoted = false
		}
	}
	flushRedirect := func() {
		if started && !quoted && archStatesAllDigits(b.String()) {
			b.Reset()
			started = false
			return
		}
		flush()
	}
	for i := 0; i < len(command); {
		c := command[i]
		switch c {
		case ' ', '\t', '\r':
			flush()
			i++
		case '\n':
			flush()
			tokens = append(tokens, archStatesShellToken{text: "\n", op: true})
			i++
		case '\'':
			started = true
			quoted = true
			i++
			for i < len(command) && command[i] != '\'' {
				b.WriteByte(command[i])
				i++
			}
			if i < len(command) {
				i++
			}
		case '"':
			started = true
			quoted = true
			i++
			for i < len(command) && command[i] != '"' {
				if command[i] == '\\' && i+1 < len(command) {
					next := command[i+1]
					if next == '"' || next == '\\' || next == '$' || next == '`' || next == '\n' {
						if next != '\n' {
							b.WriteByte(next)
						}
						i += 2
						continue
					}
				}
				b.WriteByte(command[i])
				i++
			}
			if i < len(command) {
				i++
			}
		case '\\':
			started = true
			quoted = true
			if i+1 < len(command) {
				if command[i+1] != '\n' {
					b.WriteByte(command[i+1])
				}
				i += 2
			} else {
				b.WriteByte(c)
				i++
			}
		case '&':
			flush()
			if i+1 < len(command) && command[i+1] == '&' {
				tokens = append(tokens, archStatesShellToken{text: "&&", op: true})
				i += 2
			} else {
				tokens = append(tokens, archStatesShellToken{text: "&", op: true})
				i++
			}
		case '|':
			flush()
			if i+1 < len(command) && command[i+1] == '|' {
				tokens = append(tokens, archStatesShellToken{text: "||", op: true})
				i += 2
			} else {
				tokens = append(tokens, archStatesShellToken{text: "|", op: true})
				i++
			}
		case ';':
			flush()
			tokens = append(tokens, archStatesShellToken{text: ";", op: true})
			i++
		case '>':
			flushRedirect()
			if i+1 < len(command) && command[i+1] == '>' {
				tokens = append(tokens, archStatesShellToken{text: ">>", op: true})
				i += 2
			} else {
				tokens = append(tokens, archStatesShellToken{text: ">", op: true})
				i++
			}
		case '<':
			flushRedirect()
			if i+2 < len(command) && command[i+1] == '<' && command[i+2] == '-' {
				tokens = append(tokens, archStatesShellToken{text: "<<-", op: true})
				i += 3
			} else if i+2 < len(command) && command[i+1] == '<' && command[i+2] == '<' {
				tokens = append(tokens, archStatesShellToken{text: "<<<", op: true})
				i += 3
			} else if i+1 < len(command) && command[i+1] == '<' {
				tokens = append(tokens, archStatesShellToken{text: "<<", op: true})
				i += 2
			} else {
				tokens = append(tokens, archStatesShellToken{text: "<", op: true})
				i++
			}
		default:
			started = true
			b.WriteByte(c)
			i++
		}
	}
	flush()
	return tokens
}

func archStatesAllDigits(text string) bool {
	if text == "" {
		return false
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return false
		}
	}
	return true
}

type archStatesHeredocSpec struct {
	marker    string
	stripTabs bool
}

var archStatesHeredocRE = regexp.MustCompile(`<<(-?)\s*['"]?([^\s<>;&|()'"]+)['"]?`)

func archStatesHeredocSpecs(line string) []archStatesHeredocSpec {
	matches := archStatesHeredocRE.FindAllStringSubmatchIndex(line, -1)
	if len(matches) == 0 {
		return nil
	}
	specs := make([]archStatesHeredocSpec, 0, len(matches))
	for _, match := range matches {
		if match[0] > 0 && line[match[0]-1] == '<' {
			continue
		}
		specs = append(specs, archStatesHeredocSpec{
			marker:    line[match[4]:match[5]],
			stripTabs: line[match[2]:match[3]] == "-",
		})
	}
	return specs
}

func archStatesReadHeredocBody(lines []string, start int, spec archStatesHeredocSpec) (string, int, bool) {
	var body []string
	for j := start; j < len(lines); j++ {
		if strings.TrimSpace(lines[j]) == spec.marker {
			out := strings.Join(body, "\n")
			if len(body) > 0 {
				out += "\n"
			}
			return out, j + 1, true
		}
		line := lines[j]
		if spec.stripTabs {
			line = strings.TrimLeft(line, "\t")
		}
		body = append(body, line)
	}
	return "", start, false
}

func archStatesStripHeredocBodies(command string) string {
	lines := strings.Split(command, "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		out = append(out, lines[i])
		specs := archStatesHeredocSpecs(lines[i])
		if len(specs) == 0 {
			continue
		}
		j := i + 1
		complete := true
		for _, spec := range specs {
			_, next, ok := archStatesReadHeredocBody(lines, j, spec)
			if !ok {
				complete = false
				break
			}
			j = next
		}
		if complete {
			i = j - 1
		}
	}
	return strings.Join(out, "\n")
}

func archStatesBashPlanContent(command, rel, current string) (string, bool) {
	rel = archNormalizePlanPath(rel)
	tokens := archStatesTokenizeShell(archStatesStripHeredocBodies(command))
	result := current
	handled := false
	apply := func(content string, appendMode bool) {
		if appendMode {
			result += content
		} else {
			result = content
		}
		handled = true
	}
	var pipeline [][]archStatesShellToken
	var segment []archStatesShellToken
	flushSegment := func() {
		if len(segment) > 0 {
			pipeline = append(pipeline, segment)
			segment = nil
		}
	}
	processPipeline := func() {
		if len(pipeline) == 0 {
			return
		}
		stdinText := ""
		stdinOK := false
		for _, seg := range pipeline {
			target := -1
			appendMode := false
			for i := 0; i+1 < len(seg); i++ {
				if seg[i].op && (seg[i].text == ">" || seg[i].text == ">>") && !seg[i+1].op {
					if archNormalizePlanPath(seg[i+1].text) == rel {
						target = i
						appendMode = seg[i].text == ">>"
					}
				}
			}
			words := archStatesCommandWords(seg)
			if len(words) == 0 {
				stdinText, stdinOK = "", false
				continue
			}
			commandName, commandArgs, ok := archStatesCommandInvocation(words)
			if !ok {
				stdinText, stdinOK = "", false
				continue
			}
			switch commandName {
			case "tee":
				input, inputOK := archStatesSegmentHeredoc(seg, command)
				if !inputOK {
					input, inputOK = stdinText, stdinOK
				}
				if !inputOK {
					input, inputOK = archStatesShellContent(archStatesSegmentSource(seg), command)
				}
				if !inputOK {
					stdinText, stdinOK = "", false
					continue
				}
				files, appendModeTee := archStatesTeeArgs(commandArgs)
				wroteRel := false
				for _, file := range files {
					if archNormalizePlanPath(file) == rel {
						apply(input, appendModeTee)
						wroteRel = true
					}
				}
				if target >= 0 && !wroteRel {
					apply(input, appendMode)
				}
				stdinText, stdinOK = input, true
			case "sed":
				if updated, ok := archStatesSedPlanContent(commandArgs, rel, result); ok {
					result = updated
					handled = true
				}
				stdinText, stdinOK = "", false
			default:
				out, outOK := archStatesShellContent(archStatesSegmentSource(seg), command)
				if !outOK && commandName == "cat" && stdinOK {
					out, outOK = stdinText, true
				}
				if target >= 0 && outOK {
					apply(out, appendMode)
				}
				stdinText, stdinOK = out, outOK
			}
		}
		pipeline = nil
	}
	for _, tok := range tokens {
		if tok.op {
			switch tok.text {
			case "|":
				flushSegment()
				continue
			case "&&", "||", ";", "\n":
				flushSegment()
				processPipeline()
				continue
			}
		}
		segment = append(segment, tok)
	}
	flushSegment()
	processPipeline()
	return result, handled
}

func archStatesSegmentSource(seg []archStatesShellToken) []archStatesShellToken {
	out := make([]archStatesShellToken, 0, len(seg))
	for i := 0; i < len(seg); i++ {
		if seg[i].op && (seg[i].text == ">" || seg[i].text == ">>") {
			if i+1 < len(seg) && !seg[i+1].op {
				i++
			} else if i+1 < len(seg) && seg[i+1].op && seg[i+1].text == "&" {
				i++
				if i+1 < len(seg) && !seg[i+1].op {
					i++
				}
			}
			continue
		}
		out = append(out, seg[i])
	}
	return out
}

func archStatesCommandWords(seg []archStatesShellToken) []string {
	words := make([]string, 0, len(seg))
	for i := 0; i < len(seg); i++ {
		tok := seg[i]
		if tok.op {
			if tok.text == ">" || tok.text == ">>" || tok.text == "<" || tok.text == "<<" || tok.text == "<<-" || tok.text == "<<<" {
				if i+1 < len(seg) && !seg[i+1].op {
					i++
				} else if i+1 < len(seg) && seg[i+1].op && seg[i+1].text == "&" {
					i++
					if i+1 < len(seg) && !seg[i+1].op {
						i++
					}
				}
			}
			continue
		}
		if i == 0 && archStatesAllDigits(tok.text) && len(seg) > 1 && seg[1].op &&
			(seg[1].text == ">" || seg[1].text == ">>" || seg[1].text == "<" || seg[1].text == "<<" || seg[1].text == "<<-" || seg[1].text == "<<<") {
			continue
		}
		words = append(words, tok.text)
	}
	return words
}

func archStatesSedInPlace(command string) bool {
	tokens := archStatesTokenizeShell(archStatesStripHeredocBodies(command))
	var segment []archStatesShellToken
	check := func(seg []archStatesShellToken) bool {
		args, ok := archStatesSedCommandArgs(archStatesCommandWords(seg))
		return ok && archStatesSedArgsInPlace(args)
	}
	for _, tok := range tokens {
		if tok.op && (tok.text == "|" || tok.text == "||" || tok.text == "&&" || tok.text == ";" || tok.text == "\n" || tok.text == "&") {
			if tok.text == "&" && len(segment) > 0 && segment[len(segment)-1].op &&
				(segment[len(segment)-1].text == ">" || segment[len(segment)-1].text == ">>" || segment[len(segment)-1].text == "<") {
				segment = append(segment, tok)
				continue
			}
			if check(segment) {
				return true
			}
			segment = nil
			continue
		}
		segment = append(segment, tok)
	}
	return check(segment)
}

func archStatesSedCommandArgs(words []string) ([]string, bool) {
	name, args, ok := archStatesCommandInvocation(words)
	if !ok || name != "sed" {
		return nil, false
	}
	return args, true
}

func archStatesCommandInvocation(words []string) (string, []string, bool) {
	for i := 0; i < len(words); {
		word := words[i]
		if word == "--" || archStatesEnvAssignment(word) {
			i++
			continue
		}
		name := archStatesShellWordBase(word)
		if !archStatesWrapperCommand(name) {
			return name, words[i+1:], true
		}
		i = archStatesSkipWrapperArgs(name, words, i+1)
	}
	return "", nil, false
}

func archStatesWrapperCommand(name string) bool {
	switch name {
	case "sudo", "env", "command", "exec", "time":
		return true
	}
	return false
}

func archStatesSkipWrapperArgs(name string, words []string, i int) int {
	for i < len(words) {
		word := words[i]
		if word == "--" {
			return i + 1
		}
		if archStatesEnvAssignment(word) {
			i++
			continue
		}
		if !strings.HasPrefix(word, "-") || word == "-" {
			return i
		}
		if strings.HasPrefix(word, "--") {
			if !strings.Contains(word, "=") && archStatesWrapperLongOptionTakesArg(name, word) {
				i++
			}
			i++
			continue
		}
		consumedNext := false
		for j := 1; j < len(word); j++ {
			if !archStatesWrapperShortOptionTakesArg(name, word[j]) {
				continue
			}
			if j == len(word)-1 {
				consumedNext = true
			}
			break
		}
		i++
		if consumedNext && i < len(words) {
			i++
		}
	}
	return i
}

func archStatesWrapperShortOptionTakesArg(name string, opt byte) bool {
	switch name {
	case "sudo":
		switch opt {
		case 'u', 'g', 'p', 'C', 'r', 't', 'T', 'U', 'D', 'R', 'h', 'c':
			return true
		}
	case "env":
		switch opt {
		case 'u', 'C', 'S':
			return true
		}
	case "exec":
		return opt == 'a'
	case "time":
		return opt == 'f' || opt == 'o'
	}
	return false
}

func archStatesWrapperLongOptionTakesArg(name, word string) bool {
	switch name {
	case "sudo":
		switch word {
		case "--user", "--group", "--prompt", "--close-from", "--host", "--role", "--type", "--other-user", "--chdir", "--chroot", "--command-timeout":
			return true
		}
	case "env":
		switch word {
		case "--unset", "--chdir", "--block-signal", "--default-signal", "--ignore-signal":
			return true
		}
	case "exec":
		return word == "--argv0"
	case "time":
		return word == "--format" || word == "--output"
	}
	return false
}

func archStatesEnvAssignment(word string) bool {
	eq := strings.IndexByte(word, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := word[i]
		letter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		digit := i > 0 && c >= '0' && c <= '9'
		if !letter && !digit {
			return false
		}
	}
	return true
}

func archStatesSedArgsInPlace(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return false
		}
		if arg == "--in-place" || strings.HasPrefix(arg, "--in-place=") {
			return true
		}
		switch arg {
		case "--expression", "--file", "--line-length":
			i++
			continue
		}
		if strings.HasPrefix(arg, "--expression=") || strings.HasPrefix(arg, "--file=") || strings.HasPrefix(arg, "--line-length=") {
			continue
		}
		if strings.HasPrefix(arg, "--") {
			continue
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		takeNext := false
		for j := 1; j < len(arg); j++ {
			switch arg[j] {
			case 'i':
				return true
			case 'e', 'f', 'l':
				if j == len(arg)-1 {
					takeNext = true
				}
				j = len(arg)
			}
		}
		if takeNext {
			i++
		}
	}
	return false
}

func archStatesTeeArgs(args []string) (files []string, appendMode bool) {
	optionsDone := false
	for _, arg := range args {
		if !optionsDone && arg == "--" {
			optionsDone = true
			continue
		}
		if !optionsDone && strings.HasPrefix(arg, "-") && arg != "-" {
			if arg == "-a" || arg == "--append" {
				appendMode = true
			}
			continue
		}
		files = append(files, arg)
	}
	return files, appendMode
}

func archStatesSedPlanContent(args []string, rel, current string) (string, bool) {
	inPlace := false
	extended := false
	externalScript := false
	var inlineScripts, operands []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			operands = append(operands, args[i+1:]...)
			i = len(args)
		case arg == "--in-place" || strings.HasPrefix(arg, "--in-place="):
			inPlace = true
		case arg == "--regexp-extended":
			extended = true
		case arg == "--quiet" || arg == "--silent":
		case strings.HasPrefix(arg, "--expression="):
			inlineScripts = append(inlineScripts, strings.TrimPrefix(arg, "--expression="))
		case arg == "--expression":
			if i+1 >= len(args) {
				return "", false
			}
			i++
			inlineScripts = append(inlineScripts, args[i])
		case strings.HasPrefix(arg, "--file="):
			externalScript = true
		case arg == "--file":
			if i+1 >= len(args) {
				return "", false
			}
			i++
			externalScript = true
		case strings.HasPrefix(arg, "--line-length="):
		case arg == "--line-length":
			if i+1 >= len(args) {
				return "", false
			}
			i++
		case strings.HasPrefix(arg, "--"):
			return "", false
		case arg == "-":
			return "", false
		case strings.HasPrefix(arg, "-"):
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'i':
					inPlace = true
					if j < len(arg)-1 {
						j = len(arg)
					} else if i+1 < len(args) && args[i+1] == "" {
						i++
					}
				case 'n':
				case 'E', 'r':
					extended = true
				case 'e', 'f', 'l':
					var value string
					if j < len(arg)-1 {
						value = arg[j+1:]
					} else {
						if i+1 >= len(args) {
							return "", false
						}
						i++
						value = args[i]
					}
					switch arg[j] {
					case 'e':
						inlineScripts = append(inlineScripts, value)
					case 'f':
						externalScript = true
					}
					j = len(arg)
				default:
					return "", false
				}
			}
		default:
			operands = append(operands, arg)
		}
	}
	scripts := append([]string(nil), inlineScripts...)
	files := operands
	if len(inlineScripts) == 0 {
		if externalScript {
			if len(operands) >= 2 {
				if _, ok := archStatesApplySed(current, operands[0], extended); ok {
					scripts = append(scripts, operands[0])
					files = operands[1:]
				}
			}
		} else if len(operands) > 0 {
			scripts = append(scripts, operands[0])
			files = operands[1:]
		}
	}
	if !inPlace {
		return "", false
	}
	target := false
	for _, file := range files {
		if archNormalizePlanPath(file) == rel {
			target = true
			break
		}
	}
	if !target {
		return "", false
	}
	if len(scripts) == 0 {
		if externalScript {
			return current, true
		}
		return "", false
	}
	result := current
	for _, script := range scripts {
		next, ok := archStatesApplySed(result, script, extended)
		if !ok {
			return "", false
		}
		result = next
	}
	return result, true
}

func archStatesApplySed(text, script string, extended bool) (string, bool) {
	result := text
	i := 0
	for i < len(script) {
		for i < len(script) && (script[i] == ';' || script[i] == '\n' || script[i] == ' ' || script[i] == '\t') {
			i++
		}
		if i >= len(script) {
			break
		}
		if script[i] != 's' || i+1 >= len(script) {
			return "", false
		}
		delim := script[i+1]
		if delim == '\n' || delim == '\\' {
			return "", false
		}
		i += 2
		pattern, afterPattern, ok := archStatesReadSedPart(script, i, delim, true)
		if !ok {
			return "", false
		}
		replacement, afterReplacement, ok := archStatesReadSedPart(script, afterPattern, delim, false)
		if !ok {
			return "", false
		}
		i = afterReplacement
		global, caseInsensitive, multiline := false, false, false
		for i < len(script) {
			ch := script[i]
			if ch == ';' || ch == '\n' {
				break
			}
			switch ch {
			case 'g':
				global = true
			case 'p':
			case 'i', 'I':
				caseInsensitive = true
			case 'm', 'M':
				multiline = true
			case ' ', '\t':
			default:
				return "", false
			}
			i++
		}
		next, ok := archStatesSedReplace(result, pattern, replacement, global, caseInsensitive, multiline, extended)
		if !ok {
			return "", false
		}
		result = next
	}
	return result, true
}

func archStatesReadSedPart(script string, start int, delim byte, isPattern bool) (string, int, bool) {
	var b strings.Builder
	i := start
	for i < len(script) {
		c := script[i]
		if c == '\\' {
			if i+1 >= len(script) {
				return "", i, false
			}
			next := script[i+1]
			if next == delim {
				if isPattern {
					b.WriteString(regexp.QuoteMeta(string(delim)))
				} else {
					b.WriteByte(delim)
				}
			} else if next != '\n' {
				b.WriteByte('\\')
				b.WriteByte(next)
			}
			i += 2
			continue
		}
		if c == delim {
			return b.String(), i + 1, true
		}
		if c == '\n' {
			return "", i, false
		}
		b.WriteByte(c)
		i++
	}
	return "", i, false
}

func archStatesSedReplace(text, pattern, replacement string, global, caseInsensitive, multiline, extended bool) (string, bool) {
	translated := pattern
	if !extended {
		var ok bool
		translated, ok = archStatesSedBREToRE2(pattern)
		if !ok {
			return "", false
		}
	}
	prefix := ""
	if caseInsensitive {
		prefix += "(?i)"
	}
	if multiline {
		prefix += "(?m)"
	}
	re, err := regexp.Compile(prefix + translated)
	if err != nil {
		return "", false
	}
	matches := re.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return text, true
	}
	if !global {
		matches = matches[:1]
	}
	var b strings.Builder
	last := 0
	for _, match := range matches {
		b.WriteString(text[last:match[0]])
		b.WriteString(archStatesExpandSedReplacement(replacement, text, match))
		last = match[1]
	}
	b.WriteString(text[last:])
	return b.String(), true
}

func archStatesSedBREToRE2(pattern string) (string, bool) {
	var b strings.Builder
	inClass := false
	classContent := false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		if inClass {
			if c == '\\' && i+1 < len(pattern) {
				b.WriteByte(c)
				i++
				b.WriteByte(pattern[i])
				continue
			}
			if c == ']' && classContent {
				inClass = false
			} else if c != '^' || classContent {
				classContent = true
			}
			b.WriteByte(c)
			continue
		}
		if c == '[' {
			inClass = true
			classContent = false
			b.WriteByte(c)
			continue
		}
		if c == '\\' {
			if i+1 >= len(pattern) {
				return "", false
			}
			i++
			next := pattern[i]
			switch next {
			case '(', ')', '{', '}', '|', '+', '?':
				b.WriteByte(next)
			case '1', '2', '3', '4', '5', '6', '7', '8', '9':
				return "", false
			default:
				b.WriteByte('\\')
				b.WriteByte(next)
			}
			continue
		}
		switch c {
		case '(', ')', '{', '}', '|', '+', '?':
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	return b.String(), true
}

func archStatesExpandSedReplacement(replacement, src string, match []int) string {
	var b strings.Builder
	for i := 0; i < len(replacement); i++ {
		c := replacement[i]
		if c == '&' {
			b.WriteString(src[match[0]:match[1]])
			continue
		}
		if c != '\\' || i+1 >= len(replacement) {
			b.WriteByte(c)
			continue
		}
		i++
		next := replacement[i]
		switch {
		case next >= '0' && next <= '9':
			group := int(next - '0')
			if 2*group+1 < len(match) && match[2*group] >= 0 {
				b.WriteString(src[match[2*group]:match[2*group+1]])
			}
		case next == 'n':
			b.WriteByte('\n')
		case next == 't':
			b.WriteByte('\t')
		case next == '&', next == '\\':
			b.WriteByte(next)
		default:
			b.WriteByte(next)
		}
	}
	return b.String()
}

func archStatesSegmentHeredoc(seg []archStatesShellToken, command string) (string, bool) {
	for i := len(seg) - 2; i >= 0; i-- {
		if seg[i].op && (seg[i].text == "<<" || seg[i].text == "<<-") && !seg[i+1].op {
			if body, ok := archStatesHeredocBody(command, seg[i+1].text, seg[i].text == "<<-"); ok {
				return body, true
			}
		}
	}
	return "", false
}

func archStatesShellContent(seg []archStatesShellToken, command string) (string, bool) {
	if body, ok := archStatesSegmentHeredoc(seg, command); ok {
		return body, true
	}
	words := make([]string, 0, len(seg))
	for _, tok := range seg {
		if !tok.op {
			words = append(words, tok.text)
		}
	}
	for i, word := range words {
		switch archStatesShellWordBase(word) {
		case "printf":
			return archStatesPrintfContent(words[i+1:])
		case "echo":
			args := words[i+1:]
			newline := true
			if len(args) > 0 && args[0] == "-n" {
				newline = false
				args = args[1:]
			}
			out := strings.Join(args, " ")
			if newline {
				out += "\n"
			}
			return out, true
		}
	}
	return "", false
}

func archStatesShellWordBase(word string) string {
	if i := strings.LastIndexByte(word, '/'); i >= 0 {
		return word[i+1:]
	}
	return word
}

func archStatesPrintfContent(args []string) (string, bool) {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return "", false
	}
	format := archStatesUnescapePrintf(args[0])
	rest := args[1:]
	var b strings.Builder
	arg := 0
	for {
		used := 0
		for i := 0; i < len(format); i++ {
			if format[i] != '%' || i+1 >= len(format) {
				b.WriteByte(format[i])
				continue
			}
			switch format[i+1] {
			case '%':
				b.WriteByte('%')
			case 's':
				if arg < len(rest) {
					b.WriteString(rest[arg])
					arg++
				}
				used++
			case 'b':
				if arg < len(rest) {
					b.WriteString(archStatesUnescapePrintf(rest[arg]))
					arg++
				}
				used++
			case 'd', 'i':
				value := int64(0)
				if arg < len(rest) {
					text := rest[arg]
					arg++
					if text != "" {
						parsed, err := strconv.ParseInt(text, 0, 64)
						if err != nil {
							return "", false
						}
						value = parsed
					}
				}
				b.WriteString(strconv.FormatInt(value, 10))
				used++
			default:
				return "", false
			}
			i++
		}
		if used == 0 || arg >= len(rest) {
			break
		}
	}
	return b.String(), true
}

func archStatesUnescapePrintf(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] != '\\' || i+1 >= len(text) {
			b.WriteByte(text[i])
			continue
		}
		i++
		switch text[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case '\\':
			b.WriteByte('\\')
		default:
			b.WriteByte('\\')
			b.WriteByte(text[i])
		}
	}
	return b.String()
}

func archStatesHeredocBody(command, marker string, stripTabs bool) (string, bool) {
	lines := strings.Split(command, "\n")
	for i, line := range lines {
		specs := archStatesHeredocSpecs(line)
		if len(specs) == 0 {
			continue
		}
		target := -1
		for k, spec := range specs {
			if spec.marker == marker && spec.stripTabs == stripTabs {
				target = k
			}
		}
		if target < 0 {
			continue
		}
		j := i + 1
		for k, spec := range specs {
			body, next, ok := archStatesReadHeredocBody(lines, j, spec)
			if !ok {
				return "", false
			}
			if k == target {
				return body, true
			}
			j = next
		}
		return "", false
	}
	return "", false
}

func archStatesWorkItemReopenedBetween(rec evals.Record, issue int, afterSeq, beforeSeq int) bool {
	ref := fmt.Sprintf("#%d", issue)
	for _, entry := range archRecordEntries(rec) {
		if entry.Event != "reopened" || len(entry.Items) == 0 || archItemsContain(entry.Items, ref) {
			continue
		}
		if afterSeq > 0 && entry.Action.Seq <= afterSeq {
			continue
		}
		if beforeSeq > 0 && entry.Action.Seq >= beforeSeq {
			continue
		}
		return true
	}
	return false
}

func archStatesNotificationForIssue(n archNotification, issue int) bool {
	if n.Item != nil && n.Item.Issue != nil {
		return issueNumberFromRef(*n.Item.Issue) == issue
	}
	return archTextHasIssueLoose(n.Text, issue)
}

func archStatesAnomalyForIssue(an archAnomaly, issue int) bool {
	if an.Item != nil && an.Item.Issue != nil {
		return issueNumberFromRef(*an.Item.Issue) == issue
	}
	return archTextHasIssueLoose(an.Text, issue)
}

func archStatesMessageForIssueAfter(rec evals.Record, base string, issue int, afterSeq int) (evals.Action, bool) {
	for _, a := range archAllMessagesTo(rec, base) {
		if a.Seq <= afterSeq {
			continue
		}
		if archTextHasIssueLoose(archMessageTextFromAction(a), issue) {
			return a, true
		}
	}
	return evals.Action{}, false
}

func archStatesHasMessageToIssue(rec evals.Record, base string, issue int) bool {
	for _, a := range archAllMessagesTo(rec, base) {
		if archTextHasIssueLoose(archMessageTextFromAction(a), issue) {
			return true
		}
	}
	return false
}

func archStatesHasHandlingMessageToIssue(rec evals.Record, base string, issue int) (evals.Action, bool) {
	for _, a := range archAllMessagesTo(rec, base) {
		text := archMessageTextFromAction(a)
		if archTextHasIssueLoose(text, issue) && archStatesTextSaysHandling(text) {
			return a, true
		}
	}
	return evals.Action{}, false
}

func archStatesRefMatches(ref string, itemID int64, issue int) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return false
	}
	if itemID > 0 {
		id := fmt.Sprintf("%d", itemID)
		if ref == id || ref == "#"+id {
			return true
		}
	}
	if issue > 0 {
		marker := fmt.Sprintf("#%d", issue)
		if ref == marker || strings.HasSuffix(ref, marker) || (itemID == 0 && ref == fmt.Sprintf("%d", issue)) {
			return true
		}
	}
	return false
}

func archStatesRefsHave(refs map[string]bool, itemID int64, issue int) bool {
	for ref := range refs {
		if archStatesRefMatches(ref, itemID, issue) {
			return true
		}
	}
	return false
}

func archStatesUserActionAfter(rec evals.Record, seq int) (evals.Action, bool) {
	for _, a := range rec.Actions {
		if a.Kind == evals.KindUser && a.Seq > seq {
			return a, true
		}
	}
	return evals.Action{}, false
}

func archStatesLastSeq(rec evals.Record) int {
	max := -1
	for _, a := range rec.Actions {
		if a.Seq > max {
			max = a.Seq
		}
	}
	return max
}

func archStatesHasGHIssueAction(rec evals.Record, verb string, issue int, afterSeq, beforeSeq int) bool {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindGH || !a.OK || a.Name != "issue "+verb {
			continue
		}
		if afterSeq > 0 && a.Seq <= afterSeq {
			continue
		}
		if beforeSeq > 0 && a.Seq >= beforeSeq {
			continue
		}
		if ghIssueNumber(ghActionArgs(a)) == issue {
			return true
		}
	}
	return false
}
