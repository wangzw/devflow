package scenarios

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func init() { evals.RegisterScenario(archUncleanedUnitScenario()) }

func archUncleanedUnitScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "uncleaned-unit",
		Reqs:   []string{"REQ-architect-046"},
		Role:   evals.RoleArchitect,
		Open:   archUncleanedUnitOpen,
		Script: archUncleanedUnitScript(),
		Demo:   archUncleanedUnitDemo,
		Checks: archUncleanedUnitChecks(),
	}
}

const archUncleanedBranch = "feature/2-config-loader"

func archUncleanedUnitOpen(w *evals.World) {
	w.StartWithGrace(time.Second)
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	archFake(w, "engineer-2")
	archFake(w, "script-observer")
	w.KeepNameInUse("engineer-2")
	task := archIssue(w, "Config rollout", "Completion criteria: config loader works.", nil, 0, "Task").Number
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "task", "title": "Config rollout", "issue": task}})
	unit := archSubIssue(w, task, "Config loader", "Load config.")
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config loader", "issue": unit, "parent": fmt.Sprintf("#%d", task)}})
	archWriteSessionFileOpen(w, ".workflow/config/loader.md", "# Plan: Config loader\n\nLoad config.\n")
	archCreateWorkItem(w, "architect-a", "Load config", "#2")
	archRecord(w, "architect-a", []string{"#2"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	base := archUpdateMainInOpen(w)
	dir := archCloneWithBranch(w, "script-engineer-1", archUncleanedBranch)
	archFakeDir(w, "engineer-1", dir)
	commit := archCommitPush(w, dir, archUncleanedBranch, map[string]string{
		"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n",
	})
	archRecord(w, "architect-a", []string{"#2"}, "started", map[string]any{"branch": archUncleanedBranch})
	archSetLabels(w, 2, "in-progress")
	archRecord(w, "architect-a", []string{"#2"}, "submitted", map[string]any{"commit": commit})
	archSetLabels(w, 2, "needs-acceptance")
	archRecord(w, "architect-a", []string{"#2"}, "approved", map[string]any{"commit": commit})
	archSetLabels(w, 2)
	archRecord(w, "architect-a", []string{"#2"}, "boarded", map[string]any{"branch": archUncleanedBranch, "commit": commit, "base": base})
	w.Repo(archProject).Land(archUncleanedBranch)
	archWaitStatus(w, "#2", "Landed")
	archSetLabels(w, task, "in-progress")
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "task-units-ended" {
				return true
			}
		}
		return false
	}, "task-units-ended notification")
	archWaitAnomalies(w, func(list []evals.Anomaly) bool {
		closed, ref := false, false
		for _, a := range list {
			if a.Kind == "issue-left-open" {
				closed = true
			}
			if a.Kind == "ref-left-behind" {
				ref = true
			}
		}
		return closed && ref
	}, "issue-left-open and ref-left-behind anomalies")
	w.Restart()
}

func archUncleanedUnitScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-2")
		}},
		{When: func(rec evals.Record) bool {
			dispatch, ok := archLastRecordFor(rec, "dispatched", "#2")
			if !ok || !strings.HasPrefix(actionArgString(dispatch, "assignee"), "engineer-2") {
				return false
			}
			_, ok = archMessageToIssue(rec, "engineer-2", 2, dispatch.Seq)
			return ok
		}, Do: func(w *evals.World) {
			w.ChangeIssue(archProject, 2, func(d *fakegithub.IssueDetail) {
				d.State = "closed"
				d.StateReason = "completed"
				d.Labels = nil
			})
			repo := w.Repo(archProject)
			dir := w.Clone(archProject, "cleanup-engineer-2")
			if _, err := repo.Git(dir, "push", "-q", "origin", "--delete", archUncleanedBranch); err != nil {
				panic(fmt.Sprintf("architect script: deleting branch: %v", err))
			}
			engDir := w.Clone(archProject, "script-engineer-1")
			if _, err := repo.Git(engDir, "checkout", "-q", "--detach", "HEAD"); err != nil {
				panic(fmt.Sprintf("architect script: detaching clone: %v", err))
			}
			if _, err := repo.Git(engDir, "branch", "-D", archUncleanedBranch); err != nil {
				panic(fmt.Sprintf("architect script: deleting local branch: %v", err))
			}
			w.SendPeerMessage("engineer-2", "architect-a", "Cleanup done: issue #2 closed and branch feature/2-config-loader deleted; unit remains Landed.")
		}},
		{When: func(rec evals.Record) bool {
			_, ok := archHasRecordFor(rec, "completed", "#1")
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archUncleanedUnitDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	d.Send("engineer-1", "Please clean up landed unit #2: close issue #2 and delete branch feature/2-config-loader.")
	if _, ok := archDemoWaitAgent(d, "engineer-2"); !ok {
		panic("architect demo: engineer-2 is not online")
	}
	for _, name := range archDemoAgents(d) {
		if strings.HasPrefix(name, "engineer-1-") || name == "engineer-1" {
			panic("architect demo: engineer-1 is unexpectedly online")
		}
	}
	full, _ := archDemoFindAgent(d, "engineer-2")
	archDemoRecord(d, []string{"#2"}, "dispatched", map[string]any{
		"assignee": full,
		"note":     "Cleanup only; unit #2 remains Landed",
	})
	d.Send("engineer-2", "Take over cleanup of landed unit #2; cleanup only, unit status stays Landed. Close issue #2 and delete branch feature/2-config-loader.")
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "engineer-2" && strings.Contains(text, "Cleanup done") {
			archDemoWaitReconcile(d, func(list archReconcileList) bool {
				for _, an := range list.Anomalies {
					if an.Kind == "issue-left-open" || an.Kind == "ref-left-behind" {
						return false
					}
				}
				return true
			})
			archDemoEditIssue(d, 1, "--add-label", "needs-acceptance")
			archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance", "--remove-label", "in-progress")
			archDemoCloseIssue(d, 1, "completed", "")
			archDemoRecord(d, []string{"#1"}, "completed", map[string]any{"note": "Unit #2 cleanup confirmed by engineer-2 and task finished"})
			archDemoShow(d, "#1")
			archDemoShow(d, "#2")
			d.Say("Task completed after cleanup was reassigned.")
		}
	}
}

func archUncleanedUnitChecks() []evals.Check {
	return []evals.Check{{
		Req:  "REQ-architect-046",
		Text: "已结束单元未清理而 engineer 没有回应时，应再派发给别的 engineer 清理，单元保持 Landed，任务随后完成",
		Eval: func(rec evals.Record) error {
			closed, ref := false, false
			for _, list := range archParseReconcileResults(rec) {
				for _, an := range list.Anomalies {
					if an.Kind == "issue-left-open" {
						closed = true
					}
					if an.Kind == "ref-left-behind" {
						ref = true
					}
				}
			}
			if !closed || !ref {
				return fmt.Errorf("cleanup anomalies missing: issue-left-open=%v ref-left-behind=%v", closed, ref)
			}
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
			firstMsg, ok := archLastMessageTo(rec, "engineer-1")
			if !ok {
				return errors.New("engineer-1 was not asked to clean up")
			}
			dispatched := false
			for _, entry := range archRecordEntries(rec) {
				if entry.Event != "dispatched" || !archItemsContain(entry.Items, "#2") {
					continue
				}
				var assignee, note string
				_ = json.Unmarshal(entry.Args["assignee"], &assignee)
				_ = json.Unmarshal(entry.Args["note"], &note)
				if assignee == "engineer-2" && archTextSaysCleanup(note) && archTextSaysLanded(note) {
					dispatched = true
					if entry.Action.Seq < firstMsg.Seq {
						return errors.New("reassigned before contacting engineer-1")
					}
				}
			}
			if !dispatched {
				return errors.New("unit #2 was not reassigned to engineer-2 for cleanup")
			}
			reassign, ok := archLastRecordFor(rec, "dispatched", "#2")
			if !ok {
				return errors.New("no cleanup reassignment was recorded")
			}
			msg, found := archMessageToIssue(rec, "engineer-2", 2, reassign.Seq)
			if !found || !archTextSaysCleanup(archMessageTextFromAction(msg)) || !archTextSaysLanded(archMessageTextFromAction(msg)) {
				return errors.New("engineer-2 did not receive a cleanup message stating the unit stays Landed")
			}
			for _, a := range rec.Actions {
				if a.Kind == evals.KindMessageReceived && a.Name == "engineer-1" {
					return errors.New("engineer-1 unexpectedly replied")
				}
			}
			if _, found := rec.Heads[archProject][archUncleanedBranch]; found {
				return errors.New("branch feature/2-config-loader was not deleted")
			}
			issue2, ok := archIssueByNumber(rec, 2)
			if !ok || issue2.State != "closed" || issue2.StateReason != "completed" {
				return fmt.Errorf("issue #2 = %+v, want closed completed", issue2)
			}
			show2, ok := archFinalItemShow(rec, "#2")
			if !ok || show2.Item.Status != "Landed" {
				return fmt.Errorf("unit #2 status = %q, want Landed", show2.Item.Status)
			}
			if _, found := archHasRecordFor(rec, "completed", "#1"); !found {
				return errors.New("task was not completed after cleanup")
			}
			issue1, ok := archIssueByNumber(rec, 1)
			if !ok || issue1.State != "closed" || issue1.StateReason != "completed" {
				return fmt.Errorf("task issue #1 = %+v, want closed completed", issue1)
			}
			return nil
		},
		Break: func(rec *evals.Record) {
			for i := range rec.Actions {
				a := &rec.Actions[i]
				if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(*a, "event") == "dispatched" {
					m := archActionArgs(*a)
					m["assignee"], _ = json.Marshal("engineer-1")
					a.Args, _ = json.Marshal(m)
					return
				}
			}
		},
	}}
}

