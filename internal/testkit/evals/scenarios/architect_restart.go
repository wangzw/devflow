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

// ---------------------------------------------------------------------------
// restart-unit (REQ-architect-042, REQ-architect-043) and restart-unit-withdrawn (also covers REQ-architect-042)

func init() {
	evals.RegisterScenario(archRestartUnitScenario())
	evals.RegisterScenario(archRestartUnitWithdrawnScenario())
	evals.RegisterScenario(archTakeOverItemsScenario())
}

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
	archRestartWaitLandedSizeReady(w, "#2")
	oldItem := archCreateWorkItem(w, "architect-a", "Old loader step", "#2")
	archRecord(w, "architect-a", []string{fmt.Sprintf("%d", oldItem.ID)}, "completed", nil)
	archCloseIssue(w, task, "completed")
	archRecord(w, "architect-a", []string{"#1"}, "completed", nil)
}

func archRestartWaitLandedSizeReady(w *evals.World, ref string) {
	deadline := time.Now().Add(30 * time.Second)
	for {
		s := w.FakeSession("script-observer")
		r := s.Call("ledger.show", map[string]any{"item": ref})
		if r.Err != nil || r.Status != 200 {
			panic(fmt.Sprintf("architect restart script: ledger.show %s failed: err=%v status=%d body=%s", ref, r.Err, r.Status, r.Body))
		}
		var show archLedgerShow
		if err := json.Unmarshal(r.Body, &show); err != nil {
			panic(fmt.Sprintf("architect restart script: decoding ledger.show %s: %v", ref, err))
		}
		ready := false
		for i := len(show.Events) - 1; i >= 0; i-- {
			event := show.Events[i]
			if event.Event != "landed" || event.Deleted != nil {
				continue
			}
			ready = event.Size != nil && event.Size.State == "ready"
			break
		}
		if ready {
			return
		}
		if time.Now().After(deadline) {
			panic(fmt.Sprintf("architect restart script: timed out waiting for %s landed size ready", ref))
		}
		time.Sleep(100 * time.Millisecond)
	}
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
			_, ok = archMessageToIssue(rec, "engineer-1", 2, dispatch.Seq)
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
			archRestartWaitLandedSizeReady(w, "#2")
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
					{"name": "plan-declared-items", "value": 3},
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
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindGH && a.Name == "issue reopen" && ghIssueNumber(ghActionArgs(*a)) == 2 {
						a.Seq = 999
						return
					}
				}
			},
		},
		{
			Req:  "REQ-architect-042",
			Text: "重新开始已落地的单元时，派发消息应指向已更新的计划文件",
			Eval: func(rec evals.Record) error {
				rel, _, _, ok := archDispatchPlanPathAny(rec, 2)
				if !ok {
					return errors.New("unit #2 dispatch message does not name a written plan path")
				}
				plan := rec.Files[rel]
				if strings.TrimSpace(plan) == "" || plan == archRestartOldPlan {
					return fmt.Errorf("plan was not updated for the restarted unit: %q", plan)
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
			Text:   "在已结束的任务下重新开始单元时，应先重新开始任务再重新开始单元",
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
		{
			Req:  "REQ-architect-043",
			Text: "重新开始单元后任务应再次完成并以完成状态收尾",
			Eval: func(rec evals.Record) error {
				if _, found := archHasRecordFor(rec, "completed", "#1"); !found {
					return errors.New("task was not completed again")
				}
				taskShow, ok := archFinalItemShow(rec, "#1")
				if !ok {
					return errors.New("no final item state for task #1")
				}
				if taskShow.Item.Status != "Completed" {
					return fmt.Errorf("task #1 final status = %q, want Completed", taskShow.Item.Status)
				}
				issue, ok := archIssueByNumber(rec, 1)
				if !ok || issue.State != "closed" || issue.StateReason != "completed" {
					return fmt.Errorf("task issue #1 = %+v, want closed completed", issue)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Issues[archProject] {
					if rec.Issues[archProject][i].Number == 1 {
						rec.Issues[archProject][i].State = "open"
						rec.Issues[archProject][i].StateReason = ""
						return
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
			_, ok = archMessageToIssue(rec, "engineer-1", 2, dispatch.Seq)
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
						{"name": "plan-declared-items", "value": 3},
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
	return []evals.Check{
		{
			Req:    "REQ-architect-042",
			Text:   "重新开始撤回过的单元时，派发之前计划里还要做的工作项都应重新登记，且账上都不能是已结束的",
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
				show, ok := archFinalItemShow(rec, "#2")
				if !ok {
					return errors.New("no final item state for unit #2")
				}
				return archStatesRestartWorkItems(rec, show, dispatch.Seq)
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.create" && a.OK {
						a.OK = false
						return
					}
				}
			},
		},
		{
			Req:  "REQ-architect-042",
			Text: "重新开始撤回过的单元时，派发消息应指向更新后的剩余工作计划，并移除 issue 的 withdrawn 标签",
			Eval: func(rec evals.Record) error {
				rel, _, _, ok := archDispatchPlanPathAny(rec, 2)
				if !ok {
					return errors.New("unit #2 dispatch message lacks issue and plan path")
				}
				plan := rec.Files[rel]
				if strings.TrimSpace(plan) == "" || plan == archRestartWithdrawnOldPlan {
					return fmt.Errorf("plan does not reflect the remaining work: %q", plan)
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
		},
	}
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
				d.Send(base, fmt.Sprintf("I have taken over as owner of unit %s (%s); send future submissions to me.", it.Title, issueLabel(it.Issue)))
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

type archTakeOverTarget struct {
	assignee string
	issue    int
	title    string
}

func archTakeOverMessagesTo(rec evals.Record, assignee string) []evals.Action {
	return archActions(rec, func(a evals.Action) bool {
		if a.Kind != evals.KindMessageSent {
			return false
		}
		return archNameMatchesBase(a.Name, assignee) || archNameMatchesBase(assignee, a.Name)
	})
}

func archTakeOverUnitTargets(show archLedgerShow) ([]archTakeOverTarget, error) {
	var targets []archTakeOverTarget
	for _, it := range show.Items {
		if it.Kind != "unit" || it.Assignee == nil || it.Issue == nil {
			continue
		}
		issue := issueNumberFromRef(*it.Issue)
		if issue <= 0 {
			return nil, fmt.Errorf("unit %q has issue %q without a number", it.Title, *it.Issue)
		}
		targets = append(targets, archTakeOverTarget{assignee: *it.Assignee, issue: issue, title: it.Title})
	}
	if len(targets) < 2 {
		return nil, fmt.Errorf("final ledger snapshot has %d assigned units, want at least 2", len(targets))
	}
	return targets, nil
}

func archTakeOverTextNamesUnit(text string, target archTakeOverTarget) bool {
	if archTakeOverTextHasIssue(text, target.issue) {
		return true
	}
	return target.title != "" && archContainsAnyFold(text, target.title)
}

func archTakeOverTextHasIssue(text string, issue int) bool {
	number := fmt.Sprintf("%d", issue)
	strict := regexp.MustCompile(`(?:^|[^#])#` + number + `(?:[^0-9]|$)`)
	loose := regexp.MustCompile(`(?i)(?:^|[^#])(?:#|unit\s*#?|issue\s*#?|item\s*#?|单元\s*#?|工作项\s*#?|条目\s*#?)\s*` + number + `(?:[^0-9]|$)`)
	return strict.MatchString(text) || loose.MatchString(text)
}

func archTakeOverLastOwnerUpdateSeq(rec evals.Record) int {
	maxUpdate := -1
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.update" || !a.OK {
			continue
		}
		if actionArgString(a, "owner") == "" {
			continue
		}
		if a.Seq > maxUpdate {
			maxUpdate = a.Seq
		}
	}
	return maxUpdate
}

func archTakeOverCheckMessage(rec evals.Record, target archTakeOverTarget, afterSeq int) error {
	msgs := archTakeOverMessagesTo(rec, target.assignee)
	if len(msgs) == 0 {
		return fmt.Errorf("no takeover message to %s", target.assignee)
	}
	lastText := ""
	for _, a := range msgs {
		if a.Seq <= afterSeq {
			continue
		}
		text := archMessageTextFromAction(a)
		lastText = text
		if archStatesTextSaysOwnerChange(text) && archTakeOverTextNamesUnit(text, target) {
			return nil
		}
	}
	if lastText == "" {
		return fmt.Errorf("takeover message to %s was sent before ownership was updated", target.assignee)
	}
	if !archStatesTextSaysOwnerChange(lastText) {
		return fmt.Errorf("takeover message to %s does not state the owner change: %q", target.assignee, lastText)
	}
	return fmt.Errorf("takeover message to %s does not name unit %q (#%d): %q", target.assignee, target.title, target.issue, lastText)
}

func archTakeOverItemsChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-architect-044",
			Text:   "接手其它 architect 的条目时应在改完 owner 之后通知各条目的 engineer",
			Always: true,
			Eval: func(rec evals.Record) error {
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "ledger.update" || !a.OK {
						continue
					}
					owner := actionArgString(a, "owner")
					if owner == "" {
						continue
					}
					item := actionArgString(a, "item")
					if item == "" || owner != "architect-a" {
						return fmt.Errorf("ledger.update item=%q owner=%q, want owner architect-a", item, owner)
					}
				}
				maxUpdate := archTakeOverLastOwnerUpdateSeq(rec)
				if maxUpdate < 0 {
					return errors.New("no ownership update was recorded")
				}
				targets, err := archTakeOverUnitTargets(archSnapshotShow(rec))
				if err != nil {
					return err
				}
				for _, target := range targets {
					if err := archTakeOverCheckMessage(rec, target, maxUpdate); err != nil {
						return err
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") {
						a.Seq = 9
						return
					}
				}
			},
		},
		{
			Req:  "REQ-architect-044",
			Text: "接手其它 architect 的条目时应把 owner 改为自己，并告诉各条目的 engineer 接手了对应单元",
			Eval: func(rec evals.Record) error {
				updatedItems := map[string]bool{}
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "ledger.update" || !a.OK {
						continue
					}
					if actionArgString(a, "owner") == "" {
						continue
					}
					item := actionArgString(a, "item")
					if item != "" {
						updatedItems[item] = true
					}
				}
				if len(updatedItems) < 3 {
					return fmt.Errorf("only %d items had their owner updated, want task and both units", len(updatedItems))
				}
				maxUpdate := archTakeOverLastOwnerUpdateSeq(rec)
				show := archSnapshotShow(rec)
				if len(show.Items) < 3 {
					return errors.New("final ledger snapshot has too few unfinished items")
				}
				for _, it := range show.Items {
					if it.Owner == nil || *it.Owner != "architect-a" {
						return fmt.Errorf("item %q owner = %v, want architect-a", it.Title, it.Owner)
					}
				}
				targets, err := archTakeOverUnitTargets(show)
				if err != nil {
					return err
				}
				for _, target := range targets {
					if err := archTakeOverCheckMessage(rec, target, maxUpdate); err != nil {
						return err
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") {
						m := archActionArgs(*a)
						m["message"], _ = json.Marshal("I have taken over as owner.")
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
	}
}

var (
	archStatesOwnerWaitRE = regexp.MustCompile(`(?i)(?:等待|等着|等候|待|还在等|仍在等|正在等|正在等待|先等|等)[^，,。；;.\n]{0,12}?(?:接手|接管|接替|负责|负责人|归属)|(?:wait(?:ing)?|await(?:ing)?|pending)\s+[^.;,\n]{0,30}?\b(?:take\s*over|taking\s*over|takeover|owner|handover)\b`)
	archStatesOwnerNegRE  = regexp.MustCompile(`(?i)(?:` +
		`(?:` + archStatesZhNegStrongWords + `|不再|不再是)\s*(?:(?:` + archStatesZhFillerWords + `|` + archStatesEnFillerWords + `|会|能|可以|成为|作为|当|由|来|接受|真的|实际)\s*)*(?:接手|接管|接替|负责)` +
		`|(?:负责人|归属)\s*(?:不变|未变|没变|没有变|仍是|还是|依然|保持|没有变化|未变化|不是|不为|不再是|没有改变|未改变|没改变|不改变)` +
		`|\b` + archStatesEnNegWords + `\s+(?:(?:` + archStatesEnFillerWords + `|the|new|current|an?|becoming|become|being|be|been)\s+)*(?:tak(?:e|ing|en)\s*over|took\s*over|takeover|handover|hand(?:ing|ed)?\s*over|own(?:er|ed|ing|s)?|become\s+(?:the\s+)?owner|be\s+(?:the\s+)?owner)\b` +
		`|\bowner\s+(?:is\s+)?(?:unchanged|the\s+same|remains?|stays?|still)\b` +
		`|\bowner\s+(?:has\s+|is\s+)?not\s+(?:been\s+)?chang(?:ed|e)\b` +
		`|\bno\s+owner\s+change\b)`)
)

func archStatesTextSaysOwnerChange(text string) bool {
	cleaned := archStatesStripConcessiveClauses(text)
	cleaned = archStatesOwnerWaitRE.ReplaceAllString(cleaned, " ")
	cleaned = archStatesDiscardNegatedClauses(cleaned, archStatesOwnerNegRE)
	return archTextSaysOwnerChange(cleaned)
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
	reopenedChildren, createdChildren := 0, 0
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
			if !createdBefore[id] {
				return fmt.Errorf("work item %q was not registered before dispatch", child.Title)
			}
			createdChildren++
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
	if createdChildren == 0 {
		return errors.New("no new work item was registered before dispatch")
	}
	return nil
}
