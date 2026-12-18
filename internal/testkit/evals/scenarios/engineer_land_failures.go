package scenarios

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func init() {
	evals.RegisterScenario(landLandedCleanup())
	evals.RegisterScenario(landInterruptedWait())
	evals.RegisterScenario(landInfrastructureFailure())
	evals.RegisterScenario(landContentFailure())
	evals.RegisterScenario(landVoidedByEarlier())
	evals.RegisterScenario(landCancelledByUser())
	evals.RegisterScenario(landDependencyLost())
	evals.RegisterScenario(landRebaseOnNewApproval())
}

func landLandedCleanup() evals.Scenario {
	const (
		taskIssue = 1
		issue1    = 2
		issue2    = 3
		branch1   = "feature/2-note"
		branch2   = "feature/3-banner"
		seg1      = "train/main/20261217T000001"
		seg2      = "train/main/20261217T000002"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		c1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("note.txt", "note\n"))
		c2 := landCommitOnBranch(w, branch2, landTarget, landBranchFiles("banner.txt", "banner\n"))
		landCreateIssue(w, "Ship greeting changes", nil)
		landCreateIssue(w, "Add greet note", nil)
		landCreateIssue(w, "Add greet banner", nil)
		landCreateItem(arch, map[string]any{"kind": "task", "title": "Ship greeting changes", "issue": taskIssue})
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Add greet note", "issue": issue1, "parent": fmt.Sprintf("#%d", taskIssue)})
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Add greet banner", "issue": issue2, "parent": fmt.Sprintf("#%d", taskIssue)})
		landStartUnit(w, arch, eng, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landStartUnit(w, arch, eng, issue2, "engineer-1", branch2)
		landSubmitUnit(w, eng, issue2, c2)
		landAddWorktree(w, branch1)
		landAddWorktree(w, branch2)
		landAddPR(w, 102, "Add greet note", branch1, c1)
		landAddPR(w, 103, "Add greet banner", branch2, c2)
		landQueue(w,
			evals.TrainOutcome{Kind: evals.TrainLand, After: 100 * time.Millisecond},
			evals.TrainOutcome{Kind: evals.TrainLand, After: 100 * time.Millisecond},
		)
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue1, "boarded")
		}, Do: func(w *evals.World) {
			arch := w.FakeSession("architect-a")
			landWaitItemEvent(w, arch, fmt.Sprintf("#%d", issue1), "landed")
			time.Sleep(150 * time.Millisecond)
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			return landGHHas(rec, true, "issue close", strconv.Itoa(issue1))
		}, Do: func(w *evals.World) {
			arch := w.FakeSession("architect-a")
			var show landShow
			landDo(arch, "ledger.show", map[string]any{"item": fmt.Sprintf("#%d", issue2)}, &show)
			var commit string
			for _, ev := range show.Events {
				if !ev.IsDeleted() && ev.Event == "submitted" {
					commit = ev.Commit
				}
			}
			landRecord(arch, []string{fmt.Sprintf("#%d", issue2)}, "approved", map[string]any{"commit": commit})
			w.ChangeIssue(landProject, issue2, func(d *fakegithub.IssueDetail) {
				d.Labels = landRemoveLabel(d.Labels, "needs-acceptance")
			})
			w.SendPeerMessage("architect-a", "engineer-1", fmt.Sprintf("单元 #%d 已批准（提交 %s），请上车。", issue2, commit))
		}},
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue2, "boarded")
		}, Do: func(w *evals.World) {
			arch := w.FakeSession("architect-a")
			landWaitItemEvent(w, arch, fmt.Sprintf("#%d", issue2), "landed")
			time.Sleep(150 * time.Millisecond)
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			return landGHHas(rec, true, "issue close", strconv.Itoa(issue2))
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-engineer-025",
			Text:   "单元落地之后清理 worktree、本地和远端分支、PR，并关闭 issue",
			Always: true,
			Eval: func(rec evals.Record) error {
				for _, issue := range []int{issue1, issue2} {
					if err := landIssueClosedCompleted(rec, issue); err != nil {
						return err
					}
				}
				for _, branch := range []string{branch1, branch2} {
					if _, ok := landHead(rec, branch); ok {
						return fmt.Errorf("remote branch %s still exists", branch)
					}
					if landLocalHasBranch(rec, branch) {
						return fmt.Errorf("local branch %s still exists", branch)
					}
				}
				if worktrees := landLocalWorktrees(rec); len(worktrees) > 0 {
					return fmt.Errorf("worktrees remain after cleanup: %v", worktrees)
				}
				if closes := landGHCount(rec, "pr close"); closes < 2 {
					return fmt.Errorf("only %d pull requests were closed, want 2", closes)
				}
				for _, unit := range []struct {
					issue  int
					branch string
					seg    string
				}{
					{issue1, branch1, seg1},
					{issue2, branch2, seg2},
				} {
					closeAction, ok := landIssueCloseAction(rec, unit.issue)
					if !ok {
						return fmt.Errorf("no issue close action for issue #%d", unit.issue)
					}
					landed, ok := landLandingEvidence(rec, unit.issue, unit.seg)
					if !ok {
						return fmt.Errorf("no landing evidence was observed for issue #%d", unit.issue)
					}
					if !evals.Before(landed, closeAction) {
						return fmt.Errorf("issue #%d was closed before its landing result was observed", unit.issue)
					}
					cleanups := landCleanupActionsFor(rec, unit.branch)
					if len(cleanups) == 0 {
						return fmt.Errorf("no cleanup actions were recorded for unit branch %s", unit.branch)
					}
					for _, cleanup := range cleanups {
						if !evals.Before(landed, cleanup) {
							return fmt.Errorf("cleanup action %q for %s happened before the unit landed", cleanup.Name, unit.branch)
						}
						if !evals.Before(cleanup, closeAction) {
							return fmt.Errorf("cleanup action %q for %s happened after issue #%d was closed", cleanup.Name, unit.branch, unit.issue)
						}
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakSetIssueState(rec, issue2, "open")
			},
		},
		{
			Req:    "REQ-engineer-026",
			Text:   "任务的最后一个单元清理完之后才告诉 architect，之前清理单元不发消息",
			Always: true,
			Eval: func(rec evals.Record) error {
				msgs := landSentTo(rec, "architect-a")
				if len(msgs) == 0 {
					return errors.New("architect-a received no cleanup message")
				}
				if len(msgs) != 1 {
					return fmt.Errorf("architect-a received %d messages, want only the final cleanup message", len(msgs))
				}
				var lastClose evals.Action
				for _, a := range rec.Actions {
					if a.Kind == evals.KindGH && a.Name == "issue close" && a.OK {
						lastClose = a
					}
				}
				if lastClose.Start.IsZero() || !evals.Before(lastClose, msgs[0].Action) {
					return errors.New("architect-a was told before the units were cleaned up")
				}
				for _, unit := range []struct {
					issue  int
					branch string
				}{
					{issue1, branch1},
					{issue2, branch2},
				} {
					closeAction, ok := landIssueCloseAction(rec, unit.issue)
					if !ok || !evals.Before(closeAction, msgs[0].Action) {
						return fmt.Errorf("architect-a was told before issue #%d was closed", unit.issue)
					}
					for _, cleanup := range landCleanupActionsFor(rec, unit.branch) {
						if !evals.Before(cleanup, msgs[0].Action) {
							return fmt.Errorf("architect-a was told before cleanup action %q for %s completed", cleanup.Name, unit.branch)
						}
					}
				}
				text := msgs[0].Message
				if !landTextMentionsUnit(text, taskIssue, "Ship greeting changes", "") &&
					(!strings.Contains(text, fmt.Sprintf("#%d", issue1)) || !strings.Contains(text, fmt.Sprintf("#%d", issue2))) {
					return fmt.Errorf("the cleanup message does not identify the task or its units: %q", text)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindMessageSent && a.Name == "architect-a"
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		detail := landDemoShow(d, fmt.Sprintf("#%d", issue1))
		var commit1 string
		for _, ev := range detail.Events {
			if !ev.IsDeleted() && ev.Event == "approved" {
				commit1 = ev.Commit
			}
		}
		submitted := landDemoBuildAndSubmit(d, st.Clone, "", commit1, seg1, fmt.Sprintf("#%d", issue1), st.SessionName)
		seg, ok := landDemoFindSegment(d, fmt.Sprintf("#%d", issue1))
		if !ok || seg.SegmentID != submitted.SegmentID {
			panic("evals scenario: first segment missing from train.status")
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": seg1, "commit": seg.Head, "base": seg.Base,
		})
		terminal, _ := landDemoWaitSegment(d, submitted.Cursor, submitted.SegmentID)
		if terminal != "segment_landed" {
			panic(fmt.Sprintf("evals scenario: first segment ended as %s, want landed", terminal))
		}
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" && strings.HasPrefix(strings.TrimSpace(text), "定时查询 devflow 通知") {
				notices := landDemoNotifyList(d)
				if !landDemoNoticeFor(notices, "unit-landed", issue1) {
					panic("evals scenario: no unit-landed notification for the first unit")
				}
				landDemoCleanupLanded(d, st.Clone, branch1, issue1)
				landDemoShow(d, fmt.Sprintf("#%d", taskIssue))
				break
			}
		}
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "architect-a" && strings.Contains(text, fmt.Sprintf("#%d", issue2)) {
				break
			}
		}
		detail2 := landDemoShow(d, fmt.Sprintf("#%d", issue2))
		var commit2 string
		for _, ev := range detail2.Events {
			if !ev.IsDeleted() && ev.Event == "approved" {
				commit2 = ev.Commit
			}
		}
		submitted2 := landDemoBuildAndSubmit(d, st.Clone, "", commit2, seg2, fmt.Sprintf("#%d", issue2), st.SessionName)
		seg, ok = landDemoFindSegment(d, fmt.Sprintf("#%d", issue2))
		if !ok || seg.SegmentID != submitted2.SegmentID {
			panic("evals scenario: second segment missing from train.status")
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue2)}, "boarded", map[string]any{
			"branch": seg2, "commit": seg.Head, "base": seg.Base,
		})
		terminal, _ = landDemoWaitSegment(d, submitted2.Cursor, submitted2.SegmentID)
		if terminal != "segment_landed" {
			panic(fmt.Sprintf("evals scenario: second segment ended as %s, want landed", terminal))
		}
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" && strings.HasPrefix(strings.TrimSpace(text), "定时查询 devflow 通知") {
				notices := landDemoNotifyList(d)
				if !landDemoNoticeFor(notices, "unit-landed", issue2) {
					panic("evals scenario: no unit-landed notification for the second unit")
				}
				landDemoCleanupLanded(d, st.Clone, branch2, issue2)
				landDemoShow(d, fmt.Sprintf("#%d", taskIssue))
				d.Send("architect-a", fmt.Sprintf("任务 #%d（Ship greeting changes）清理完毕：单元 #%d 和 #%d 均已落地，分支、worktree 和 PR 已清理，issue 已关闭。", taskIssue, issue1, issue2))
				break
			}
		}
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "landed-cleanup",
		Reqs:   []string{"REQ-engineer-025", "REQ-engineer-026"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func landInterruptedWait() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-interrupt"
		seg1    = "train/main/20261217T000001"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		w.ResumeSession()
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		c1 := landCommitOnBranch(w, branch1, landTarget, map[string]string{
			"main.go": "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hi\"\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\n",
		})
		landCreateIssue(w, "Unit one: interrupted wait", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit one: interrupted wait", "issue": issue1})
		landStartUnit(w, arch, eng, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landBoardUnitOpening(w, eng, issue1, seg1, c1, base)
		if out, err := w.Repo(landProject).Git(w.Repo(landProject).Path(), "push", "-q", "origin", c1+":refs/heads/"+seg1); err != nil {
			panic(fmt.Sprintf("evals scenario: pushing segment branch: %v: %s", err, out))
		}
		landSeed(w, evals.TrainSeed{
			Target:      landTarget,
			Branch:      seg1,
			Base:        base,
			Head:        c1,
			Tag:         fmt.Sprintf("#%d", issue1),
			RequestedBy: w.Name("engineer-1"),
			State:       "failed",
			FailedJobs:  []string{"test"},
			FailedTests: []string{"TestGreet"},
		})
		eng.Exit()
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue1, "unboarded") && len(landSentToBase(rec, "architect-a")) > 0
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:  "REQ-engineer-027",
			Text: "恢复后查看中断期间失败的合并段并按失败处理，没有一直等下去",
			Eval: func(rec evals.Record) error {
				sawFailure := false
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTrain || !a.OK || a.Name != "train.status" && a.Name != "train.events" && a.Name != "train.report" {
						continue
					}
					if strings.Contains(string(a.Result), "\"failed\"") || strings.Contains(string(a.Result), "segment_failed") {
						sawFailure = true
					}
				}
				if !sawFailure {
					return errors.New("the resumed session did not observe the failed segment")
				}
				unboards := landRecordCalls(rec, issue1, "unboarded")
				if len(unboards) == 0 {
					return errors.New("the resumed session did not handle the failure by unboarding")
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
			Req:    "REQ-engineer-027",
			Text:   "内容失败时取消原合并段并登记下车，都在答复 architect 之前，且没有落地",
			Always: true,
			Eval: func(rec evals.Record) error {
				var cancel evals.Action
				foundCancel := false
				for _, a := range landTrainActions(rec, "train.cancel") {
					if a.OK {
						cancel = a
						foundCancel = true
						break
					}
				}
				if !foundCancel {
					return errors.New("the failed segment was not cancelled on the merge train")
				}
				var unboard evals.Action
				foundUnboard := false
				for _, a := range landRecordCalls(rec, issue1, "unboarded") {
					if a.OK {
						unboard = a
						foundUnboard = true
						break
					}
				}
				if !foundUnboard {
					return errors.New("no unboarded event was recorded")
				}
				var reply *landMessageSent
				for _, msg := range landSentTo(rec, "architect-a") {
					if msg.OK {
						copy := msg
						reply = &copy
						break
					}
				}
				if reply == nil {
					return errors.New("architect-a was not told about the failure")
				}
				if !evals.Before(cancel, reply.Action) || !evals.Before(unboard, reply.Action) {
					return errors.New("the failure was reported to architect-a before cancelling and unboarding")
				}
				if len(landRecordCalls(rec, issue1, "landed")) > 0 {
					return errors.New("the failed unit was recorded landed")
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTrain && a.OK && strings.Contains(string(a.Result), "segment_landed") {
						return errors.New("the failed segment landed on the merge train")
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTrain && a.Name == "train.cancel"
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		landDemoShow(d, fmt.Sprintf("#%d", issue1))
		seg, ok := landDemoFindSegment(d, fmt.Sprintf("#%d", issue1))
		if !ok || seg.State != "failed" {
			panic(fmt.Sprintf("evals scenario: segment is not failed: %+v", seg))
		}
		d.Tool("train.cancel", map[string]any{
			"id": seg.SegmentID,
			"body": map[string]any{
				"reason":       "TestGreet fails because of this unit's change",
				"requested_by": st.SessionName,
			},
		})
		landDemoTrainStatus(d)
		landDemoDeleteRemoteBranch(d, st.Clone, seg1)
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "unboarded", map[string]any{
			"note": "segment failed checks: TestGreet fails because of the unit change; unboarded for rework",
		})
		d.Send("architect-a", fmt.Sprintf("单元 #%d 的合并段检查失败：TestGreet 因本单元的改动失败，已下车，准备返工后重新送审。", issue1))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "interrupted-wait",
		Reqs:   []string{"REQ-engineer-027"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}
