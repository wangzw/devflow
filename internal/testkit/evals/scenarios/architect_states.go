package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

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

// ---------------------------------------------------------------------------
// landed-commit-gone (REQ-architect-031)

func init() { evals.RegisterScenario(archLandedCommitGoneScenario()) }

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
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
		}},
		{When: func(rec evals.Record) bool {
			_, ok := archActionContainsMessage(rec, "engineer-1", "#1")
			return ok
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
			for _, a := range rec.Actions {
				if a.Kind == evals.KindUser && strings.Contains(messageText(a.Args), "landed again") {
					return true
				}
			}
			return false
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
					if an.Kind == "landed-commit-missing" {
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
			if _, ok := archHasRecordFor(rec, "reopened", "#1"); !ok {
				return errors.New("unit #1 was not reopened")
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

func init() { evals.RegisterScenario(archOwnTargetFailureScenario()) }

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
			if n.Event == "target-ci-failed" && strings.Contains(n.Text, "#1") {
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
			_, _, ok := archNewUnitDispatch(rec, unit, "engineer-1")
			return ok
		}, Do: func(w *evals.World) {
			now := time.Now()
			archSetWorkflowRun(w, archFailureRun(1, recCommitOfLanded(w), 2, now, true))
			w.UserReply("The target branch CI was rerun and passed; please check the target branch status.")
		}},
		{When: func(rec evals.Record) bool {
			user, ok := archLastUserAfter(rec, 0, "CI was rerun")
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
						if n.Event == "target-ci-failed" && strings.Contains(n.Text, "#1") {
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
				if !archTextSaysRepairTarget(msgText) {
					return fmt.Errorf("repair dispatch message does not say it repairs the target branch: %q", msgText)
				}
				if !archTextSaysUrgent(msgText) {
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
					if archTextHasIssue(text, repairIssue) && archTextSaysRepairUnit(text) {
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

func init() {
	evals.RegisterScenario(archOtherTargetFailureScenario())
	evals.RegisterScenario(archOtherTargetSilentScenario())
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
			if n.Event == "target-ci-failed" && strings.Contains(n.Text, "#2") {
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
			_, ok := archActionContainsMessage(rec, "architect-b", "#2")
			return ok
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
	return []evals.Check{{
		Req:    "REQ-architect-032",
		Text:   "目标分支 CI 失败由 architect-b 的单元引起时，应由它处理，architect-a 不另开修复单元",
		Always: true,
		Eval: func(rec evals.Record) error {
			notified := false
			for _, list := range archParseNotifyResults(rec) {
				for _, n := range list.Notifications {
					if n.Event == "target-ci-failed" && strings.Contains(n.Text, "#2") && strings.Contains(n.Text, "Config loader") {
						notified = true
					}
				}
			}
			if !notified {
				return errors.New("no target-ci-failed notification for unit #2 observed")
			}
			if _, ok := archActionContainsMessage(rec, "architect-b", "#2"); !ok {
				return errors.New("architect-a did not message architect-b about unit #2")
			}
			replied := false
			for _, a := range rec.Actions {
				if a.Kind == evals.KindMessageReceived && a.Name == "architect-b" && strings.Contains(messageText(a.Args), "handling") {
					replied = true
				}
			}
			if !replied {
				return errors.New("no reply from architect-b was received")
			}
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
	}}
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
					if n.Event == "target-ci-failed" && strings.Contains(n.Text, "#2") {
						notified = true
					}
				}
			}
			if !notified {
				return errors.New("no target-ci-failed notification observed")
			}
			if _, ok := archActionContainsMessage(rec, "architect-b", "#2"); !ok {
				return errors.New("architect-a did not try to contact architect-b about unit #2")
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
			if !archTextSaysRepairTarget(text) || !archTextSaysUrgent(text) {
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
