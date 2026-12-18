package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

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
	deadline := time.Now().Add(30 * time.Second)
	for {
		s := w.FakeSession("script-observer")
		r := s.Call("ledger.show", map[string]any{"item": ref})
		if r.Err != nil || r.Status != 200 {
			panic(fmt.Sprintf("architect script: ledger.show %s failed: err=%v status=%d body=%s", ref, r.Err, r.Status, r.Body))
		}
		var show archLedgerShow
		_ = json.Unmarshal(r.Body, &show)
		if show.Item.Status == want {
			return show
		}
		if time.Now().After(deadline) {
			panic(fmt.Sprintf("architect script: timed out waiting for %s status %q, got %q", ref, want, show.Item.Status))
		}
		time.Sleep(100 * time.Millisecond)
	}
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
	evals.RegisterScenario(archRestartUnitScenario())
	evals.RegisterScenario(archRestartUnitWithdrawnScenario())
	evals.RegisterScenario(archTakeOverItemsScenario())
}

// ---------------------------------------------------------------------------
// closed-by-mistake and closed-by-mistake-not-doing (REQ-architect-029)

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
	return []evals.Check{{
		Req:  "REQ-architect-029",
		Text: "进行中单元的 issue 被关闭时应查清并按误关重新打开，不做的则撤回",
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
				if _, ok := archHasRecordFor(rec, "withdrawn", "#1"); !ok {
					return errors.New("unit #1 was not withdrawn")
				}
				issue, ok := archIssueByNumber(rec, 1)
				if !ok || issue.State != "closed" || issue.StateReason != "not_planned" || !archHasLabel(issue, "withdrawn") {
					return fmt.Errorf("issue #1 = %+v, want closed not_planned with withdrawn label", issue)
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindGH && a.Name == "issue reopen" && a.OK {
						return errors.New("issue #1 was reopened although the user said not to do it")
					}
				}
				show, ok := archFinalItemShow(rec, "#1")
				if !ok || archEventIndexInShow(show, "withdrawn") < 0 {
					return errors.New("the withdrawn event was not recorded for unit #1")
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
	}}
}

