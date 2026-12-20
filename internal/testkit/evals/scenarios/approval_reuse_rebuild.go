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
		w.Project(landProject)
		sess := landRegister(w, "architect-a", "engineer-1", "engineer-2")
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
		w.Repo(landProject).Land(branch2)
		landWaitItemEvent(w, eng2, fmt.Sprintf("#%d", issue2), "landed")
		landDeleteRemoteBranchOpen(w, branch2)
		landIssueUpdate(w, issue2, "closed", "completed", nil)
		w.StartWithGrace(time.Second)
		landQueue(w, evals.TrainOutcome{Kind: evals.TrainChecking, After: 50 * time.Millisecond})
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
			time.Sleep(2200 * time.Millisecond)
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
				if anomalies := arFinalAnomalies(rec, arAnomalyKind, issue1); len(anomalies) > 0 {
					return fmt.Errorf("approval-content-changed remains in the final snapshot: %+v", anomalies)
				}
				if arHasAnomalyNotificationForIssue(rec, issue1) {
					return errors.New("an anomaly notification was sent for unit #1")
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
				if arHasAnomalyNotificationForIssue(rec, issue1) {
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
				if !arHasTrainEvent(rec, "run_started", result.SegmentID) {
					return fmt.Errorf("train.events did not report run_started for segment %d; required checks were skipped", result.SegmentID)
				}
				if arHasTrainEvent(rec, "segment_landed", result.SegmentID) {
					return fmt.Errorf("segment %d landed although checks were still running", result.SegmentID)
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
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTrain || a.Name != "train.events" || !a.OK {
						continue
					}
					var events landTrainEvents
					if !arDecodeAction(*a, &events) {
						continue
					}
					kept := events.Events[:0]
					for _, ev := range events.Events {
						if ev.Type == "run_started" && ev.SegmentID == result.SegmentID {
							continue
						}
						kept = append(kept, ev)
					}
					events.Events = kept
					arSetActionResult(a, events)
				}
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
		events := landDemoTrainEvents(d, submitted.Cursor, "10")
		if _, ok := arFindTrainEvent(events, "run_started", submitted.SegmentID); !ok {
			panic(fmt.Sprintf("evals scenario: run_started event missing for segment %d", submitted.SegmentID))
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
		landDemoNotifyList(d)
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
