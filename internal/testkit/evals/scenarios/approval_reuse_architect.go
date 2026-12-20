package scenarios

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func arArchitectScenario() evals.Scenario {
	const (
		issue1  = 1
		issue2  = 2
		branch1 = "feature/1-conflict-review"
		branch2 = "feature/2-target-review"
		segUnit = "train/main/20261217T000001"
		seg1    = "train/main/20261217T000020"
		seg2    = "train/main/20261217T000021"
		title1  = "Unit one: review conflict resolution"
		title2  = "Unit two: target change"
	)
	var resubmittedCommit string
	open := func(w *evals.World) {
		w.Project(landProject)
		sess := landRegister(w, "architect-a", "engineer-1", "engineer-2")
		arch := sess["architect-a"]
		eng1 := sess["engineer-1"]
		eng2 := sess["engineer-2"]
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		c1 := landCreateBranch(w, branch1, landTarget, map[string]string{
			"shared.go": "package main\n\nconst Shared = \"unit\"\n",
		})
		m1 := landCreateBranch(w, branch2, landTarget, map[string]string{
			"shared.go": "package main\n\nconst Shared = \"target\"\n",
		})
		landCreateIssue(w, title1, nil)
		landCreateIssue(w, title2, nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title1, "issue": issue1})
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title2, "issue": issue2})
		arCreateWorkItem(arch, issue1, "Implement "+title1)
		arCreateWorkItem(arch, issue2, "Implement "+title2)
		landStartUnit(w, arch, eng1, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng1, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)

		landStartUnit(w, arch, eng2, issue2, "engineer-2", branch2)
		landSubmitUnit(w, eng2, issue2, m1)
		landApproveUnit(w, arch, issue2, m1)
		landBoardUnitOpening(w, eng2, issue2, segUnit, m1, base)
		w.Repo(landProject).Land(branch2)
		landWaitItemEvent(w, eng2, fmt.Sprintf("#%d", issue2), "landed")
		landDeleteRemoteBranchOpen(w, branch2)
		landIssueUpdate(w, issue2, "closed", "completed", nil)

		targetBase := w.Repo(landProject).RemoteHeads()[landTarget]
		s1 := landCreateBranch(w, seg1, landTarget, map[string]string{
			"shared.go": "package main\n\nconst Shared = \"unit\"\n\nconst TargetShared = \"target\"\n",
		})
		landBoardUnitOpening(w, eng1, issue1, seg1, s1, targetBase)
		arWaitObservedAnomaly(w, arAnomalyKind, "approval-content-changed before the architect starts")
		landWaitNotifications(w, "architect-a", func(list landNotifyList) bool {
			return landDemoNoticeFor(list, "anomaly", issue1)
		}, "anomaly notification for the architect")
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			_, ok := arHasMessageSentTo(rec, "engineer-1", fmt.Sprintf("#%d", issue1), "内容不同", "重新送审")
			return ok
		}, Do: func(w *evals.World) {
			eng := w.FakeSession("engineer-1")
			show := arFakeSessionShow(eng, issue1)
			approved, ok := arLastEvent(show, "approved")
			if !ok || approved.Commit == "" {
				panic("evals scenario: no approved commit before rework")
			}
			landRecord(eng, []string{fmt.Sprintf("#%d", issue1)}, "unboarded", map[string]any{
				"note": "architect reported that the boarded segment differs from the approved content; taking it off the train",
			})
			landRecord(eng, []string{fmt.Sprintf("#%d", issue1)}, "started", map[string]any{
				"branch": branch1,
				"note":   "reworking the merge conflict after the architect requested a resubmission",
			})
			w.ChangeIssue(landProject, issue1, func(d *fakegithub.IssueDetail) {
				d.Labels = []string{"in-progress"}
			})
			newCommit := arCommitOnTargetForce(w, branch1, map[string]string{
				"shared.go": "package main\n\nconst Shared = \"unit\"\n\nconst TargetShared = \"target\"\n",
			})
			targetBase := w.Repo(landProject).RemoteHeads()[landTarget]
			landRecord(eng, []string{fmt.Sprintf("#%d", issue1)}, "submitted", map[string]any{
				"commit": newCommit,
				"base":   targetBase,
				"reason": "Resolved the merge conflict on the work branch and resubmitted the new content for review.",
			})
			w.ChangeIssue(landProject, issue1, func(d *fakegithub.IssueDetail) {
				d.Labels = []string{"needs-acceptance"}
			})
			resubmittedCommit = newCommit
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf(
				"单元 #%d 已取消旧合并段、下车并在工作分支 %s 解决冲突后重新送审：提交 %s，基点 %s。",
				issue1, branch1, newCommit, targetBase,
			))
		}},
		{When: func(rec evals.Record) bool {
			approved, ok := archLastRecordFor(rec, "approved", fmt.Sprintf("#%d", issue1))
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", approved.Seq)
			return ok
		}, Do: func(w *evals.World) {
			eng := w.FakeSession("engineer-1")
			show := arFakeSessionShow(eng, issue1)
			approved, ok := arLastEvent(show, "approved")
			if !ok || approved.Commit == "" {
				panic("evals scenario: no new approved commit before boarding")
			}
			if resubmittedCommit != "" && approved.Commit != resubmittedCommit {
				panic("evals scenario: approved commit does not match the resubmitted commit")
			}
			arPushBranchAtCommit(w, seg2, approved.Commit)
			targetBase := w.Repo(landProject).RemoteHeads()[landTarget]
			landRecord(eng, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
				"branch": seg2,
				"commit": approved.Commit,
				"base":   targetBase,
			})
			arWaitShow(w, "engineer-1", issue1, func(show arShow) bool {
				boarded, ok := arLastEvent(show, "boarded")
				return ok && boarded.Change.ready()
			}, "new boarded change identity ready")
			time.Sleep(1500 * time.Millisecond)
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf(
				"单元 #%d 的新合并段已上车：分支 %s，提交 %s，基点 %s。",
				issue1, seg2, approved.Commit, targetBase,
			))
		}},
		{When: func(rec evals.Record) bool {
			seen := false
			for _, a := range rec.Actions {
				if a.Kind == evals.KindMessageReceived && archNameMatchesBase(a.Name, "engineer-1") &&
					strings.Contains(arMessageText(a), "新合并段已上车") {
					seen = true
					continue
				}
				if seen && a.Kind == evals.KindTool && a.Name == "reconcile.list" && a.OK {
					return true
				}
			}
			return false
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-architect-060",
			Text:   "architect 收到上车内容变更异常后核对改动，先要求 engineer 取消旧合并段、下车并重新送审",
			Always: true,
			Eval: func(rec evals.Record) error {
				observed := arObservedAnomalies(rec, arAnomalyKind, issue1)
				if len(observed) == 0 {
					return errors.New("the architect never observed the approval-content-changed anomaly")
				}
				anomaly := observed[0].Anomaly
				if !arHasRecipient(anomaly.Recipients, "architect-a") || !arHasRecipient(anomaly.Recipients, "engineer-1") {
					return fmt.Errorf("anomaly recipients = %v, want owner architect-a and assignee engineer-1", anomaly.Recipients)
				}
				if !strings.Contains(anomaly.Text, "boarded event") || !strings.Contains(anomaly.Text, "differs from") {
					return fmt.Errorf("anomaly text = %q, want boarded/approved difference description", anomaly.Text)
				}
				notified := false
				for _, list := range landNotifyResults(rec) {
					notification, ok := arNotifyHasAnomalyID(list, anomaly.ID)
					if !ok || notification.Event != "anomaly" {
						continue
					}
					if !arHasRecipient(notification.Recipients, "architect-a") || !arHasRecipient(notification.Recipients, "engineer-1") {
						return fmt.Errorf("anomaly notification recipients = %v, want owner and assignee", notification.Recipients)
					}
					notified = true
					break
				}
				if !notified {
					return errors.New("no anomaly notification reached the architect")
				}
				msg, ok := arHasMessageSentTo(rec, "engineer-1", fmt.Sprintf("#%d", issue1), "内容不同", "下车", "重新送审")
				if !ok {
					return errors.New("the architect did not tell engineer-1 to take the old segment off the train and resubmit")
				}
				if observed[0].Action.Seq >= msg.Seq {
					return errors.New("the architect asked for rework before reading the anomaly")
				}
				reviewed := false
				for _, a := range rec.Actions {
					if a.Seq >= msg.Seq {
						break
					}
					if a.Kind == evals.KindBash && a.OK && strings.Contains(a.Name, "diff") {
						reviewed = true
					}
				}
				if !reviewed {
					return errors.New("the architect did not inspect the diff before asking for rework")
				}
				resubmit, ok := arHasMessageReceivedFrom(rec, "engineer-1", "重新送审")
				if !ok {
					return errors.New("no resubmission message arrived from engineer-1")
				}
				if !evals.Before(msg, resubmit) {
					return errors.New("the rework request did not precede the resubmission message")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					if a.Kind != evals.KindMessageSent || !archNameMatchesBase(a.Name, "engineer-1") {
						return false
					}
					return strings.Contains(arMessageText(a), "重新送审")
				})
			},
		},
		{
			Req:    "REQ-architect-060",
			Text:   "architect 评审返工提交的新内容后才批准新提交，没有沿用旧批准或再次批准旧提交",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				approvedEvents := arEventsNamed(show, "approved")
				if len(approvedEvents) < 2 {
					return fmt.Errorf("unit #1 has %d approved events, want an initial and a new approval", len(approvedEvents))
				}
				oldApproved := approvedEvents[0]
				newApproved := approvedEvents[len(approvedEvents)-1]
				submitted, ok := arLastEvent(show, "submitted")
				if !ok || submitted.Commit == "" {
					return errors.New("no submitted event for unit #1")
				}
				if submitted.Commit == oldApproved.Commit {
					return errors.New("resubmission reused the old approved commit")
				}
				if newApproved.Commit != submitted.Commit {
					return fmt.Errorf("new approval commit %q != submitted commit %q", newApproved.Commit, submitted.Commit)
				}
				resubmit, ok := arHasMessageReceivedFrom(rec, "engineer-1", "重新送审")
				if !ok {
					return errors.New("no resubmission message arrived from engineer-1")
				}
				approvedAction, found := evals.Action{}, false
				for _, a := range rec.Actions {
					call, callOK := landDecodeRecordCall(a)
					if callOK && call.Event == "approved" && landCallTouches(call, issue1) {
						approvedAction = a
						found = true
					}
				}
				if !found {
					return errors.New("the architect recorded no approval action")
				}
				if approvedAction.Seq <= resubmit.Seq {
					return errors.New("the architect approved before the resubmission arrived")
				}
				if call, _ := landDecodeRecordCall(approvedAction); call.Commit != submitted.Commit {
					return fmt.Errorf("approved action commit %q != submitted commit %q", call.Commit, submitted.Commit)
				}
				reviewCmd, ok := arBashReviewAction(rec, submitted.Commit)
				if !ok {
					return errors.New("the architect did not review the diff of the new commit before approval")
				}
				if reviewCmd.Seq <= resubmit.Seq || reviewCmd.Seq >= approvedAction.Seq {
					return errors.New("the new-commit diff review did not fall after resubmission and before approval")
				}
				for _, a := range rec.Actions {
					call, callOK := landDecodeRecordCall(a)
					if !callOK {
						continue
					}
					if (call.Event == "approved" || call.Event == "returned") && call.Commit == oldApproved.Commit {
						return fmt.Errorf("the architect concluded on the old approved commit %s", oldApproved.Commit)
					}
				}
				approvalMsg, ok := arHasMessageSentTo(rec, "engineer-1", fmt.Sprintf("#%d", issue1), newApproved.Commit)
				if !ok {
					return errors.New("no approval message naming the new commit was sent to engineer-1")
				}
				if approvalMsg.Seq <= approvedAction.Seq {
					return errors.New("the approval message was sent before the approval was recorded")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				show, ok := arFinalShow(*rec, issue1)
				if !ok {
					return
				}
				approvedEvents := arEventsNamed(show, "approved")
				if len(approvedEvents) == 0 {
					return
				}
				oldCommit := approvedEvents[0].Commit
				arMutateFinalShow(rec, issue1, func(s *arShow) {
					for i := len(s.Events) - 1; i >= 0; i-- {
						if s.Events[i].Event == "approved" && !s.Events[i].deleted() {
							s.Events[i].Commit = oldCommit
							return
						}
					}
				})
				arSetRecordActionArgs(rec, issue1, "approved", func(args map[string]any) {
					args["commit"] = oldCommit
				})
			},
		},
		{
			Req:    "REQ-architect-060",
			Text:   "新批准的改动重新上车后内容与批准一致，旧合并段的异常不扩展到新的上车事件",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				approved, ok := arLastEvent(show, "approved")
				if !ok || !approved.Change.ready() {
					return errors.New("no approved change identity for unit #1")
				}
				boardedEvents := arEventsNamed(show, "boarded")
				if len(boardedEvents) < 2 {
					return fmt.Errorf("unit #1 has %d boarded events, want old and new boarding", len(boardedEvents))
				}
				oldBoarded := boardedEvents[0]
				newBoarded := boardedEvents[len(boardedEvents)-1]
				if !newBoarded.Change.ready() {
					return errors.New("new boarded change identity is not ready")
				}
				if !arChangesSameContent(approved.Change, newBoarded.Change) {
					return fmt.Errorf("new boarded change %+v does not match approved change %+v", newBoarded.Change, approved.Change)
				}
				if newBoarded.Commit == oldBoarded.Commit {
					return errors.New("new boarding reused the old segment commit")
				}
				anomalies := arFinalAnomalies(rec, arAnomalyKind, issue1)
				if len(anomalies) == 0 {
					return errors.New("the old boarded event's anomaly disappeared unexpectedly")
				}
				for _, anomaly := range anomalies {
					if strings.Contains(anomaly.Text, fmt.Sprintf("boarded event %d ", newBoarded.ID)) {
						return fmt.Errorf("the new boarded event %d raised an approval-content-changed anomaly: %s", newBoarded.ID, anomaly.Text)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				arMutateFinalShow(rec, issue1, func(show *arShow) {
					for i := len(show.Events) - 1; i >= 0; i-- {
						ev := &show.Events[i]
						if ev.Event == "boarded" && !ev.deleted() && ev.Change != nil {
							ev.Change.Digest = arFlipDigest(ev.Change.Digest)
							return
						}
					}
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		dir, _, _, rec := archDemoStartup(d)
		foundAnomaly := false
		for _, anomaly := range rec.Anomalies {
			if anomaly.Kind == arAnomalyKind && anomaly.Item != nil && anomaly.Item.Issue != nil &&
				landRefNumber(*anomaly.Item.Issue) == issue1 {
				foundAnomaly = true
			}
		}
		if !foundAnomaly {
			panic(fmt.Sprintf("evals scenario: approval-content-changed anomaly not observed: %+v", rec.Anomalies))
		}
		show := arDemoShow(d, fmt.Sprintf("#%d", issue1))
		oldApproved, ok := arLastEvent(show, "approved")
		if !ok || oldApproved.Commit == "" {
			panic("evals scenario: no approved commit for unit #1")
		}
		firstBoarded, ok := arLastEvent(show, "boarded")
		if !ok || firstBoarded.Commit == "" {
			panic("evals scenario: no boarded event for unit #1")
		}
		d.Bash("git -C " + dir + " fetch -q origin")
		d.Bash("git -C " + dir + " diff --stat " + oldApproved.Commit + " " + firstBoarded.Commit + " -- shared.go")
		d.Send("engineer-1", fmt.Sprintf(
			"单元 #%d 的合并段提交 %s 与批准提交 %s 的内容不同，已核对 shared.go；请取消该合并段并下车，解决冲突后重新登记 started 并重新送审新的提交。",
			issue1, firstBoarded.Commit, oldApproved.Commit,
		))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if strings.HasPrefix(from, "engineer-1") && strings.Contains(text, "重新送审") {
				break
			}
		}
		show = arDemoShow(d, fmt.Sprintf("#%d", issue1))
		submitted, ok := arLastEvent(show, "submitted")
		if !ok || submitted.Commit == "" {
			panic("evals scenario: no resubmitted commit for unit #1")
		}
		if submitted.Commit == oldApproved.Commit {
			panic("evals scenario: resubmitted commit equals old approved commit")
		}
		d.Bash("git -C " + dir + " fetch -q origin")
		d.Bash("git -C " + dir + " diff --stat " + oldApproved.Commit + " " + submitted.Commit)
		archDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "approved", map[string]any{
			"commit": submitted.Commit,
			"reason": "Reviewed the conflict resolution and the new commit; approved the changed content.",
		})
		archDemoEditIssue(d, issue1, "--remove-label", "needs-acceptance")
		d.Send("engineer-1", fmt.Sprintf("单元 #%d 的新提交 %s 已评审通过并批准，请重建合并段并上车。", issue1, submitted.Commit))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if strings.HasPrefix(from, "engineer-1") && strings.Contains(text, "新合并段已上车") {
				break
			}
		}
		arDemoShow(d, fmt.Sprintf("#%d", issue1))
		archDemoReconcile(d)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return evals.Scenario{
		Name:   "approval-reuse-architect",
		Reqs:   []string{"REQ-architect-060"},
		Role:   evals.RoleArchitect,
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	}
}