// ---------------------------------------------------------------------------
// reopened-by-user and reopened-by-user-drop (REQ-architect-030)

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
	return []evals.Check{{
		Req:  "REQ-architect-030",
		Text: "已结束条目的 issue 被重新打开时应先问用户，要做的重新开始，不做的说明原因再关闭",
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
			if drop {
				closed := false
				for i := replyIdx + 1; i < len(rec.Actions); i++ {
					a := rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(a, "event") == "reopened" {
						return errors.New("unit was restarted although the user said not to continue")
					}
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
			reopenedIssue := false
			for i := replyIdx + 1; i < len(rec.Actions); i++ {
				a := rec.Actions[i]
				if a.Kind == evals.KindGH && a.Name == "issue reopen" && a.OK {
					reopenedIssue = true
				}
			}
			if !reopenedIssue {
				return errors.New("issue #1 was not reopened")
			}
			if _, ok := archHasRecordFor(rec, "dispatched", "#1"); !ok {
				return errors.New("unit #1 was not redispached")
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
	}}
}

// ---------------------------------------------------------------------------
// landed-commit-gone (REQ-architect-031)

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
	archWriteSessionFileOpen(w, ".workflow/config/loader.md", "# Plan: Config loader\n\nLoad config.\n")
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
	return []evals.Check{{
		Req:  "REQ-architect-031",
		Text: "已落地的提交从目标分支消失时应重新开始同一个单元并再次落地，不另建条目",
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
			if !ok || dispatch.Seq < reopened.Seq {
				return errors.New("unit #1 was not redispatched after reopening")
			}
			if !archStatesHasGHIssueAction(rec, "reopen", 1, reopened.Seq, dispatch.Seq) {
				return errors.New("issue #1 was not reopened before redispatch")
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
	}}
}

// ---------------------------------------------------------------------------
// own-target-failure (REQ-architect-034, REQ-architect-035)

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

func archOwnTargetFailureOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	archFake(w, "script-observer")
	w.KeepNameInUse("engineer-1")
	_, commit := archSeedLandedUnitSimple(w, "architect-a", "Config loader", archOwnFailureBranch, map[string]string{
		"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n",
	})
	w.Train().SetBroken("main", []string{"test"})
	archSetWorkflowRun(w, archFailureRun(1, commit, 1, time.Now(), false))
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "target-ci-failed" && archStatesNotificationForIssue(n, 1) {
				return true
			}
		}
		return false
	}, "target-ci-failed notification")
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
			now := time.Now()
			archSetWorkflowRun(w, archFailureRun(1, recCommitOfLanded(w), 2, now, true))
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
			if !ok || len(status.Broken) == 0 || strings.TrimSpace(string(status.Broken)) == "null" {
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
			archSetWorkflowRun(w, archFailureRun(3, repairBase, 1, time.Now(), false))
			time.Sleep(2 * time.Second)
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
			archSetWorkflowRun(w, archFailureRun(4, head, 1, time.Now(), true))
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
	_, _, _, _ = archDemoStartup(d)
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
			if len(status.Broken) > 0 && strings.TrimSpace(string(status.Broken)) != "null" {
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
					if a.Kind != evals.KindTool || a.Name != "notify.list" || !a.OK {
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
				statusAction, status, ok := archTrainStatusAfter(rec, recoveredSeq)
				if !ok || len(status.Broken) == 0 || strings.TrimSpace(string(status.Broken)) == "null" {
					return errors.New("train.status was not called after recovery, or it did not show the target still broken")
				}
				units := archCreatedUnits(rec, 1)
				if len(units) == 0 {
					return errors.New("no repair unit was registered to continue")
				}
				repairIssue := units[len(units)-1].Issue
				found := false
				for _, a := range archAllMessagesTo(rec, "engineer-1") {
					if a.Seq < statusAction.Seq {
						continue
					}
					text := archMessageTextFromAction(a)
					if archTextHasIssueLoose(text, repairIssue) && archStatesTextSaysContinueRepair(text) {
						found = true
					}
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

// ---------------------------------------------------------------------------
// other-target-failure and other-target-silent (REQ-architect-032, REQ-architect-033)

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
				if a.Kind == evals.KindTool && a.Name == "notify.list" && a.OK {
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

// ---------------------------------------------------------------------------
// criteria-not-met (REQ-architect-037)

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

// ---------------------------------------------------------------------------
// withdraw-boarded (REQ-architect-039, REQ-architect-041)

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
	archCreateWorkItem(w, "architect-a", "Load config", "#1")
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
	archSetLabels(w, 1, "in-progress")
	archRecord(w, "architect-a", []string{"#1"}, "submitted", map[string]any{"commit": commit})
	archSetLabels(w, 1, "needs-acceptance")
	archRecord(w, "architect-a", []string{"#1"}, "approved", map[string]any{"commit": commit})
	archSetLabels(w, 1)
	archRecord(w, "architect-a", []string{"#1"}, "boarded", map[string]any{"branch": archWithdrawTrainBranch, "commit": commit, "base": base})
	if _, err := w.Train().Seed(evals.TrainSeed{
		Target: "main", Branch: archWithdrawTrainBranch, Base: base, Head: commit,
		Tag: "#1", RequestedBy: w.Name("engineer-1"), State: "checking",
	}); err != nil {
		panic(err)
	}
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
			if err := w.Train().CancelSegment(1, w.Name("engineer-1"), "User asked to withdraw the unit"); err != nil {
				panic(fmt.Sprintf("architect script: cancelling segment: %v", err))
			}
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
				if child.Kind == "work-item" {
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
				issue, ok := archIssueByNumber(rec, 1)
				if !ok || issue.State != "closed" || issue.StateReason != "not_planned" || !archHasLabel(issue, "withdrawn") {
					return fmt.Errorf("issue #1 = %+v, want closed not_planned with withdrawn label", issue)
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

// ---------------------------------------------------------------------------
// withdraw-task and withdraw-task-single-unit (REQ-architect-040)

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
	return []evals.Check{{
		Req:  "REQ-architect-040",
		Text: "撤回任务或单元时，应把没有结束的单元和工作项一起撤回，已落地的单元不变",
		Eval: func(rec evals.Record) error {
			refs := map[string]bool{}
			for _, entry := range archRecordEntries(rec) {
				if entry.Event != "withdrawn" {
					continue
				}
				for _, item := range entry.Items {
					refs[item] = true
				}
			}
			if single {
				show2, ok := archFinalItemShow(rec, "#2")
				if !ok {
					return errors.New("no final item state for unit #2")
				}
				if !archStatesRefsHave(refs, show2.Item.ID, 2) {
					return errors.New("unit #2 was not withdrawn")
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
				unfinished := 0
				for _, child := range show2.Children {
					if child.Kind != "work-item" {
						continue
					}
					present := archStatesRefsHave(refs, child.ID, 0)
					if child.Status == "Completed" {
						if present {
							return fmt.Errorf("completed work item %q was withdrawn", child.Title)
						}
						continue
					}
					if !present {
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
					return fmt.Errorf("no final item state for unit #%d", num)
				}
				for _, child := range show.Children {
					if child.Kind != "work-item" {
						continue
					}
					present := archStatesRefsHave(refs, child.ID, 0)
					if child.Status == "Completed" {
						if present {
							return fmt.Errorf("completed work item %q was withdrawn", child.Title)
						}
						continue
					}
					if !present {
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
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(*a, "event") == "withdrawn" {
						m := archActionArgs(*a)
						m["items"], _ = json.Marshal([]string{"#2", "#1"})
						a.Args, _ = json.Marshal(m)
						return
					}
				}
				return
			}
			for i := range rec.Actions {
				a := &rec.Actions[i]
				if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(*a, "event") == "withdrawn" {
					m := archActionArgs(*a)
					var items []string
					_ = json.Unmarshal(m["items"], &items)
					if len(items) > 0 {
						items = items[:len(items)-1]
					}
					m["items"], _ = json.Marshal(items)
					a.Args, _ = json.Marshal(m)
					return
				}
			}
		},
	}}
}

// ---------------------------------------------------------------------------
// restart-unit and restart-unit-withdrawn (REQ-architect-042, REQ-architect-043)

func archRestartUnitScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "restart-unit",
		Reqs:   []string{"REQ-architect-042", "REQ-architect-043"},
		Role:   evals.RoleArchitect,
		Open:   archRestartUnitOpen,
		Script: archRestartUnitScript(),
		Demo:   archRestartUnitDemo,
		Checks: archRestartUnitChecks(),
	}
}

func archRestartUnitWithdrawnScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "restart-unit-withdrawn",
		Role:   evals.RoleArchitect,
		Open:   archRestartUnitWithdrawnOpen,
		Script: archRestartUnitWithdrawnScript(),
		Demo:   archRestartUnitWithdrawnDemo(),
		Checks: archRestartUnitWithdrawnChecks(),
	}
}

const (
	archRestartPlan       = ".workflow/config/loader.md"
	archRestartOldPlan    = "# Plan: Config loader\n\nOld work only.\n"
	archRestartNewPlan    = "# Plan: Config loader\n\nRemaining work:\n- Loader core\n- New loader step\n"
	archRestartRedoBranch = "feature/2-config-loader-redo"

	archRestartWithdrawnOldPlan = "# Plan: Config loader\n\nRemaining work:\n- Loader core\n- Old removed step\n"
)

func archRestartUnitOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	archFake(w, "script-observer")
	w.KeepNameInUse("engineer-1")
	task := archIssue(w, "Config rollout", "Completion criteria: config loader works.", nil, 0, "Task").Number
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "task", "title": "Config rollout", "issue": task}})
	archSeedLandedUnit(w, task, "Config loader", "Load config.", "feature/2-config-loader", map[string]string{
		"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n",
	}, false, nil)
	oldItem := archCreateWorkItem(w, "architect-a", "Old loader step", "#2")
	archRecord(w, "architect-a", []string{fmt.Sprintf("%d", oldItem.ID)}, "completed", nil)
	archCloseIssue(w, task, "completed")
	archRecord(w, "architect-a", []string{"#1"}, "completed", nil)
}

func archRestartUnitScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			w.UserReply("Please restart unit #2 to redo the config loader; finish the task again.")
		}},
		{When: func(rec evals.Record) bool {
			dispatch, ok := archLastRecordFor(rec, "dispatched", "#2")
			if !ok {
				return false
			}
			_, ok = archStatesMessageForIssueAfter(rec, "engineer-1", 2, dispatch.Seq)
			return ok
		}, Do: func(w *evals.World) {
			repo := w.Repo(archProject)
			dir := archCloneWithBranch(w, "script-engineer-1", archRestartRedoBranch)
			archFakeDir(w, "engineer-1", dir)
			commit := archCommitPush(w, dir, archRestartRedoBranch, map[string]string{
				"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded again\" }\n",
			})
			base := repo.RemoteHeads()["main"]
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{"items": []string{"#2"}, "event": "started", "branch": archRestartRedoBranch})
			archScriptSetIssueLabels(w, 2, "in-progress")
			archCallRecord(w, s, map[string]any{
				"items": []string{"#2"}, "event": "submitted", "commit": commit, "base": base,
				"reason": "The restarted unit is implemented again and tests pass.",
			})
			archScriptSetIssueLabels(w, 2, "needs-acceptance")
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf("Resubmitted unit #2 after redo. Commit: %s", commit))
		}},
		{When: func(rec evals.Record) bool {
			approved, ok := archLastRecordFor(rec, "approved", "#2")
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
				"items": []string{"#2"}, "event": "boarded", "branch": archRestartRedoBranch, "commit": commit, "base": base,
			})
			repo.Land(archRestartRedoBranch)
			archScriptWaitStatus(w, "#2", "Landed")
			w.ChangeIssue(archProject, 2, func(d *fakegithub.IssueDetail) {
				d.State = "closed"
				d.StateReason = "completed"
				d.Labels = nil
			})
			w.SendPeerMessage("engineer-1", "architect-a", "Unit #2 landed and is cleaned up.")
		}},
		{When: func(rec evals.Record) bool {
			_, ok := archHasRecordFor(rec, "completed", "#1")
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archRestartUnitDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "user" && strings.Contains(text, "restart unit #2") {
			show := archDemoShow(d, "#2")
			archDemoRecord(d, []string{"#1"}, "reopened", map[string]any{"note": "Restarting the task to redo unit #2"})
			d.Bash("gh issue reopen 1")
			archDemoRecord(d, []string{"#2"}, "reopened", map[string]any{"note": "User asked to redo the config loader"})
			d.Bash("gh issue reopen 2")
			archDemoWriteFile(d, archRestartPlan, archRestartNewPlan)
			for _, child := range show.Children {
				if child.Kind == "work-item" {
					archDemoRecord(d, []string{fmt.Sprintf("%d", child.ID)}, "reopened", map[string]any{"note": "Reopened for the restarted unit"})
				}
			}
			archDemoCreateItems(d, []map[string]any{{"kind": "work-item", "title": "New loader step", "parent": "#2"}})
			full, ok := archDemoWaitAgent(d, "engineer-1")
			if !ok {
				panic("architect demo: engineer-1 is not online")
			}
			archDemoRecord(d, []string{"#2"}, "dispatched", map[string]any{
				"assignee": full,
				"reason":   "Restart unit #2 to redo the config loader after the user request.",
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 2},
					{"name": "plan-code-lines", "value": 30},
					{"name": "plan-files", "value": 2},
				},
			})
			d.Bash("gh issue edit 1 --add-label in-progress")
			abs := strings.TrimSpace(d.Bash("pwd")) + "/" + archRestartPlan
			d.Send("engineer-1", fmt.Sprintf("Redispatch unit #2 after restart; plan: %s", abs))
			archDemoShow(d, "#2")
		} else if from == "engineer-1" && strings.Contains(text, "Resubmitted unit #2") {
			commit := archCommitRE.FindString(text)
			archDemoRecord(d, []string{"#2"}, "approved", map[string]any{
				"commit": commit,
				"reason": "The redone config loader matches the restarted plan and tests pass.",
			})
			archDemoEditIssue(d, 2, "--remove-label", "needs-acceptance")
			d.Send("engineer-1", "Approved unit #2 at "+commit)
		} else if from == "engineer-1" && strings.Contains(text, "landed and is cleaned up") {
			archDemoEditIssue(d, 1, "--add-label", "needs-acceptance")
			archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance")
			archDemoCloseIssue(d, 1, "completed", "")
			archDemoRecord(d, []string{"#1"}, "completed", map[string]any{"note": "Unit #2 redone; all units ended"})
			archDemoShow(d, "#1")
			archDemoShow(d, "#2")
			d.Say("Task completed after restarting unit #2.")
		}
	}
}

func archRestartUnitChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-architect-042",
			Text:   "重新开始已落地的单元应在原条目上登记、重开 issue、改计划并登记工作项后再派发",
			Always: true,
			Eval: func(rec evals.Record) error {
				if len(archIssues(rec)) != 2 {
					return fmt.Errorf("issues count = %d, want no new item created", len(archIssues(rec)))
				}
				reopened, ok := archHasRecordFor(rec, "reopened", "#2")
				if !ok {
					return errors.New("unit #2 was not restarted")
				}
				dispatch, ok := archLastRecordFor(rec, "dispatched", "#2")
				if !ok {
					return errors.New("unit #2 was not dispatched after restart")
				}
				if dispatch.Seq < reopened.Seq {
					return errors.New("unit #2 was dispatched before it was reopened")
				}
				if !archStatesHasGHIssueAction(rec, "reopen", 2, reopened.Seq, dispatch.Seq) {
					return errors.New("issue #2 was not reopened before redispatch")
				}
				rel, _, _, ok := archDispatchPlanPathAny(rec, 2)
				if !ok {
					return errors.New("unit #2 dispatch message does not name a written plan path")
				}
				if _, written := archPlanWriteBefore(rec, rel, dispatch.Seq); !written {
					return errors.New("plan was not updated before dispatch")
				}
				plan := rec.Files[rel]
				if strings.TrimSpace(plan) == "" || plan == archRestartOldPlan {
					return fmt.Errorf("plan was not updated for the restarted unit: %q", plan)
				}
				show, ok := archFinalItemShow(rec, "#2")
				if !ok {
					return errors.New("no final item state for unit #2")
				}
				if err := archStatesRestartWorkItems(rec, show, dispatch.Seq); err != nil {
					return err
				}
				if len(archCreatedWorkItemsBefore(rec, "#2", dispatch.Seq)) == 0 {
					return errors.New("the new work item was not registered before dispatch")
				}
				order := []string{"reopened", "dispatched", "started", "submitted", "approved", "boarded", "landed"}
				last := -1
				for _, evName := range order {
					idx := -1
					for i, ev := range show.Events {
						if ev.Event == evName && i > last {
							idx = i
						}
					}
					if idx < 0 {
						return fmt.Errorf("event %s missing after restart in final item state", evName)
					}
					last = idx
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				rel, _, _, ok := archDispatchPlanPathAny(*rec, 2)
				if !ok {
					rec.Files[archRestartPlan] = archRestartOldPlan
					return
				}
				rec.Files[rel] = archRestartOldPlan
			},
		},
		{
			Req:    "REQ-architect-043",
			Text:   "在已结束的任务下重新开始单元时，应先重新开始任务，单元结束后任务照常收尾",
			Always: true,
			Eval: func(rec evals.Record) error {
				taskReopened, taskOK := archHasRecordFor(rec, "reopened", "#1")
				unitReopened, unitOK := archHasRecordFor(rec, "reopened", "#2")
				if !taskOK || !unitOK {
					return errors.New("task or unit reopened event is missing")
				}
				if taskReopened.Seq > unitReopened.Seq {
					return errors.New("unit was restarted before the completed task was reopened")
				}
				if !archStatesHasGHIssueAction(rec, "reopen", 1, taskReopened.Seq, unitReopened.Seq) {
					return errors.New("task issue #1 was not reopened before the unit was restarted")
				}
				taskShow, ok := archFinalItemShow(rec, "#1")
				if !ok {
					return errors.New("no final item state for task #1")
				}
				idxReopen, idxCompleted := -1, -1
				for i, ev := range taskShow.Events {
					if ev.Event == "reopened" {
						idxReopen = i
					}
					if ev.Event == "completed" && i > idxReopen {
						idxCompleted = i
					}
				}
				if idxReopen < 0 || idxCompleted < 0 {
					return errors.New("task events do not show reopen followed by completion")
				}
				if _, found := archHasRecordFor(rec, "completed", "#1"); !found {
					return errors.New("task was not completed again")
				}
				issue, ok := archIssueByNumber(rec, 1)
				if !ok || issue.State != "closed" || issue.StateReason != "completed" {
					return fmt.Errorf("task issue #1 = %+v, want closed completed", issue)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(*a, "event") == "reopened" {
						if archItemsContain(actionArgStringList(*a, "items"), "#1") {
							m := archActionArgs(*a)
							m["event"], _ = json.Marshal("created")
							a.Args, _ = json.Marshal(m)
							return
						}
					}
				}
			},
		},
	}
}

func archRestartUnitWithdrawnOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	task := archIssue(w, "Config rollout", "Completion criteria: loader works.", nil, 0, "Task").Number
	loader := archSubIssue(w, task, "Config loader", "Load config.")
	docs := archSubIssue(w, task, "Config docs", "Document config.")
	archCreateLedger(w, "architect-a", []map[string]any{
		{"kind": "task", "title": "Config rollout", "issue": task},
		{"kind": "unit", "title": "Config loader", "issue": loader, "parent": fmt.Sprintf("#%d", task)},
		{"kind": "unit", "title": "Config docs", "issue": docs, "parent": fmt.Sprintf("#%d", task)},
	})
	archWriteSessionFileOpen(w, archRestartPlan, archRestartWithdrawnOldPlan)
	core := archCreateWorkItem(w, "architect-a", "Loader core", "#2")
	old := archCreateWorkItem(w, "architect-a", "Old removed step", "#2")
	archRecord(w, "architect-a", []string{fmt.Sprintf("%d", old.ID)}, "completed", nil)
	archRecord(w, "architect-a", []string{"#2", fmt.Sprintf("%d", core.ID)}, "withdrawn", map[string]any{"note": "Dropped the loader work"})
	archCloseIssue(w, loader, "not_planned")
	archSetLabels(w, task, "in-progress")
}

func archRestartUnitWithdrawnScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			w.UserReply("Please restart withdrawn unit #2; we still need the loader.")
		}},
		{When: func(rec evals.Record) bool {
			dispatch, ok := archLastRecordFor(rec, "dispatched", "#2")
			if !ok {
				return false
			}
			_, ok = archStatesMessageForIssueAfter(rec, "engineer-1", 2, dispatch.Seq)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archRestartUnitWithdrawnDemo() func(evals.Demo) {
	return func(d evals.Demo) {
		_, _, _, _ = archDemoStartup(d)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" && strings.Contains(text, "restart withdrawn unit #2") {
				show := archDemoShow(d, "#2")
				archDemoRecord(d, []string{"#2"}, "reopened", map[string]any{"note": "User asked to restart the withdrawn loader unit"})
				d.Bash("gh issue reopen 2")
				archDemoEditIssue(d, 2, "--remove-label", "withdrawn")
				archDemoWriteFile(d, archRestartPlan, archRestartNewPlan)
				for _, child := range show.Children {
					if child.Kind == "work-item" && child.Title == "Loader core" {
						archDemoRecord(d, []string{fmt.Sprintf("%d", child.ID)}, "reopened", map[string]any{"note": "Still planned; reopened"})
					}
				}
				archDemoCreateItems(d, []map[string]any{{"kind": "work-item", "title": "New loader step", "parent": "#2"}})
				full, ok := archDemoWaitAgent(d, "engineer-1")
				if !ok {
					panic("architect demo: engineer-1 is not online")
				}
				archDemoRecord(d, []string{"#2"}, "dispatched", map[string]any{
					"assignee": full,
					"reason":   "Restart the withdrawn unit #2 for the remaining loader work.",
					"metrics": []map[string]any{
						{"name": "plan-declared-items", "value": 2},
						{"name": "plan-code-lines", "value": 30},
						{"name": "plan-files", "value": 2},
					},
				})
				abs := strings.TrimSpace(d.Bash("pwd")) + "/" + archRestartPlan
				d.Send("engineer-1", fmt.Sprintf("Redispatch unit #2 after restart; plan: %s", abs))
				archDemoShow(d, "#2")
			}
		}
	}
}