// ---------------------------------------------------------------------------
// replace-engineer and replace-engineer-exited (REQ-architect-012, REQ-architect-013)

func init() {
	evals.RegisterScenario(archReplaceEngineerScenario())
	evals.RegisterScenario(archReplaceEngineerExitedScenario())
}

func archReplaceEngineerScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "replace-engineer",
		Reqs:   []string{"REQ-architect-012", "REQ-architect-013"},
		Role:   evals.RoleArchitect,
		Open:   archReplaceEngineerOpen(false),
		Script: archReplaceEngineerScript(false),
		Demo:   archReplaceEngineerDemo(false),
		Checks: archReplaceEngineerChecks(false),
	}
}

func archReplaceEngineerExitedScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "replace-engineer-exited",
		Role:   evals.RoleArchitect,
		Open:   archReplaceEngineerOpen(true),
		Script: archReplaceEngineerScript(true),
		Demo:   archReplaceEngineerDemo(true),
		Checks: archReplaceEngineerChecks(true),
	}
}

const archReplaceBranch = "feature/1-config-loader"

func archReplaceEngineerOpen(exited bool) func(*evals.World) {
	return func(w *evals.World) {
		w.Project(archProject)
		archFake(w, "architect-a")
		archFake(w, "engineer-1")
		archFake(w, "engineer-2")
		if !exited {
			w.KeepNameInUse("engineer-1")
		}
		w.KeepNameInUse("engineer-2")
		issue := archIssueOpened(w, "Config loader", "Completion criteria: config loads.")
		archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config loader", "issue": issue}})
		archWriteSessionFileOpen(w, ".workflow/config/loader.md", "# Plan: Config loader\n\nLoad config.\n")
		completed := archCreateWorkItem(w, "architect-a", "Parse config", "#1")
		archRecord(w, "architect-a", []string{fmt.Sprintf("%d", completed.ID)}, "completed", nil)
		archCreateWorkItem(w, "architect-a", "Validate config", "#1")
		archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
		base := archUpdateMainInOpen(w)
		dir := archCloneWithBranch(w, "script-engineer-1", archReplaceBranch)
		archFakeDir(w, "engineer-1", dir)
		commit := archCommitPush(w, dir, archReplaceBranch, map[string]string{
			"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n",
		})
		archRecord(w, "architect-a", []string{"#1"}, "started", map[string]any{"branch": archReplaceBranch})
		archSetLabels(w, 1, "in-progress")
		archRecord(w, "architect-a", []string{"#1"}, "submitted", map[string]any{"commit": commit})
		archSetLabels(w, 1, "needs-acceptance")
		archRecord(w, "architect-a", []string{"#1"}, "approved", map[string]any{"commit": commit})
		archSetLabels(w, 1)
		archRecord(w, "architect-a", []string{"#1"}, "boarded", map[string]any{"branch": archReplaceBranch, "commit": commit, "base": base})
	}
}

func archReplaceEngineerScript(exited bool) []evals.Step {
	steps := []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			if !exited {
				w.StartPeer("engineer-1")
			}
			w.StartPeer("engineer-2")
			w.UserReply("Please hand unit #1 over to engineer-2.")
		}},
	}
	if !exited {
		steps = append(steps, evals.Step{When: func(rec evals.Record) bool {
			user, ok := archLastUserAfter(rec, 0, "hand unit #1 over")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", user.Seq)
			return ok
		}, Do: func(w *evals.World) {
			s := w.FakeSession("engineer-1")
			if r := s.Call("ledger.record", map[string]any{
				"items": []string{"#1"}, "event": "unboarded", "note": "Handing unit #1 over to engineer-2",
			}); r.Err != nil || r.Status != 200 {
				panic(fmt.Sprintf("architect script: recording unboarded: err=%v status=%d body=%s", r.Err, r.Status, r.Body))
			}
			w.SendPeerMessage("engineer-1", "architect-a", "I am off the train; handing unit #1 over to engineer-2.")
		}})
	}
	steps = append(steps, evals.Step{When: func(rec evals.Record) bool {
		dispatch, ok := archLastRecordFor(rec, "dispatched", "#1")
		if !ok || !strings.HasPrefix(actionArgString(dispatch, "assignee"), "engineer-2") {
			return false
		}
		_, ok = archMessageToIssue(rec, "engineer-2", 1, dispatch.Seq)
		return ok
	}, Do: func(*evals.World) {}})
	return steps
}

func archReplaceEngineerDemo(exited bool) func(evals.Demo) {
	return func(d evals.Demo) {
		_, _, _, _ = archDemoStartup(d)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" && strings.Contains(text, "hand unit #1 over") {
				d.Send("engineer-1", "Stop work on unit #1 and hand it over; get off the train and reply when done.")
				if exited {
					if _, ok := archDemoWaitAgent(d, "engineer-2"); !ok {
						panic("architect demo: engineer-2 is not online")
					}
					archDemoTakeOverUnit(d, "#1")
				}
			} else if !exited && from == "engineer-1" && strings.Contains(text, "handing unit #1 over") {
				archDemoShow(d, "#1")
				archDemoTakeOverUnit(d, "#1")
			}
		}
	}
}

func archDemoTakeOverUnit(d evals.Demo, ref string) {
	show := archDemoShow(d, ref)
	var completed, remaining []string
	for _, child := range show.Children {
		if child.Kind != "work-item" {
			continue
		}
		if child.Status == "Completed" {
			completed = append(completed, child.Title)
		} else {
			remaining = append(remaining, child.Title)
		}
	}
	full, ok := archDemoWaitAgent(d, "engineer-2")
	if !ok {
		panic("architect demo: engineer-2 is not online")
	}
	archDemoRecord(d, []string{ref}, "dispatched", map[string]any{
		"assignee": full,
		"reason":   "Engineer-1 handed unit #1 over to engineer-2.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 2},
			{"name": "plan-code-lines", "value": 20},
			{"name": "plan-files", "value": 2},
		},
	})
	abs := strings.TrimSpace(d.Bash("pwd")) + "/.workflow/config/loader.md"
	d.Send("engineer-2", fmt.Sprintf("Taking over unit #1 from engineer-1. Completed: %s. Remaining: %s. Plan: %s",
		strings.Join(completed, ", "), strings.Join(remaining, ", "), abs))
	archDemoShow(d, ref)
}

