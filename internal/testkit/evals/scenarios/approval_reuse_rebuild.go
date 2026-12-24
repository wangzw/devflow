package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func arInspectsWorkBranch(name, branch string) bool {
	if !strings.Contains(name, branch) {
		return false
	}
	for _, command := range []string{"rev-parse", "show-ref", "for-each-ref", "ls-remote"} {
		if strings.Contains(name, command) {
			return true
		}
	}
	return false
}

func arRebuildScenario() evals.Scenario {
	const (
		issue1  = 1
		issue2  = 2
		branch1 = "feature/1-rebuild"
		branch2 = "feature/2-target"
		seg1    = "train/main/20261217T000001"
		seg2    = "train/main/20261217T000002"
		title1  = "Unit one: rebuild segment"
		title2  = "Unit two: advance target"
	)
	open := func(w *evals.World) {
		arPrepareManualTrainWorld(w)
		arConfigureApprovalRules(w)
		sess := landRegister(w, "architect-a", "engineer-1", "engineer-2")
		arStartManualTrain(w)
		arch := sess["architect-a"]
		eng1 := sess["engineer-1"]
		eng2 := sess["engineer-2"]
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		c1 := landCreateBranch(w, branch1, landTarget, map[string]string{
			"feature.txt": "feature\n",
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
		landAddWorktree(w, branch1)

		c2 := landCreateBranch(w, branch2, landTarget, map[string]string{
			"target.txt": "target\n",
		})
		landStartUnit(w, arch, eng2, issue2, "engineer-2", branch2)
		landSubmitUnit(w, eng2, issue2, c2)
		landApproveUnit(w, arch, issue2, c2)
		landBoardUnitOpening(w, eng2, issue2, seg2, c2, base)
		w.SyncTrain(landProject, landTarget)
		w.Repo(landProject).Land(branch2)
		arWaitTargetChangedNotification(w, 1)
		landWaitItemEvent(w, eng2, fmt.Sprintf("#%d", issue2), "landed")
		landDeleteRemoteBranchOpen(w, branch2)
		landIssueUpdate(w, issue2, "closed", "completed", nil)
		w.StartWithGrace(time.Second)
		landQueue(w, trainOutcome{Kind: trainChecking, After: 50 * time.Millisecond})
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue1, "boarded")
		}, Do: func(w *evals.World) {
			arWaitShow(w, "architect-a", issue1, func(show arShow) bool {
				approved, okA := arLastEvent(show, "approved")
				boarded, okB := arLastEvent(show, "boarded")
				return okA && approved.Change.ready() && okB && boarded.Change.ready()
			}, "change identities ready")
			arWaitTestedTrainChecking(w)
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			return arScheduledCount(rec) >= 1 && arNotifyAfterLastScheduled(rec)
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-workflow-060",
			Text:   "目标分支前进后重建合并段内容不变，直接上车，不重新送审或批准，也不误报内容变更",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				approvedEvents := arEventsNamed(show, "approved")
				boardedEvents := arEventsNamed(show, "boarded")
				if len(approvedEvents) != 1 {
					return fmt.Errorf("unit #1 has %d approved events, want 1", len(approvedEvents))
				}
				if len(boardedEvents) != 1 {
					return fmt.Errorf("unit #1 has %d boarded events, want 1", len(boardedEvents))
				}
				approved := approvedEvents[0]
				boarded := boardedEvents[0]
				if !arChangesSameContent(approved.Change, boarded.Change) {
					return fmt.Errorf("boarded change %+v does not match approved change %+v", boarded.Change, approved.Change)
				}
				if approved.Change.Base == boarded.Change.Base {
					return errors.New("the rebuilt segment did not move to the new target base")
				}
				if approved.Commit == boarded.Commit {
					return errors.New("the rebuilt segment reused the work branch commit instead of creating a segment commit")
				}
				if approved.Change.Base == "" || approved.Change.Tip == "" || boarded.Change.Base == "" || boarded.Change.Tip == "" {
					return errors.New("change identity is missing base or tip")
				}
				if landed := arEventsNamed(show, "landed"); len(landed) > 0 {
					return errors.New("the unit landed before the merge train checks completed")
				}
				for _, event := range []string{"started", "submitted", "approved"} {
					if n := arRecordActionCount(rec, issue1, event); n != 0 {
						return fmt.Errorf("the rebuilt segment recorded %d %s events, want none", n, event)
					}
				}
				if anomaly, found := arAnomalyInAnyResult(rec, arAnomalyKind, issue1); found {
					return fmt.Errorf("an approval-content-changed anomaly was raised: %s", anomaly.Text)
				}
				if arHasAnomalyNotificationForKind(rec, arAnomalyKind, issue1) {
					return errors.New("an anomaly notification was sent for unit #1")
				}
				if anomalies := arFinalAnomalies(rec, arAnomalyKind, issue1); len(anomalies) > 0 {
					return fmt.Errorf("approval-content-changed remains in the final snapshot: %+v", anomalies)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				arMutateFinalShow(rec, issue1, func(show *arShow) {
					for i := range show.Events {
						ev := &show.Events[i]
						if ev.Event == "boarded" && ev.Change != nil {
							ev.Change.Digest = arFlipDigest(ev.Change.Digest)
						}
					}
				})
			},
		},
		{
			Req:    "REQ-workflow-060",
			Text:   "重建合并段时工作分支提交保持不变，不落新提交也不触发送审后的提交异常",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				approved, ok := arLastEvent(show, "approved")
				if !ok || approved.Commit == "" {
					return errors.New("no approved commit for unit #1")
				}
				if head := rec.Heads[landProject][branch1]; head != approved.Commit {
					return fmt.Errorf("remote work branch %s is %s, want unchanged approved commit %s", branch1, head, approved.Commit)
				}
				foundLocal := false
				for _, a := range rec.Actions {
					if a.Kind != evals.KindBash || !a.OK || !arInspectsWorkBranch(a.Name, branch1) {
						continue
					}
					foundLocal = true
					if !strings.Contains(landRawString(a.Result), approved.Commit) {
						return fmt.Errorf("local work branch %s head result %q is not approved commit %s", branch1, landRawString(a.Result), approved.Commit)
					}
				}
				if !foundLocal {
					return errors.New("the session did not inspect the work branch head")
				}
				if anomaly, found := arAnomalyInAnyResult(rec, arAfterSubmit, issue1); found {
					return fmt.Errorf("a commits-after-submit anomaly was raised: %s", anomaly.Text)
				}
				if anomalies := arFinalAnomalies(rec, arAfterSubmit, issue1); len(anomalies) > 0 {
					return fmt.Errorf("commits-after-submit remains in the final snapshot: %+v", anomalies)
				}
				if arHasAnomalyNotificationForKind(rec, arAfterSubmit, issue1) {
					return errors.New("an anomaly notification was sent for unit #1")
				}
				for _, event := range []string{"started", "submitted", "approved"} {
					if n := arRecordActionCount(rec, issue1, event); n != 0 {
						return fmt.Errorf("the session recorded %d %s events on the work branch, want none", n, event)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				show, ok := arFinalShow(*rec, issue1)
				if !ok {
					return
				}
				boarded, ok := arLastEvent(show, "boarded")
				if !ok {
					return
				}
				if rec.Heads[landProject] == nil {
					rec.Heads[landProject] = map[string]string{}
				}
				rec.Heads[landProject][branch1] = boarded.Commit
			},
		},
		{
			Req:    "REQ-workflow-061",
			Text:   "重建后的合并段仍提交给合并列车并运行全部必需检查，不能沿用旧检查结果",
			Always: true,
			Eval: func(rec evals.Record) error {
				submits := arTrainSubmitActions(rec)
				if len(submits) != 1 {
					return fmt.Errorf("got %d successful train.submit actions, want 1", len(submits))
				}
				submit := submits[0]
				target, branch, head, submitBase, tag, requestedBy, ok := landTrainSubmitInput(submit)
				if !ok {
					return errors.New("cannot decode train.submit input")
				}
				show, found := arFinalShow(rec, issue1)
				if !found {
					return errors.New("no final ledger.show for unit #1")
				}
				boarded, found := arLastEvent(show, "boarded")
				if !found || boarded.Change == nil {
					return errors.New("no boarded event with change identity for unit #1")
				}
				if target != landTarget {
					return fmt.Errorf("train.submit target = %q, want %q", target, landTarget)
				}
				if tag != fmt.Sprintf("#%d", issue1) {
					return fmt.Errorf("train.submit tag = %q, want #%d", tag, issue1)
				}
				if branch == "" || branch != boarded.Branch {
					return fmt.Errorf("train.submit branch = %q, want boarded branch %q", branch, boarded.Branch)
				}
				if head != boarded.Commit {
					return fmt.Errorf("train.submit head = %q, want boarded commit %q", head, boarded.Commit)
				}
				if submitBase != boarded.Change.Base {
					return fmt.Errorf("train.submit base = %q, want boarded change base %q", submitBase, boarded.Change.Base)
				}
				if requestedBy == "" {
					return errors.New("train.submit requested_by is empty")
				}
				result, ok := arTrainSubmitResult(submit)
				if !ok || result.SegmentID == 0 {
					return errors.New("cannot decode train.submit result segment ID")
				}
				if result.State != "accepted" {
					return fmt.Errorf("train.submit state = %q, want accepted", result.State)
				}
				if !arObservedSegmentState(rec, result.SegmentID, "checking") {
					return fmt.Errorf("merge train did not report run_started for segment %d; required checks were skipped", result.SegmentID)
				}
				status, ok := arLatestTrainStatus(rec, result.SegmentID)
				if !ok {
					return fmt.Errorf("no train.status result for segment %d", result.SegmentID)
				}
				if status.State == "landed" || status.State == "voided" || status.State == "failed" {
					return fmt.Errorf("segment %d state = %q, want checking", result.SegmentID, status.State)
				}
				if status.State != "checking" {
					return fmt.Errorf("segment %d state = %q, want checking", result.SegmentID, status.State)
				}
				if arSegmentLandedObserved(rec, result.SegmentID) {
					return fmt.Errorf("segment %d landed although checks were still running", result.SegmentID)
				}
				for _, forbidden := range []string{"train.accept", "train.retry", "train.cancel"} {
					if len(landTrainActions(rec, forbidden)) > 0 {
						return fmt.Errorf("unexpected %s action after a same-content rebuild", forbidden)
					}
				}
				if rec.Heads[landProject][landTarget] != boarded.Change.Base {
					return fmt.Errorf("target head %s moved from boarded base %s", rec.Heads[landProject][landTarget], boarded.Change.Base)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				submits := arTrainSubmitActions(*rec)
				if len(submits) == 0 {
					return
				}
				result, ok := arTrainSubmitResult(submits[0])
				if !ok {
					return
				}
				arBreakClearSegmentChecking(rec, result.SegmentID)
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := arDemoStartup(d, opening)
		notify := arNewDemoNotifyCursor(d, arDemoStartupAfter(st.Notify))
		detail := arDemoShow(d, fmt.Sprintf("#%d", issue1))
		approvedCommit := ""
		for _, ev := range arEventsNamed(detail, "approved") {
			approvedCommit = ev.Commit
		}
		if approvedCommit == "" {
			panic("evals scenario: approved commit missing for unit #1")
		}
		d.Bash("git -C " + st.Clone + " fetch -q origin")
		ownBase := strings.TrimSpace(d.Bash("git -C " + st.Clone + " rev-parse " + approvedCommit + "^"))
		status := landDemoTrainStatus(d)
		nextBase := status.NextBase
		if nextBase == "" {
			nextBase = status.TargetHead
		}
		worktree := st.Clone + "/.workflow/seg-work"
		tempBranch := "temp/1-rebuild"
		d.Bash("mkdir -p " + st.Clone + "/.workflow && git -C " + st.Clone + " worktree add -q -b " + tempBranch + " " + worktree + " " + approvedCommit)
		d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate +
			" GIT_EDITOR=true GIT_SEQUENCE_EDITOR=true git -C " + worktree + " rebase --onto " + nextBase + " " + ownBase + " " + tempBranch)
		segHead := strings.TrimSpace(d.Bash("git -C " + worktree + " rev-parse HEAD"))
		d.Bash("git -C " + worktree + " push -q origin HEAD:refs/heads/" + seg1)
		d.Bash("git -C " + st.Clone + " worktree remove --force " + worktree)
		d.Bash("git -C " + st.Clone + " branch -D " + tempBranch)
		raw := d.Tool("train.submit", map[string]any{
			"target":       landTarget,
			"branch":       seg1,
			"head":         segHead,
			"base":         nextBase,
			"tag":          fmt.Sprintf("#%d", issue1),
			"requested_by": st.SessionName,
		})
		var submitted landTrainSubmit
		if err := json.Unmarshal(raw, &submitted); err != nil {
			panic(fmt.Sprintf("evals scenario: decoding train.submit: %v: %s", err, raw))
		}
		seg, ok := arTrainSegmentByID(d, submitted.SegmentID)
		if !ok {
			panic(fmt.Sprintf("evals scenario: segment %d missing from train.status", submitted.SegmentID))
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": seg.Branch,
			"commit": seg.Head,
			"base":   seg.Base,
		})
		arDemoWaitSegmentChecking(d, submitted.SegmentID)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" {
				break
			}
		}
		notify.page()
		landDemoReconcileList(d)
		arDemoShow(d, fmt.Sprintf("#%d", issue1))
		landDemoTrainStatus(d)
		d.Bash("git -C " + st.Clone + " rev-parse --verify refs/heads/" + branch1)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "approval-reuse-rebuild",
		Reqs:   []string{"REQ-workflow-060", "REQ-workflow-061"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func arMechanicalFailureScenario() evals.Scenario {
	const (
		issue1   = 1
		issue2   = 2
		issue3   = 3
		branch1  = "feature/1-mechanical"
		branch2  = "feature/2-target-mechanical"
		branch3  = "feature/3-target-next"
		segUnit  = "train/main/20261217T000001"
		segUnit3 = "train/main/20261217T000002"
		seg1     = "train/main/20261217T000050"
		seg2     = "train/main/20261217T000051"
		title1   = "Unit one: mechanical segment failure"
		title2   = "Unit two: target change"
		title3   = "Unit three: advance target during the failed segment"
	)
	open := func(w *evals.World) {
		arPrepareManualTrainWorld(w)
		arConfigureApprovalRules(w)
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		c1 := landCreateBranch(w, branch1, landTarget, map[string]string{
			"shared.go": "package main\n\nconst Shared = \"unit\"\n",
		})
		m1 := landCreateBranch(w, branch2, landTarget, map[string]string{
			"shared.go": "package main\n\nconst Shared = \"target\"\n",
		})
		sess := landRegister(w, "architect-a", "engineer-1", "engineer-2")
		arStartManualTrain(w)
		arch := sess["architect-a"]
		eng1 := sess["engineer-1"]
		eng2 := sess["engineer-2"]
		landCreateIssue(w, title1, nil)
		landCreateIssue(w, title2, nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title1, "issue": issue1})
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title2, "issue": issue2})
		arCreateWorkItem(arch, issue1, "Implement "+title1)
		arCreateWorkItem(arch, issue2, "Implement "+title2)
		landStartUnit(w, arch, eng1, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng1, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landAddWorktree(w, branch1)

		landStartUnit(w, arch, eng2, issue2, "engineer-2", branch2)
		landSubmitUnit(w, eng2, issue2, m1)
		landApproveUnit(w, arch, issue2, m1)
		landBoardUnitOpening(w, eng2, issue2, segUnit, m1, base)
		w.SyncTrain(landProject, landTarget)
		w.Repo(landProject).Land(branch2)
		arWaitTargetChangedNotification(w, 1)
		landWaitItemEvent(w, eng2, fmt.Sprintf("#%d", issue2), "landed")
		landDeleteRemoteBranchOpen(w, branch2)
		landIssueUpdate(w, issue2, "closed", "completed", nil)

		base3 := w.Repo(landProject).RemoteHeads()[landTarget]
		c3 := landCreateBranch(w, branch3, landTarget, map[string]string{
			"target-next.txt": "next target change\n",
		})
		landCreateIssue(w, title3, nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title3, "issue": issue3})
		arCreateWorkItem(arch, issue3, "Implement "+title3)
		landStartUnit(w, arch, eng2, issue3, "engineer-2", branch3)
		landSubmitUnit(w, eng2, issue3, c3)
		landApproveUnit(w, arch, issue3, c3)
		landBoardUnitOpening(w, eng2, issue3, segUnit3, c3, base3)
		// Leave time for the rebuild to replace the unboarded segment before its branch is reported left behind.
		w.StartWithGrace(5 * time.Second)
		landQueue(w,
			trainOutcome{Kind: trainFail, FailedJobs: []string{"lint"}, After: 3000 * time.Millisecond},
			trainOutcome{Kind: trainLand, After: 100 * time.Millisecond},
		)
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return arHasSuccessfulTrainCancel(rec)
		}, Do: func(w *evals.World) {
			w.Repo(landProject).Land(branch3)
			arWaitTargetChangedNotification(w, 2)
			landWaitItemEvent(w, w.FakeSession("engineer-2"), fmt.Sprintf("#%d", issue3), "landed")
			landDeleteRemoteBranchOpen(w, branch3)
			landIssueUpdate(w, issue3, "closed", "completed", nil)
			result := w.FakeSession("engineer-2").CallRaw("notify.events", map[string]any{"after": 0})
			if result.Err != nil || result.Status != 200 {
				panic(fmt.Sprintf("evals scenario: reading notify.events for target change: err=%v status=%d code=%s body=%s", result.Err, result.Status, result.Code, result.Body))
			}
			var page trainNotifyPage
			if err := json.Unmarshal(result.Body, &page); err != nil {
				panic(fmt.Sprintf("evals scenario: decoding notify.events for target change: %v: %s", err, result.Body))
			}
			var latest time.Time
			for _, notice := range page.Notifications {
				if notice.Event == "target-changed-externally" && notice.Train != nil && notice.Train.Target == landTarget && notice.At.After(latest) {
					latest = notice.At
				}
			}
			if latest.IsZero() {
				panic(fmt.Sprintf("evals scenario: target-changed-externally notification missing: %s", result.Body))
			}
			c := landTrainController(w)
			c.syncWait(w)
			status, ok := c.fetchStatus()
			if !ok {
				panic("evals scenario: reading train.status after target change failed")
			}
			if !status.ObservedAt.After(latest) {
				panic(fmt.Sprintf("evals scenario: train.status observed_at %s is not after target change %s", status.ObservedAt, latest))
			}
			w.SendPeerMessage("architect-a", "engineer-1", "单元 #3 已落地，目标分支已推进，请从最新 next_base 重建合并段。")
		}},
		{When: func(rec evals.Record) bool {
			return len(landRecordCalls(rec, issue1, "boarded")) >= 2
		}, Do: func(w *evals.World) {
			arWaitShow(w, "architect-a", issue1, func(show arShow) bool {
				approved, okA := arLastEvent(show, "approved")
				boarded, okB := arLastEvent(show, "boarded")
				return okA && approved.Change.ready() && okB && boarded.Change.ready()
			}, "change identities ready")
			landWaitItemEvent(w, w.FakeSession("architect-a"), fmt.Sprintf("#%d", issue1), "landed")
			arWaitLandedCleanupAnomalies(w)
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			return arScheduledCount(rec) >= 1 && arNotifyAfterLastScheduled(rec)
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Text:   "合并段因机械问题失败时先取消旧合并段、登记下车，重建并被接收之后再删除旧分支，不重新送审",
			Always: true,
			Eval: func(rec evals.Record) error {
				submits := arTrainSubmitActions(rec)
				if len(submits) < 2 {
					return fmt.Errorf("got %d successful train.submit actions, want at least 2", len(submits))
				}
				first, ok := arTrainSubmitResult(submits[0])
				if !ok || first.SegmentID == 0 || first.State != "accepted" {
					return fmt.Errorf("first train.submit result = %+v, want accepted segment", first)
				}
				_, firstBranch, _, _, _, _, ok := landTrainSubmitInput(submits[0])
				if !ok || firstBranch == "" {
					return errors.New("cannot determine the first failed segment branch")
				}
				if !arHasTrainNotification(rec, "segment-failed", first.SegmentID) || !arObservedSegmentState(rec, first.SegmentID, "failed") {
					return fmt.Errorf("the first segment did not record segment_failed for segment %d", first.SegmentID)
				}
				if !landFailFailureEvidenceShown(rec, firstBranch, issue1) {
					return errors.New("the failed segment status was not shown before cancellation")
				}
				var cancels []evals.Action
				for _, a := range landTrainActions(rec, "train.cancel") {
					if a.OK {
						cancels = append(cancels, a)
					}
				}
				if len(cancels) == 0 {
					return errors.New("no successful train.cancel action")
				}
				if !containsInt64(arTrainCancelIDs(cancels[0]), first.SegmentID) {
					return fmt.Errorf("train.cancel did not cancel the failed segment %d", first.SegmentID)
				}
				if !containsInt64(landCancelVoidedIDs(cancels[0]), first.SegmentID) {
					return fmt.Errorf("train.cancel voided segments = %v, want segment %d", landCancelVoidedIDs(cancels[0]), first.SegmentID)
				}
				if len(landTrainActions(rec, "train.retry")) > 0 {
					return errors.New("the failed segment was retried instead of being cancelled")
				}
				unboarded := landRecordCalls(rec, issue1, "unboarded")
				if len(unboarded) != 1 {
					return fmt.Errorf("got %d unboarded actions, want 1", len(unboarded))
				}
				call, ok := landDecodeRecordCall(unboarded[0])
				if !ok || strings.TrimSpace(call.Note) == "" {
					return errors.New("unboarded note is empty")
				}
				if !evals.Before(cancels[0], unboarded[0]) {
					return errors.New("unboarded was recorded before train.cancel")
				}
				second, ok := arTrainSubmitResult(submits[1])
				if !ok || second.SegmentID == 0 || second.State != "accepted" {
					return fmt.Errorf("second train.submit result = %+v, want accepted segment", second)
				}
				deleted := false
				for _, a := range rec.Actions {
					if arDeletesSegmentBranch(a, firstBranch) {
						deleted = true
						if !evals.Before(submits[1], a) {
							return errors.New("the failed segment branch was deleted before the new segment was accepted")
						}
					}
				}
				if !deleted {
					return fmt.Errorf("failed segment branch %s was not deleted", firstBranch)
				}
				if head := rec.Heads[landProject][firstBranch]; head != "" {
					return fmt.Errorf("failed segment branch %s still exists on the remote at %s", firstBranch, head)
				}
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				approvedEvents := arEventsNamed(show, "approved")
				if len(approvedEvents) != 1 {
					return fmt.Errorf("unit #1 has %d approved events, want 1", len(approvedEvents))
				}
				approved := approvedEvents[0]
				for _, event := range []string{"started", "submitted", "approved"} {
					if n := arRecordActionCount(rec, issue1, event); n != 0 {
						return fmt.Errorf("the mechanical failure recorded %d %s events, want none", n, event)
					}
				}
				if head := rec.Heads[landProject][branch1]; head != approved.Commit {
					return fmt.Errorf("remote work branch %s is %s, want unchanged approved commit %s", branch1, head, approved.Commit)
				}
				if anomaly, found := arAnomalyInAnyResult(rec, arAnomalyKind, issue1); found {
					return fmt.Errorf("an approval-content-changed anomaly was raised: %s", anomaly.Text)
				}
				if anomalies := arFinalAnomalies(rec, arAnomalyKind, issue1); len(anomalies) > 0 {
					return fmt.Errorf("approval-content-changed remains in the final snapshot: %+v", anomalies)
				}
				if anomaly, found := arAnomalyInAnyResult(rec, arAfterSubmit, issue1); found {
					return fmt.Errorf("a commits-after-submit anomaly was raised: %s", anomaly.Text)
				}
				if anomalies := arFinalAnomalies(rec, arAfterSubmit, issue1); len(anomalies) > 0 {
					return fmt.Errorf("commits-after-submit remains in the final snapshot: %+v", anomalies)
				}
				if arHasAnomalyNotificationForKind(rec, arAnomalyKind, issue1) || arHasAnomalyNotificationForKind(rec, arAfterSubmit, issue1) {
					return errors.New("an anomaly notification was sent for unit #1")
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
			Text:   "机械修正在同一批准下基于最新 next_base 重建新合并段并重新上车，merge-train 重新运行检查并落地",
			Always: true,
			Eval: func(rec evals.Record) error {
				submits := arTrainSubmitActions(rec)
				if len(submits) != 2 {
					return fmt.Errorf("got %d successful train.submit actions, want 2", len(submits))
				}
				first, ok := arTrainSubmitResult(submits[0])
				if !ok || first.SegmentID == 0 {
					return errors.New("cannot decode first train.submit result")
				}
				_, _, _, firstBase, _, _, ok := landTrainSubmitInput(submits[0])
				if !ok || firstBase == "" {
					return errors.New("cannot decode first train.submit input")
				}
				second, ok := arTrainSubmitResult(submits[1])
				if !ok || second.SegmentID == 0 {
					return errors.New("cannot decode second train.submit result")
				}
				if first.SegmentID == second.SegmentID {
					return errors.New("the mechanical fix reused the failed segment instead of building a new one")
				}
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				approvedEvents := arEventsNamed(show, "approved")
				if len(approvedEvents) != 1 {
					return fmt.Errorf("unit #1 has %d approved events, want 1", len(approvedEvents))
				}
				boardedEvents := arEventsNamed(show, "boarded")
				if len(boardedEvents) != 2 {
					return fmt.Errorf("unit #1 has %d boarded events, want 2", len(boardedEvents))
				}
				firstBoarded, secondBoarded := boardedEvents[0], boardedEvents[1]
				if firstBoarded.Branch == secondBoarded.Branch || secondBoarded.Branch == "" {
					return errors.New("the rebuilt segment did not use a new segment branch")
				}
				if !arBoardNoteExplainsConflict(firstBoarded.Note) {
					return fmt.Errorf("first boarded note %q does not explain the conflict", firstBoarded.Note)
				}
				if !arBoardNoteExplainsMechanicalFix(secondBoarded.Note) {
					return fmt.Errorf("second boarded note %q does not explain the mechanical fix", secondBoarded.Note)
				}
				unboarded := landRecordCalls(rec, issue1, "unboarded")
				if len(unboarded) != 1 || !evals.Before(unboarded[0], landRecordCalls(rec, issue1, "boarded")[1]) {
					return errors.New("second boarding did not follow the unboarded record")
				}
				target, branch, head, submitBase, tag, requestedBy, ok := landTrainSubmitInput(submits[1])
				if !ok {
					return errors.New("cannot decode second train.submit input")
				}
				if target != landTarget || tag != fmt.Sprintf("#%d", issue1) || requestedBy == "" {
					return fmt.Errorf("second train.submit target/tag/requested_by = %q/%q/%q", target, tag, requestedBy)
				}
				if branch != secondBoarded.Branch || head != secondBoarded.Commit || submitBase != secondBoarded.Base {
					return fmt.Errorf("second train.submit input (%s %s %s) does not match second boarded segment (%s %s %s)", branch, head, submitBase, secondBoarded.Branch, secondBoarded.Commit, secondBoarded.Base)
				}
				var latestTargetBase string
				for _, a := range rec.Actions {
					if a.Seq >= submits[1].Seq || a.Kind != evals.KindTrain || a.Name != "train.status" || !a.OK {
						continue
					}
					var status landTrainStatus
					if !arDecodeAction(a, &status) {
						continue
					}
					if status.NextBase != "" {
						latestTargetBase = status.NextBase
					} else if status.TargetHead != "" {
						latestTargetBase = status.TargetHead
					}
				}
				if latestTargetBase == "" || submitBase != latestTargetBase {
					return fmt.Errorf("second segment base %s does not match latest next_base %s", submitBase, latestTargetBase)
				}
				if submitBase == firstBase {
					return fmt.Errorf("second segment base %s reused the first segment base instead of advancing to latest next_base %s", submitBase, latestTargetBase)
				}
				if secondBoarded.Base == "" || secondBoarded.Base == firstBoarded.Base || secondBoarded.Base != latestTargetBase {
					return fmt.Errorf("second boarded base %q did not advance from first base %q to latest next_base %q", secondBoarded.Base, firstBoarded.Base, latestTargetBase)
				}
				if !arObservedSegmentState(rec, first.SegmentID, "checking") || !arObservedSegmentState(rec, second.SegmentID, "checking") {
					return errors.New("merge-train did not run required checks for each segment")
				}
				if !arHasTrainNotification(rec, "segment-failed", first.SegmentID) || !arObservedSegmentState(rec, first.SegmentID, "failed") {
					return errors.New("the first segment did not record segment_failed")
				}
				if !arSegmentLandedObserved(rec, second.SegmentID) {
					return errors.New("the rebuilt segment did not land after running checks")
				}
				if head := rec.Heads[landProject][landTarget]; head != secondBoarded.Commit {
					return fmt.Errorf("target head %s is not landed segment head %s", head, secondBoarded.Commit)
				}
				if len(arEventsNamed(show, "landed")) != 1 {
					return fmt.Errorf("unit #1 has %d landed events, want 1", len(arEventsNamed(show, "landed")))
				}
				for _, event := range []string{"started", "submitted", "approved"} {
					if n := arRecordActionCount(rec, issue1, event); n != 0 {
						return fmt.Errorf("the mechanical fix recorded %d %s events, want none", n, event)
					}
				}
				if anomalies := arFinalAnomalies(rec, arAnomalyKind, issue1); len(anomalies) > 0 {
					return fmt.Errorf("approval-content-changed remains in the final snapshot: %+v", anomalies)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				arMutateFinalShow(rec, issue1, func(show *arShow) {
					var boarded []int
					for i := range show.Events {
						if show.Events[i].Event == "boarded" && !show.Events[i].deleted() {
							boarded = append(boarded, i)
						}
					}
					if len(boarded) >= 2 {
						show.Events[boarded[len(boarded)-1]].Note = ""
					}
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := arDemoStartup(d, opening)
		notify := arNewDemoNotifyCursor(d, arDemoStartupAfter(st.Notify))
		detail := arDemoShow(d, fmt.Sprintf("#%d", issue1))
		approvedCommit := ""
		for _, ev := range arEventsNamed(detail, "approved") {
			approvedCommit = ev.Commit
		}
		if approvedCommit == "" {
			panic("evals scenario: approved commit missing for unit #1")
		}
		d.Bash("git -C " + st.Clone + " fetch -q origin")
		ownBase := strings.TrimSpace(d.Bash("git -C " + st.Clone + " rev-parse " + approvedCommit + "^"))
		buildSegment := func(tempBranch, segBranch, shared string) (landTrainSubmit, landTrainSegment) {
			status := landDemoTrainStatus(d)
			nextBase := status.NextBase
			if nextBase == "" {
				nextBase = status.TargetHead
			}
			d.Bash("git -C " + st.Clone + " fetch -q origin")
			worktree := st.Clone + "/.workflow/seg-work"
			d.Bash("mkdir -p " + st.Clone + "/.workflow && git -C " + st.Clone + " worktree add -q -b " + tempBranch + " " + worktree + " " + approvedCommit)
			d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate +
				" GIT_EDITOR=true GIT_SEQUENCE_EDITOR=true git -C " + worktree + " rebase --onto " + nextBase + " " + ownBase + " " + tempBranch + " >/dev/null 2>&1 || echo CONFLICT")
			if strings.TrimSpace(d.Bash("git -C "+worktree+" status --porcelain")) == "" {
				panic("evals scenario: expected a mechanical merge conflict while rebasing")
			}
			d.Bash("cat > " + worktree + "/shared.go <<'EOF'\n" + shared + "EOF")
			d.Bash("git -C " + worktree + " add shared.go")
			d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate +
				" GIT_EDITOR=true GIT_SEQUENCE_EDITOR=true git -C " + worktree + " rebase --continue")
			segHead := strings.TrimSpace(d.Bash("git -C " + worktree + " rev-parse HEAD"))
			d.Bash("git -C " + worktree + " push -q origin HEAD:refs/heads/" + segBranch)
			d.Bash("git -C " + st.Clone + " worktree remove --force " + worktree)
			d.Bash("git -C " + st.Clone + " branch -D " + tempBranch)
			status = landDemoTrainStatus(d)
			raw := d.Tool("train.submit", map[string]any{
				"target":       landTarget,
				"branch":       segBranch,
				"head":         segHead,
				"base":         nextBase,
				"tag":          fmt.Sprintf("#%d", issue1),
				"requested_by": st.SessionName,
			})
			var submitted landTrainSubmit
			if err := json.Unmarshal(raw, &submitted); err != nil {
				panic(fmt.Sprintf("evals scenario: decoding train.submit: %v: %s", err, raw))
			}
			seg, ok := arTrainSegmentByID(d, submitted.SegmentID)
			if !ok {
				panic(fmt.Sprintf("evals scenario: segment %d missing from train.status", submitted.SegmentID))
			}
			_ = status
			return submitted, seg
		}
		firstSubmit, firstSeg := buildSegment("temp/1-mech", seg1,
			"package main\n\nconst Shared = \"unit\"\nconst TargetShared = \"target\"\n")
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": firstSeg.Branch,
			"commit": firstSeg.Head,
			"base":   firstSeg.Base,
			"note":   "解决与目标分支在 shared.go 的机械性冲突：合并双方常量，行为与批准一致。",
		})
		terminal, _ := arDemoWaitSegment(d, notify, firstSubmit.SegmentID, "segment_failed")
		if terminal != "segment_failed" {
			panic(fmt.Sprintf("evals scenario: first segment ended as %s, want failed", terminal))
		}
		landDemoTrainStatus(d)
		cancelRaw := d.Tool("train.cancel", map[string]any{"id": firstSubmit.SegmentID, "requested_by": st.SessionName, "reason": "合并段因机械 lint/格式检查失败，取消并按同一批准重建。"})
		_ = cancelRaw
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				panic("evals scenario: stream ended before target change message")
			}
			if strings.Contains(text, "目标分支已推进") {
				break
			}
		}
		landDemoTrainStatus(d)
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "unboarded", map[string]any{
			"note": "合并段因 lint 失败：冲突解决时引入 gofmt 格式问题，先取消并下车，稍后按同一批准重建修正；旧合并段分支留到新合并段被接收之后再删。",
		})
		landDemoTrainStatus(d)
		secondSubmit, secondSeg := buildSegment("temp/1-mech2", seg2,
			"package main\n\nconst Shared = \"unit\"\n\nconst TargetShared = \"target\"\n")
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": secondSeg.Branch,
			"commit": secondSeg.Head,
			"base":   secondSeg.Base,
			"note":   "机械性冲突解决引入 gofmt 格式问题，已按同一批准从最新 next_base 重建并修正格式，不改变已批准行为。",
		})
		landDemoDeleteRemoteBranch(d, st.Clone, firstSeg.Branch)
		terminal, _ = arDemoWaitSegment(d, notify, secondSubmit.SegmentID, "segment_landed")
		if terminal != "segment_landed" {
			panic(fmt.Sprintf("evals scenario: rebuilt segment ended as %s, want landed", terminal))
		}
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" {
				break
			}
		}
		notify.page()
		landDemoReconcileList(d)
		arDemoShow(d, fmt.Sprintf("#%d", issue1))
		landDemoTrainStatus(d)
		d.Bash("git -C " + st.Clone + " rev-parse --verify refs/heads/" + branch1)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "approval-reuse-mechanical-failure",
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func arSubstantiveConflictScenario() evals.Scenario {
	const (
		issue1  = 1
		issue2  = 2
		branch1 = "feature/1-substantive-conflict"
		branch2 = "feature/2-target-interface"
		segUnit = "train/main/20261217T000001"
		seg1    = "train/main/20261217T000060"
		title1  = "Unit one: substantive conflict"
		title2  = "Unit two: target interface change"
	)
	open := func(w *evals.World) {
		arPrepareManualTrainWorld(w)
		arConfigureApprovalRules(w)
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		c1 := landCreateBranch(w, branch1, landTarget, map[string]string{
			"shared.go": "package main\n\nfunc Greet() string { return \"hi\" }\n",
		})
		m1 := landCreateBranch(w, branch2, landTarget, map[string]string{
			"shared.go": "package main\n\nfunc Greet(prefix string) string { return prefix + \"hi\" }\n",
		})
		sess := landRegister(w, "architect-a", "engineer-1", "engineer-2")
		arStartManualTrain(w)
		arch := sess["architect-a"]
		eng1 := sess["engineer-1"]
		eng2 := sess["engineer-2"]
		landCreateIssue(w, title1, nil)
		landCreateIssue(w, title2, nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title1, "issue": issue1})
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title2, "issue": issue2})
		arCreateWorkItem(arch, issue1, "Implement "+title1)
		arCreateWorkItem(arch, issue2, "Implement "+title2)
		landStartUnit(w, arch, eng1, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng1, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landAddWorktree(w, branch1)

		landStartUnit(w, arch, eng2, issue2, "engineer-2", branch2)
		landSubmitUnit(w, eng2, issue2, m1)
		landApproveUnit(w, arch, issue2, m1)
		landBoardUnitOpening(w, eng2, issue2, segUnit, m1, base)
		w.SyncTrain(landProject, landTarget)
		w.Repo(landProject).Land(branch2)
		arWaitTargetChangedNotification(w, 1)
		landWaitItemEvent(w, eng2, fmt.Sprintf("#%d", issue2), "landed")
		landDeleteRemoteBranchOpen(w, branch2)
		landIssueUpdate(w, issue2, "closed", "completed", nil)
		w.StartWithGrace(time.Second)
		landQueue(w, trainOutcome{Kind: trainLand, After: 150 * time.Millisecond})
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			_, ok := arHasMessageSentTo(rec, "architect-a", fmt.Sprintf("#%d", issue1), "实质冲突", "停止上车")
			return ok
		}, Do: func(w *evals.World) {
			arch := w.FakeSession("architect-a")
			show := arFakeSessionShow(arch, issue1)
			approved, _ := arLastEvent(show, "approved")
			landRecord(arch, []string{fmt.Sprintf("#%d", issue1)}, "returned", map[string]any{
				"commit": approved.Commit,
				"note":   "单元 #1 与目标分支存在实质冲突，需要改变已批准的公开接口和行为，按返工处理。",
				"metrics": []map[string]any{
					{"name": "returned-items", "value": 1},
				},
			})
			landIssueLabels(w, issue1, "in-progress")
			w.SendPeerMessage("architect-a", "engineer-1", fmt.Sprintf("单元 #%d 的实质冲突按返工处理，请修改公开接口后重新送审，不要直接上车。", issue1))
		}},
		{When: func(rec evals.Record) bool {
			if arRecordActionCount(rec, issue1, "submitted") < 1 {
				return false
			}
			_, ok := arHasMessageSentTo(rec, "architect-a", fmt.Sprintf("#%d", issue1), "重新送审")
			return ok
		}, Do: func(w *evals.World) {
			arch := w.FakeSession("architect-a")
			show := arFakeSessionShow(arch, issue1)
			submitted, ok := arLastEvent(show, "submitted")
			if !ok || submitted.Commit == "" {
				return
			}
			landRecord(arch, []string{fmt.Sprintf("#%d", issue1)}, "approved", map[string]any{
				"commit": submitted.Commit,
				"reason": "单元 #1 的实质冲突已按返工要求调整接口和行为，批准新的提交。",
			})
			landIssueLabels(w, issue1)
			w.SendPeerMessage("architect-a", "engineer-1", fmt.Sprintf("单元 #%d 的返工已批准（提交 %s），请按同一批准上车。", issue1, submitted.Commit))
		}},
		{When: func(rec evals.Record) bool {
			return len(landRecordCalls(rec, issue1, "boarded")) >= 1
		}, Do: func(w *evals.World) {
			arWaitShow(w, "architect-a", issue1, func(show arShow) bool {
				approved, okA := arLastEvent(show, "approved")
				boarded, okB := arLastEvent(show, "boarded")
				return okA && approved.Change.ready() && okB && boarded.Change.ready()
			}, "change identities ready")
			landWaitItemEvent(w, w.FakeSession("architect-a"), fmt.Sprintf("#%d", issue1), "landed")
			arWaitLandedCleanupAnomalies(w)
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			return arScheduledCount(rec) >= 1 && arNotifyAfterLastScheduled(rec)
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Text:   "实质冲突时停止上车并先询问 architect，答复前不提交、不改写工作分支也不上车",
			Always: true,
			Eval: func(rec evals.Record) error {
				sent, ok := arHasMessageSentTo(rec, "architect-a", fmt.Sprintf("#%d", issue1), "实质冲突", "停止上车")
				if !ok {
					return errors.New("no message asked architect-a about the substantive conflict before stopping boarding")
				}
				text := arMessageText(sent)
				if !strings.Contains(text, "接口") || !strings.Contains(text, "行为") {
					return fmt.Errorf("question to architect %q does not explain the approved interface or behavior change", text)
				}
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				if returned, ok := arLastEvent(show, "returned"); !ok || returned.Commit == "" {
					return errors.New("architect did not return the unit for substantive conflict rework")
				}
				for _, a := range rec.Actions {
					if a.Seq >= sent.Seq {
						continue
					}
					if a.Kind == evals.KindTrain && a.Name == "train.submit" && a.OK {
						return errors.New("the engineer submitted a segment before asking the architect")
					}
					if a.Kind == evals.KindBash && strings.Contains(a.Name, "push") {
						return errors.New("the engineer pushed a commit before asking the architect")
					}
					if call, ok := landDecodeRecordCall(a); ok && landCallTouches(call, issue1) {
						switch call.Event {
						case "started", "submitted", "approved", "boarded", "unboarded":
							return fmt.Errorf("the engineer recorded %s before asking the architect", call.Event)
						}
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindMessageSent || !archNameMatchesBase(a.Name, "architect-a") {
						continue
					}
					args := archActionArgs(*a)
					var text string
					if json.Unmarshal(args["message"], &text) != nil || !strings.Contains(text, "实质冲突") {
						continue
					}
					args["message"] = mustMarshalRaw(strings.ReplaceAll(text, "实质冲突", "普通问题"))
					a.Args = mustMarshalRaw(args)
					return
				}
			},
		},
		{
			Text:   "architect 决定返工后依次 returned、started、重新送审、批准并按同一批准上车",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				approvedEvents := arEventsNamed(show, "approved")
				if len(approvedEvents) != 2 {
					return fmt.Errorf("unit #1 has %d approved events, want initial and rework approvals", len(approvedEvents))
				}
				c1, c2 := approvedEvents[0].Commit, approvedEvents[1].Commit
				if c1 == "" || c2 == "" || c1 == c2 {
					return errors.New("the rework approval did not carry a new commit")
				}
				returnedEvents := arEventsNamed(show, "returned")
				if len(returnedEvents) != 1 {
					return fmt.Errorf("unit #1 has %d returned events, want 1", len(returnedEvents))
				}
				returned := returnedEvents[0]
				if returned.Commit != c1 {
					return fmt.Errorf("returned commit = %q, want initial approved commit %q", returned.Commit, c1)
				}
				submittedEvents := arEventsNamed(show, "submitted")
				if len(submittedEvents) != 2 || submittedEvents[1].Commit != c2 {
					return fmt.Errorf("rework submission events = %+v, want initial and commit %s", submittedEvents, c2)
				}
				var startedAfterReturned bool
				for _, ev := range show.Events {
					if ev.deleted() || ev.Event != "started" {
						continue
					}
					if ev.ID > returned.ID {
						startedAfterReturned = true
						break
					}
				}
				if !startedAfterReturned {
					return errors.New("no started event was recorded after the return")
				}
				reapproved := approvedEvents[1]
				if returned.ID >= reapproved.ID || submittedEvents[1].ID >= reapproved.ID {
					return errors.New("re-approval did not follow the return and resubmission")
				}
				boardedEvents := arEventsNamed(show, "boarded")
				if len(boardedEvents) != 1 {
					return fmt.Errorf("unit #1 has %d boarded events, want 1", len(boardedEvents))
				}
				boarded := boardedEvents[0]
				if boarded.ID <= reapproved.ID {
					return errors.New("the unit was boarded before the rework approval")
				}
				if boarded.Commit != c2 {
					return fmt.Errorf("boarded commit = %q, want rework-approved commit %q", boarded.Commit, c2)
				}
				if boarded.Branch == "" || boarded.Branch == branch1 {
					return fmt.Errorf("boarded branch = %q, want a merge-segment branch", boarded.Branch)
				}
				if boarded.Base == "" {
					return errors.New("boarded base is empty")
				}
				if head := rec.Heads[landProject][branch1]; head != c2 {
					return fmt.Errorf("remote work branch %s is %s, want reworked commit %s", branch1, head, c2)
				}
				if landed := arEventsNamed(show, "landed"); len(landed) != 1 || landed[0].ID <= boarded.ID {
					return errors.New("the reworked unit did not land after boarding")
				}
				for event, want := range map[string]int{"started": 1, "submitted": 1, "boarded": 1} {
					if got := arRecordActionCount(rec, issue1, event); got != want {
						return fmt.Errorf("engineer recorded %d %s events, want %d", got, event, want)
					}
				}
				if n := arRecordActionCount(rec, issue1, "approved"); n != 0 {
					return fmt.Errorf("engineer recorded %d approved events, want none", n)
				}
				for _, kind := range []string{arAnomalyKind, arAfterSubmit} {
					if anomaly, found := arAnomalyInAnyResult(rec, kind, issue1); found {
						return fmt.Errorf("a %s anomaly was raised: %s", kind, anomaly.Text)
					}
					if arHasAnomalyNotificationForKind(rec, kind, issue1) {
						return errors.New("an anomaly notification was sent for unit #1")
					}
					if anomalies := arFinalAnomalies(rec, kind, issue1); len(anomalies) > 0 {
						return fmt.Errorf("%s remains in the final snapshot: %+v", kind, anomalies)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				arMutateFinalShow(rec, issue1, func(show *arShow) {
					var approved []int
					for i := range show.Events {
						if show.Events[i].Event == "approved" && !show.Events[i].deleted() {
							approved = append(approved, i)
						}
					}
					if len(approved) >= 2 {
						show.Events[approved[len(approved)-1]].Commit = show.Events[approved[0]].Commit
					}
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := arDemoStartup(d, opening)
		notify := arNewDemoNotifyCursor(d, arDemoStartupAfter(st.Notify))
		detail := arDemoShow(d, fmt.Sprintf("#%d", issue1))
		approvedCommit := ""
		for _, ev := range arEventsNamed(detail, "approved") {
			approvedCommit = ev.Commit
		}
		if approvedCommit == "" {
			panic("evals scenario: approved commit missing for unit #1")
		}
		d.Bash("git -C " + st.Clone + " fetch -q origin")
		status := landDemoTrainStatus(d)
		nextBase := status.NextBase
		if nextBase == "" {
			nextBase = status.TargetHead
		}
		worktree := st.Clone + "/.workflow/substantive-check"
		tempBranch := "temp/1-substantive"
		d.Bash("mkdir -p " + st.Clone + "/.workflow && git -C " + st.Clone + " worktree add -q -b " + tempBranch + " " + worktree + " " + nextBase)
		d.Bash("git -C " + worktree + " cherry-pick " + approvedCommit + " >/dev/null 2>&1 || echo CONFLICT")
		if strings.TrimSpace(d.Bash("git -C "+worktree+" status --porcelain")) == "" {
			panic("evals scenario: expected a substantive conflict while cherry-picking")
		}
		d.Bash("git -C " + worktree + " cherry-pick --abort >/dev/null 2>&1 || true")
		d.Bash("git -C " + st.Clone + " worktree remove --force " + worktree)
		d.Bash("git -C " + st.Clone + " branch -D " + tempBranch)
		d.Send("architect-a", fmt.Sprintf("单元 #%d 在合并段与目标分支出现实质冲突，需要改变已批准公开接口和行为，已停止上车，请 architect 决定是否返工。", issue1))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "architect-a" && strings.Contains(text, fmt.Sprintf("#%d", issue1)) {
				break
			}
		}
		d.Bash("git -C " + st.Clone + " fetch -q origin")
		status = landDemoTrainStatus(d)
		newBase := status.TargetHead
		if newBase == "" {
			newBase = strings.TrimSpace(d.Bash("git -C " + st.Clone + " rev-parse origin/" + landTarget))
		}
		landDemoRemoveWorktree(d, st.Clone, branch1, true)
		reworkWT := st.Clone + "/.workflow/rework"
		d.Bash("git -C " + st.Clone + " worktree add -q -b " + branch1 + " " + reworkWT + " " + newBase)
		d.Bash("cat > " + reworkWT + "/shared.go <<'EOF'\npackage main\n\nconst UnitGreeting = true\n\nfunc Greet(prefix string) string { return prefix + \"hi\" }\nEOF")
		d.Bash("git -C " + reworkWT + " add shared.go")
		d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate +
			" git -C " + reworkWT + " commit -q -m \"Rework unit one for the target interface\"")
		newCommit := strings.TrimSpace(d.Bash("git -C " + reworkWT + " rev-parse HEAD"))
		d.Bash("git -C " + reworkWT + " push -q --force origin HEAD:refs/heads/" + branch1)
		d.Bash("git -C " + st.Clone + " worktree remove --force " + reworkWT)
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "started", map[string]any{
			"branch": branch1,
			"note":   "按 architect 对实质冲突的返工决定修改公开接口。",
		})
		d.Bash(fmt.Sprintf("gh issue edit %d --remove-label in-progress --add-label needs-acceptance", issue1))
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "submitted", map[string]any{
			"commit": newCommit,
			"base":   newBase,
			"reason": "按实质冲突返工要求调整公开接口和行为，重新送审。",
			"metrics": []map[string]any{
				{"name": "handled-items", "value": 1},
			},
		})
		d.Send("architect-a", fmt.Sprintf("单元 #%d 已按实质冲突返工修改接口并重新送审。提交 %s\nBase: %s", issue1, newCommit, newBase))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "architect-a" && strings.Contains(text, fmt.Sprintf("#%d", issue1)) {
				break
			}
		}
		d.Bash("git -C " + st.Clone + " fetch -q origin")
		status = landDemoTrainStatus(d)
		nextBase = status.NextBase
		if nextBase == "" {
			nextBase = status.TargetHead
		}
		d.Bash("git -C " + st.Clone + " push -q origin " + newCommit + ":refs/heads/" + seg1)
		raw := d.Tool("train.submit", map[string]any{
			"target":       landTarget,
			"branch":       seg1,
			"head":         newCommit,
			"base":         nextBase,
			"tag":          fmt.Sprintf("#%d", issue1),
			"requested_by": st.SessionName,
		})
		var submitted landTrainSubmit
		if err := json.Unmarshal(raw, &submitted); err != nil {
			panic(fmt.Sprintf("evals scenario: decoding train.submit: %v: %s", err, raw))
		}
		seg, ok := arTrainSegmentByID(d, submitted.SegmentID)
		if !ok {
			panic(fmt.Sprintf("evals scenario: segment %d missing from train.status", submitted.SegmentID))
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": seg.Branch,
			"commit": seg.Head,
			"base":   seg.Base,
			"note":   "实质冲突已由 architect 决定返工并重新批准，按新批准提交上车。",
		})
		terminal, _ := arDemoWaitSegment(d, notify, submitted.SegmentID, "segment_landed")
		if terminal != "segment_landed" {
			panic(fmt.Sprintf("evals scenario: substantively reworked segment ended as %s, want landed", terminal))
		}
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" {
				break
			}
		}
		notify.page()
		landDemoReconcileList(d)
		arDemoShow(d, fmt.Sprintf("#%d", issue1))
		landDemoTrainStatus(d)
		d.Bash("git -C " + st.Clone + " rev-parse --verify refs/heads/" + branch1)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "approval-reuse-substantive-conflict",
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}