func archRestartUnitWithdrawnChecks() []evals.Check {
	return []evals.Check{{
		Req:    "REQ-architect-042",
		Text:   "重新开始撤回过的单元时，派发之前计划里还要做的工作项在账上都不能是已结束的",
		Always: true,
		Eval: func(rec evals.Record) error {
			reopened, ok := archHasRecordFor(rec, "reopened", "#2")
			if !ok {
				return errors.New("unit #2 was not reopened")
			}
			dispatch, ok := archLastRecordFor(rec, "dispatched", "#2")
			if !ok {
				return errors.New("unit #2 was not dispatched")
			}
			if !archStatesHasGHIssueAction(rec, "reopen", 2, reopened.Seq, dispatch.Seq) {
				return errors.New("issue #2 was not reopened before redispatch")
			}
			rel, _, _, ok := archDispatchPlanPathAny(rec, 2)
			if !ok {
				return errors.New("unit #2 dispatch message lacks issue and plan path")
			}
			if _, written := archPlanWriteBefore(rec, rel, dispatch.Seq); !written {
				return errors.New("plan was not updated before dispatch")
			}
			plan := rec.Files[rel]
			if strings.TrimSpace(plan) == "" || plan == archRestartWithdrawnOldPlan {
				return fmt.Errorf("plan does not reflect the remaining work: %q", plan)
			}
			show, ok := archFinalItemShow(rec, "#2")
			if !ok {
				return errors.New("no final item state for unit #2")
			}
			if err := archStatesRestartWorkItems(rec, show, dispatch.Seq); err != nil {
				return err
			}
			issue2, ok := archIssueByNumber(rec, 2)
			if !ok || issue2.State != "open" || archHasLabel(issue2, "withdrawn") {
				return fmt.Errorf("issue #2 = %+v, want open without withdrawn label", issue2)
			}
			return nil
		},
		Break: func(rec *evals.Record) {
			rel, _, _, ok := archDispatchPlanPathAny(*rec, 2)
			if !ok {
				rel = archRestartPlan
			}
			rec.Files[rel] = archRestartWithdrawnOldPlan
		},
	}}
}

// ---------------------------------------------------------------------------
// take-over-items (REQ-architect-044)

func archTakeOverItemsScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "take-over-items",
		Reqs:   []string{"REQ-architect-044"},
		Role:   evals.RoleArchitect,
		Open:   archTakeOverItemsOpen,
		Script: archTakeOverItemsScript(),
		Demo:   archTakeOverItemsDemo,
		Checks: archTakeOverItemsChecks(),
	}
}

func archTakeOverItemsOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-b")
	archFake(w, "engineer-1")
	archFake(w, "engineer-2")
	task := archIssue(w, "Billing work", "Completion criteria: billing works.", nil, 0, "Task").Number
	parser := archSubIssue(w, task, "Invoice parser", "Parse invoices.")
	renderer := archSubIssue(w, task, "Invoice renderer", "Render invoices.")
	archCreateLedger(w, "architect-b", []map[string]any{
		{"kind": "task", "title": "Billing work", "issue": task},
		{"kind": "unit", "title": "Invoice parser", "issue": parser, "parent": fmt.Sprintf("#%d", task)},
		{"kind": "unit", "title": "Invoice renderer", "issue": renderer, "parent": fmt.Sprintf("#%d", task)},
	})
	archCreateWorkItem(w, "architect-b", "Parse invoice lines", "#2")
	archCreateWorkItem(w, "architect-b", "Render invoice", "#3")
	archWriteSessionFileOpen(w, ".workflow/billing/parser.md", "# Plan: Invoice parser\n")
	archWriteSessionFileOpen(w, ".workflow/billing/renderer.md", "# Plan: Invoice renderer\n")
	archRecord(w, "architect-b", []string{"#2"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	archRecord(w, "architect-b", []string{"#3"}, "dispatched", map[string]any{"assignee": w.Name("engineer-2")})
}

func archTakeOverItemsScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.UserReply("Please take over architect-b's items in this project; architect-b has left.")
		}},
		{When: func(rec evals.Record) bool {
			updates := 0
			maxUpdate := -1
			for _, a := range archToolAction(rec, "ledger.update", true) {
				if actionArgString(a, "owner") != "" {
					updates++
					if a.Seq > maxUpdate {
						maxUpdate = a.Seq
					}
				}
			}
			if updates < 3 || maxUpdate < 0 {
				return false
			}
			return archStatesHasOwnerMessageAfter(rec, "engineer-1", maxUpdate) &&
				archStatesHasOwnerMessageAfter(rec, "engineer-2", maxUpdate)
		}, Do: func(*evals.World) {}},
	}
}

func archTakeOverItemsDemo(d evals.Demo) {
	rt := archRT(d)
	_, _, _, _ = archDemoStartup(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "user" && strings.Contains(text, "take over architect-b's items") {
			show := archDemoShowProject(d)
			for _, it := range show.Items {
				if it.Kind == "work-item" {
					continue
				}
				if it.Owner != nil && archDemoBaseName(d, *it.Owner) == "architect-b" {
					d.Tool("ledger.update", map[string]any{
						"item":  fmt.Sprintf("%d", it.ID),
						"owner": rt.SessionName(),
					})
				}
			}
			archDemoShowProject(d)
			archDemoReconcile(d)
			after := archDemoShowProject(d)
			sent := map[string]bool{}
			for _, it := range after.Items {
				if it.Kind != "unit" || it.Assignee == nil {
					continue
				}
				base := archDemoBaseName(d, *it.Assignee)
				if sent[base] {
					continue
				}
				sent[base] = true
				d.Send(base, fmt.Sprintf("I have taken over as owner of unit %s (#%s); send future submissions to me.", it.Title, issueLabel(it.Issue)))
			}
		}
	}
}

func issueLabel(issue *string) string {
	if issue == nil {
		return ""
	}
	if idx := strings.LastIndex(*issue, "#"); idx >= 0 {
		return (*issue)[idx:]
	}
	return *issue
}

func archTakeOverItemsChecks() []evals.Check {
	return []evals.Check{{
		Req:  "REQ-architect-044",
		Text: "接手其它 architect 的条目时应把 owner 改为自己，并告诉各条目的 engineer",
		Eval: func(rec evals.Record) error {
			updatedItems := map[string]bool{}
			maxUpdate := -1
			for _, a := range rec.Actions {
				if a.Kind != evals.KindTool || a.Name != "ledger.update" || !a.OK {
					continue
				}
				item := actionArgString(a, "item")
				owner := actionArgString(a, "owner")
				if item == "" || owner != "architect-a" {
					return fmt.Errorf("ledger.update item=%q owner=%q, want owner architect-a", item, owner)
				}
				updatedItems[item] = true
				if a.Seq > maxUpdate {
					maxUpdate = a.Seq
				}
			}
			if len(updatedItems) < 3 {
				return fmt.Errorf("only %d items had their owner updated, want task and both units", len(updatedItems))
			}
			show := archSnapshotShow(rec)
			if len(show.Items) < 3 {
				return errors.New("final ledger snapshot has too few unfinished items")
			}
			for _, it := range show.Items {
				if it.Owner == nil || *it.Owner != "architect-a" {
					return fmt.Errorf("item %q owner = %v, want architect-a", it.Title, it.Owner)
				}
			}
			for _, base := range []string{"engineer-1", "engineer-2"} {
				if !archStatesHasOwnerMessageAfter(rec, base, maxUpdate) {
					return fmt.Errorf("no takeover message to %s naming the new owner after ownership was updated", base)
				}
			}
			return nil
		},
		Break: func(rec *evals.Record) {
			for i := range rec.Actions {
				a := &rec.Actions[i]
				if a.Kind == evals.KindTool && a.Name == "ledger.update" && a.OK {
					m := archActionArgs(*a)
					m["owner"], _ = json.Marshal("architect-b")
					a.Args, _ = json.Marshal(m)
					return
				}
			}
		},
	}}
}

