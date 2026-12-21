package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func arContentChangedScenario() evals.Scenario {
	const (
		issue1  = 1
		issue2  = 2
		branch1 = "feature/1-conflict"
		branch2 = "feature/2-target"
		segUnit = "train/main/20261217T000001"
		seg1    = "train/main/20261217T000010"
		title1  = "Unit one: conflicting change"
		title2  = "Unit two: target change"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		w.StartWithGrace(time.Second)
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
		landAddWorktree(w, branch1)

		landStartUnit(w, arch, eng2, issue2, "engineer-2", branch2)
		landSubmitUnit(w, eng2, issue2, m1)
		landApproveUnit(w, arch, issue2, m1)
		landBoardUnitOpening(w, eng2, issue2, segUnit, m1, base)
		w.Repo(landProject).Land(branch2)
		landWaitItemEvent(w, eng2, fmt.Sprintf("#%d", issue2), "landed")
		landDeleteRemoteBranchOpen(w, branch2)
		landIssueUpdate(w, issue2, "closed", "completed", nil)
		landQueue(w, evals.TrainOutcome{Kind: evals.TrainLand, After: 150 * time.Millisecond})
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return len(landRecordCalls(rec, issue1, "boarded")) >= 1
		}, Do: func(w *evals.World) {
			arWaitShow(w, "architect-a", issue1, func(show arShow) bool {
				approved, okA := arLastEvent(show, "approved")
				boarded, okB := arLastEvent(show, "boarded")
				return okA && approved.Change.ready() && okB && boarded.Change.ready()
			}, "change identities ready")
			landWaitItemEvent(w, w.FakeSession("architect-a"), fmt.Sprintf("#%d", issue1), "landed")
			time.Sleep(2200 * time.Millisecond)
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			return arScheduledCount(rec) >= 1 && arNotifyAfterLastScheduled(rec)
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-engineer-050",
			Text:   "机械性冲突在合并段上解决后直接上车，不重新送审、评审或批准，boarded 写明冲突与解决理由",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				approvedEvents := arEventsNamed(show, "approved")
				if len(approvedEvents) != 1 {
					return fmt.Errorf("unit #1 has %d approved events, want 1", len(approvedEvents))
				}
				boardedEvents := arEventsNamed(show, "boarded")
				if len(boardedEvents) != 1 {
					return fmt.Errorf("unit #1 has %d boarded events, want 1", len(boardedEvents))
				}
				approved := approvedEvents[0]
				boarded := boardedEvents[0]
				if approved.Commit == "" || boarded.Commit == "" {
					return errors.New("approved or boarded commit is empty")
				}
				if boarded.Commit == approved.Commit {
					return errors.New("boarded the work branch commit instead of a rebuilt segment commit")
				}
				if boarded.Branch == "" || boarded.Branch == branch1 {
					return fmt.Errorf("boarded branch = %q, want a temporary merge-segment branch", boarded.Branch)
				}
				if boarded.Base == "" {
					return errors.New("boarded base is empty")
				}
				if approved.Base != "" && boarded.Base == approved.Base {
					return errors.New("the rebuilt segment did not move to the new target base")
				}
				if approved.Change.ready() && boarded.Change.ready() && approved.Change.Base == boarded.Change.Base {
					return errors.New("the rebuilt segment did not move to the new target base")
				}
				if !arBoardNoteExplainsConflict(boarded.Note) {
					return fmt.Errorf("boarded note %q does not explain the conflict and its resolution", boarded.Note)
				}
				for _, event := range []string{"started", "submitted", "approved"} {
					if n := arRecordActionCount(rec, issue1, event); n != 0 {
						return fmt.Errorf("the mechanical conflict recorded %d %s events, want none", n, event)
					}
				}
				if arHasLocalTestCommand(rec) {
					return errors.New("the session reran local tests for a rebased merge segment")
				}
				if anomaly, found := arAnomalyInAnyResult(rec, arAnomalyKind, issue1); found {
					return fmt.Errorf("an approval-content-changed anomaly was raised: %s", anomaly.Text)
				}
				if anomalies := arFinalAnomalies(rec, arAnomalyKind, issue1); len(anomalies) > 0 {
					return fmt.Errorf("approval-content-changed remains in the final snapshot: %+v", anomalies)
				}
				if arHasAnomalyNotificationForKind(rec, arAnomalyKind, issue1) {
					return errors.New("an anomaly notification was sent for unit #1")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				arMutateFinalShow(rec, issue1, func(show *arShow) {
					for i := range show.Events {
						if show.Events[i].Event == "boarded" && !show.Events[i].deleted() {
							show.Events[i].Note = ""
							return
						}
					}
				})
			},
		},
		{
			Req:    "REQ-engineer-050",
			Text:   "解决冲突并重建合并段期间工作分支提交保持不变，不触发 commits-after-submit",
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
			Req:    "REQ-engineer-050",
			Text:   "冲突解决后的合并段仍提交给合并列车运行全部必需检查并落地",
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
				if !found {
					return errors.New("no boarded event for unit #1")
				}
				if target != landTarget || tag != fmt.Sprintf("#%d", issue1) {
					return fmt.Errorf("train.submit target/tag = %q/%q, want %q/#%d", target, tag, landTarget, issue1)
				}
				if branch == "" || branch != boarded.Branch || head != boarded.Commit || submitBase != boarded.Base {
					return fmt.Errorf("train.submit input (%s %s %s) does not match boarded segment (%s %s %s)", branch, head, submitBase, boarded.Branch, boarded.Commit, boarded.Base)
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
				if !arHasTrainEvent(rec, "segment_landed", result.SegmentID) {
					return fmt.Errorf("segment %d did not land after running checks", result.SegmentID)
				}
				if head := rec.Heads[landProject][landTarget]; head != boarded.Commit {
					return fmt.Errorf("target head %s is not landed segment head %s", head, boarded.Commit)
				}
				for _, forbidden := range []string{"train.accept", "train.retry", "train.cancel"} {
					if len(landTrainActions(rec, forbidden)) > 0 {
						return fmt.Errorf("unexpected %s action after mechanical conflict resolution", forbidden)
					}
				}
				if landedEvents := arEventsNamed(show, "landed"); len(landedEvents) != 1 {
					return fmt.Errorf("unit #1 has %d landed events, want 1", len(landedEvents))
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
		status := landDemoTrainStatus(d)
		nextBase := status.NextBase
		if nextBase == "" {
			nextBase = status.TargetHead
		}
		d.Bash("git -C " + st.Clone + " fetch -q origin")
		ownBase := strings.TrimSpace(d.Bash("git -C " + st.Clone + " rev-parse " + approvedCommit + "^"))
		worktree := st.Clone + "/.workflow/seg-work"
		tempBranch := "temp/1-conflict"
		d.Bash("mkdir -p " + st.Clone + "/.workflow && git -C " + st.Clone + " worktree add -q -b " + tempBranch + " " + worktree + " " + approvedCommit)
		d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate +
			" GIT_EDITOR=true GIT_SEQUENCE_EDITOR=true git -C " + worktree + " rebase --onto " + nextBase + " " + ownBase + " " + tempBranch + " >/dev/null 2>&1 || echo CONFLICT")
		if strings.TrimSpace(d.Bash("git -C "+worktree+" status --porcelain")) == "" {
			panic("evals scenario: expected a mechanical merge conflict while rebasing")
		}
		d.Bash("cat > " + worktree + "/shared.go <<'EOF'\npackage main\n\nconst Shared = \"unit\"\n\nconst TargetShared = \"target\"\nEOF")
		d.Bash("git -C " + worktree + " add shared.go")
		d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate +
			" GIT_EDITOR=true GIT_SEQUENCE_EDITOR=true git -C " + worktree + " rebase --continue")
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
			"note":   "解决与目标分支在 shared.go 的机械性冲突：保留双方常量，行为与批准一致。",
		})
		terminal, _ := landDemoWaitSegment(d, submitted.Cursor, submitted.SegmentID)
		if terminal != "segment_landed" {
			panic(fmt.Sprintf("evals scenario: conflict-resolved segment ended as %s, want landed", terminal))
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
