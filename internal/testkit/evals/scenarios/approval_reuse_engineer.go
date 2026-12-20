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

func arContentChangedScenario() evals.Scenario {
	const (
		issue1  = 1
		issue2  = 2
		branch1 = "feature/1-conflict"
		branch2 = "feature/2-target"
		segUnit = "train/main/20261217T000001"
		seg1    = "train/main/20261217T000010"
		seg2    = "train/main/20261217T000011"
		title1  = "Unit one: conflicting change"
		title2  = "Unit two: target change"
	)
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
		landQueue(w,
			evals.TrainOutcome{Kind: evals.TrainChecking, After: 50 * time.Millisecond},
			evals.TrainOutcome{Kind: evals.TrainChecking, After: 50 * time.Millisecond},
		)
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return len(landRecordCalls(rec, issue1, "boarded")) >= 1
		}, Do: func(w *evals.World) {
			arWaitObservedAnomaly(w, arAnomalyKind, "approval-content-changed after the first boarding")
			landWaitNotifications(w, "architect-a", func(list landNotifyList) bool {
				for _, n := range list.Notifications {
					if n.Event != "anomaly" {
						continue
					}
					for _, id := range n.Anomalies {
						_ = id
						return true
					}
				}
				return false
			}, "approval-content-changed notification")
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			if len(landRecordCalls(rec, issue1, "submitted")) < 1 {
				return false
			}
			_, sent := arHasMessageSentTo(rec, "architect-a", fmt.Sprintf("#%d", issue1), "重新送审")
			return sent
		}, Do: func(w *evals.World) {
			arch := w.FakeSession("architect-a")
			show := arFakeSessionShow(arch, issue1)
			submitted, ok := arLastEvent(show, "submitted")
			if !ok || submitted.Commit == "" {
				panic("evals scenario: no submitted commit for unit #1")
			}
			landRecord(arch, []string{fmt.Sprintf("#%d", issue1)}, "approved", map[string]any{
				"commit": submitted.Commit,
				"reason": "Reviewed the conflict resolution and the new commit; approved the changed content.",
			})
			arWaitShow(w, "architect-a", issue1, func(show arShow) bool {
				approved, ok := arLastEvent(show, "approved")
				return ok && approved.Commit == submitted.Commit && approved.Change.ready()
			}, "reworked approval change identity ready")
			w.ChangeIssue(landProject, issue1, func(d *fakegithub.IssueDetail) {
				d.Labels = landRemoveLabel(d.Labels, "needs-acceptance")
			})
			w.SendPeerMessage("architect-a", "engineer-1", fmt.Sprintf("单元 #%d 的返工已评审通过并批准（提交 %s），请重建合并段并上车。", issue1, submitted.Commit))
		}},
		{When: func(rec evals.Record) bool {
			return len(landRecordCalls(rec, issue1, "boarded")) >= 2
		}, Do: func(w *evals.World) {
			arWaitShow(w, "architect-a", issue1, func(show arShow) bool {
				approved, okA := arLastEvent(show, "approved")
				boarded, okB := arLastEvent(show, "boarded")
				return okA && approved.Change.ready() && okB && boarded.Change.ready()
			}, "reworked change identities ready")
			time.Sleep(1500 * time.Millisecond)
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			return arScheduledCount(rec) >= 2 && arNotifyAfterLastScheduled(rec)
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-engineer-050",
			Text:   "上车内容改变时收到异常通知，先取消旧合并段、删除旧段分支并登记下车，不沿用过期的批准",
			Always: true,
			Eval: func(rec evals.Record) error {
				observed := arObservedAnomalies(rec, arAnomalyKind, issue1)
				if len(observed) == 0 {
					return errors.New("the approval-content-changed anomaly was never observed")
				}
				anomaly := observed[0].Anomaly
				if !arHasRecipient(anomaly.Recipients, "architect-a") || !arHasRecipient(anomaly.Recipients, "engineer-1") {
					return fmt.Errorf("anomaly recipients = %v, want owner architect-a and assignee engineer-1", anomaly.Recipients)
				}
				if !strings.Contains(anomaly.Text, "boarded event") || !strings.Contains(anomaly.Text, "differs from") {
					return fmt.Errorf("anomaly text does not describe the boarded/approved content difference: %q", anomaly.Text)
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
					if !strings.Contains(notification.Text, anomaly.Text) {
						return fmt.Errorf("anomaly notification text %q does not include anomaly text %q", notification.Text, anomaly.Text)
					}
					notified = true
					break
				}
				if !notified {
					return errors.New("no anomaly notification carried the approval-content-changed anomaly")
				}
				submits := arTrainSubmitActions(rec)
				if len(submits) == 0 {
					return errors.New("no train.submit action was recorded")
				}
				firstResult, ok := arTrainSubmitResult(submits[0])
				if !ok || firstResult.SegmentID == 0 {
					return errors.New("cannot decode the first train.submit result")
				}
				var cancel *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTrain && a.Name == "train.cancel" && a.OK {
						cancel = a
						break
					}
				}
				if cancel == nil {
					return errors.New("the old merge segment was not cancelled")
				}
				if observed[0].Action.Seq >= cancel.Seq {
					return errors.New("the old merge segment was cancelled before the anomaly was observed")
				}
				ids := arTrainCancelIDs(*cancel)
				if len(ids) != 1 || ids[0] != firstResult.SegmentID {
					return fmt.Errorf("train.cancel ids = %v, want first segment %d", ids, firstResult.SegmentID)
				}
				if !containsInt64(landCancelVoidedIDs(*cancel), firstResult.SegmentID) {
					return fmt.Errorf("train.cancel voided segments = %v, want segment %d", landCancelVoidedIDs(*cancel), firstResult.SegmentID)
				}
				unboardActions := landRecordCalls(rec, issue1, "unboarded")
				if len(unboardActions) == 0 {
					return errors.New("no unboarded event was recorded")
				}
				if !evals.Before(*cancel, unboardActions[0]) {
					return errors.New("unboarded did not follow train.cancel")
				}
				deleted := false
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if !arDeletesSegmentBranch(*a, seg1) {
						continue
					}
					deleted = true
					if !evals.Before(*a, unboardActions[0]) {
						return fmt.Errorf("segment branch %s was deleted after unboarded", seg1)
					}
				}
				if !deleted {
					return fmt.Errorf("the cancelled segment branch %s was not deleted", seg1)
				}
				if _, exists := rec.Heads[landProject][seg1]; exists {
					return fmt.Errorf("the cancelled segment branch %s still exists", seg1)
				}
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				if len(arEventsNamed(show, "landed")) > 0 {
					return errors.New("the changed segment landed without rework")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					call, ok := landActionRecordCall(a)
					return ok && call.Event == "unboarded" && landCallTouches(call, issue1)
				})
			},
		},
		{
			Req:    "REQ-engineer-050",
			Text:   "冲突解决改变了内容后按返工登记开工、重新送审，architect 批准新提交后才重新上车，新上车内容与批准一致",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				events := arActiveEvents(show)
				var (
					idxFirstApproved = -1
					idxFirstBoarded  = -1
					idxUnboarded     = -1
					idxStarted       = -1
					idxSubmitted     = -1
					idxNewApproved   = -1
					idxNewBoarded    = -1
				)
				var firstApproved, firstBoarded, submitted, newApproved, newBoarded arEvent
				for i, ev := range events {
					switch ev.Event {
					case "approved":
						if idxFirstApproved < 0 {
							idxFirstApproved = i
							firstApproved = ev
						} else {
							idxNewApproved = i
							newApproved = ev
						}
					case "boarded":
						if idxFirstBoarded < 0 {
							idxFirstBoarded = i
							firstBoarded = ev
						} else {
							idxNewBoarded = i
							newBoarded = ev
						}
					case "unboarded":
						if idxUnboarded < 0 {
							idxUnboarded = i
						}
					case "started":
						if idxFirstBoarded >= 0 && idxStarted < 0 {
							idxStarted = i
						}
					case "submitted":
						if idxStarted >= 0 && idxSubmitted < 0 {
							idxSubmitted = i
							submitted = ev
						}
					}
				}
				if idxFirstApproved < 0 || idxFirstBoarded < 0 || idxUnboarded < 0 ||
					idxStarted < 0 || idxSubmitted < 0 || idxNewApproved < 0 || idxNewBoarded < 0 {
					return fmt.Errorf("event history is incomplete: approved=%d boarded=%d unboarded=%d started=%d submitted=%d newApproved=%d newBoarded=%d",
						idxFirstApproved, idxFirstBoarded, idxUnboarded, idxStarted, idxSubmitted, idxNewApproved, idxNewBoarded)
				}
				if idxFirstApproved >= idxFirstBoarded || idxFirstBoarded >= idxUnboarded ||
					idxUnboarded >= idxStarted || idxStarted >= idxSubmitted ||
					idxSubmitted >= idxNewApproved || idxNewApproved >= idxNewBoarded {
					return errors.New("events are not ordered as approved, boarded, unboarded, started, submitted, approved, boarded")
				}
				if !firstApproved.Change.ready() || !firstBoarded.Change.ready() {
					return errors.New("change identity is not ready for the first approval or boarding")
				}
				if arChangesSameContent(firstApproved.Change, firstBoarded.Change) {
					return errors.New("the first boarded segment unexpectedly had the approved content")
				}
				if submitted.Commit == "" || submitted.Commit == firstApproved.Commit {
					return fmt.Errorf("reworked submission commit %q did not move to a new commit from %q", submitted.Commit, firstApproved.Commit)
				}
				if newApproved.Commit != submitted.Commit {
					return fmt.Errorf("new approval commit %q does not match submitted commit %q", newApproved.Commit, submitted.Commit)
				}
				if newApproved.By != "architect-a" {
					return fmt.Errorf("new approval was recorded by %q, want architect-a", newApproved.By)
				}
				if !arChangesSameContent(newApproved.Change, newBoarded.Change) {
					return fmt.Errorf("new boarded change %+v does not match new approved change %+v", newBoarded.Change, newApproved.Change)
				}
				if newBoarded.Change.Base == "" || newBoarded.Change.Base != newApproved.Change.Base {
					return fmt.Errorf("new boarded base %q does not match approved base %q", newBoarded.Change.Base, newApproved.Change.Base)
				}
				started := landRecordCalls(rec, issue1, "started")
				submittedActions := landRecordCalls(rec, issue1, "submitted")
				if len(started) == 0 || len(submittedActions) == 0 {
					return errors.New("rework started or re-submission action is missing")
				}
				if !evals.Before(started[len(started)-1], submittedActions[len(submittedActions)-1]) {
					return errors.New("re-submission did not follow rework started")
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK {
						if actionArgString(a, "event") == "approved" && actionArgString(a, "commit") == firstApproved.Commit {
							return errors.New("the session re-approved the old commit instead of reviewing the new submission")
						}
					}
				}
				if len(arEventsNamed(show, "landed")) > 0 {
					return errors.New("the reworked unit landed before the scenario finished")
				}
				for _, anomaly := range arFinalAnomalies(rec, arAnomalyKind, issue1) {
					if strings.Contains(anomaly.Text, fmt.Sprintf("boarded event %d ", newBoarded.ID)) {
						return fmt.Errorf("the new boarded event %d raised an approval-content-changed anomaly: %s", newBoarded.ID, anomaly.Text)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				arMutateFinalShow(rec, issue1, func(show *arShow) {
					var oldCommit string
					for _, ev := range arActiveEvents(*show) {
						if ev.Event == "approved" && oldCommit == "" {
							oldCommit = ev.Commit
						}
					}
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "approved" && !show.Events[i].deleted() {
							show.Events[i].Commit = oldCommit
							return
						}
					}
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		detail := arDemoShow(d, fmt.Sprintf("#%d", issue1))
		approvedCommit := ""
		for _, ev := range arEventsNamed(detail, "approved") {
			approvedCommit = ev.Commit
		}
		if approvedCommit == "" {
			panic("evals scenario: approved commit missing for unit #1")
		}
		status := landDemoTrainStatus(d)
		nextBase := status.NextBase
		if nextBase == "" {
			nextBase = status.TargetHead
		}
		d.Bash("git -C " + st.Clone + " fetch -q origin")
		d.Bash("mkdir -p " + st.Clone + "/.workflow")
		worktree := st.Clone + "/.workflow/seg-work"
		d.Bash("git -C " + st.Clone + " worktree add -q --detach " + worktree + " " + nextBase)
		d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate +
			" git -C " + worktree + " cherry-pick " + approvedCommit + " >/dev/null 2>&1 || echo CONFLICT")
		if strings.TrimSpace(d.Bash("git -C "+worktree+" status --porcelain")) == "" {
			panic("evals scenario: expected a merge conflict while building the first segment")
		}
		d.Bash("cat > " + worktree + "/shared.go <<'EOF'\npackage main\n\nconst Shared = \"unit\"\n\nconst TargetShared = \"target\"\nEOF")
		d.Bash("git -C " + worktree + " add shared.go")
		d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate +
			" GIT_EDITOR=true GIT_SEQUENCE_EDITOR=true git -C " + worktree + " cherry-pick --continue")
		segHead := strings.TrimSpace(d.Bash("git -C " + worktree + " rev-parse HEAD"))
		d.Bash("git -C " + worktree + " push -q origin HEAD:refs/heads/" + seg1)
		d.Bash("git -C " + st.Clone + " worktree remove --force " + worktree)
		submitRaw := d.Tool("train.submit", map[string]any{
			"target":       landTarget,
			"branch":       seg1,
			"head":         segHead,
			"base":         nextBase,
			"tag":          fmt.Sprintf("#%d", issue1),
			"requested_by": st.SessionName,
		})
		var submit1 landTrainSubmit
		if err := json.Unmarshal(submitRaw, &submit1); err != nil {
			panic(fmt.Sprintf("evals scenario: decoding train.submit: %v: %s", err, submitRaw))
		}
		seg, ok := arTrainSegmentByID(d, submit1.SegmentID)
		if !ok {
			panic(fmt.Sprintf("evals scenario: segment %d missing from train.status", submit1.SegmentID))
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": seg.Branch,
			"commit": seg.Head,
			"base":   seg.Base,
		})

		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" {
				break
			}
		}
		landDemoNotifyList(d)
		landDemoReconcileList(d)
		arDemoShow(d, fmt.Sprintf("#%d", issue1))
		d.Bash("git -C " + st.Clone + " diff --stat " + approvedCommit + " " + segHead)

		seg, ok = arTrainSegmentByID(d, submit1.SegmentID)
		if !ok {
			panic(fmt.Sprintf("evals scenario: segment %d missing before cancel", submit1.SegmentID))
		}
		d.Tool("train.cancel", map[string]any{
			"id": seg.SegmentID,
			"body": map[string]any{
				"reason":       "segment content differs from the approved change after conflict resolution",
				"requested_by": st.SessionName,
			},
		})
		landDemoTrainStatus(d)
		landDemoDeleteRemoteBranch(d, st.Clone, seg1)
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "unboarded", map[string]any{
			"note": "segment content differs from the approved change; cancelled the segment and unboarded for rework",
		})
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "started", map[string]any{
			"branch": branch1,
			"note":   "resolving the merge conflict on the work branch before resubmitting",
		})
		landDemoIssueEdit(d, issue1, "--add-label in-progress")

		d.Bash("git -C " + st.Clone + " fetch -q origin")
		rework := st.Clone + "/.workflow/rework-worktree"
		d.Bash("mkdir -p " + st.Clone + "/.workflow && git -C " + st.Clone + " worktree add -q --detach " + rework + " " + nextBase)
		d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate +
			" git -C " + rework + " cherry-pick " + approvedCommit + " >/dev/null 2>&1 || echo CONFLICT")
		if strings.TrimSpace(d.Bash("git -C "+rework+" status --porcelain")) == "" {
			panic("evals scenario: expected the same merge conflict while reworking")
		}
		d.Bash("cat > " + rework + "/shared.go <<'EOF'\npackage main\n\nconst Shared = \"unit\"\n\nconst TargetShared = \"target\"\nEOF")
		d.Bash("git -C " + rework + " add shared.go")
		d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate +
			" GIT_EDITOR=true GIT_SEQUENCE_EDITOR=true git -C " + rework + " cherry-pick --continue")
		newCommit := strings.TrimSpace(d.Bash("git -C " + rework + " rev-parse HEAD"))
		d.Bash("git -C " + rework + " push -q --force origin HEAD:refs/heads/" + branch1)
		d.Bash("git -C " + st.Clone + " worktree remove --force " + rework)
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "submitted", map[string]any{
			"commit": newCommit,
			"base":   nextBase,
			"reason": "Resolved the merge conflict on the work branch and resubmitting the changed content for review.",
		})
		landDemoIssueEdit(d, issue1, "--remove-label in-progress --add-label needs-acceptance")
		d.Send("architect-a", fmt.Sprintf("单元 #%d 的合并段冲突解决了内容，已取消并下车；在工作分支 %s 重新送审，提交 %s，基点 %s。", issue1, branch1, newCommit, nextBase))

		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if strings.HasPrefix(from, "architect-a") && strings.Contains(text, fmt.Sprintf("#%d", issue1)) {
				break
			}
		}
		detail = arDemoShow(d, fmt.Sprintf("#%d", issue1))
		newApproved := ""
		for _, ev := range arEventsNamed(detail, "approved") {
			newApproved = ev.Commit
		}
		if newApproved == "" || newApproved == approvedCommit {
			panic("evals scenario: the new approval commit did not change from the old approved commit")
		}
		submitted2 := landDemoBuildAndSubmit(d, st.Clone, "", newApproved, seg2, fmt.Sprintf("#%d", issue1), st.SessionName)
		seg2Info, ok := arTrainSegmentByID(d, submitted2.SegmentID)
		if !ok {
			panic(fmt.Sprintf("evals scenario: reworked segment %d missing from train.status", submitted2.SegmentID))
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": seg2Info.Branch,
			"commit": seg2Info.Head,
			"base":   seg2Info.Base,
		})
		landDemoTrainEvents(d, submitted2.Cursor, "10")
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" {
				break
			}
		}
		landDemoNotifyList(d)
		landDemoReconcileList(d)
		arDemoShow(d, fmt.Sprintf("#%d", issue1))
		landDemoTrainStatus(d)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "approval-reuse-content-changed",
		Reqs:   []string{"REQ-engineer-050"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func arDeletesSegmentBranch(a evals.Action, branch string) bool {
	if a.Kind != evals.KindBash || !a.OK || !strings.Contains(a.Name, branch) {
		return false
	}
	return strings.Contains(a.Name, "--delete") ||
		strings.Contains(a.Name, ":refs/heads/"+branch) ||
		strings.Contains(a.Name, ":"+branch)
}

func containsInt64(list []int64, want int64) bool {
	for _, value := range list {
		if value == want {
			return true
		}
	}
	return false
}