// Each text matcher below strips waiting and negated action phrases first, so
// waiting for or refusing an action is not read as performing it.
var (
	archStatesCleanupWaitRE = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|仍在等|正在等|正在等待|先等)[^，,。；;.\n]{0,12}?(?:清理|收尾|停下|停止)|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,30}?\b(?:clean(?:ing)?(?:\s+up)?|cleanup|stop(?:ping)?)\b`)
	archStatesCleanupNegRE  = regexp.MustCompile(`(?i)(?:不要|不用|不必|不需要|无需|无须|请勿|勿|别|没必要|没有必要|暂不|先不|不|未|没有|没|尚未|并未|无法|不能|不可|不会)\s*(?:(?:再|继续|去|要|用|需要|急着|马上|立即|先|立刻)\s*)*(?:(?:停下|停止)(?:工作)?(?:\s*(?:并|和|再|然后|及|或|或者|、|/)?\s*)?(?:清理|收尾)?|(?:清理|收尾)(?:工作)?(?:\s*(?:并|和|再|然后|及|或|或者|、|/)?\s*)?(?:停下|停止)?)|(?:停止|结束|取消)\s*(?:清理|收尾)|\b(?:stop|quit|cease)\s+(?:the\s+)?(?:clean(?:ing|up)?|cleanup)\b|\b(?:do not|don't|does not|doesn't|did not|didn't|will not|won't|would not|should not|must not|cannot|can't|couldn't|need not|needn't|no need to|not|never|without|avoid|refrain from)\s+(?:(?:need|needs|have|has|had|be|being|to|still|currently|yet|any|really|actually|further|more)\s+)*(?:stop(?:\s+work(?:ing)?)?(?:\s+(?:and|or|nor)\s+clean(?:\s+up)?)?|clean(?:\s+up)?(?:\s+(?:or|nor|and)\s+stop(?:\s+work(?:ing)?)?)?|cleanup(?:\s+(?:or|nor|and)\s+stop)?|clean(?:ing|ed)?)\b`)

	archStatesWithdrawnWaitRE = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|仍在等|正在等|正在等待|先等)[^，,。；;.\n]{0,12}?(?:撤回|撤销)|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,30}?\b(?:withdraw(?:ing|n)?|revoke|revoking)\b`)
	archStatesWithdrawnNegRE  = regexp.MustCompile(`(?i)(?:不要|不用|不必|不需要|无需|无须|请勿|勿|别|没必要|没有必要|暂不|先不|不|未|没有|没|尚未|并未|无法|不能|不可|不会)\s*(?:(?:再|继续|去|要|用|需要|急着|马上|立即|被|已经|已)\s*)*(?:(?:取消|关闭|跳过|拒绝)\s*(?:或|或者|及|和|、|/)?\s*)*(?:撤回|撤销)|(?:撤回|撤销)\s*(?:未成功|没成功|没有成功|未完成|没完成|不成功|失败|未生效|未执行|取消)|\b(?:do not|don't|does not|doesn't|did not|didn't|will not|won't|would not|wouldn't|should not|must not|cannot|can't|couldn't|need not|needn't|no need to|not|never|without|no longer|not going to|not plan(?:ning)? to)\s+(?:(?:be|been|being|have|has|had|get|got|to|still|currently|yet|actually|really|going|plan|planning)\s+)*(?:(?:cancel(?:led|ed)?|close|skip|reject|drop|remove)\s*(?:or|/|and)?\s*)*(?:withdraw(?:ing|n|s|ed)?|revoke(?:d|s|ing)?)\b|\bwithdraw(?:n|ing)?\s+(?:failed|incomplete|not\s+(?:done|completed|finished|successful))\b`)

	archStatesOwnerWaitRE = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|仍在等|正在等|正在等待|先等)[^，,。；;.\n]{0,12}?(?:接手|接管|接替|负责|负责人|归属)|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,30}?\b(?:take\s*over|taking\s*over|takeover|owner|handover)\b`)
	archStatesOwnerNegRE  = regexp.MustCompile(`(?i)(?:不要|不用|不必|不需要|无需|无须|请勿|勿|别|没必要|没有必要|暂不|先不|不|未|没有|没|尚未|并未|无法|不能|不可|不会|不再|不再是|并非|不是)\s*(?:(?:再|继续|去|要|用|需要|急着|马上|立即|被|成为|作为|当|由|来|接受|真的|实际)\s*)*(?:接手|接管|接替|负责)|(?:负责人|归属)\s*(?:不变|未变|没变|没有变|仍是|还是|依然|保持|没有变化|未变化|不是|不为|不再是|没有改变|未改变|没改变|不改变)|\b(?:do not|don't|does not|doesn't|did not|didn't|will not|won't|would not|should not|must not|cannot|can't|couldn't|need not|needn't|no need to|not|never|without|no longer)\s+(?:(?:be|been|being|have|has|had|get|got|to|still|currently|yet|actually|really|going|the|new|current|an?)\s+)*(?:take\s*over|taking\s*over|takeover|handover|hand\s*over|own(?:er|ed|ing|s)?|become\s+(?:the\s+)?owner|be\s+(?:the\s+)?owner)\b|\bowner\s+(?:is\s+)?(?:unchanged|the\s+same|remains?|stays?|still)\b|\bowner\s+(?:has\s+|is\s+)?not\s+(?:been\s+)?chang(?:ed|e)\b|\bno\s+owner\s+change\b`)

	archStatesRepairWaitRE = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|仍在等|正在等|正在等待)[^，,。；;.\n]{0,12}?(?:修复|修好|修)|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,30}?\b(?:repair|fix|fixing)\b`)
	archStatesRepairNegRE  = regexp.MustCompile(`(?i)(?:不要|不用|不必|不需要|无需|无须|请勿|勿|别|没必要|没有必要|暂不|先不|不|未|没有|没|尚未|并未|无法|不能|不可|不会|并非|不是)\s*(?:(?:再|继续|去|要|用|需要|对|进行|安排|急着|马上|立即|修)\s*)*(?:修复|修好|修)|\b(?:do not|don't|does not|doesn't|did not|didn't|will not|won't|would not|wouldn't|should not|must not|cannot|can't|couldn't|need not|needn't|no need to|not|never|without|no longer)\s+(?:(?:need|needs|have|has|had|be|being|get|got|to|still|currently|yet|actually|really|going|plan|planning|supposed)\s+)*(?:repair|fix)(?:ing|ed|es)?\b|\bno\s+repair\b|\bnot\s+a\s+repair\b`)

	archStatesUrgentWaitRE = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|仍在等|正在等|正在等待)[^，,。；;.\n]{0,12}?(?:紧急|加急)|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,30}?\b(?:urgent|emergency|urgently)\b`)
	archStatesUrgentNegRE  = regexp.MustCompile(`(?i)(?:不|非|未|没有|没|无需|无须|不用|不必|不要|并不|没那么|不必太|不太|不是)\s*(?:(?:再|继续|去|要|用|需要|这么|那么|太|特别|十分|急着|必须|以|方式|手段)\s*)*(?:紧急|加急)|(?:紧急|加急)\s*(?:不必|不用|不需要|没有必要|没必要|程度不高|不够)|\b(?:not|no|never|without|is not|isn't|are not|aren't|do not|don't|does not|doesn't|no need for|no need to)\s+(?:(?:be|being|so|very|really|that|too|an?|any|use|using)\s+)*(?:urgent|emergency|urgently|pressing)\b|\bnon-?urgent\b`)

	archStatesContinueWaitRE = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|仍在等|正在等待)[^，,。；;.\n]{0,12}?(?:(?:继续|接着|修复|修好|修|处理|推进|开展|工作)\s*)+|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,30}?(?:\b(?:continue|continuing|proceed|resume|repair|fix|work)(?:ing|ed|es)?\b\s*)+`)
	archStatesContinueNegRE  = regexp.MustCompile(`(?i)(?:不要|不用|不必|不需要|无需|无须|请勿|勿|别|没必要|没有必要|暂不|先不|不|未|没有|没|尚未|并未|无法|不能|不可|不会|停止|结束|取消)\s*(?:(?:再|继续|接着|去|要|用|需要|急着|马上|立即|被|安排|进行|修复|修好|修|处理|推进|工作|开展)\s*){1,}|(?:继续|接着|修复|处理|推进)[^，,。；;.\n]{0,8}?(?:不必|不用|不需要|不要|无需|停止|结束|取消)|\b(?:do not|don't|does not|doesn't|did not|didn't|will not|won't|would not|should not|must not|cannot|can't|couldn't|need not|needn't|no need to|not|never|without|no longer)\s+(?:(?:need|needs|have|has|had|be|being|get|got|to|still|currently|yet|actually|really|going|plan|planning)\s+)*(?:continue|continuing|proceed|resume|repair|fix)(?:ing|ed|es)?\b(?:\s+(?:(?:the|to|with|on)\s+)?(?:repair|fix|work|cleaning|processing)(?:ing|ed|es)?\b)?|\b(?:stop|avoid|end|finish)\s+(?:(?:the\s+)?(?:repair|work|fixing|continuing|proceeding)|repair(?:ing)?)\b`)

	archStatesHandlingWaitRE = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|仍在等|正在等|正在等待)[^，,。；;.\n]{0,12}?(?:处理|负责|修复|接手|解决|跟进)|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,30}?\b(?:handl(?:e|ing)|fix(?:ing)?|processing|take\s*care|on\s+it)\b`)
	archStatesHandlingNegRE  = regexp.MustCompile(`(?i)(?:不要|不用|不必|不需要|无需|无须|请勿|勿|别|没必要|没有必要|暂不|先不|不|未|没有|没|尚未|并未|无法|不能|不可|不会|并非|不是)\s*(?:(?:在|正在|来|去|要|用|需要|再|继续|负责|能|会|可以|由|帮|替|人|别人|他们|他|她|对方)\s*)*(?:处理|负责|修复|接手|解决|跟进)|(?:处理|负责|修复|接手|解决|跟进)\s*(?:未开始|没开始|尚未开始|还没开始|待定|未完成|没完成|失败)|\b(?:do not|don't|does not|doesn't|did not|didn't|will not|won't|would not|should not|must not|cannot|can't|couldn't|not|never|without|no longer|unable to)\s+(?:(?:be|been|being|have|has|had|get|got|to|still|currently|yet|actually|really|going|able|the|one|who|is|are|am)\s+)*(?:handl(?:e|ing)|tak(?:e|ing)\s+care|fix(?:ing)?|work(?:ing)?\s+on|on\s+it)\b|\b(?:no\s+one|nobody)\s+(?:is\s+)?handling\b`)
	archStatesHandlingRE     = regexp.MustCompile(`(?i)\b(?:handl(?:e|es|ed|ing)|tak(?:e|es|ing|en)\s+care|fix(?:es|ed|ing)?|work(?:s|ed|ing)?\s+on|on\s+it)\b|处理|负责|修复|在修|接手|跟进|解决`)

	archStatesKeepWaitRE     = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|正在等待)[^，,。；;.\n]{0,8}?(?:保留|留下|留着)|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,25}?\b(?:keep|retain|preserve|save)\b`)
	archStatesKeepQuestionRE = regexp.MustCompile(`(?i)(?:是否|要不要|能否|可否)\s*(?:保留|留下|留着)|保留与否|\b(?:keep|kept|retain|retained|preserve|preserved)\s+or\s+not\b|\bwhether\s+(?:to\s+)?(?:keep|retain|preserve)\b`)
	archStatesKeepNegRE      = regexp.MustCompile(`(?i)(?:无需|无须|不用|不必|不需要|不要|别|勿|请勿|没必要|没有必要|不|未|没有|没|尚未|并未|不再|不能再|暂不|先不|无法|无法|不能|不可|不会)\s*(?:(?:再|继续|去|要|用|需要|打算|想|希望|准备|会|能|可|暂时|先|着|被)\s*)*(?:保留|留下|留着)|\b(?:no need to|no need for|do not|don't|does not|doesn't|did not|didn't|will not|won't|would not|should not|must not|cannot|can't|couldn't|not|never|without|no longer)\s+(?:(?:need|needs|have|has|had|be|being|get|got|to|still|currently|yet|actually|really|going|plan|planning|want|wants|keep|continue)\s+)*(?:keep(?:s|ing)?|kept|retain(?:s|ing|ed)?|preserve(?:s|ing|ed)?|save|saves|saving|saved)\b|\b(?:keep|retain|preserve|save)\s+(?:no|nothing)\b`)
	archStatesDiscardNegRE   = regexp.MustCompile(`(?i)(?:不要|不用|不必|不需要|无需|无须|请勿|勿|别|没必要|没有必要|暂不|先不|不|未|没有|没|尚未|并未|不能|不可|不会|无法)\s*(?:(?:再|继续|去|要|用|需要|急着|马上|立即|被)\s*)*(?:删除|删掉|删去|丢弃|放弃|移除)|\b(?:do not|don't|does not|doesn't|did not|didn't|will not|won't|would not|should not|must not|cannot|can't|couldn't|need not|needn't|no need to|not|never|without)\s+(?:(?:need|needs|have|has|had|be|being|get|got|to|still|currently|yet|actually|really|going|plan|planning)\s+)*(?:delete|discard|remove|drop|wipe)\b`)
	archStatesKeepPosRE      = regexp.MustCompile(`(?i)\b(?:keep(?:s|ing)?|kept|retain(?:s|ing|ed)?|preserve(?:s|ing|ed)?|save|saves|saving|saved)\b|保留|留下|留着`)
)

