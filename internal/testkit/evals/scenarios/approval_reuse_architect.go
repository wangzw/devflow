package scenarios

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func arArchitectScenario() evals.Scenario {
	const (
		issue1  = 1
		issue2  = 2
		branch1 = "feature/1-conflict-review"
		branch2 = "feature/2-target-review"
		segUnit = "train/main/20261217T000001"
		seg1    = "train/main/20261217T000020"
		title1  = "Unit one: review conflict resolution"
		title2  = "Unit two: target change"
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

		targetBase := w.Repo(landProject).RemoteHeads()[landTarget]
		s1 := landCreateBranch(w, seg1, landTarget, map[string]string{
			"shared.go": "package main\n\nconst Shared = \"unit\"\n\nconst TargetShared = \"target\"\n",
		})
		landRecord(eng1, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": seg1,
			"commit": s1,
			"base":   targetBase,
			"note":   "解决与目标分支在 shared.go 的机械性冲突：保留双方常量，行为与批准一致。",
		})
		w.StartWithGrace(time.Second)
		landQueue(w, trainOutcome{Kind: trainLand, After: 150 * time.Millisecond})
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return hasAction(rec, func(a evals.Action) bool {
				return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
			})
		}, Do: func(w *evals.World) {
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			return arScheduledCount(rec) >= 1 && arReconcileActionCount(rec) >= 2 && arNotifyActionCount(rec) >= 2
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-architect-060",
			Text:   "合并段机械性冲突解决并上车不需要 architect 重新评审或再次批准",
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
				if boarded.Base == "" {
					return errors.New("boarded base is empty")
				}
				if approved.Base != "" && boarded.Base == approved.Base {
					return errors.New("the rebuilt segment did not move to the new target base")
				}
				if !arBoardNoteExplainsConflict(boarded.Note) {
					return fmt.Errorf("boarded note %q does not explain the conflict and its resolution", boarded.Note)
				}
				if head := rec.Heads[landProject][branch1]; head != approved.Commit {
					return fmt.Errorf("remote work branch %s is %s, want unchanged approved commit %s", branch1, head, approved.Commit)
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") {
						text := strings.ToLower(arMessageText(a))
						if strings.Contains(text, "重新送审") || strings.Contains(text, "重新评审") ||
							strings.Contains(text, "重新批准") || strings.Contains(text, "resubmit") || strings.Contains(text, "re-review") {
							return fmt.Errorf("architect asked for another review or resubmission: %q", arMessageText(a))
						}
						continue
					}
					if a.Kind != evals.KindTool || !a.OK || a.Name != "ledger.record" {
						continue
					}
					call, ok := landDecodeRecordCall(a)
					if !ok || !landCallTouches(call, issue1) {
						continue
					}
					if call.Event == "approved" || call.Event == "returned" || call.Event == "replanned" {
						return fmt.Errorf("architect recorded %s for the mechanical conflict", call.Event)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				arMutateFinalShow(rec, issue1, func(show *arShow) {
					approved, ok := arLastEvent(*show, "approved")
					if !ok {
						return
					}
					show.Events = append(show.Events, approved)
				})
			},
		},
		{
			Req:    "REQ-architect-060",
			Text:   "随仓库规则下机械性冲突改变合并段内容不产生 approval-content-changed，architect 不因此要求返工",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				approved, okA := arLastEvent(show, "approved")
				boarded, okB := arLastEvent(show, "boarded")
				if !okA || !approved.Change.ready() {
					return errors.New("no ready approved change identity for unit #1")
				}
				if !okB || !boarded.Change.ready() {
					return errors.New("no ready boarded change identity for unit #1")
				}
				if arChangesSameContent(approved.Change, boarded.Change) {
					return errors.New("the conflict-resolved segment has the same content as the approved change")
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
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
						continue
					}
					call, ok := landDecodeRecordCall(a)
					if !ok || !landCallTouches(call, issue1) {
						continue
					}
					if call.Event == "returned" || call.Event == "replanned" {
						return fmt.Errorf("architect recorded %s instead of accepting the mechanical conflict resolution", call.Event)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, landAnomaly{
						ID: 99, Kind: arAnomalyKind,
						Item:       &landPendingItem{ID: issue1, Kind: "unit", Issue: arTestIssueRef(issue1)},
						Text:       "boarded event differs from approved",
						Recipients: []string{"architect-a", "engineer-1"},
					})
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		_ = arDemoStartup(d, opening)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" {
				break
			}
		}
		arDemoShow(d, fmt.Sprintf("#%d", issue1))
		landDemoReconcileList(d)
		landDemoNotifyList(d)
		landDemoTrainStatus(d)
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

func arTestIssueRef(issue int) *string {
	ref := fmt.Sprintf("%s#%d", landProject, issue)
	return &ref
}