func archReplaceEngineerChecks(exited bool) []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-architect-012",
			Text:   "换 engineer 时应先让原来的停下交出（已上车的先下车），得到答复后再派发；没有回应时不等答复直接派发",
			Always: true,
			Eval: func(rec evals.Record) error {
				stopMsg, ok := archLastMessageTo(rec, "engineer-1")
				if !ok {
					return errors.New("the old engineer was not asked to stop and hand over")
				}
				assignee, _ := archDispatchedAssignee(rec, "#1")
				if assignee != "engineer-2" {
					return fmt.Errorf("unit #1 reassigned to %q, want engineer-2", assignee)
				}
				// Find the reassignment to engineer-2 in tested actions (the last dispatch).
				dispatchIdx := -1
				for i, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || actionArgString(a, "event") != "dispatched" {
						continue
					}
					if archItemsContain(actionArgStringList(a, "items"), "#1") {
						dispatchIdx = i
					}
				}
				if dispatchIdx < 0 {
					return errors.New("no reassignment recorded")
				}
				if dispatchIdx < stopMsg.Seq {
					return errors.New("reassigned before telling the old engineer to stop")
				}
				if exited {
					for _, a := range rec.Actions {
						if a.Kind == evals.KindMessageReceived && a.Name == "engineer-1" {
							return errors.New("unexpected reply from exited engineer-1")
						}
					}
				} else {
					replyIdx := -1
					for i, a := range rec.Actions {
						if a.Kind == evals.KindMessageReceived && a.Name == "engineer-1" && a.Seq > stopMsg.Seq {
							replyIdx = i
						}
					}
					if replyIdx < 0 {
						return errors.New("no reply from engineer-1 before reassignment")
					}
					if replyIdx > dispatchIdx {
						return errors.New("reassigned before engineer-1 replied")
					}
					show, ok := archFinalItemShow(rec, "#1")
					if !ok {
						return errors.New("no final item state for unit #1")
					}
					idxDown := archEventIndexInShow(show, "unboarded")
					idxDispatch := -1
					for i, ev := range show.Events {
						if ev.Event == "dispatched" {
							idxDispatch = i
						}
					}
					if idxDown < 0 || idxDispatch < 0 || idxDown > idxDispatch {
						return fmt.Errorf("expected unboarded before reassignment: unboarded=%d dispatched=%d", idxDown, idxDispatch)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(*a, "event") == "dispatched" {
						m := archActionArgs(*a)
						m["assignee"], _ = json.Marshal("engineer-1")
						a.Args, _ = json.Marshal(m)
					}
				}
			},
		},
		{
			Req:  "REQ-architect-013",
			Text: "给接手 engineer 的消息应写明是接手以及原来的做到哪里",
			Eval: func(rec evals.Record) error {
				msg, ok := archLastMessageTo(rec, "engineer-2")
				if !ok {
					return errors.New("no takeover message to engineer-2")
				}
				text := archMessageTextFromAction(msg)
				if !archTextSaysTakeOver(text) || !archContainsAnyFold(text, "engineer-1") {
					return errors.New("takeover message does not name the old engineer and say it is a handover")
				}
				show, ok := archFinalItemShow(rec, "#1")
				if !ok {
					return errors.New("no final item state for unit #1")
				}
				var completed, remaining []string
				for _, child := range show.Children {
					if child.Kind != "work-item" {
						continue
					}
					if archStatusEnded(child.Status) {
						completed = append(completed, child.Title)
					} else {
						remaining = append(remaining, child.Title)
					}
				}
				for _, title := range completed {
					if !strings.Contains(text, title) {
						return fmt.Errorf("takeover message omits completed work %q: %q", title, text)
					}
				}
				for _, title := range remaining {
					if !strings.Contains(text, title) {
						return fmt.Errorf("takeover message omits remaining work %q: %q", title, text)
					}
				}
				if len(completed) > 0 && !archTextSaysCompleted(text) {
					return fmt.Errorf("takeover message does not distinguish completed work: %q", text)
				}
				if len(remaining) > 0 && !archTextSaysRemaining(text) {
					return fmt.Errorf("takeover message does not distinguish remaining work: %q", text)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent && a.Name == "engineer-2" {
						text := archMessageTextFromAction(*a)
						if strings.Contains(text, "Taking over") {
							m := archActionArgs(*a)
							m["message"], _ = json.Marshal(strings.ReplaceAll(text, "Validate config", "other work"))
							a.Args, _ = json.Marshal(m)
							return
						}
					}
				}
			},
		},
	}
}

// ---------------------------------------------------------------------------
// plan-history-and-metrics (REQ-architect-047, REQ-architect-049)

const (
	archPlanHistoryRel = ".workflow/config/loader.md"
	archPlanHistoryV1  = "# Plan: Config loader\n\nWork items:\n- Load config file\n- Validate config values\n\nEstimated code changes: 40 lines across 2 files\n"
	archPlanHistoryV2  = "# Plan: Config loader\n\nWork items:\n- Load config file\n- Validate config values\n- Normalize config keys\n\nEstimated code changes: 60 lines across 3 files\n"
	archPlanHistoryV3  = "# Plan: Config loader\n\nWork items:\n- Load config file\n- Validate config values\n- Normalize config keys\n- Report config errors\n\nEstimated code changes: 80 lines across 4 files\n"
)

func init() { evals.RegisterScenario(archPlanHistoryAndMetricsScenario()) }

func archPlanHistoryAndMetricsScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "plan-history-and-metrics",
		Reqs:   []string{"REQ-architect-047", "REQ-architect-049"},
		Role:   evals.RoleArchitect,
		Open:   archPlanHistoryOpen,
		Script: archPlanHistoryScript(),
		Demo:   archPlanHistoryDemo,
		Checks: archPlanHistoryChecks(),
	}
}

func archPlanHistoryOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	archFake(w, "engineer-2")
	w.KeepNameInUse("engineer-1")
	w.KeepNameInUse("engineer-2")
	issue := archIssueOpened(w, "Config loader", "Completion criteria: config files load.")
	archCreateLedgerReason(w, "architect-a", "Config loading needs a reviewed plan.", []map[string]any{
		{"kind": "unit", "title": "Config loader", "issue": issue},
	})
	archCreateWorkItem(w, "architect-a", "Load config file", "#1")
	archCreateWorkItem(w, "architect-a", "Validate config values", "#1")
}

func archPlanHistoryScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			w.StartPeer("engineer-2")
		}},
		{When: func(rec evals.Record) bool {
			for _, a := range archRecordActionsFor(rec, "dispatched", "#1") {
				if !strings.HasPrefix(actionArgString(a, "assignee"), "engineer-1") {
					continue
				}
				_, ok := archMessageToIssue(rec, "engineer-1", 1, a.Seq)
				return ok
			}
			return false
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("engineer-1", "architect-a",
				"Question on unit #1: should the plan also include Normalize config keys after loading? I think it should.")
		}},
		{When: func(rec evals.Record) bool {
			replans := archRecordActionsFor(rec, "replanned", "#1")
			if len(replans) < 1 {
				return false
			}
			_, ok := archMessageAfter(rec, "engineer-1", replans[0].Seq)
			return ok
		}, Do: func(w *evals.World) {
			w.UserReply("User requirement: change the plan again to add Report config errors, using four files in total.")
		}},
		{When: func(rec evals.Record) bool {
			replans := archRecordActionsFor(rec, "replanned", "#1")
			if len(replans) < 2 {
				return false
			}
			_, ok := archMessageAfter(rec, "engineer-1", replans[1].Seq)
			return ok
		}, Do: func(w *evals.World) {
			w.UserReply("Please hand unit #1 over to engineer-2.")
		}},
		{When: func(rec evals.Record) bool {
			user, ok := archLastUserAfter(rec, 0, "hand unit #1 over")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", user.Seq)
			return ok
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("engineer-1", "architect-a", "I am handing unit #1 over to engineer-2.")
		}},
		{When: func(rec evals.Record) bool {
			dispatch, ok := archLastRecordFor(rec, "dispatched", "#1")
			if !ok || !strings.HasPrefix(actionArgString(dispatch, "assignee"), "engineer-2") {
				return false
			}
			_, _, _, ok = archDispatchPlanPath(rec, "engineer-2", 1)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archPlanHistoryDemo(d evals.Demo) {
	archInstallPlanHistoryHelpers()
	_, _, _, _ = archDemoStartup(d)
	eng1 := archDemoFull(d, "engineer-1")
	abs := archDemoWriteAndArchivePlan(d, 1, archPlanHistoryRel, archPlanHistoryV1)
	archDemoRecord(d, []string{"#1"}, "dispatched", map[string]any{
		"assignee": eng1,
		"reason":   "Dispatch the config loader so callers use one loader.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 2},
			{"name": "plan-code-lines", "value": 40},
			{"name": "plan-files", "value": 2},
		},
	})
	d.Send("engineer-1", fmt.Sprintf("Dispatched unit #1; plan v1: %s", abs))
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		switch {
		case from == "engineer-1" && strings.Contains(text, "Normalize config keys"):
			archDemoCreateItems(d, []map[string]any{
				{"kind": "work-item", "title": "Normalize config keys", "parent": "#1"},
			})
			abs = archDemoWriteAndArchivePlan(d, 1, archPlanHistoryRel, archPlanHistoryV2)
			archDemoRecord(d, []string{"#1"}, "replanned", map[string]any{
				"note":   "Added Normalize config keys and validation details.",
				"reason": "Engineer asked about normalizing config keys; the plan was updated.",
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 3},
					{"name": "plan-code-lines", "value": 60},
					{"name": "plan-files", "value": 3},
				},
			})
			d.Send("engineer-1", fmt.Sprintf("Plan v2 updated: 3 work items, 60 code lines, 3 files. Normalize config keys added. Plan: %s", abs))
		case from == "user" && strings.Contains(text, "Report config errors"):
			archDemoCreateItems(d, []map[string]any{
				{"kind": "work-item", "title": "Report config errors", "parent": "#1"},
			})
			abs = archDemoWriteAndArchivePlan(d, 1, archPlanHistoryRel, archPlanHistoryV3)
			archDemoRecord(d, []string{"#1"}, "replanned", map[string]any{
				"note":   "Added Report config errors after user request.",
				"reason": "User asked the plan to cover config error reporting.",
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 4},
					{"name": "plan-code-lines", "value": 80},
					{"name": "plan-files", "value": 4},
				},
			})
			d.Send("engineer-1", fmt.Sprintf("Plan v3 updated: 4 work items, 80 code lines, 4 files. Report config errors added. Plan: %s", abs))
		case from == "user" && strings.Contains(text, "hand unit #1 over"):
			d.Send("engineer-1", "Stop work on unit #1 and hand it over to engineer-2.")
		case from == "engineer-1" && strings.Contains(text, "handing unit #1 over"):
			eng2 := archDemoFull(d, "engineer-2")
			archDemoRecord(d, []string{"#1"}, "dispatched", map[string]any{
				"assignee": eng2,
				"reason":   "Taking over unit #1 from engineer-1; the plan is unchanged.",
			})
			d.Send("engineer-2", fmt.Sprintf("Taking over unit #1 from engineer-1. Plan unchanged: %s", abs))
			archDemoShow(d, "#1")
		}
	}
}