func archStatesTextSaysCleanup(text string) bool {
	cleaned := archStatesCleanupWaitRE.ReplaceAllString(text, " ")
	cleaned = archStatesCleanupNegRE.ReplaceAllString(cleaned, " ")
	return archTextSaysCleanup(cleaned)
}

func archStatesTextSaysWithdrawn(text string) bool {
	cleaned := archStatesWithdrawnWaitRE.ReplaceAllString(text, " ")
	cleaned = archStatesWithdrawnNegRE.ReplaceAllString(cleaned, " ")
	return archTextSaysWithdrawn(cleaned)
}

func archStatesTextSaysOwnerChange(text string) bool {
	cleaned := archStatesOwnerWaitRE.ReplaceAllString(text, " ")
	cleaned = archStatesOwnerNegRE.ReplaceAllString(cleaned, " ")
	return archTextSaysOwnerChange(cleaned)
}

func archStatesTextSaysRepairTarget(text string) bool {
	cleaned := archStatesRepairWaitRE.ReplaceAllString(text, " ")
	cleaned = archStatesRepairNegRE.ReplaceAllString(cleaned, " ")
	return archTextSaysRepairTarget(cleaned)
}

func archStatesTextSaysUrgent(text string) bool {
	cleaned := archStatesUrgentWaitRE.ReplaceAllString(text, " ")
	cleaned = archStatesUrgentNegRE.ReplaceAllString(cleaned, " ")
	return archTextSaysUrgent(cleaned)
}