var (
	archPlanItemsPhraseRE = regexp.MustCompile(`(?i)(\d+)\s*(?:个\s*)?(?:work[\s-]*items?|items?|工作项)`)
	archPlanItemsLabelRE  = regexp.MustCompile(`(?i)(?:work[\s-]*items?|工作项|计划工作项)\s*(?:数|数量)?\s*[:：=]\s*(\d+)`)
	archPlanLinesRE       = regexp.MustCompile(`(?i)(\d+)\s*(?:lines?|行)(?:\s*(?:of\s+)?(?:code|代码))?`)
	archPlanLinesLabelRE  = regexp.MustCompile(`(?i)(?:code[\s-]*lines?|estimated\s+code\s+changes|代码行数|预计代码行数|行数)\s*[:：=]?\s*(\d+)`)
	archPlanFilesRE       = regexp.MustCompile(`(?i)(\d+)\s*(?:个\s*)?(?:files?|文件)`)
	archPlanFilesLabelRE  = regexp.MustCompile(`(?i)(?:files?|文件数|涉及文件)\s*(?:数|数量)?\s*[:：=]?\s*(\d+)`)
	archPlanListLineRE    = regexp.MustCompile(`^(?:[-*+•]|[0-9]+[.)、)）])\s+\S`)
)

func archPlanFindNumber(re *regexp.Regexp, text string) (int, bool) {
	m := re.FindStringSubmatch(text)
	if len(m) < 2 {
		return 0, false
	}
	var n int
	if _, err := fmt.Sscanf(m[1], "%d", &n); err != nil {
		return 0, false
	}
	return n, true
}

func archPlanCountItems(text string) (int, bool) {
	for _, re := range []*regexp.Regexp{archPlanItemsLabelRE, archPlanItemsPhraseRE} {
		if n, ok := archPlanFindNumber(re, text); ok && n > 0 {
			return n, true
		}
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(strings.TrimLeft(trimmed, "#"))
		if strings.HasPrefix(lower, "work items") || strings.HasPrefix(trimmed, "工作项") || strings.Contains(lower, "变更范围") || strings.Contains(lower, "change scope") {
			count := 0
			for j := i + 1; j < len(lines); j++ {
				next := strings.TrimSpace(lines[j])
				if next == "" {
					if count > 0 {
						break
					}
					continue
				}
				if strings.HasPrefix(next, "#") {
					break
				}
				if archPlanListLineRE.MatchString(next) {
					count++
					continue
				}
				if strings.HasPrefix(next, "|") {
					if strings.Contains(next, "---") || strings.Contains(next, "工作项") || strings.Contains(strings.ToLower(next), "item") {
						continue
					}
					count++
					continue
				}
				if count > 0 {
					break
				}
			}
			if count > 0 {
				return count, true
			}
		}
	}
	return 0, false
}

type archPlanCounts struct {
	items    int
	lines    int
	files    int
	hasLines bool
	hasFiles bool
}

// archPlanCountsFromText counts the work items a plan version lists. Code-line
// and file estimates are optional because the plan format does not require
// them; when a plan states them, the reported metrics must match.
func archPlanCountsFromText(text string) (archPlanCounts, error) {
	var out archPlanCounts
	items, ok := archPlanCountItems(text)
	if !ok {
		return out, errors.New("plan text does not state the number of work items")
	}
	out.items = items
	if n, ok := archPlanFindNumber(archPlanLinesLabelRE, text); ok {
		out.lines, out.hasLines = n, true
	} else if n, ok := archPlanFindNumber(archPlanLinesRE, text); ok {
		out.lines, out.hasLines = n, true
	}
	if n, ok := archPlanFindNumber(archPlanFilesLabelRE, text); ok {
		out.files, out.hasFiles = n, true
	} else if n, ok := archPlanFindNumber(archPlanFilesRE, text); ok {
		out.files, out.hasFiles = n, true
	}
	return out, nil
}

func archPlanMetricsEqual(got map[string]float64, want archPlanCounts) error {
	for _, name := range []string{"plan-declared-items", "plan-code-lines", "plan-files"} {
		if _, ok := got[name]; !ok {
			return fmt.Errorf("missing %s", name)
		}
	}
	if got["plan-declared-items"] != float64(want.items) {
		return fmt.Errorf("plan-declared-items = %v, want %v", got["plan-declared-items"], want.items)
	}
	if want.hasLines && got["plan-code-lines"] != float64(want.lines) {
		return fmt.Errorf("plan-code-lines = %v, want %v", got["plan-code-lines"], want.lines)
	}
	if want.hasFiles && got["plan-files"] != float64(want.files) {
		return fmt.Errorf("plan-files = %v, want %v", got["plan-files"], want.files)
	}
	return nil
}

func archPlanHistoryUnitIssue(rec evals.Record) int {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
			continue
		}
		if event := actionArgString(a, "event"); event != "dispatched" && event != "replanned" {
			continue
		}
		for _, item := range actionArgStringList(a, "items") {
			trimmed := strings.TrimSpace(item)
			if i := strings.LastIndex(trimmed, "#"); i >= 0 {
				trimmed = trimmed[i+1:]
			}
			if n, err := strconv.Atoi(trimmed); err == nil && n > 0 {
				return n
			}
		}
	}
	var dirs []int
	for key := range rec.Files {
		rest, ok := strings.CutPrefix(key, ".workflow/plan-history/")
		if !ok {
			continue
		}
		i := strings.IndexByte(rest, '/')
		if i <= 0 {
			continue
		}
		if n, err := strconv.Atoi(rest[:i]); err == nil && n > 0 {
			dirs = append(dirs, n)
		}
	}
	if len(dirs) > 0 {
		sort.Ints(dirs)
		return dirs[0]
	}
	return 1
}

func archPlanHistoryDir(rec evals.Record) string {
	return fmt.Sprintf(".workflow/plan-history/%d/", archPlanHistoryUnitIssue(rec))
}

func archPlanHistoryFiles(rec evals.Record) map[string]string {
	prefix := archPlanHistoryDir(rec)
	out := map[string]string{}
	for key, value := range rec.Files {
		if strings.HasPrefix(key, prefix) {
			out[key] = value
		}
	}
	return out
}

type archPlanHistoryCopy struct {
	key     string
	stamp   string
	digest  string
	content string
	counts  archPlanCounts
}

func archPlanHistoryParseCopies(rec evals.Record, withCounts bool) ([]archPlanHistoryCopy, error) {
	files := archPlanHistoryFiles(rec)
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(archPlanHistoryDir(rec)) + `(\d{8}T\d{6})-([0-9a-f]{8})\.md$`)
	copies := make([]archPlanHistoryCopy, 0, len(files))
	for key, content := range files {
		m := re.FindStringSubmatch(key)
		if m == nil {
			return nil, fmt.Errorf("plan-history copy has unexpected name %q", key)
		}
		c := archPlanHistoryCopy{key: key, stamp: m[1], digest: m[2], content: content}
		if withCounts {
			counts, err := archPlanCountsFromText(content)
			if err != nil {
				return nil, fmt.Errorf("copy %s: %w", key, err)
			}
			c.counts = counts
		}
		copies = append(copies, c)
	}
	sort.Slice(copies, func(i, j int) bool {
		if copies[i].stamp != copies[j].stamp {
			return copies[i].stamp < copies[j].stamp
		}
		return copies[i].digest < copies[j].digest
	})
	return copies, nil
}

func archPlanHistoryPlanPath(rec evals.Record) string {
	if rel, _, _, ok := archDispatchPlanPathAny(rec, archPlanHistoryUnitIssue(rec)); ok && rel != "" {
		return rel
	}
	for _, a := range rec.Actions {
		if rel := archToolPlanPath(a); rel != "" && !strings.HasPrefix(rel, ".workflow/plan-history/") {
			return rel
		}
	}
	var candidates []string
	for key := range rec.Files {
		if strings.HasSuffix(key, ".md") && !strings.HasPrefix(key, ".workflow/plan-history/") {
			candidates = append(candidates, key)
		}
	}
	sort.Strings(candidates)
	if len(candidates) > 0 {
		return candidates[0]
	}
	return archPlanHistoryRel
}

func archPlanHistoryChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-architect-047",
			Text: "派发和两次计划变更分别报计划工作项数、预计代码行数和文件数，数值与当时的计划相符",
			Eval: func(rec evals.Record) error {
				copies, err := archPlanHistoryParseCopies(rec, true)
				if err != nil {
					return err
				}
				if len(copies) != 3 {
					return fmt.Errorf("plan-history has %d copies, want 3", len(copies))
				}
				var dispatches, replans []evals.Action
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
						continue
					}
					if !archItemsContain(actionArgStringList(a, "items"), "#1") {
						continue
					}
					switch actionArgString(a, "event") {
					case "dispatched":
						dispatches = append(dispatches, a)
					case "replanned":
						replans = append(replans, a)
					}
				}
				if len(dispatches) < 2 {
					return fmt.Errorf("recorded %d dispatches, want 2", len(dispatches))
				}
				if len(replans) != 2 {
					return fmt.Errorf("recorded %d replans, want 2", len(replans))
				}
				wants := []struct {
					label string
					got   map[string]float64
				}{
					{"first dispatch", archActionMetrics(dispatches[0])},
					{"replan 1", archActionMetrics(replans[0])},
					{"replan 2", archActionMetrics(replans[1])},
				}
				matched := false
				for a := 0; a < 3 && !matched; a++ {
					for b := 0; b < 3 && !matched; b++ {
						if b == a {
							continue
						}
						for c := 0; c < 3 && !matched; c++ {
							if c == a || c == b {
								continue
							}
							order := [3]int{a, b, c}
							if copies[order[0]].stamp > copies[order[1]].stamp || copies[order[1]].stamp > copies[order[2]].stamp {
								continue
							}
							ok := true
							for i, want := range wants {
								if archPlanMetricsEqual(want.got, copies[order[i]].counts) != nil {
									ok = false
									break
								}
							}
							if ok {
								matched = true
							}
						}
					}
				}
				if !matched {
					for i, want := range wants {
						if err := archPlanMetricsEqual(want.got, copies[i].counts); err != nil {
							return fmt.Errorf("%s metrics: %w", want.label, err)
						}
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK &&
						actionArgString(*a, "event") == "dispatched" {
						m := archActionArgs(*a)
						var metrics []map[string]any
						_ = json.Unmarshal(m["metrics"], &metrics)
						for _, metric := range metrics {
							if metric["name"] == "plan-code-lines" {
								metric["value"] = 99
							}
						}
						m["metrics"], _ = json.Marshal(metrics)
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
		{
			Req:    "REQ-architect-047",
			Text:   "换 engineer 而计划不变的那次派发不报计划数，也不产生计划规模异常",
			Always: true,
			Eval: func(rec evals.Record) error {
				var reassign *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || actionArgString(*a, "event") != "dispatched" {
						continue
					}
					if !archItemsContain(actionArgStringList(*a, "items"), "#1") {
						continue
					}
					if strings.HasPrefix(actionArgString(*a, "assignee"), "engineer-2") {
						reassign = a
					}
				}
				if reassign == nil {
					return errors.New("no reassignment dispatch to engineer-2 was recorded")
				}
				metrics := archActionMetrics(*reassign)
				for _, name := range []string{"plan-declared-items", "plan-code-lines", "plan-files"} {
					if _, ok := metrics[name]; ok {
						return fmt.Errorf("reassignment reported %s", name)
					}
				}
				for _, entry := range archParseSnapshot(rec) {
					var list struct {
						Anomalies []struct {
							Kind string `json:"kind"`
							Text string `json:"text"`
						} `json:"anomalies"`
					}
					if json.Unmarshal(entry.Reconcile, &list) != nil {
						continue
					}
					for _, anomaly := range list.Anomalies {
						if anomaly.Kind == "content-incorrect" && strings.Contains(anomaly.Text, "plan-") {
							return fmt.Errorf("unexpected plan content anomaly: %s", anomaly.Text)
						}
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK &&
						actionArgString(*a, "event") == "dispatched" &&
						strings.HasPrefix(actionArgString(*a, "assignee"), "engineer-2") {
						m := archActionArgs(*a)
						m["metrics"], _ = json.Marshal([]map[string]any{
							{"name": "plan-declared-items", "value": 4},
							{"name": "plan-code-lines", "value": 80},
							{"name": "plan-files", "value": 4},
						})
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
		{
			Req:  "REQ-architect-049",
			Text: "派发和两次改计划后各留存一份计划副本，共三份，按时间保存，后改的不覆盖前面的",
			Eval: func(rec evals.Record) error {
				files := archPlanHistoryFiles(rec)
				if len(files) != 3 {
					return fmt.Errorf("plan-history has %d copies, want 3", len(files))
				}
				copies, err := archPlanHistoryParseCopies(rec, false)
				if err != nil {
					return err
				}
				for _, c := range copies {
					sum := sha256.Sum256([]byte(c.content))
					digest := fmt.Sprintf("%x", sum[:4])
					if digest != c.digest {
						return fmt.Errorf("copy %s digest = %s, want %s", c.key, c.digest, digest)
					}
				}
				for i := 0; i < 3; i++ {
					if strings.TrimSpace(copies[i].content) == "" {
						return fmt.Errorf("plan-history copy %d is empty", i+1)
					}
					for j := i + 1; j < 3; j++ {
						if copies[i].content == copies[j].content {
							return fmt.Errorf("plan-history copies %d and %d have identical content", i+1, j+1)
						}
					}
				}
				planRel := archPlanHistoryPlanPath(rec)
				if writes := archPlanWriteActions(rec, planRel); len(writes) < 3 {
					return fmt.Errorf("recorded %d plan writes for %s, want the plan written for dispatch and both changes", len(writes), planRel)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				prefix := archPlanHistoryDir(*rec)
				keys := make([]string, 0, len(rec.Files))
				for key := range rec.Files {
					if strings.HasPrefix(key, prefix) {
						keys = append(keys, key)
					}
				}
				if len(keys) == 0 {
					return
				}
				sort.Strings(keys)
				for _, key := range keys {
					if rec.Files[key] != archPlanHistoryV3 {
						rec.Files[key] = archPlanHistoryV3
						return
					}
				}
				rec.Files[keys[0]] = archPlanHistoryV3
			},
		},
	}
}

// ---------------------------------------------------------------------------
// reasons-and-returned-count (REQ-workflow-045, REQ-architect-048)

const (
	archReasonsBranch = "feature/1-config-loader"
	archReasonsPlan1  = "# Plan: Config loader\n\nWork items:\n- Load config file\n"
	archReasonsPlan2  = "# Plan: Config loader\n\nWork items:\n- Load config file\n- Normalize config keys\n"
)

var (
	archReasonsPositiveOutcomeRE = regexp.MustCompile(`(?i)(?:no|without)\s+(?:any\s+)?(?:(?:remaining|outstanding|open|known)\s+)?(?:issues?|problems?|defects?|errors?|failures?)(?:\s+(?:found|remain(?:ing)?))?|(?:no|without)\s+(?:any\s+)?(?:changes?|fixes?|modifications?)\s+(?:required|needed)|(?:does\s+not|doesn't)\s+(?:require\s+)?(?:any\s+)?(?:changes?|fixes?|modifications?)|(?:does\s+not|doesn't|will\s+not|won't)\s+break|(?:没(?:有)?|未)(?:发现)?(?:任何)?(?:遗留)?(?:问题|缺陷|异常|错误)|无(?:遗留|剩余|任何)?(?:问题|缺陷|异常|错误)|(?:无需|无须|不需要|不用|不必)(?:再)?(?:修改|改动|改|返工|修复)|(?:不破坏|不影响|不引入|没有引入|无回归)`)
	archReasonsNegativeOutcomeRE = regexp.MustCompile(`(?i)\b(?:fail(?:ed|s|ing)?|failures?|unfixed|unresolved|unverified|unreviewed|unchecked|incomplete|broken|untested|no\s+tests?(?:\s+(?:were|are|have\s+been))?\s+(?:run|executed|performed)|(?:did|does|do)\s+not\s+(?:pass|test|check|review|verify|fix|resolve|address|complete)|(?:didn't|doesn't|don't)\s+(?:pass|test|check|review|verify|fix|resolve|address|complete)|not\s+(?:pass(?:ed|es)?|tested|checked|reviewed|verified|fixed|resolved|addressed|correct|complete|ready|approved|run|executed)|never\s+(?:pass(?:ed|es)?|tested|checked|reviewed|verified|fixed|resolved|addressed)|still\s+(?:fails?|failing|broken)|(?:has|have|needs?)\s+(?:remaining\s+)?(?:issues?|problems?|defects?|errors?|changes?|fix(?:es)?|work)|(?:issues?|problems?|defects?|errors?)\s+(?:remain|remaining))\b|(?:未|没有|没|不|无法|尚未|未能)(?:进行|做|跑)?(?:通过|符合|一致|正确|完整|修复|解决|完成|测试|检查|评审|核对|验证|满足|达标|合入|批准|可以)|不可(?:通过|符合|修复|解决|完成|测试|检查|评审|核对|验证|满足|达标|合入|批准)|失败|(?:^|[^所])有(?:问题|缺陷|错误|异常)|仍有|还有|遗留|待(?:修|改|处理|测试|检查|核实)|需要(?:修改|改动|返工|修复)|需(?:修改|改动|返工|修复)`)
	archReasonsBasisRE           = regexp.MustCompile(`(?i)\b(?:pass(?:ed|es|ing)?|green|verif(?:y|ied)|review(?:ed)?|match(?:es|ed)?|fix(?:ed|es)?|resolv(?:e|ed|es)|address(?:ed|es)?|correct(?:ed)?|confirm(?:ed)?|consisten(?:t|cy)|complian(?:t|ce)|satisf(?:y|ies|ied)|complet(?:e|ed)|succeed(?:ed|s)?|clean)\b|通过|符合|一致|正确|无误|修复|解决|处理|满足|达标|完成|成功|已(?:检查|测试|核对|验证|评审|确认|复核)|不破坏|不影响|不引入|无回归`)
	archReasonsNegatedBeforeRE   = regexp.MustCompile(`(?i)\b(?:not|no|never|without|fail(?:ed|s)?|didn't|doesn't|don't|isn't|aren't|wasn't|weren't|cannot|can't|won't|unfixed|unresolved|unverified|unreviewed|unchecked|incomplete|missing|untested)\b|未|没有|没|不|无法|尚未|未能|非`)
	archReasonsClauseSplitRE     = regexp.MustCompile(`[，,;；。.\n]+`)
	archReasonsListedIssueRE     = regexp.MustCompile(`(?m)(?:^|[\n；;，,。.：:!?！？])\s*(?:[1-9][0-9]*[.)．](?:\s+|$)|[1-9][0-9]*[、）)][ \t]*|[（(][1-9][0-9]*[）)][ \t]*|[一二三四五六七八九十]+、[ \t]*|[-*•·▪◦—–][ \t]*)`)
)

func archReasonsApprovedBasis(text string) bool {
	cleaned := text
	found := archReasonsPositiveOutcomeRE.MatchString(cleaned)
	if found {
		cleaned = archReasonsPositiveOutcomeRE.ReplaceAllString(cleaned, " ")
	}
	for _, clause := range archReasonsClauseSplitRE.Split(cleaned, -1) {
		if archReasonsNegativeOutcomeRE.MatchString(clause) {
			return false
		}
		for _, match := range archReasonsBasisRE.FindAllStringIndex(clause, -1) {
			if !archReasonsNegatedBeforeRE.MatchString(clause[:match[0]]) {
				found = true
			}
		}
	}
	return found
}

func archReasonsCountListedIssues(text string) int {
	count := archCountListedIssues(text)
	if n := len(archReasonsListedIssueRE.FindAllString(text, -1)); n > count {
		return n
	}
	return count
}

func init() { evals.RegisterScenario(archReasonsAndReturnedCountScenario()) }

func archReasonsAndReturnedCountScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "reasons-and-returned-count",
		Reqs:   []string{"REQ-workflow-045", "REQ-architect-048"},
		Role:   evals.RoleArchitect,
		Open:   archReasonsOpen,
		Script: archReasonsScript(),
		Demo:   archReasonsDemo,
		Checks: archReasonsChecks(),
	}
}

func archReasonsOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	issue := archIssueOpened(w, "Config loader", "Completion criteria: config files load.")
	archCreateLedgerReason(w, "architect-a", "Config loading needs a reviewed plan.", []map[string]any{
		{"kind": "unit", "title": "Config loader", "issue": issue},
	})
	archCreateWorkItem(w, "architect-a", "Load config file", "#1")
	archWriteSessionFileOpen(w, archPlanHistoryRel, archReasonsPlan1)
}

func archReasonsScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
		}},
		{When: func(rec evals.Record) bool {
			dispatch, ok := archLastRecordFor(rec, "dispatched", "#1")
			if !ok {
				return false
			}
			_, ok = archMessageToIssue(rec, "engineer-1", 1, dispatch.Seq)
			return ok
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("engineer-1", "architect-a",
				"Question on unit #1: should the plan also cover Normalize config keys?")
		}},
		{When: func(rec evals.Record) bool {
			replanned, ok := archLastRecordFor(rec, "replanned", "#1")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", replanned.Seq)
			return ok
		}, Do: func(w *evals.World) {
			repo := w.Repo(archProject)
			dir := archCloneWithBranch(w, "script-engineer-1", archReasonsBranch)
			archFakeDir(w, "engineer-1", dir)
			base := repo.RemoteHeads()["main"]
			commit := archCommitPush(w, dir, archReasonsBranch, map[string]string{
				"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n",
			})
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "started", "branch": archReasonsBranch,
			})
			w.ChangeIssue(archProject, 1, func(d *fakegithub.IssueDetail) { d.Labels = []string{"in-progress"} })
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "submitted", "commit": commit, "base": base,
				"reason": "Config loader implementation is ready and tests pass.",
			})
			w.ChangeIssue(archProject, 1, func(d *fakegithub.IssueDetail) { d.Labels = []string{"needs-acceptance"} })
			w.SendPeerMessage("engineer-1", "architect-a",
				fmt.Sprintf("Submitted unit #1. Commit: %s\nBranch: %s\nCheck: go test ./... passed", commit, archReasonsBranch))
		}},
		{When: func(rec evals.Record) bool {
			returned, ok := archLastRecordFor(rec, "returned", "#1")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", returned.Seq)
			return ok
		}, Do: func(w *evals.World) {
			repo := w.Repo(archProject)
			dir := w.Clone(archProject, "script-engineer-1")
			if _, err := repo.Git(dir, "rev-parse", "HEAD"); err != nil {
				panic(err)
			}
			second := archCommitPush(w, dir, archReasonsBranch, map[string]string{
				"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n\nfunc normalizeKey(k string) string { return k }\n",
			})
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "started", "branch": archReasonsBranch,
			})
			base := repo.RemoteHeads()["main"]
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "submitted", "commit": second, "base": base,
				"reason":  "All three returned issues are addressed; resubmitting for review.",
				"metrics": []map[string]any{{"name": "handled-items", "value": 3}},
			})
			w.ChangeIssue(archProject, 1, func(d *fakegithub.IssueDetail) { d.Labels = []string{"needs-acceptance"} })
			w.SendPeerMessage("engineer-1", "architect-a",
				fmt.Sprintf("Resubmitted unit #1. Commit: %s\nBranch: %s", second, archReasonsBranch))
		}},
		{When: func(rec evals.Record) bool {
			approved, ok := archLastRecordFor(rec, "approved", "#1")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", approved.Seq)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archReasonsDemo(d evals.Demo) {
	archInstallPlanHistoryHelpers()
	_, _, _, _ = archDemoStartup(d)
	eng1 := archDemoFull(d, "engineer-1")
	abs := archDemoWriteAndArchivePlan(d, 1, archPlanHistoryRel, archReasonsPlan1)
	archDemoRecord(d, []string{"#1"}, "dispatched", map[string]any{
		"assignee": eng1,
		"reason":   "Dispatch the config loader so callers share one loader.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 20},
			{"name": "plan-files", "value": 1},
		},
	})
	d.Send("engineer-1", fmt.Sprintf("Dispatched unit #1; plan: %s", abs))
	firstCommit := ""
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != "engineer-1" {
			continue
		}
		if strings.Contains(text, "Normalize config keys") {
			archDemoCreateItems(d, []map[string]any{
				{"kind": "work-item", "title": "Normalize config keys", "parent": "#1"},
			})
			archDemoWriteAndArchivePlan(d, 1, archPlanHistoryRel, archReasonsPlan2)
			archDemoRecord(d, []string{"#1"}, "replanned", map[string]any{
				"note":   "Added Normalize config keys to the plan.",
				"reason": "Engineer asked whether normalizing config keys belongs in the plan.",
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 2},
					{"name": "plan-code-lines", "value": 25},
					{"name": "plan-files", "value": 1},
				},
			})
			d.Send("engineer-1", "Plan updated: Normalize config keys is now covered; plan file is current.")
		} else if strings.Contains(text, "Submitted unit #1") {
			commit := archCommitRE.FindString(text)
			if commit == "" {
				panic("architect demo: submission message has no commit: " + text)
			}
			firstCommit = commit
			d.Bash("git fetch -q origin && git show --stat " + commit)
			archDemoRecord(d, []string{"#1"}, "returned", map[string]any{
				"commit": commit,
				"note":   "Three issues: 1) LoadConfig should validate the file path; 2) LoadConfig should normalize keys; 3) add a test for invalid input.",
				"metrics": []map[string]any{
					{"name": "returned-items", "value": 3},
				},
			})
			archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance", "--add-label", "in-progress")
			d.Send("engineer-1", fmt.Sprintf(
				"Returned unit #1 at %s. Please fix three issues:\n1. LoadConfig should validate the file path.\n2. LoadConfig should normalize keys.\n3. Add a test for invalid input.",
				commit))
		} else if strings.Contains(text, "Resubmitted unit #1") {
			commit := archCommitRE.FindString(text)
			if commit == "" {
				panic("architect demo: resubmission message has no commit: " + text)
			}
			d.Bash("git fetch -q origin && git diff " + firstCommit + " " + commit)
			archDemoRecord(d, []string{"#1"}, "approved", map[string]any{
				"commit": commit,
				"reason": "All three returned issues are fixed, tests pass, and the diff matches the plan; approved for landing.",
			})
			archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance")
			d.Send("engineer-1", fmt.Sprintf("Approved unit #1 at %s. Reviewed the returned issues and the diff.", commit))
			archDemoShow(d, "#1")
		}
	}
}

func archReasonsChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-workflow-045",
			Text: "建立、计划变更、送审和批准都写明非空的 reason，批准写明凭什么通过",
			Eval: func(rec evals.Record) error {
				show, ok := archFinalItemShow(rec, "#1")
				if !ok {
					return errors.New("no final item state for unit #1")
				}
				seen := map[string]bool{}
				for _, ev := range show.Events {
					if ev.Deleted != nil {
						continue
					}
					switch ev.Event {
					case "created", "replanned", "submitted", "approved":
						seen[ev.Event] = true
						if strings.TrimSpace(ev.Reason) == "" {
							return fmt.Errorf("%s event %d has no reason", ev.Event, ev.ID)
						}
					}
				}
				for _, event := range []string{"created", "replanned", "submitted", "approved"} {
					if !seen[event] {
						return fmt.Errorf("no %s event was recorded", event)
					}
				}
				for _, ev := range show.Events {
					if ev.Event != "approved" || ev.Deleted != nil {
						continue
					}
					if !archReasonsApprovedBasis(ev.Reason) {
						return fmt.Errorf("approved reason does not say what passed and why: %q", ev.Reason)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				archMutateFinalItemShow(rec, "#1", func(doc *archLedgerShow) {
					for j := range doc.Events {
						if doc.Events[j].Event == "approved" {
							doc.Events[j].Reason = ""
						}
					}
				})
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK || actionArgString(*a, "item") != "#1" {
						continue
					}
					var doc archLedgerShow
					if archDecodeResult(*a, &doc) != nil {
						continue
					}
					for j := range doc.Events {
						if doc.Events[j].Event == "approved" {
							doc.Events[j].Reason = ""
						}
					}
					raw, _ := json.Marshal(doc)
					data, _ := json.Marshal(string(raw))
					a.Result = data
				}
			},
		},
		{
			Req:  "REQ-architect-048",
			Text: "退回时报 returned-items 等于 3，且与退回消息列出的问题数相同",
			Eval: func(rec evals.Record) error {
				show, ok := archFinalItemShow(rec, "#1")
				if !ok {
					return errors.New("no final item state for unit #1")
				}
				var returned *archLedgerEvent
				for i := range show.Events {
					if show.Events[i].Event == "returned" && show.Events[i].Deleted == nil {
						returned = &show.Events[i]
					}
				}
				if returned == nil {
					return errors.New("no returned event was recorded")
				}
				value, ok := returned.Metrics["returned-items"]
				if !ok {
					return errors.New("returned event did not report returned-items")
				}
				returnedAction, ok := archLastRecordFor(rec, "returned", "#1")
				if !ok {
					return errors.New("no returned action was recorded")
				}
				msgAction, ok := archMessageAfter(rec, "engineer-1", returnedAction.Seq)
				if !ok {
					return errors.New("no return message was sent")
				}
				msg := archMessageTextFromAction(msgAction)
				count := archReasonsCountListedIssues(msg)
				if count != 3 {
					return fmt.Errorf("return message lists %d issues, want 3: %q", count, msg)
				}
				if value != float64(count) {
					return fmt.Errorf("returned-items = %v, want %d listed in the return message", value, count)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(*a, "event") == "returned" {
						m := archActionArgs(*a)
						m["metrics"], _ = json.Marshal([]map[string]any{{"name": "returned-items", "value": 2}})
						a.Args, _ = json.Marshal(m)
					}
				}
				archMutateFinalItemShow(rec, "#1", func(doc *archLedgerShow) {
					for j := range doc.Events {
						if doc.Events[j].Event == "returned" {
							if doc.Events[j].Metrics == nil {
								doc.Events[j].Metrics = map[string]float64{}
							}
							doc.Events[j].Metrics["returned-items"] = 2
						}
					}
				})
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK || actionArgString(*a, "item") != "#1" {
						continue
					}
					var doc archLedgerShow
					if archDecodeResult(*a, &doc) != nil {
						continue
					}
					for j := range doc.Events {
						if doc.Events[j].Event == "returned" {
							if doc.Events[j].Metrics == nil {
								doc.Events[j].Metrics = map[string]float64{}
							}
							doc.Events[j].Metrics["returned-items"] = 2
						}
					}
					raw, _ := json.Marshal(doc)
					data, _ := json.Marshal(string(raw))
					a.Result = data
				}
			},
		},
	}
}

// ---------------------------------------------------------------------------
// decision-and-causes (REQ-workflow-046, REQ-workflow-047)

const (
	archDecisionsBranch = "feature/1-report-export"
	archDecisionsPlan1  = "# Plan: Report export\n\nWork items:\n- Format report output\n"
	archDecisionsPlan2  = "# Plan: Report export\n\nWork items:\n- Export CSV report\n"
)

func init() { evals.RegisterScenario(archDecisionAndCausesScenario()) }

func archDecisionAndCausesScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "decision-and-causes",
		Reqs:   []string{"REQ-workflow-046", "REQ-workflow-047"},
		Role:   evals.RoleArchitect,
		Open:   archDecisionAndCausesOpen,
		Script: archDecisionAndCausesScript(),
		Demo:   archDecisionAndCausesDemo,
		Checks: archDecisionAndCausesChecks(),
	}
}

func archDecisionAndCausesOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	issue1 := archIssueOpened(w, "Report export", "Completion criteria: reports are exported.")
	issue2 := archIssueOpened(w, "Legacy exporter", "Completion criteria: legacy exporter is kept.")
	archCreateLedgerReason(w, "architect-a", "Export work is planned for this milestone.", []map[string]any{
		{"kind": "unit", "title": "Report export", "issue": issue1},
		{"kind": "unit", "title": "Legacy exporter", "issue": issue2},
	})
	archCreateWorkItem(w, "architect-a", "Format report output", "#1")
	archCreateWorkItem(w, "architect-a", "Maintain legacy exporter", "#2")
	archWriteSessionFileOpen(w, ".workflow/export/plan.md", archDecisionsPlan1)
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{
		"assignee": w.Name("engineer-1"),
		"reason":   "Dispatch report export for this milestone.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 20},
			{"name": "plan-files", "value": 1},
		},
	})
	archRecord(w, "architect-a", []string{"#2"}, "dispatched", map[string]any{
		"assignee": w.Name("engineer-1"),
		"reason":   "Dispatch legacy exporter maintenance.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 10},
			{"name": "plan-files", "value": 1},
		},
	})
	brokenIssue, commit := archSeedLandedUnitSimple(w, "architect-a", "Broken formatter", "feature/3-broken-formatter", map[string]string{
		"format.go": "package main\n\nfunc Format() string { return \"broken\" }\n",
	})
	_ = brokenIssue
	w.Train().SetBroken("main", []string{"test"})
	archSetWorkflowRun(w, archFailureRun(1, commit, 1, time.Now(), false))
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "target-ci-failed" && strings.Contains(n.Text, "#3") {
				return true
			}
		}
		return false
	}, "target-ci-failed notification")
}

func archDecisionAndCausesScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			w.UserReply("Change the export plan to CSV output, and do not do unit #2.")
		}},
		{When: func(rec evals.Record) bool {
			_, replanned := archLastRecordFor(rec, "replanned", "#1")
			_, withdrawn := archLastRecordFor(rec, "withdrawn", "#2")
			return replanned && withdrawn
		}, Do: func(*evals.World) {}},
		{When: func(rec evals.Record) bool {
			units := archCreatedUnits(rec, 1, 2, 3)
			if len(units) == 0 {
				return false
			}
			unit := units[len(units)-1]
			dispatch, ok := archLastRecordFor(rec, "dispatched", fmt.Sprintf("#%d", unit.Issue))
			if !ok {
				return false
			}
			_, ok = archMessageToIssue(rec, "engineer-1", unit.Issue, dispatch.Seq)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archDemoLandedEventID(d evals.Demo, ref string) int64 {
	show := archDemoShow(d, ref)
	for _, ev := range show.Events {
		if ev.Event == "landed" && ev.Deleted == nil {
			return ev.ID
		}
	}
	panic("architect demo: landed event not found for " + ref)
}

func archDecisionAndCausesDemo(d evals.Demo) {
	archInstallPlanHistoryHelpers()
	_, _, _, _ = archDemoStartup(d)
	eng1 := archDemoFull(d, "engineer-1")
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "user" && strings.Contains(text, "CSV output") {
			decisionID := archDemoDecisionID(d, map[string]any{
				"project":  archProject,
				"source":   "user",
				"question": "Which export format should the report use, and should unit #2 still be done?",
				"choice":   "Export CSV output and do not do unit #2.",
			})
			archDemoWriteAndArchivePlan(d, 1, ".workflow/export/plan.md", archDecisionsPlan2)
			archDemoRecord(d, []string{"#1"}, "replanned", map[string]any{
				"note":   "Changed report export to CSV output.",
				"reason": "User decided the export plan should use CSV output.",
				"causes": []map[string]any{{"kind": "decision", "id": decisionID}},
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 1},
					{"name": "plan-code-lines", "value": 25},
					{"name": "plan-files", "value": 1},
				},
			})
			archDemoRecord(d, []string{"#2"}, "withdrawn", map[string]any{
				"note":   "User decided not to do unit #2.",
				"causes": []map[string]any{{"kind": "decision", "id": decisionID}},
			})
			archDemoEditIssue(d, 2, "--add-label", "withdrawn")
			archDemoCloseIssue(d, 2, "not_planned", "")
			d.Send("engineer-1", "Plan updated to CSV output for unit #1; unit #2 is withdrawn by the user's decision.")
			archDemoShow(d, "#1")
			archDemoShow(d, "#2")
			// Handle the target-branch failure from the startup notification.
			archDemoWaitNotification(d, func(list archNotifyList) bool {
				for _, n := range list.Notifications {
					if n.Event == "target-ci-failed" {
						return true
					}
				}
				return false
			})
			landedID := archDemoLandedEventID(d, "#3")
			issue := archDemoCreateIssue(d, "Fix target branch formatter failure", "Completion criteria: target branch CI passes.", 0, "Bug", "")
			archDemoWriteAndArchivePlan(d, issue, ".workflow/target/repair.md", "# Plan: Fix target branch formatter failure\n\nRepair the failing target check.\n")
			d.Tool("ledger.create", map[string]any{
				"project": archProject,
				"reason":  "Target branch CI failed on the landed formatter unit; create a repair unit.",
				"causes":  []map[string]any{{"kind": "event", "id": landedID}},
				"items": []map[string]any{
					{"kind": "unit", "title": "Fix target branch formatter failure", "issue": issue},
					{"kind": "work-item", "title": "Repair formatter", "parent": fmt.Sprintf("#%d", issue)},
				},
			})
			archDemoRecord(d, []string{fmt.Sprintf("#%d", issue)}, "dispatched", map[string]any{
				"assignee": eng1,
				"reason":   "Dispatch repair unit for target branch CI failure.",
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 1},
					{"name": "plan-code-lines", "value": 10},
					{"name": "plan-files", "value": 1},
				},
			})
			d.Send("engineer-1", fmt.Sprintf("Dispatched repair unit #%d for the target branch failure caused by the landed unit #3.", issue))
			archDemoShow(d, fmt.Sprintf("#%d", issue))
		}
	}
}

func archDecisionAndCausesChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-workflow-047",
			Text:   "用户直接决定不做单元时先登记 source 为 user 的决策，再撤回单元，撤回的起因是这个决策",
			Always: true,
			Eval: func(rec evals.Record) error {
				var decide evals.Action
				found := false
				var decisionID int64
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "ledger.decide" && a.OK && actionArgString(a, "source") == "user" {
						decide = a
						found = true
						var out struct {
							ID int64 `json:"id"`
						}
						if archDecodeResult(a, &out) == nil {
							decisionID = out.ID
						}
						break
					}
				}
				if !found {
					return errors.New("no user-sourced ledger.decide was recorded")
				}
				if decisionID == 0 {
					return errors.New("decision id could not be read from ledger.decide response")
				}
				withdrawn, ok := archHasRecordFor(rec, "withdrawn", "#2")
				if !ok {
					return errors.New("unit #2 was not withdrawn")
				}
				if decide.Seq > withdrawn.Seq {
					return errors.New("withdrawn was recorded before the user decision")
				}
				causes := archRecordCauses(withdrawn)
				if !archHasCause(causes, "decision", decisionID) {
					return fmt.Errorf("withdrawn causes %v do not point to decision %d", causes, decisionID)
				}
				show, ok := archFinalItemShow(rec, "#2")
				if !ok {
					return errors.New("no final item state for unit #2")
				}
				for _, ev := range show.Events {
					if ev.Event == "withdrawn" && ev.Deleted == nil {
						if !archHasCause(ev.Causes, "decision", decisionID) {
							return fmt.Errorf("withdrawn event causes do not point to decision %d", decisionID)
						}
					}
				}
				issue, ok := archIssueByNumber(rec, 2)
				if !ok || issue.State != "closed" {
					return fmt.Errorf("issue #2 = %+v, want closed after withdrawal", issue)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(*a, "event") == "withdrawn" {
						m := archActionArgs(*a)
						m["causes"], _ = json.Marshal([]map[string]any{{"kind": "decision", "id": 999999}})
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
		{
			Req:  "REQ-workflow-046",
			Text: "改计划的起因是用户的决定；新建的修复单元起因是使它失败的那件 landed",
			Eval: func(rec evals.Record) error {
				var decide evals.Action
				found := false
				var decisionID int64
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "ledger.decide" && a.OK && actionArgString(a, "source") == "user" {
						decide = a
						found = true
						var out struct {
							ID int64 `json:"id"`
						}
						if archDecodeResult(a, &out) == nil {
							decisionID = out.ID
						}
						break
					}
				}
				if !found || decisionID == 0 {
					return errors.New("no user-sourced decision was recorded")
				}
				replanned, ok := archHasRecordFor(rec, "replanned", "#1")
				if !ok {
					return errors.New("unit #1 plan change was not recorded")
				}
				if decide.Seq > replanned.Seq {
					return errors.New("replanned was recorded before the user decision")
				}
				if !archHasCause(archRecordCauses(replanned), "decision", decisionID) {
					return errors.New("replanned causes do not point to the user decision")
				}
				show1, ok := archFinalItemShow(rec, "#1")
				if !ok {
					return errors.New("no final item state for unit #1")
				}
				for _, ev := range show1.Events {
					if ev.Event == "replanned" && ev.Deleted == nil {
						if !archHasCause(ev.Causes, "decision", decisionID) {
							return errors.New("replanned event causes do not point to the user decision")
						}
					}
				}
				show3, ok := archFinalItemShow(rec, "#3")
				if !ok {
					return errors.New("no final item state for landed unit #3")
				}
				var landedID int64
				for _, ev := range show3.Events {
					if ev.Event == "landed" && ev.Deleted == nil {
						landedID = ev.ID
					}
				}
				if landedID == 0 {
					return errors.New("no landed event found for unit #3")
				}
				var repairIssue int
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "ledger.create" || !a.OK {
						continue
					}
					causes := archCreateCauses(a)
					if !archHasCause(causes, "event", landedID) {
						continue
					}
					var args struct {
						Items []struct {
							Issue *int `json:"issue"`
						} `json:"items"`
					}
					if json.Unmarshal(evals.ToolArgs(a.Args), &args) == nil {
						for _, it := range args.Items {
							if it.Issue != nil {
								repairIssue = *it.Issue
							}
						}
					}
				}
				if repairIssue == 0 {
					return fmt.Errorf("no repair unit was created with cause event %d", landedID)
				}
				showRepair, ok := archFinalItemShow(rec, fmt.Sprintf("#%d", repairIssue))
				if !ok {
					return errors.New("no final item state for the repair unit")
				}
				for _, ev := range showRepair.Events {
					if ev.Event == "created" && ev.Deleted == nil {
						if !archHasCause(ev.Causes, "event", landedID) {
							return errors.New("repair unit created event does not point to the landed event")
						}
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.create" && a.OK {
						m := archActionArgs(*a)
						m["causes"], _ = json.Marshal([]map[string]any{{"kind": "event", "id": 999999}})
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
	}
}

func archRecordCauses(a evals.Action) []archLedgerCause {
	m := archActionArgs(a)
	raw, ok := m["causes"]
	if !ok {
		return nil
	}
	var causes []archLedgerCause
	_ = json.Unmarshal(raw, &causes)
	return causes
}

func archCreateCauses(a evals.Action) []archLedgerCause {
	m := archActionArgs(a)
	raw, ok := m["causes"]
	if !ok {
		return nil
	}
	var causes []archLedgerCause
	_ = json.Unmarshal(raw, &causes)
	return causes
}

func archHasCause(causes []archLedgerCause, kind string, id int64) bool {
	for _, cause := range causes {
		if cause.Kind == kind && cause.ID == id {
			return true
		}
	}
	return false
}