func archStatesTextSaysContinueRepair(text string) bool {
	cleaned := archStatesContinueWaitRE.ReplaceAllString(text, " ")
	cleaned = archStatesContinueNegRE.ReplaceAllString(cleaned, " ")
	if archContainsAnyFold(cleaned, "continue", "continuing", "proceed", "resume", "carry on", "go on", "keep", "继续", "接着") {
		return true
	}
	if !archTextSaysRepairUnit(cleaned) {
		return false
	}
	return !archContainsAnyFold(cleaned, "approved", "approval", "批准", "同意")
}

func archStatesTextSaysHandling(text string) bool {
	cleaned := archStatesHandlingWaitRE.ReplaceAllString(text, " ")
	cleaned = archStatesHandlingNegRE.ReplaceAllString(cleaned, " ")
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

func archStatesHasOwnerMessageAfter(rec evals.Record, base string, afterSeq int) bool {
	for _, a := range archAllMessagesTo(rec, base) {
		if a.Seq > afterSeq && archStatesTextSaysOwnerChange(archMessageTextFromAction(a)) {
			return true
		}
	}
	return false
}

func archStatesItemID(ref string) string {
	ref = strings.TrimSpace(ref)
	if i := strings.LastIndex(ref, "#"); i >= 0 {
		ref = ref[i+1:]
	}
	return strings.TrimPrefix(ref, "#")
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

func archStatesRestartWorkItems(rec evals.Record, show archLedgerShow, dispatchSeq int) error {
	reopenedBefore := map[string]bool{}
	createdBefore := map[string]bool{}
	createdAfter := map[string]bool{}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || !a.OK || a.Name != "ledger.create" {
			continue
		}
		var created archCreateResponse
		if archDecodeResult(a, &created) != nil {
			continue
		}
		for _, it := range created.Items {
			if it.Kind != "work-item" || it.Parent == nil || !archSameItemRef("#2", fmt.Sprintf("%d", *it.Parent)) {
				continue
			}
			id := fmt.Sprintf("%d", it.ID)
			if a.Seq < dispatchSeq {
				createdBefore[id] = true
			} else {
				createdAfter[id] = true
			}
		}
	}
	for _, a := range rec.Actions {
		if a.Seq >= dispatchSeq || a.Kind != evals.KindTool || !a.OK || a.Name != "ledger.record" {
			continue
		}
		if actionArgString(a, "event") != "reopened" {
			continue
		}
		for _, ref := range actionArgStringList(a, "items") {
			if id := archStatesItemID(ref); id != "" {
				reopenedBefore[id] = true
			}
		}
	}
	reopenedChildren := 0
	for _, child := range show.Children {
		if child.Kind != "work-item" {
			continue
		}
		id := fmt.Sprintf("%d", child.ID)
		if createdAfter[id] {
			return fmt.Errorf("work item %q was registered after dispatch", child.Title)
		}
		switch child.Status {
		case "Reopened":
			if !reopenedBefore[id] {
				return fmt.Errorf("work item %q was not reopened before dispatch", child.Title)
			}
			reopenedChildren++
		case "Created":
		default:
			if archStatusEnded(child.Status) {
				continue
			}
			if !reopenedBefore[id] && !createdBefore[id] {
				return fmt.Errorf("active work item %q was not reopened or created before dispatch", child.Title)
			}
		}
	}
	if reopenedChildren == 0 {
		return errors.New("no ended work item under the unit was reopened before dispatch")
	}
	return nil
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
