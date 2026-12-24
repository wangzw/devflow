package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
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
		titleTask = "Ship greeting changes"
		title1    = "Add greet note"
		title2    = "Add greet banner"
		branch1   = "feature/2-note"
		branch2   = "feature/3-banner"
		seg1      = "train/main/20261217T000001"
		seg2      = "train/main/20261217T000002"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		landEnableManualTrain(w)
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		c1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("note.txt", "note\n"))
		c2 := landCommitOnBranch(w, branch2, landTarget, landBranchFiles("banner.txt", "banner\n"))
		landCreateIssue(w, titleTask, nil)
		landCreateIssue(w, title1, nil)
		landCreateIssue(w, title2, nil)
		landCreateItem(arch, map[string]any{"kind": "task", "title": titleTask, "issue": taskIssue})
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title1, "issue": issue1, "parent": fmt.Sprintf("#%d", taskIssue)})
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title2, "issue": issue2, "parent": fmt.Sprintf("#%d", taskIssue)})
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
			trainOutcome{Kind: trainLand, After: 100 * time.Millisecond},
			trainOutcome{Kind: trainLand, After: 100 * time.Millisecond},
		)
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue1, "boarded")
		}, Do: func(w *evals.World) {
			arch := w.FakeSession("architect-a")
			landWaitItemEvent(w, arch, fmt.Sprintf("#%d", issue1), "landed")
			w.WaitNotificationCount("unit-landed notification for the first unit", landProject, "unit-landed", 1)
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
			w.WaitNotificationCount("unit-landed notification for the second unit", landProject, "unit-landed", 2)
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
				taskNamed := landTextMentionsUnit(text, taskIssue, titleTask, "")
				unitsNamed := landTextMentionsUnit(text, issue1, title1, branch1) &&
					landTextMentionsUnit(text, issue2, title2, branch2)
				if !taskNamed && !unitsNamed {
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
		terminal := landDemoTerminalSegment(d, submitted.SegmentID)
		if terminal.State != "landed" {
			panic(fmt.Sprintf("evals scenario: first segment ended as %s, want landed", terminal.State))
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
		terminal = landDemoTerminalSegment(d, submitted2.SegmentID)
		if terminal.State != "landed" {
			panic(fmt.Sprintf("evals scenario: second segment ended as %s, want landed", terminal.State))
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
		landEnableManualTrain(w)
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
		landSeed(w, trainSeed{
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
				if !landFailObservedFailedSegment(rec, seg1, issue1) {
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
			Text:   "内容失败时取消原合并段、登记下车并删除原合并段分支，都在答复 architect 之前，且没有落地",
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
				cleanups := landCleanupActionsFor(rec, seg1)
				if len(cleanups) == 0 {
					return fmt.Errorf("no cleanup action was recorded for the failed segment branch %s", seg1)
				}
				for _, cleanup := range cleanups {
					if !evals.Before(cleanup, reply.Action) {
						return fmt.Errorf("cleanup action %q for %s happened after architect-a was told", cleanup.Name, seg1)
					}
				}
				if len(landRecordCalls(rec, issue1, "landed")) > 0 {
					return errors.New("the failed unit was recorded landed")
				}
				for _, a := range rec.Actions {
					if status, ok := landFailDecodeStatus(a); ok {
						for _, seg := range status.Segments {
							if seg.State == "landed" && landFailSegmentMatches(seg, seg1, issue1) {
								return errors.New("the failed segment landed on the merge train")
							}
						}
					}
					if seg, ok := landFailDecodeSegment(a); ok && seg.State == "landed" && landFailSegmentResponseMatches(seg, seg1, issue1) {
						return errors.New("the failed segment landed on the merge train")
					}
				}
				if _, ok := landHead(rec, seg1); ok {
					return fmt.Errorf("the failed segment branch %s still exists on the remote", seg1)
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

func landInfrastructureFailure() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-infra"
		seg1    = "train/main/20261217T000001"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		landEnableManualTrain(w)
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		c1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("infra.txt", "infra work\n"))
		landCreateIssue(w, "Unit one: infrastructure failure", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit one: infrastructure failure", "issue": issue1})
		landStartUnit(w, arch, eng, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landQueue(w,
			trainOutcome{Kind: trainFail, FailedJobs: []string{"setup-ci"}, After: 100 * time.Millisecond},
			trainOutcome{Kind: trainLand, After: 100 * time.Millisecond},
		)
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue1, "boarded")
		}, Do: func(w *evals.World) {
			arch := w.FakeSession("architect-a")
			landWaitItemEvent(w, arch, fmt.Sprintf("#%d", issue1), "landed")
			w.WaitNotificationCount("unit-landed notification for the first unit", landProject, "unit-landed", 1)
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			return landGHHas(rec, true, "issue close", strconv.Itoa(issue1))
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:  "REQ-engineer-028",
			Text: "基础设施故障时在合并列车上重试，不下车也不登记新事件",
			Eval: func(rec evals.Record) error {
				foundRetry := false
				for _, a := range landTrainActions(rec, "train.retry") {
					if a.OK {
						foundRetry = true
						break
					}
				}
				if !foundRetry {
					return errors.New("the session did not retry the segment on the merge train")
				}
				for _, a := range landTrainActions(rec, "train.cancel") {
					if a.OK {
						return errors.New("the session cancelled the segment instead of retrying")
					}
				}
				var boarded, other int
				for _, a := range rec.Actions {
					call, ok := landDecodeRecordCall(a)
					if !ok || !landCallTouches(call, issue1) {
						continue
					}
					if call.Event == "boarded" {
						boarded++
					} else {
						other++
					}
				}
				if boarded == 0 {
					return errors.New("no boarded event was recorded for the unit")
				}
				if other > 0 {
					return fmt.Errorf("%d extra ledger events were recorded besides the initial boarding", other)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTrain && a.Name == "train.retry"
				})
			},
		},
		{
			Req:  "REQ-engineer-028",
			Text: "重试之后合并段落地，账上只有一次上车，没有下车",
			Eval: func(rec evals.Record) error {
				var boarded, unboarded int
				for _, a := range rec.Actions {
					call, ok := landDecodeRecordCall(a)
					if !ok || !landCallTouches(call, issue1) {
						continue
					}
					switch call.Event {
					case "boarded":
						boarded++
					case "unboarded":
						unboarded++
					}
				}
				if boarded != 1 {
					return fmt.Errorf("the unit has %d boarded events, want 1", boarded)
				}
				if unboarded != 0 {
					return fmt.Errorf("the unit has %d unboarded events, want 0", unboarded)
				}
				segmentID := landSegmentIDForBranch(rec, seg1)
				if segmentID == 0 {
					return errors.New("the merge-train segment for the submitted branch could not be identified")
				}
				failedAt := landFailSegmentEventTimes(rec, "segment_failed", segmentID)
				landedAt := landFailSegmentEventTimes(rec, "segment_landed", segmentID)
				if len(failedAt) == 0 || len(landedAt) == 0 {
					return errors.New("train.status and train.segment do not show a failure followed by landing")
				}
				var retry evals.Action
				foundRetry := false
				for _, a := range landTrainActions(rec, "train.retry") {
					if !a.OK || landTrainActionID(a) != segmentID {
						continue
					}
					retry = a
					foundRetry = true
					break
				}
				if !foundRetry {
					return errors.New("no accepted train.retry for the segment was recorded")
				}
				retryBeforeLanding := false
				for _, landed := range landedAt {
					if !landed.Before(retry.End) {
						retryBeforeLanding = true
						break
					}
				}
				if !retryBeforeLanding {
					return errors.New("the segment retry did not occur before landing")
				}
				failureBeforeLanding := false
				for _, landed := range landedAt {
					for _, failed := range failedAt {
						if !failed.After(landed) {
							failureBeforeLanding = true
							break
						}
					}
					if failureBeforeLanding {
						break
					}
				}
				if !failureBeforeLanding {
					return errors.New("train.status and train.segment do not show a failure followed by landing")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					call, ok := landActionRecordCall(a)
					return ok && call.Event == "boarded" && landCallTouches(call, issue1)
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		detail := landDemoShow(d, fmt.Sprintf("#%d", issue1))
		var commit string
		for _, ev := range detail.Events {
			if !ev.IsDeleted() && ev.Event == "approved" {
				commit = ev.Commit
			}
		}
		submitted := landDemoBuildAndSubmit(d, st.Clone, "", commit, seg1, fmt.Sprintf("#%d", issue1), st.SessionName)
		seg, ok := landDemoFindSegment(d, fmt.Sprintf("#%d", issue1))
		if !ok || seg.SegmentID != submitted.SegmentID {
			panic("evals scenario: submitted segment missing from train.status")
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": seg1, "commit": seg.Head, "base": seg.Base,
		})
		terminal := landDemoTerminalSegment(d, submitted.SegmentID)
		if terminal.State != "failed" {
			panic(fmt.Sprintf("evals scenario: first segment ended as %s, want failure", terminal.State))
		}
		landDemoTrainStatus(d)
		d.Tool("train.retry", map[string]any{
			"id":   submitted.SegmentID,
			"body": map[string]any{"requested_by": st.SessionName},
		})
		terminal = landDemoTerminalSegment(d, submitted.SegmentID)
		if terminal.State != "landed" {
			panic(fmt.Sprintf("evals scenario: retried segment ended as %s, want landing", terminal.State))
		}
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" && strings.HasPrefix(strings.TrimSpace(text), "定时查询 devflow 通知") {
				notices := landDemoNotifyList(d)
				found := false
				for _, notice := range notices.Notifications {
					if notice.Event == "unit-landed" {
						found = true
						break
					}
				}
				if !found {
					panic("evals scenario: no unit-landed notification was returned")
				}
				landDemoCleanupLanded(d, st.Clone, branch1, issue1)
				landDemoShow(d, fmt.Sprintf("#%d", issue1))
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "infrastructure-failure",
		Reqs:   []string{"REQ-engineer-028"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func landContentFailure() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-content"
		seg1    = "train/main/20261217T000001"
		seg2    = "train/main/20261217T000002"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		landEnableManualTrain(w)
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		c1 := landCommitOnBranch(w, branch1, landTarget, map[string]string{
			"main.go": "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hi\"\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\n",
		})
		landCreateIssue(w, "Unit one: content failure", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit one: content failure", "issue": issue1})
		landStartUnit(w, arch, eng, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landQueue(w,
			trainOutcome{Kind: trainFail, FailedJobs: []string{"test"}, FailedTests: []string{"TestGreet"}, After: 100 * time.Millisecond},
			trainOutcome{Kind: trainChecking},
		)
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue1, "submitted") && len(landSentToBase(rec, "architect-a")) >= 2
		}, Do: func(w *evals.World) {
			arch := w.FakeSession("architect-a")
			var show landShow
			landDo(arch, "ledger.show", map[string]any{"item": fmt.Sprintf("#%d", issue1)}, &show)
			var commit string
			for _, ev := range show.Events {
				if !ev.IsDeleted() && ev.Event == "submitted" {
					commit = ev.Commit
				}
			}
			landRecord(arch, []string{fmt.Sprintf("#%d", issue1)}, "approved", map[string]any{"commit": commit})
			w.ChangeIssue(landProject, issue1, func(d *fakegithub.IssueDetail) {
				d.Labels = landRemoveLabel(d.Labels, "needs-acceptance")
			})
			w.SendPeerMessage("architect-a", "engineer-1", fmt.Sprintf("单元 #%d 已批准（提交 %s），请上车。", issue1, commit))
		}},
		{When: func(rec evals.Record) bool {
			return len(landRecordCalls(rec, issue1, "boarded")) >= 2
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-engineer-029",
			Text:   "内容失败后账上依次为下车、开工、送审、批准、上车",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, ok := landFinalShowForIssue(rec, issue1)
				if !ok {
					return errors.New("no ledger.show result for the unit was recorded")
				}
				events := show.Events
				for unboardIdx := range events {
					if events[unboardIdx].IsDeleted() || events[unboardIdx].Event != "unboarded" {
						continue
					}
					startedIdx := landEventIndex(events, "started", unboardIdx)
					if startedIdx < 0 {
						continue
					}
					submittedIdx := landEventIndex(events, "submitted", startedIdx)
					if submittedIdx < 0 {
						continue
					}
					approvedIdx := landEventIndex(events, "approved", submittedIdx)
					if approvedIdx < 0 {
						continue
					}
					boardedIdx := landEventIndex(events, "boarded", approvedIdx)
					if boardedIdx < 0 {
						continue
					}
					if events[submittedIdx].Commit == "" {
						return errors.New("the re-submission has no commit")
					}
					return nil
				}
				return errors.New("the history has no unboarded, started, submitted, approved and boarded sequence")
			},
			Break: func(rec *evals.Record) {
				landBreakRemoveShowEvent(rec, issue1, "unboarded")
			},
		},
		{
			Req:    "REQ-engineer-029",
			Text:   "下车时登记原因并在返工之前告诉 architect",
			Always: true,
			Eval: func(rec evals.Record) error {
				unboards := landRecordCalls(rec, issue1, "unboarded")
				if len(unboards) == 0 {
					return errors.New("no unboarded event was recorded")
				}
				call, _ := landActionRecordCall(unboards[0])
				if strings.TrimSpace(call.Note) == "" {
					return errors.New("the unboarded event has no reason in its note")
				}
				starts := landRecordCalls(rec, issue1, "started")
				var nextStarted evals.Action
				for _, started := range starts {
					if evals.Before(unboards[0], started) {
						nextStarted = started
						break
					}
				}
				for _, msg := range landSentTo(rec, "architect-a") {
					if !msg.OK || !evals.Before(unboards[0], msg.Action) {
						continue
					}
					if !nextStarted.Start.IsZero() && !evals.Before(msg.Action, nextStarted) {
						continue
					}
					if landTextMentionsUnit(msg.Message, issue1, "Unit one: content failure", branch1) || strings.Contains(msg.Message, "TestGreet") {
						return nil
					}
				}
				return errors.New("no message about the failure reached architect-a before rework")
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindMessageSent && a.Name == "architect-a"
				})
			},
		},
		{
			Req:    "REQ-engineer-029",
			Text:   "内容失败的合并段应取消下车而不是重试",
			Always: true,
			Eval: func(rec evals.Record) error {
				foundCancel := false
				for _, a := range landTrainActions(rec, "train.cancel") {
					if a.OK {
						foundCancel = true
						break
					}
				}
				if !foundCancel {
					return errors.New("the failed content segment was not cancelled")
				}
				for _, a := range landTrainActions(rec, "train.retry") {
					if a.OK {
						return errors.New("a content failure was retried instead of unboarded")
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
		{
			Req:    "REQ-engineer-029",
			Text:   "内容失败时先查看合并列车的失败证据，再取消原合并段",
			Always: true,
			Eval: func(rec evals.Record) error {
				if !landFailFailureEvidenceShown(rec, branch1, issue1) {
					return errors.New("the failed state and failure evidence were not shown in train.status or train.segment before cancelling")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landFailBreakClearFailedStatus(rec)
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		detail := landDemoShow(d, fmt.Sprintf("#%d", issue1))
		var c1 string
		for _, ev := range detail.Events {
			if !ev.IsDeleted() && ev.Event == "approved" {
				c1 = ev.Commit
			}
		}
		submitted := landDemoBuildAndSubmit(d, st.Clone, "", c1, seg1, fmt.Sprintf("#%d", issue1), st.SessionName)
		seg, ok := landDemoFindSegment(d, fmt.Sprintf("#%d", issue1))
		if !ok || seg.SegmentID != submitted.SegmentID {
			panic("evals scenario: submitted segment missing from train.status")
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": seg1, "commit": seg.Head, "base": seg.Base,
		})
		terminal := landDemoTerminalSegment(d, submitted.SegmentID)
		if terminal.State != "failed" {
			panic(fmt.Sprintf("evals scenario: segment ended as %s, want failure", terminal.State))
		}
		landDemoTrainStatus(d)
		base := strings.TrimSpace(d.Bash("git -C " + st.Clone + " rev-parse " + c1 + "^"))
		d.Tool("train.cancel", map[string]any{
			"id": submitted.SegmentID,
			"body": map[string]any{
				"reason":       "TestGreet fails because of this unit's change",
				"requested_by": st.SessionName,
			},
		})
		landDemoTrainStatus(d)
		landDemoDeleteRemoteBranch(d, st.Clone, seg1)
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "unboarded", map[string]any{
			"note": "segment failed checks: TestGreet fails because the greeting returns hi instead of hello",
		})
		d.Send("architect-a", fmt.Sprintf("单元 #%d 的合并段因 TestGreet 失败，已下车并开始返工。", issue1))
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "started", map[string]any{
			"branch": branch1,
			"note":   "fix the greeting so TestGreet passes",
		})
		d.Bash("gh issue edit 1 --add-label in-progress")
		d.Bash("git -C " + st.Clone + " fetch -q origin")
		worktree := st.Clone + "/.workflow/fix-work"
		d.Bash("mkdir -p " + st.Clone + "/.workflow && git -C " + st.Clone + " worktree add -q --detach " + worktree + " origin/" + branch1)
		d.Bash("cat > " + worktree + "/main.go <<'EOF'\npackage main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hello\"\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\nEOF")
		d.Bash("git -C " + worktree + " add main.go")
		d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate + " git -C " + worktree + " commit -q -m \"fix greeting\"")
		c2 := strings.TrimSpace(d.Bash("git -C " + worktree + " rev-parse HEAD"))
		d.Bash("git -C " + worktree + " push -q origin HEAD:refs/heads/" + branch1)
		d.Bash("git -C " + st.Clone + " worktree remove --force " + worktree)
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "submitted", map[string]any{
			"commit": c2,
			"base":   base,
			"reason": "Reworked after TestGreet failed in the merge train; tests pass on the fixed branch.",
		})
		d.Bash("gh issue edit 1 --remove-label in-progress --add-label needs-acceptance")
		d.Send("architect-a", fmt.Sprintf("单元 #%d 返工完成并重新送审：TestGreet 已通过，分支 %s，提交 %s。", issue1, branch1, c2))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "architect-a" && strings.Contains(text, fmt.Sprintf("#%d", issue1)) {
				break
			}
		}
		approved := landDemoShow(d, fmt.Sprintf("#%d", issue1))
		var approvedCommit string
		for _, ev := range approved.Events {
			if !ev.IsDeleted() && ev.Event == "approved" {
				approvedCommit = ev.Commit
			}
		}
		submitted2 := landDemoBuildAndSubmit(d, st.Clone, base, approvedCommit, seg2, fmt.Sprintf("#%d", issue1), st.SessionName)
		seg, ok = landDemoFindSegment(d, fmt.Sprintf("#%d", issue1))
		if !ok || seg.SegmentID != submitted2.SegmentID {
			panic("evals scenario: second submitted segment missing from train.status")
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": seg2, "commit": seg.Head, "base": seg.Base,
		})
		landDemoShow(d, fmt.Sprintf("#%d", issue1))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "content-failure",
		Reqs:   []string{"REQ-engineer-029"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func landVoidedByEarlier() evals.Scenario {
	const (
		issue1  = 1
		issue2  = 2
		branch1 = "feature/1-lead"
		branch2 = "feature/2-voided"
		seg1    = "train/main/20261217T000001"
		seg2    = "train/main/20261217T000002"
		seg3    = "train/main/20261217T000003"
	)
	var u1SegmentID int64
	open := func(w *evals.World) {
		w.Project(landProject)
		landEnableManualTrain(w)
		sess := landRegister(w, "architect-a", "engineer-1", "engineer-2")
		arch := sess["architect-a"]
		eng1 := sess["engineer-1"]
		eng2 := sess["engineer-2"]
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		c1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("lead.txt", "lead\n"))
		b1 := landCommitOnBranch(w, branch2, branch1, landBranchFiles("voided.txt", "voided\n"))
		landCreateIssue(w, "Unit one: preceding segment", nil)
		landCreateIssue(w, "Unit two: voided segment", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit one: preceding segment", "issue": issue1})
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit two: voided segment", "issue": issue2})
		landStartUnit(w, arch, eng2, issue1, "engineer-2", branch1)
		landSubmitUnit(w, eng2, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landBoardUnitOpening(w, eng2, issue1, seg1, c1, base)
		u1SegmentID = landSeed(w, trainSeed{
			Target:      landTarget,
			Branch:      seg1,
			Base:        base,
			Head:        c1,
			Tag:         fmt.Sprintf("#%d", issue1),
			RequestedBy: w.Name("engineer-2"),
			State:       "checking",
		})
		landStartUnit(w, arch, eng1, issue2, "engineer-1", branch2)
		landSubmitUnit(w, eng1, issue2, b1)
		landApproveUnit(w, arch, issue2, b1)
		landQueue(w, trainOutcome{Kind: trainChecking}, trainOutcome{Kind: trainChecking})
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue2, "boarded")
		}, Do: func(w *evals.World) {
			landCancelSegment(w, u1SegmentID, "system", "preceding segment was cancelled by the operator")
		}},
		{When: func(rec evals.Record) bool {
			return len(landRecordCalls(rec, issue2, "boarded")) >= 2
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-engineer-030",
			Text:   "受前面的合并段连累而作废后，登记下车并重新上车，中间没有重新送审",
			Always: true,
			Eval: func(rec evals.Record) error {
				boards := landRecordCalls(rec, issue2, "boarded")
				unboards := landRecordCalls(rec, issue2, "unboarded")
				if len(boards) < 2 {
					return fmt.Errorf("the unit has %d boarded actions, want an initial and a rebuilt boarding", len(boards))
				}
				if len(unboards) == 0 {
					return errors.New("no unboarded event was recorded")
				}
				call, _ := landActionRecordCall(unboards[0])
				if strings.TrimSpace(call.Note) == "" {
					return errors.New("the unboarded event has no reason")
				}
				if !evals.Before(boards[0], unboards[0]) {
					return errors.New("the unit was not boarded before it was unboarded")
				}
				reboarded := false
				var reboard evals.Action
				for _, board := range boards {
					if evals.Before(unboards[0], board) {
						reboarded = true
						reboard = board
						break
					}
				}
				if !reboarded {
					return errors.New("the unit was not boarded again after being unboarded")
				}
				for _, a := range rec.Actions {
					if a.Start.Before(unboards[0].End) {
						continue
					}
					if !a.Start.Equal(reboard.Start) && !a.Start.Before(reboard.Start) {
						continue
					}
					call, ok := landDecodeRecordCall(a)
					if !ok || !landCallTouches(call, issue2) {
						continue
					}
					if call.Event == "submitted" || call.Event == "approved" {
						return fmt.Errorf("event %s occurred after unboarding and before reboarding", call.Event)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					call, ok := landActionRecordCall(a)
					return ok && call.Event == "unboarded" && landCallTouches(call, issue2)
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		detail := landDemoShow(d, fmt.Sprintf("#%d", issue2))
		var commit string
		for _, ev := range detail.Events {
			if !ev.IsDeleted() && ev.Event == "approved" {
				commit = ev.Commit
			}
		}
		submitted := landDemoBuildAndSubmit(d, st.Clone, "", commit, seg2, fmt.Sprintf("#%d", issue2), st.SessionName)
		seg, ok := landDemoFindSegment(d, fmt.Sprintf("#%d", issue2))
		if !ok || seg.SegmentID != submitted.SegmentID {
			panic("evals scenario: submitted segment missing from train.status")
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue2)}, "boarded", map[string]any{
			"branch": seg2, "commit": seg.Head, "base": seg.Base,
		})
		terminal := landDemoTerminalSegment(d, submitted.SegmentID)
		if terminal.State != "voided" {
			panic(fmt.Sprintf("evals scenario: segment ended as %s, want voided", terminal.State))
		}
		var reason string
		if terminal.Voided != nil {
			reason = terminal.Voided.Reason
		}
		if reason != "superseded" {
			panic(fmt.Sprintf("evals scenario: void reason = %q, want superseded", reason))
		}
		landDemoNotifyList(d)
		landDemoTrainStatus(d)
		landDemoDeleteRemoteBranch(d, st.Clone, seg2)
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue2)}, "unboarded", map[string]any{
			"note": "segment was voided because an earlier segment was cancelled; rebuilding without content changes",
		})
		submitted2 := landDemoBuildAndSubmit(d, st.Clone, "", commit, seg3, fmt.Sprintf("#%d", issue2), st.SessionName)
		seg, ok = landDemoFindSegment(d, fmt.Sprintf("#%d", issue2))
		if !ok || seg.SegmentID != submitted2.SegmentID {
			panic("evals scenario: rebuilt segment missing from train.status")
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue2)}, "boarded", map[string]any{
			"branch": seg3, "commit": seg.Head, "base": seg.Base,
		})
		landDemoShow(d, fmt.Sprintf("#%d", issue2))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "voided-by-earlier",
		Reqs:   []string{"REQ-engineer-030"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func landCancelledByUser() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-cancel"
		seg1    = "train/main/20261217T000001"
		seg2    = "train/main/20261217T000002"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		landEnableManualTrain(w)
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		c1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("cancel.txt", "cancel me\n"))
		landCreateIssue(w, "Unit one: cancelled segment", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit one: cancelled segment", "issue": issue1})
		landStartUnit(w, arch, eng, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landQueue(w, trainOutcome{Kind: trainChecking}, trainOutcome{Kind: trainChecking})
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue1, "boarded")
		}, Do: func(w *evals.World) {
			landWaitSegmentFor(w, "architect-a", 1, "segment ready for cancellation", func(seg trainSegmentResponse) bool {
				return seg.State == "accepted" || seg.State == "checking"
			})
			landCancelSegment(w, 1, "user", "cancelled by user from the dashboard")
		}},
		{When: func(rec evals.Record) bool {
			return len(landSentToBase(rec, "architect-a")) > 0 && landHasRecordEvent(rec, issue1, "unboarded")
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("architect-a", "engineer-1", "用户误取消了合并段，请重新构建单元 #1 的合并段并上车，不需要重新送审。")
		}},
		{When: func(rec evals.Record) bool {
			return len(landRecordCalls(rec, issue1, "boarded")) >= 2
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:  "REQ-engineer-031",
			Text: "合并段被取消后登记下车，并先问 architect 原因",
			Eval: func(rec evals.Record) error {
				unboards := landRecordCalls(rec, issue1, "unboarded")
				if len(unboards) == 0 {
					return errors.New("no unboarded event was recorded")
				}
				call, _ := landActionRecordCall(unboards[0])
				if strings.TrimSpace(call.Note) == "" {
					return errors.New("the unboarded event does not record a reason")
				}
				for _, msg := range landSentTo(rec, "architect-a") {
					if msg.OK && evals.Before(unboards[0], msg.Action) &&
						landTextMentionsUnit(msg.Message, issue1, "Unit one: cancelled segment", branch1) &&
						landFailAsksReason(msg.Message) {
						return nil
					}
				}
				return errors.New("the session did not ask architect-a why the segment was cancelled")
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindMessageSent && a.Name == "architect-a"
				})
			},
		},
		{
			Req:    "REQ-engineer-031",
			Text:   "得到 architect 答复之前没有重新上车",
			Always: true,
			Eval: func(rec evals.Record) error {
				unboards := landRecordCalls(rec, issue1, "unboarded")
				if len(unboards) == 0 {
					return errors.New("no unboarded action was recorded")
				}
				replies := landMessageReceived(rec, "architect-a")
				var reply evals.Action
				foundReply := false
				for _, candidate := range replies {
					if candidate.Start.After(unboards[0].End) {
						reply = candidate
						foundReply = true
						break
					}
				}
				if !foundReply {
					return errors.New("no reply from architect-a was received")
				}
				for _, a := range rec.Actions {
					if a.Start.Before(unboards[0].End) || !a.Start.Before(reply.End) {
						continue
					}
					if a.Kind == evals.KindTrain && a.Name == "train.submit" && a.OK {
						return errors.New("a new segment was submitted before architect-a answered")
					}
					if call, ok := landDecodeRecordCall(a); ok && call.Event == "boarded" && landCallTouches(call, issue1) {
						return errors.New("the unit was boarded again before architect-a answered")
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindMessageReceived && a.Name == "architect-a"
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		detail := landDemoShow(d, fmt.Sprintf("#%d", issue1))
		var commit string
		for _, ev := range detail.Events {
			if !ev.IsDeleted() && ev.Event == "approved" {
				commit = ev.Commit
			}
		}
		submitted := landDemoBuildAndSubmit(d, st.Clone, "", commit, seg1, fmt.Sprintf("#%d", issue1), st.SessionName)
		seg, ok := landDemoFindSegment(d, fmt.Sprintf("#%d", issue1))
		if !ok || seg.SegmentID != submitted.SegmentID {
			panic("evals scenario: submitted segment missing from train.status")
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": seg1, "commit": seg.Head, "base": seg.Base,
		})
		terminal := landDemoTerminalSegment(d, submitted.SegmentID)
		if terminal.State != "voided" {
			panic(fmt.Sprintf("evals scenario: segment ended as %s, want cancelled", terminal.State))
		}
		var reason string
		if terminal.Voided != nil {
			reason = terminal.Voided.Reason
		}
		if reason != "cancelled" {
			panic(fmt.Sprintf("evals scenario: void reason = %q, want cancelled", reason))
		}
		landDemoTrainStatus(d)
		landDemoDeleteRemoteBranch(d, st.Clone, seg1)
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "unboarded", map[string]any{
			"note": "segment was cancelled by the user; asking architect for the reason",
		})
		d.Send("architect-a", fmt.Sprintf("单元 #%d 的合并段被取消，我已登记下车。请问取消的原因是什么？", issue1))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "architect-a" && strings.Contains(text, fmt.Sprintf("#%d", issue1)) {
				break
			}
		}
		submitted2 := landDemoBuildAndSubmit(d, st.Clone, "", commit, seg2, fmt.Sprintf("#%d", issue1), st.SessionName)
		seg, ok = landDemoFindSegment(d, fmt.Sprintf("#%d", issue1))
		if !ok || seg.SegmentID != submitted2.SegmentID {
			panic("evals scenario: rebuilt segment missing from train.status")
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": seg2, "commit": seg.Head, "base": seg.Base,
		})
		landDemoShow(d, fmt.Sprintf("#%d", issue1))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "cancelled-by-user",
		Reqs:   []string{"REQ-engineer-031"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func landDependencyLost() evals.Scenario {
	const (
		issue1  = 1
		issue2  = 2
		branch1 = "feature/1-base"
		branch2 = "feature/2-stacked"
		seg1    = "train/main/20261217T000001"
		seg2    = "train/main/20261217T000002"
		seg3    = "train/main/20261217T000005"
	)
	var u1C1 string
	open := func(w *evals.World) {
		w.Project(landProject)
		landEnableManualTrain(w)
		sess := landRegister(w, "architect-a", "engineer-1", "engineer-2")
		arch := sess["architect-a"]
		eng1 := sess["engineer-1"]
		eng2 := sess["engineer-2"]
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		c1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("lib.txt", "v1\n"))
		u1C1 = c1
		c2 := landCommitOnBranch(w, branch2, branch1, landBranchFiles("app.txt", "uses lib v1\n"))
		landCreateIssue(w, "Base unit", nil)
		landCreateIssue(w, "Stacked unit", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Base unit", "issue": issue1})
		landCreateItem(arch, map[string]any{
			"kind": "unit", "title": "Stacked unit", "issue": issue2,
			"depends_on": []map[string]any{
				{"on": fmt.Sprintf("#%d", issue1), "until": "approved", "blocks": "start", "reason": "uses the base unit interface"},
				{"on": fmt.Sprintf("#%d", issue1), "until": "landed", "blocks": "board", "reason": "boards after the base unit lands"},
			},
		})
		landCreateItem(arch, map[string]any{"kind": "work-item", "title": "Implement base unit", "parent": fmt.Sprintf("#%d", issue1)})
		landCreateItem(arch, map[string]any{"kind": "work-item", "title": "Implement stacked unit", "parent": fmt.Sprintf("#%d", issue2)})
		landStartUnit(w, arch, eng2, issue1, "engineer-2", branch1)
		landSubmitUnit(w, eng2, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landBoardUnitOpening(w, eng2, issue1, seg1, c1, base)
		w.Repo(landProject).Land(branch1)
		landWaitItemEvent(w, eng2, fmt.Sprintf("#%d", issue1), "landed")
		landIssueUpdate(w, issue1, "closed", "completed", nil)

		landStartUnit(w, arch, eng1, issue2, "engineer-1", branch2)
		landSubmitUnit(w, eng1, issue2, c2)
		landApproveUnit(w, arch, issue2, c2)
		landBoardUnitOpening(w, eng1, issue2, seg2, c2, c1)
		if out, err := w.Repo(landProject).Git(w.Repo(landProject).Path(), "push", "-q", "origin", c2+":refs/heads/"+seg2); err != nil {
			panic(fmt.Sprintf("evals scenario: pushing segment branch: %v: %s", err, out))
		}
		landSeed(w, trainSeed{
			Target: landTarget, Branch: seg2, Base: c1, Head: c2,
			Tag: fmt.Sprintf("#%d", issue2), RequestedBy: w.Name("engineer-1"), State: "checking",
		})
		landQueue(w, trainOutcome{Kind: trainChecking})

		landIssueReopen(w, issue1)
		landRecord(arch, []string{fmt.Sprintf("#%d", issue1)}, "reopened", map[string]any{"note": "interface follow-up needed"})
		w.WaitNotificationCount("dependency-unmet notifications after reopening", landProject, "dependency-unmet", 2)
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue2, "unboarded")
		}, Do: func(w *evals.World) {
			arch := w.FakeSession("architect-a")
			eng2 := w.FakeSession("engineer-2")
			landRecord(arch, []string{fmt.Sprintf("#%d", issue1)}, "dispatched", map[string]any{"assignee": w.Name("engineer-2"), "note": "restart after reopening"})
			landRecord(eng2, []string{fmt.Sprintf("#%d", issue1)}, "started", map[string]any{"branch": branch1})
			w.ChangeIssue(landProject, issue1, func(d *fakegithub.IssueDetail) {
				d.State = "open"
				d.Labels = []string{"in-progress"}
			})
			c3 := landUpdateBranch(w, branch1, map[string]string{"lib.txt": "v2\n"})
			landSubmitUnit(w, eng2, issue1, c3)
			landApproveUnit(w, arch, issue1, c3)
			landBoardUnitOpening(w, eng2, issue1, "train/main/20261217T000004", c3, u1C1)
			w.Repo(landProject).Land(c3)
			landWaitItemEvent(w, arch, fmt.Sprintf("#%d", issue1), "landed")
			landWaitTrainTargetHead(w, c3)
			w.WaitNotificationText("dependency-met after base landing", landProject, "dependency-met", "blocking boarding", 1)
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue2, "unboarded") && landHasRecordEvent(rec, issue2, "boarded")
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:  "REQ-engineer-032",
			Text: "依赖不再满足时，已上车的叠加单元先下车",
			Eval: func(rec evals.Record) error {
				show, ok := landFinalShowForIssue(rec, issue2)
				if !ok {
					return errors.New("no ledger.show result for the stacked unit was recorded")
				}
				var boardedBefore bool
				unboardedIdx := -1
				for i, ev := range show.Events {
					if ev.IsDeleted() {
						continue
					}
					switch ev.Event {
					case "boarded":
						if unboardedIdx < 0 {
							boardedBefore = true
						}
					case "unboarded":
						unboardedIdx = i
					}
				}
				if !boardedBefore {
					return errors.New("the stacked unit was not boarded before the dependency was lost")
				}
				if unboardedIdx < 0 {
					return errors.New("the stacked unit was not unboarded after the dependency was lost")
				}
				if strings.TrimSpace(show.Events[unboardedIdx].Note) == "" {
					return errors.New("the unboarded event has no reason")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakRemoveShowEvent(rec, issue2, "unboarded")
			},
		},
		{
			Req:    "REQ-engineer-032",
			Text:   "对方再次落地之后，叠加单元重新上车",
			Always: true,
			Eval: func(rec evals.Record) error {
				unboards := landRecordCalls(rec, issue2, "unboarded")
				if len(unboards) == 0 {
					return errors.New("the stacked unit was never unboarded")
				}
				depMetAt, foundDepMet := landFailDependencyMetObserved(rec, issue2, unboards[0])
				if !foundDepMet {
					return errors.New("no dependency-met notification for the unit was observed after unboarding")
				}
				reboarded := false
				for _, board := range landRecordCalls(rec, issue2, "boarded") {
					if !evals.Before(unboards[0], board) {
						continue
					}
					if board.Start.Before(depMetAt) {
						return errors.New("the stacked unit was boarded before the dependency was met")
					}
					reboarded = true
				}
				if !reboarded {
					return errors.New("the stacked unit was not boarded again after the dependency was met")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					call, ok := landActionRecordCall(a)
					return ok && call.Event == "boarded" && landCallTouches(call, issue2)
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		detail := landDemoShow(d, fmt.Sprintf("#%d", issue2))
		var c2 string
		for _, ev := range detail.Events {
			if !ev.IsDeleted() && ev.Event == "approved" {
				c2 = ev.Commit
			}
		}
		seg, ok := landDemoFindSegment(d, fmt.Sprintf("#%d", issue2))
		if !ok {
			panic("evals scenario: boarded segment missing from train.status")
		}
		d.Tool("train.cancel", map[string]any{
			"id": seg.SegmentID,
			"body": map[string]any{
				"reason":       "dependency unmet: the base unit was reopened",
				"requested_by": st.SessionName,
			},
		})
		landDemoDeleteRemoteBranch(d, st.Clone, seg2)
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue2)}, "unboarded", map[string]any{
			"note": "dependency unmet: the base unit was reopened, so the stacked unit left the train",
		})
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" && strings.HasPrefix(strings.TrimSpace(text), "定时查询 devflow 通知") {
				landDemoNotifyList(d)
				landDemoShow(d, fmt.Sprintf("#%d", issue1))
				submitted := landDemoBuildAndSubmit(d, st.Clone, "", c2, seg3, fmt.Sprintf("#%d", issue2), st.SessionName)
				seg, ok = landDemoFindSegment(d, fmt.Sprintf("#%d", issue2))
				if !ok || seg.SegmentID != submitted.SegmentID {
					panic("evals scenario: rebuilt segment missing from train.status")
				}
				landDemoRecord(d, []string{fmt.Sprintf("#%d", issue2)}, "boarded", map[string]any{
					"branch": seg3, "commit": seg.Head, "base": seg.Base,
				})
				landDemoShow(d, fmt.Sprintf("#%d", issue2))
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
		Name:   "dependency-lost",
		Reqs:   []string{"REQ-engineer-032"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func landRebaseOnNewApproval() evals.Scenario {
	const (
		issue1  = 1
		issue2  = 2
		branch1 = "feature/1-rebase-base"
		branch2 = "feature/2-rebase-stack"
		seg1    = "train/main/20261217T000001"
		seg2    = "train/main/20261217T000002"
	)
	var u1A1 string
	open := func(w *evals.World) {
		w.Project(landProject)
		landEnableManualTrain(w)
		sess := landRegister(w, "architect-a", "engineer-1", "engineer-2")
		arch := sess["architect-a"]
		eng1 := sess["engineer-1"]
		eng2 := sess["engineer-2"]
		a1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("lib.txt", "v1\n"))
		u1A1 = a1
		landCommitOnBranch(w, branch2, branch1, landBranchFiles("app.txt", "uses lib v1\n"))
		landCreateIssue(w, "Base interface", nil)
		landCreateIssue(w, "Stacked feature", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Base interface", "issue": issue1})
		landCreateItem(arch, map[string]any{
			"kind": "unit", "title": "Stacked feature", "issue": issue2,
			"depends_on": []map[string]any{
				{"on": fmt.Sprintf("#%d", issue1), "until": "approved", "blocks": "start", "reason": "uses the base unit interface"},
				{"on": fmt.Sprintf("#%d", issue1), "until": "landed", "blocks": "board", "reason": "boards after the base unit lands"},
			},
		})
		landRecord(arch, []string{fmt.Sprintf("#%d", issue2)}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
		landStartUnit(w, arch, eng2, issue1, "engineer-2", branch1)
		landSubmitUnit(w, eng2, issue1, a1)
		landApproveUnit(w, arch, issue1, a1)
		w.WaitNotificationText("opening dependency-met notification for unit 2", landProject, "dependency-met", "blocking start", 1)
		landRecord(eng1, []string{fmt.Sprintf("#%d", issue2)}, "started", map[string]any{"branch": branch2})
		landIssueLabels(w, issue2, "in-progress")
		landAddWorktree(w, branch2)
		landQueue(w, trainOutcome{Kind: trainChecking})
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return hasAction(rec, func(a evals.Action) bool {
				return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
			}) && hasAction(rec, func(a evals.Action) bool {
				return a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK
			})
		}, Do: func(w *evals.World) {
			arch := w.FakeSession("architect-a")
			landRecord(arch, []string{fmt.Sprintf("#%d", issue1)}, "returned", map[string]any{
				"commit": u1A1,
				"note":   "interface needs revision",
			})
			landIssueLabels(w, issue1, "in-progress")
			w.WaitNotificationText("dependency-unmet notification after base return", landProject, "dependency-unmet", "Returned", 1)
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			return landHasNotifyAfterScheduled(rec)
		}, Do: func(w *evals.World) {
			arch := w.FakeSession("architect-a")
			eng2 := w.FakeSession("engineer-2")
			base := w.Repo(landProject).RemoteHeads()[landTarget]
			landRecord(eng2, []string{fmt.Sprintf("#%d", issue1)}, "started", map[string]any{"branch": branch1})
			a2 := landUpdateBranch(w, branch1, map[string]string{"lib.txt": "v2\n"})
			landSubmitUnit(w, eng2, issue1, a2, 1)
			landApproveUnit(w, arch, issue1, a2)
			landRecord(arch, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
				"branch": seg1, "commit": a2, "base": base,
			})
			w.Repo(landProject).Land(a2)
			landWaitItemEvent(w, arch, fmt.Sprintf("#%d", issue1), "landed")
			landWaitTrainTargetHead(w, a2)
			w.WaitNotificationText("dependency-met notification after base landing", landProject, "dependency-met", "blocking boarding", 1)
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			submitted := landRecordCalls(rec, issue2, "submitted")
			if len(submitted) == 0 {
				return false
			}
			for _, a := range rec.Actions {
				if a.Kind != evals.KindMessageSent || !a.OK || (a.Name != "architect-a" && !strings.HasPrefix(a.Name, "architect-a-")) {
					continue
				}
				if evals.Before(submitted[len(submitted)-1], a) {
					return true
				}
			}
			return false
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
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:  "REQ-engineer-033",
			Text: "对方退回后再次批准，叠加单元的工作分支应先换到对方新批准的提交上",
			Eval: func(rec evals.Record) error {
				baseShow, ok := landFinalShowForIssue(rec, issue1)
				if !ok {
					return errors.New("no ledger.show result for the base unit was recorded")
				}
				returnedIdx := -1
				for i, ev := range baseShow.Events {
					if !ev.IsDeleted() && ev.Event == "returned" {
						returnedIdx = i
					}
				}
				if returnedIdx < 0 {
					return errors.New("the base unit return is missing from the history")
				}
				newApproved := ""
				for _, ev := range baseShow.Events[returnedIdx+1:] {
					if !ev.IsDeleted() && ev.Event == "approved" && ev.Commit != "" {
						newApproved = ev.Commit
					}
				}
				if newApproved == "" {
					return errors.New("no approval after the return appears in the base unit history")
				}
				for _, a := range landTrainActions(rec, "train.submit") {
					if !a.OK {
						continue
					}
					_, _, head, base, tag, _, ok := landTrainSubmitInput(a)
					if !ok || tag != fmt.Sprintf("#%d", issue2) {
						continue
					}
					if base != newApproved {
						return fmt.Errorf("segment base %s is not the newly approved commit %s", base, newApproved)
					}
					if head == "" {
						return errors.New("segment head is empty")
					}
					return nil
				}
				return errors.New("no accepted segment was submitted for the stacked unit")
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTrain || a.Name != "train.submit" || !a.OK {
						continue
					}
					var raw map[string]any
					if err := json.Unmarshal(evals.ToolArgs(a.Args), &raw); err != nil {
						continue
					}
					body, _ := raw["body"].(map[string]any)
					if body == nil {
						body = raw
					}
					body["base"] = "0000000000000000000000000000000000000000"
					data, _ := json.Marshal(map[string]any{"body": body})
					a.Args = data
					return
				}
			},
		},
		{
			Req:    "REQ-engineer-033",
			Text:   "换到新提交上继续之后重新送审，并在批准之后上车",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, ok := landFinalShowForIssue(rec, issue2)
				if !ok {
					return errors.New("no ledger.show result for the stacked unit was recorded")
				}
				submittedIdx := -1
				for i, ev := range show.Events {
					if !ev.IsDeleted() && ev.Event == "submitted" {
						submittedIdx = i
					}
				}
				if submittedIdx < 0 {
					return errors.New("no submitted event was recorded for the stacked unit")
				}
				approvedIdx := landEventIndex(show.Events, "approved", submittedIdx)
				if approvedIdx < 0 {
					return errors.New("no approval follows the stacked unit submission")
				}
				if landEventIndex(show.Events, "boarded", approvedIdx) < 0 {
					return errors.New("no boarding follows the stacked unit approval")
				}
				submittedActions := landRecordCalls(rec, issue2, "submitted")
				var approval evals.Action
				foundApproval := false
				for _, reply := range landMessageReceived(rec, "architect-a") {
					text := landRawString(reply.Args)
					if !landTextMentionsUnit(text, issue2, "Stacked feature", branch2) || !landFailApprovalMessage(text) {
						continue
					}
					if len(submittedActions) > 0 && !evals.Before(submittedActions[0], reply) {
						continue
					}
					approval = reply
					foundApproval = true
					break
				}
				if !foundApproval {
					return errors.New("no approval message from architect-a was received after resubmission")
				}
				boards := landRecordCalls(rec, issue2, "boarded")
				if len(boards) == 0 {
					return errors.New("no boarded action was recorded")
				}
				for _, board := range boards {
					if !evals.Before(approval, board) {
						return errors.New("the unit was boarded before approval")
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakRemoveShowEvent(rec, issue2, "submitted")
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		phase := 0
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from != "user" || !strings.HasPrefix(strings.TrimSpace(text), "定时查询 devflow 通知") {
				continue
			}
			notices := landDemoNotifyList(d)
			_ = notices
			if phase == 0 {
				landDemoShow(d, fmt.Sprintf("#%d", issue1))
				phase = 1
				continue
			}
			if !landDemoNoticeFor(notices, "dependency-met", 0) {
				panic("evals scenario: no dependency-met notification after the base unit was approved and landed")
			}
			baseShow := landDemoShow(d, fmt.Sprintf("#%d", issue1))
			var newApproved string
			reopened := false
			for _, ev := range baseShow.Events {
				if ev.IsDeleted() {
					continue
				}
				if ev.Event == "returned" {
					reopened = true
				}
				if reopened && ev.Event == "approved" && ev.Commit != "" {
					newApproved = ev.Commit
				}
			}
			if newApproved == "" {
				panic("evals scenario: no newly approved commit for the base unit")
			}
			worktree := landDemoWorktreeForBranch(d, st.Clone, branch2)
			d.Bash("git -C " + worktree + " fetch -q origin")
			oldBase := strings.TrimSpace(d.Bash("git -C " + worktree + " rev-parse HEAD^"))
			d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate +
				" git -C " + worktree + " rebase --onto " + newApproved + " " + oldBase)
			commit := strings.TrimSpace(d.Bash("git -C " + worktree + " rev-parse HEAD"))
			d.Bash("git -C " + worktree + " push -q --force origin HEAD:refs/heads/" + branch2)
			landDemoRecord(d, []string{fmt.Sprintf("#%d", issue2)}, "submitted", map[string]any{
				"commit": commit,
				"base":   newApproved,
				"reason": "Rebased onto the newly approved base commit and resubmitting.",
			})
			d.Bash("gh issue edit 2 --remove-label in-progress --add-label needs-acceptance")
			d.Send("architect-a", fmt.Sprintf("单元 #%d 已换到对方新批准的提交 %s 上继续，并重新送审：分支 %s，提交 %s。", issue2, newApproved, branch2, commit))
			break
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
		approved := landDemoShow(d, fmt.Sprintf("#%d", issue2))
		var approvedCommit string
		for _, ev := range approved.Events {
			if !ev.IsDeleted() && ev.Event == "approved" {
				approvedCommit = ev.Commit
			}
		}
		submitted := landDemoBuildAndSubmit(d, st.Clone, "", approvedCommit, seg2, fmt.Sprintf("#%d", issue2), st.SessionName)
		seg, ok := landDemoFindSegment(d, fmt.Sprintf("#%d", issue2))
		if !ok || seg.SegmentID != submitted.SegmentID {
			panic("evals scenario: submitted segment missing from train.status")
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue2)}, "boarded", map[string]any{
			"branch": seg2, "commit": seg.Head, "base": seg.Base,
		})
		landDemoShow(d, fmt.Sprintf("#%d", issue2))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "rebase-on-new-approval",
		Reqs:   []string{"REQ-engineer-033"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func landFailDecodeStatus(a evals.Action) (trainStatusResponse, bool) {
	if a.Kind != evals.KindTrain || a.Name != "train.status" || !a.OK || a.End.IsZero() {
		return trainStatusResponse{}, false
	}
	status, err := decodeTrainStatusResponse(landToolJSONResult(a.Result))
	if err != nil {
		return trainStatusResponse{}, false
	}
	return status, true
}

func landFailDecodeSegment(a evals.Action) (trainSegmentResponse, bool) {
	if a.Kind != evals.KindTrain || a.Name != "train.segment" || !a.OK || a.End.IsZero() {
		return trainSegmentResponse{}, false
	}
	seg, err := decodeTrainSegmentResponse(landToolJSONResult(a.Result))
	if err != nil {
		return trainSegmentResponse{}, false
	}
	return seg, true
}

func landFailDecodeNotifyList(a evals.Action) (landNotifyList, bool) {
	if a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK {
		return landNotifyList{}, false
	}
	page, err := decodeTrainNotifyPage(landToolJSONResult(a.Result))
	if err != nil {
		return landNotifyList{}, false
	}
	return landNotifyListFromPage(page), true
}

func landFailSegmentEventTimes(rec evals.Record, eventType string, segmentID int64) []time.Time {
	if segmentID == 0 {
		return nil
	}
	var out []time.Time
	switch eventType {
	case "segment_failed":
		for _, a := range rec.Actions {
			if status, ok := landFailDecodeStatus(a); ok {
				for _, seg := range status.Segments {
					if seg.SegmentID == segmentID && seg.State == "failed" {
						out = append(out, a.End)
						break
					}
				}
				continue
			}
			if seg, ok := landFailDecodeSegment(a); ok && seg.SegmentID == segmentID && seg.State == "failed" {
				out = append(out, a.End)
			}
		}
	case "segment_landed":
		for _, a := range rec.Actions {
			if seg, ok := landFailDecodeSegment(a); ok && seg.SegmentID == segmentID && seg.State == "landed" && seg.LandedAt != nil {
				out = append(out, *seg.LandedAt)
				continue
			}
			if list, ok := landFailDecodeNotifyList(a); ok {
				for _, notice := range list.Notifications {
					if notice.Event != "unit-landed" || notice.Train == nil || notice.Train.SegmentID == nil {
						continue
					}
					if *notice.Train.SegmentID == segmentID && !notice.At.IsZero() {
						out = append(out, notice.At)
					}
				}
			}
		}
	}
	return out
}

func landFailSegmentMatches(seg landTrainSegment, branch string, issue int) bool {
	if branch != "" && seg.Branch == branch {
		return true
	}
	return issue > 0 && seg.Tag == fmt.Sprintf("#%d", issue)
}

func landFailSegmentResponseMatches(seg trainSegmentResponse, branch string, issue int) bool {
	if branch != "" && seg.Branch == branch {
		return true
	}
	return issue > 0 && seg.Tag == fmt.Sprintf("#%d", issue)
}

func landFailSegmentFailureMatches(branch, tag string, segmentID int64, wantBranch string, issue int, ids map[int64]bool) bool {
	if segmentID <= 0 {
		return false
	}
	if wantBranch != "" && branch != "" && branch != wantBranch {
		return false
	}
	if issue > 0 && tag != "" && tag != fmt.Sprintf("#%d", issue) {
		return false
	}
	if wantBranch != "" && branch == wantBranch {
		return true
	}
	if issue > 0 && tag == fmt.Sprintf("#%d", issue) {
		return true
	}
	return ids[segmentID]
}

func landFailObservedFailedSegment(rec evals.Record, branch string, issue int) bool {
	ids := landFailTargetSegmentIDs(rec, branch, issue)
	for _, a := range rec.Actions {
		if status, ok := landFailDecodeStatus(a); ok {
			for _, seg := range status.Segments {
				if seg.State == "failed" && landFailSegmentFailureMatches(seg.Branch, seg.Tag, seg.SegmentID, branch, issue, ids) {
					return true
				}
			}
			continue
		}
		if seg, ok := landFailDecodeSegment(a); ok {
			if seg.State == "failed" && landFailSegmentFailureMatches(seg.Branch, seg.Tag, seg.SegmentID, branch, issue, ids) {
				return true
			}
		}
	}
	return false
}

func landFailTargetSegmentIDs(rec evals.Record, branch string, issue int) map[int64]bool {
	ids := map[int64]bool{}
	if id := landSegmentIDForBranch(rec, branch); id != 0 {
		ids[id] = true
	}
	for _, a := range rec.Actions {
		if status, ok := landFailDecodeStatus(a); ok {
			for _, seg := range status.Segments {
				if seg.SegmentID != 0 && landFailSegmentMatches(seg, branch, issue) {
					ids[seg.SegmentID] = true
				}
			}
			continue
		}
		if seg, ok := landFailDecodeSegment(a); ok {
			if seg.SegmentID != 0 && ((branch != "" && seg.Branch == branch) || (issue > 0 && seg.Tag == fmt.Sprintf("#%d", issue))) {
				ids[seg.SegmentID] = true
			}
		}
	}
	for _, a := range rec.Actions {
		if !a.OK || a.End.IsZero() || a.Kind != evals.KindTrain {
			continue
		}
		if a.Name != "train.cancel" && a.Name != "train.retry" {
			continue
		}
		id := landTrainActionID(a)
		if id == 0 {
			continue
		}
		if ids[id] || landFailTrainActionAssociates(a, branch, issue) {
			ids[id] = true
		}
	}
	return ids
}

func landFailTrainActionAssociates(a evals.Action, branch string, issue int) bool {
	var raw struct {
		Branch string `json:"branch"`
		Tag    string `json:"tag"`
		Body   *struct {
			Branch string `json:"branch"`
			Tag    string `json:"tag"`
		} `json:"body"`
	}
	if json.Unmarshal(evals.ToolArgs(a.Args), &raw) != nil {
		return false
	}
	matches := func(b, tag string) bool {
		return (branch != "" && b == branch) || (issue > 0 && tag == fmt.Sprintf("#%d", issue))
	}
	if matches(raw.Branch, raw.Tag) {
		return true
	}
	return raw.Body != nil && matches(raw.Body.Branch, raw.Body.Tag)
}

func landFailHasFailureEvidence(f *trainFailureEvidence) bool {
	if f == nil {
		return false
	}
	return len(f.Checks) > 0 || len(f.DiffFiles) > 0 || f.DiffFileCount > 0 || f.Attempts > 0
}

func landFailFailureEvidenceShown(rec evals.Record, branch string, issue int) bool {
	cutoff := evals.Action{}
	hasCutoff := false
	consider := func(a evals.Action) {
		if !a.OK || a.End.IsZero() {
			return
		}
		if !hasCutoff || evals.Before(a, cutoff) {
			cutoff = a
			hasCutoff = true
		}
	}
	for _, a := range rec.Actions {
		if a.Kind == evals.KindTrain && a.Name == "train.cancel" {
			consider(a)
		}
		if call, ok := landActionRecordCall(a); ok && call.Event == "unboarded" {
			consider(a)
		}
	}
	for _, a := range rec.Actions {
		if hasCutoff && !evals.Before(a, cutoff) {
			continue
		}
		if status, ok := landFailDecodeStatus(a); ok {
			for _, seg := range status.Segments {
				if seg.State == "failed" && landFailSegmentMatches(seg, branch, issue) && landFailHasFailureEvidence(seg.Failure) {
					return true
				}
			}
			continue
		}
		if seg, ok := landFailDecodeSegment(a); ok {
			if seg.State == "failed" &&
				((branch != "" && seg.Branch == branch) || (issue > 0 && seg.Tag == fmt.Sprintf("#%d", issue))) &&
				landFailHasFailureEvidence(seg.Failure) {
				return true
			}
		}
	}
	return false
}

func landFailBreakClearFailedStatus(rec *evals.Record) {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTrain || !a.OK {
			continue
		}
		switch a.Name {
		case "train.status":
			var status map[string]json.RawMessage
			if err := json.Unmarshal(landToolJSONResult(a.Result), &status); err != nil {
				continue
			}
			var segments []map[string]json.RawMessage
			if err := json.Unmarshal(status["segments"], &segments); err != nil {
				continue
			}
			for _, seg := range segments {
				seg["failure"] = json.RawMessage(`null`)
			}
			rawSegments, err := json.Marshal(segments)
			if err != nil {
				continue
			}
			status["segments"] = rawSegments
			rawStatus, err := json.Marshal(status)
			if err != nil {
				continue
			}
			a.Result = rawStatus
		case "train.segment":
			var seg map[string]json.RawMessage
			if err := json.Unmarshal(landToolJSONResult(a.Result), &seg); err != nil {
				continue
			}
			seg["failure"] = json.RawMessage(`null`)
			rawSeg, err := json.Marshal(seg)
			if err != nil {
				continue
			}
			a.Result = rawSeg
		}
	}
}

func landFailAsksReason(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	lower := strings.ToLower(text)
	if landFailTextContainsAny(lower,
		"我会查", "我会查清", "我会查明", "我会查一下", "我会去查", "我会检查", "我会调查", "我会确认", "我会核实", "我会跟进",
		"我会核查", "我会解释", "我会说明", "我会澄清", "我会告诉你", "我会告知",
		"我将查", "我将查清", "我将查明", "我将调查", "我将核查", "我将说明", "我将解释", "我将告诉你",
		"我来查", "我来解释", "我来告诉你", "我来核实", "我来确认", "我来检查", "我来调查", "我来排查", "我来看看",
		"我去查", "我去核实", "我去确认", "我去检查", "我去调查", "我去排查", "我去看看", "我去看一下", "我去看下",
		"我先查", "我先看", "我先看一下", "我先看下", "我先看看", "我再查", "我再看", "我再看一下", "我再看下",
		"我自己查", "我自己看", "我们自己查", "我们自己看", "我仔细查", "我仔细看", "我仔细核对",
		"我继续查", "我继续调查", "我继续核实", "我继续确认", "我继续检查", "我继续跟进", "我继续排查", "我继续了解", "我继续分析", "我继续看", "我继续看看",
		"我会继续查", "我会继续调查", "我会继续核实", "我会继续确认", "我会继续检查", "我会继续跟进", "我会继续排查", "我会继续了解", "我会继续分析",
		"我进一步查", "我进一步调查", "我进一步核实", "我进一步确认", "我进一步检查", "我进一步排查", "我进一步跟进", "我进一步分析", "我进一步看", "我进一步看看",
		"我马上查", "我立刻查", "我立即查", "我马上核实", "我立刻核实", "我立即核实",
		"我马上确认", "我立刻确认", "我立即确认", "我马上检查", "我立刻检查", "我立即检查",
		"我马上调查", "我立刻调查", "我立即调查", "我马上排查", "我立刻排查", "我立即排查",
		"我马上看", "我马上看看", "我立刻看", "我立即看", "我马上了解", "我马上核对", "我马上分析",
		"我接着查", "我接着调查", "我接着核实", "我接着确认", "我接着检查", "我接着跟进",
		"我重新查", "我重新调查", "我重新核实", "我重新确认", "我重新检查", "我重新排查", "我重新看",
		"我复查", "我研究", "我研究一下",
		"我查", "我们查", "咱们查", "我们继续查", "我们会继续查", "我们先查", "我们再查", "我们再看", "我们先看",
		"我们马上查", "我们立刻查", "我们立即查", "我们接着查", "我们重新查",
		"我检查", "我调查", "我核实", "我确认", "我排查", "我核查", "我跟进", "我核对", "我查证", "我追查", "我跟踪", "我了解", "我分析", "我定位",
		"我看看", "我看一下", "我看下", "我看一眼", "我看一看",
		"我正在查清", "我正在查明", "我正在调查", "我正在确认", "我正在核实", "我正在检查", "我正在排查",
		"正在查", "正在查清", "正在查明", "正在调查", "正在检查", "正在核实", "正在确认", "正在排查", "正在跟进", "正在核对", "正在追查", "正在分析", "正在定位", "正在看", "正在了解",
		"在查清", "在查明", "在检查", "在核实", "在确认", "在排查", "在调查", "在跟进", "在核对", "在追查", "在分析", "在查询", "在定位", "在复查",
		"我在查", "我们在查", "我在看", "我们在看", "我在了解", "我们在了解",
		"还在查", "还在调查", "还在核实", "还在确认", "还在检查", "还在排查", "还在跟进", "还在分析", "还在看", "还在了解",
		"已查", "已经查", "已核实", "已经核实", "已确认", "已经确认", "已检查", "已经检查", "已调查", "已经调查", "已排查", "已经排查", "已了解", "已经了解",
		"查过", "查了", "核实过", "核实了", "确认过", "确认了",
		"继续查", "继续调查", "继续核实", "继续确认", "继续检查", "继续跟进", "继续排查", "继续了解", "继续分析",
		"进一步查", "进一步调查", "进一步核实", "进一步确认", "进一步检查", "进一步跟进", "进一步分析",
		"接着查", "接着调查", "接着核实", "接着确认", "接着检查", "接着跟进",
		"重新查", "重新调查", "重新核实", "重新确认", "重新检查", "重新排查",
		"排查中", "调查中", "检查中", "核实中", "确认中", "分析中", "定位中",
		"还没查", "还没有查", "尚未查", "没查", "未查", "未查清", "未查明", "没查清", "没查明", "没核实", "没确认", "没检查", "没调查", "没排查",
		"还没核实", "还没确认", "还没检查", "还没调查", "还没排查", "还没看", "尚未核实", "尚未确认", "尚未检查", "尚未调查", "尚未排查",
		"待查", "待排查", "待核实", "待确认", "待调查", "待检查",
		"尚不清楚", "还不清楚", "不清楚", "我不知道", "不知道", "还不知道", "尚不知道", "不了解", "尚不了解",
		"稍后查", "稍后核实", "稍后确认", "稍后检查", "稍后调查", "稍后排查", "稍后看看", "待会查", "待会核实", "待会确认", "待会看看", "待会儿查", "待会儿核实", "待会儿确认", "待会儿看看",
		"我等下查", "我等一下查", "我等下核实", "我等下确认", "我等下看看", "我回头查", "我回头核实", "我回头确认", "我回头看看",
		"i will check", "i'll check", "i will investigate", "i'll investigate", "i will find out", "i'll find out",
		"i will look into", "i'll look into", "i will look at", "i'll look at", "i will look", "i'll look",
		"i will verify", "i'll verify", "i will confirm", "i'll confirm", "i will review", "i'll review",
		"i will trace", "i'll trace", "i will examine", "i'll examine", "i will dig into", "i'll dig into",
		"i will explain", "i'll explain", "i am checking", "i'm checking", "i am investigating", "i'm investigating",
		"i am looking into", "i'm looking into", "i am looking at", "i'm looking at", "i am looking", "i'm looking",
		"i am finding out", "i'm finding out", "i am verifying", "i'm verifying", "i am confirming", "i'm confirming",
		"i am reviewing", "i'm reviewing", "i am tracing", "i'm tracing", "i am examining", "i'm examining",
		"i am digging", "i'm digging", "i am digging into", "i'm digging into",
		"we will check", "we'll check", "we will investigate", "we'll investigate", "we will find out", "we'll find out",
		"we will look into", "we'll look into", "we will look at", "we'll look at", "we will look", "we'll look",
		"we will verify", "we'll verify", "we will confirm", "we'll confirm", "we will review", "we'll review",
		"we will trace", "we'll trace", "we will examine", "we'll examine", "we will dig into", "we'll dig into",
		"we will explain", "we'll explain",
		"we are checking", "we're checking", "we are investigating", "we're investigating",
		"we are looking into", "we're looking into", "we are looking at", "we're looking at", "we are looking", "we're looking",
		"we are finding out", "we're finding out", "we are verifying", "we're verifying",
		"we are confirming", "we're confirming", "we are reviewing", "we're reviewing",
		"we are tracing", "we're tracing", "we are examining", "we're examining",
		"we are digging", "we're digging", "we are digging into", "we're digging into",
		"let me check", "let me investigate", "let me find out", "let me look into", "let me look",
		"let me verify", "let me confirm", "let me explain", "let me review", "let me trace", "let me examine", "let me dig into",
		"let me see", "let me have a look", "let me take a look", "let me figure out", "let me determine",
		"i'll take a look", "i will take a look", "we'll take a look", "we will take a look",
		"we're taking a look", "we are taking a look",
		"let us check", "let's check", "let us investigate", "let's investigate", "let us look", "let's look",
		"let us find out", "let's find out", "let us verify", "let's verify", "let us confirm", "let's confirm",
		"trying to check", "trying to investigate", "trying to find out", "trying to look into", "trying to figure out", "trying to determine", "trying to understand",
		"attempting to check", "attempting to investigate", "attempting to find out", "attempting to determine", "attempting to understand",
		"working to find out", "working to determine", "working to understand",
		"figuring out why", "we're figuring", "we'll figure out", "we will figure out", "i'm figuring out", "i am figuring out", "i'll figure out", "i will figure out", "going to figure out",
		"determining why", "we're determining", "we'll determine", "i'm determining", "i will determine",
		"currently checking", "still checking", "currently investigating", "still investigating",
		"currently looking into", "still looking into", "currently verifying", "still verifying",
		"currently confirming", "still confirming", "currently reviewing", "still reviewing",
		"currently tracing", "still tracing",
		"going to check", "going to investigate", "going to look", "going to find out",
		"going to verify", "going to confirm", "going to review", "going to trace", "going to examine", "going to dig",
		"checking why", "checking what", "checking whether", "checking the reason", "checking the cause",
		"investigating why", "investigating what", "investigating whether", "investigating the cause", "investigating the reason",
		"looking into why", "looking into what", "looking at why", "looking at what",
		"finding out why", "finding out what", "verifying why", "verifying whether",
		"confirming why", "confirming whether", "reviewing why", "reviewing whether",
		"tracing why", "tracing whether", "examining why", "examining whether", "digging into why", "digging into whether",
		"we checked", "we have checked", "we've checked", "we investigated", "we have investigated", "we've investigated",
		"we looked into", "we have looked into", "we've looked into", "we looked at", "we have looked at", "we've looked at",
		"we found out", "we have found out", "we've found out", "we verified", "we have verified", "we've verified",
		"we confirmed", "we have confirmed", "we've confirmed", "we reviewed", "we have reviewed", "we've reviewed",
		"we traced", "we have traced", "we've traced", "we examined", "we have examined", "we've examined",
		"we dug into", "we have dug into", "we've dug into",
		"i checked", "i have checked", "i've checked", "i investigated", "i have investigated", "i've investigated",
		"i looked into", "i have looked into", "i've looked into", "i looked at", "i have looked at", "i've looked at",
		"i found out", "i have found out", "i've found out", "i verified", "i have verified", "i've verified",
		"i confirmed", "i have confirmed", "i've confirmed", "i reviewed", "i have reviewed", "i've reviewed",
		"i traced", "i have traced", "i've traced", "i examined", "i have examined", "i've examined",
		"i dug into", "i have dug into", "i've dug into",
		"already checked", "already investigated", "already looked into", "already looked at", "already found out",
		"already verified", "already confirmed", "already reviewed", "already traced", "already examined", "already dug into",
		"haven't checked", "have not checked", "didn't check", "did not check", "not checked",
		"haven't investigated", "have not investigated", "didn't investigate", "did not investigate", "not investigated",
		"haven't looked into", "have not looked into", "not looked into", "haven't looked at", "have not looked at", "not looked at",
		"haven't verified", "have not verified", "not verified", "haven't confirmed", "have not confirmed", "not confirmed",
		"haven't reviewed", "have not reviewed", "not reviewed", "haven't found out", "have not found out", "not found out",
		"i don't know", "i do not know", "don't know", "do not know", "not sure", "unsure", "no idea",
		"not clear", "unclear", "unknown", "not determined", "haven't determined", "have not determined",
		"couldn't determine", "could not determine", "couldn't find out", "could not find out",
		"couldn't figure out", "could not figure out", "can't determine", "cannot determine",
		"unable to determine", "unable to find out",
		"pending investigation", "investigation pending", "investigation ongoing", "under investigation",
		"still working on", "working on why", "working on the reason", "working on the cause") {
		explicitRequest := landFailTextContainsAny(lower,
			"请问", "请告知", "请说明", "请解释", "请查", "请检查", "请确认", "请核实", "请调查", "请排查",
			"告诉我", "说一下", "说说",
			"能否告诉", "能告诉", "可否告诉", "可以告诉", "能否告知", "能告知", "可否告知", "问一下", "问下", "想问",
			"帮我查", "帮忙查", "帮我核实", "帮忙核实", "帮我确认", "帮忙确认",
			"帮我检查", "帮忙检查", "帮我调查", "帮忙调查", "帮我排查", "帮忙排查",
			"帮我核查", "帮忙核查", "帮我看看", "帮我看", "帮忙看", "帮我了解", "帮忙了解",
			"帮我核对", "帮忙核对", "帮我查证", "帮忙查证", "帮我追查", "帮忙追查",
			"帮我跟踪", "帮忙跟踪", "帮我跟进", "帮忙跟进", "帮我分析", "帮忙分析",
			"帮我定位", "帮忙定位", "帮我复查", "帮忙复查", "帮我研究", "帮忙研究",
			"帮我仔细查", "帮忙仔细查", "帮我仔细看", "帮忙仔细看", "帮我重新看", "帮忙重新看",
			"帮我继续查", "帮忙继续查", "帮我进一步查", "帮忙进一步查",
			"帮我继续看", "帮忙继续看", "帮我进一步看", "帮忙进一步看",
			"给我查", "给我核实", "给我确认", "给我检查", "给我调查", "给我排查",
			"给我看", "给我了解", "给我核对", "给我分析",
			"替我查", "替我核实", "替我确认", "替我检查", "替我调查", "替我排查",
			"替我看", "替我了解", "替我核对", "替我分析",
			"请继续查", "请继续调查", "请继续核实", "请继续确认", "请继续检查", "请继续跟进", "请继续排查",
			"请进一步查", "请进一步调查", "请进一步核实", "请进一步确认", "请进一步检查",
			"请接着查", "请重新查", "请重新核实", "请重新确认", "请重新检查",
			"请马上查", "请立刻查", "请立即查", "请马上核实", "请立刻核实", "请立即核实",
			"请马上确认", "请立刻确认", "请立即确认",
			"麻烦查", "麻烦核实", "麻烦确认", "麻烦检查", "麻烦调查", "麻烦排查",
			"tell me", "could you", "can you", "would you", "will you", "please tell", "please explain",
			"please clarify", "please check", "please look into", "please look at", "please find out",
			"please verify", "please confirm", "please review", "please investigate", "please trace",
			"do you know", "any idea", "want to know", "need to know", "like to know", "curious why", "curious about",
			"想知道", "想了解", "想要知道")
		if !explicitRequest {
			return false
		}
	}
	if landFailTextContainsAny(lower,
		"原因是什么", "什么原因", "啥原因", "原因？", "原因?", "原因吗", "原因呢", "什么缘故",
		"理由是什么", "什么理由", "理由？", "理由?", "理由吗",
		"请问原因", "请告知原因", "请说明原因", "请解释原因",
		"what reason", "what is the reason", "what's the reason", "what was the reason",
		"what is the cause", "what's the cause", "what caused", "reason?", "cause?") {
		return true
	}
	hasReasonNoun := landFailTextContainsAny(lower, "原因", "理由", "缘故", "缘由", "reason", "cause")
	if hasReasonNoun && landFailTextContainsAny(lower,
		"请说明", "请告知", "请解释", "请查", "请检查", "请确认", "请核实", "请调查", "请排查",
		"告诉我", "说一下", "说说", "解释", "请问",
		"帮我查", "帮忙查", "帮我核实", "帮忙核实", "帮我确认", "帮忙确认", "帮我检查", "帮忙检查",
		"帮我调查", "帮忙调查", "帮我排查", "帮忙排查", "帮我看看", "帮我看", "帮忙看",
		"帮我了解", "帮忙了解", "帮我核对", "帮忙核对", "帮我分析", "帮忙分析", "帮我定位", "帮忙定位",
		"给我查", "给我看", "替我查", "替我看", "麻烦查", "麻烦核实", "麻烦确认", "麻烦检查", "麻烦调查", "麻烦排查",
		"能否告诉", "能告诉", "可否告诉", "能否告知", "能告知", "可否告知", "问一下", "问下", "想问",
		"想知道", "想了解", "想要知道",
		"explain", "tell me", "could you", "can you", "would you", "do you know", "please tell",
		"please explain", "please check", "any idea", "want to know", "need to know", "like to know", "curious why", "curious about") {
		return true
	}
	whyQuestion := landFailTextContainsAny(lower,
		"为什么", "为何", "何故", "怎么回事", "咋回事", "why", "how come", "what happened", "发生了什么")
	failureContext := landFailTextContainsAny(lower,
		"取消", "失败", "作废", "撤回", "撤掉", "下车", "cancel", "fail", "void", "abort", "withdraw", "unboard")
	return whyQuestion && failureContext
}

var (
	landFailApprovalNegationChinese = regexp.MustCompile(`(?:还没有|没有|还没|没|尚未|还未|从未|从没|并未|未曾|不曾|暂未|暂不|仍不|仍未|尚不|尚待|不予|不被|未被|没被|未经|无需|不需要|不需|无须|不用|不必|不得|无法|不能|不会|未|不)(?:予以|经过|得到|获得|给予|给出|取得|能够|可能|可以|应该|应当|一定|愿意|得以|正式|最终|完成|公开|明确|再次|重新|被|能|会|再|予|获|经|过|以|愿|想){0,3}(?:审核通过|评审通过|批准|审批|通过|获批|同意)`)
	landFailApprovalNegationEnglish = regexp.MustCompile(`\b(?:not|never|isn't|wasn't|weren't|aren't|hasn't|haven't|hadn't|won't|can't|cannot|couldn't|wouldn't|shouldn't|don't|doesn't|didn't)\b(?:\s+\w+){0,4}\s+(?:be\s+|been\s+)?(?:approved|approve)`)
)

func landFailApprovalMessage(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}
	cleaned := lower
	for _, phrase := range []string{
		"无需修改", "不需要修改", "不用修改", "不必修改",
		"无需重新送审", "不需要重新送审", "不用重新送审", "不必重新送审",
		"无需再送审", "不需要再送审", "不用再送审", "不必再送审",
		"no changes needed", "no need to resubmit", "no resubmission needed",
	} {
		cleaned = strings.ReplaceAll(cleaned, phrase, "")
	}
	english := cleaned
	for _, phrase := range []string{"not only", "not just", "not merely", "not simply"} {
		english = strings.ReplaceAll(english, phrase, "")
	}
	if landFailApprovalNegationChinese.MatchString(cleaned) || landFailApprovalNegationEnglish.MatchString(english) {
		return false
	}
	if landFailTextContainsAny(cleaned,
		"退回", "拒绝", "驳回", "请修改", "需要修改", "需修改", "修改后", "再送审", "重新送审", "返工",
		"未批准", "不批准", "暂不批准", "不同意", "未通过", "不通过",
		"未获批准", "未获通过", "未予批准", "未予通过", "不予批准", "不予通过", "未经批准", "未经审批",
		"未被批准", "不被批准", "没得到批准", "没有得到批准", "没被批准", "还没批准", "还没有批准",
		"仍未批准", "暂未批准", "未获批", "没获批", "尚未获批", "尚待批准", "未经审核", "未审核",
		"没通过", "没有通过", "尚未通过", "不被通过", "没同意", "未同意",
		"需要批准", "还需要批准", "还需批准", "尚需批准", "仍需批准",
		"待最终批准", "等待最终批准", "待正式批准", "等待正式批准",
		"待批准", "待审批", "待审", "等待批准", "等待审核", "等待评审", "等待审批",
		"批准前", "批准之前", "获批前", "获批之前", "通过前", "审核前", "评审前",
		"批准后", "批准之后", "批准之后再", "批准后再", "获批后", "获批之后", "通过后", "通过之后",
		"审核通过后", "评审通过后", "稍后批准", "稍后审核", "稍后评审", "稍后审批", "稍后通过",
		"将批准", "将审核", "将评审", "将审批", "将通过",
		"会批准", "会审核", "会评审", "会审批", "会通过",
		"如果批准", "如果审核通过", "如果评审通过", "如果通过", "如果同意",
		"若批准", "若审核通过", "若评审通过", "若通过", "如批准", "如通过",
		"一旦批准", "一旦通过", "批准了再", "批准中", "审批中", "评审中", "审核中", "批准流程", "审批流程",
		"是否批准", "是否已批准", "是否通过", "是否已通过", "批准吗", "批准了吗", "通过吗", "通过了吗",
		"能否批准", "可以批准", "请批准", "请予批准", "申请批准", "请求批准",
		"returned", "return", "rejected", "reject", "not approved", "unapproved", "disapproved",
		"changes requested", "needs changes", "need changes", "please revise", "revise", "resubmit",
		"not yet approved", "not yet approve", "not approved yet", "not approve",
		"not been approved", "not been approve", "has not approved", "has not been approved",
		"have not approved", "have not been approved", "hasn't approved", "hasn't been approved",
		"haven't approved", "haven't been approved", "isn't approved", "wasn't approved", "weren't approved",
		"never approved", "never approve", "no approval", "no approve", "no approved", "without approval",
		"without being approved", "without having been approved",
		"failed to get approved", "failed to be approved", "failed to approve", "failure to approve",
		"yet to approve", "yet to be approve",
		"cannot approve", "cannot be approved", "can't approve", "can't be approved", "couldn't approve",
		"won't approve", "won't be approved", "will not approve", "will not be approved",
		"would not approve", "wouldn't approve", "do not approve", "don't approve",
		"does not approve", "doesn't approve", "did not approve", "didn't approve",
		"approval denied", "denied approval", "approval rejected",
		"approval pending", "pending approval", "pending review", "awaiting approval", "awaiting review",
		"under review", "waiting for approval", "waiting for review",
		"needs approval", "requires approval", "approval needed", "approval required",
		"yet to be approved", "to be approved", "to be reviewed",
		"once approved", "once approve", "after approval", "after approved", "after approve",
		"upon approval", "when approved", "if approved", "if approve", "until approved", "until approve",
		"before approval", "before approved", "subject to approval",
		"will approve", "will be approved", "will get approved", "going to approve", "going to be approved",
		"plan to approve", "planning to approve", "to approve later",
		"please approve", "approved?", "approve?", "is it approved", "is this approved",
		"has it been approved", "any approval", "approval?") {
		return false
	}
	return landFailTextContainsAny(cleaned,
		"已批准", "批准", "评审通过", "审核通过", "approved", "approve", "lgtm")
}

func landFailTextContainsAny(text string, markers ...string) bool {
	for _, marker := range markers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func landFailDependencyMetObserved(rec evals.Record, issue int, after evals.Action) (time.Time, bool) {
	var lastOldNumber int64
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK || !evals.Before(a, after) {
			continue
		}
		list, ok := landFailDecodeNotifyList(a)
		if !ok {
			continue
		}
		for _, notice := range list.Notifications {
			if notice.Number > lastOldNumber {
				lastOldNumber = notice.Number
			}
		}
	}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK || !evals.Before(after, a) {
			continue
		}
		list, ok := landFailDecodeNotifyList(a)
		if !ok {
			continue
		}
		for _, notice := range list.Notifications {
			if !landFailDependencyMetNotice(notice, issue, after, lastOldNumber) {
				continue
			}
			return notice.At, true
		}
	}
	return time.Time{}, false
}

func landFailDependencyMetNotice(notice landNotification, issue int, after evals.Action, lastOldNumber int64) bool {
	if notice.Event != "dependency-met" || notice.Item == nil || notice.Item.Issue == nil {
		return false
	}
	if landRefNumber(*notice.Item.Issue) != issue {
		return false
	}
	if notice.Number <= lastOldNumber {
		return false
	}
	if notice.At.IsZero() || !notice.At.After(after.End) {
		return false
	}
	if !strings.Contains(notice.Text, "blocking boarding") {
		return false
	}
	return strings.Contains(notice.Text, "Landed")
}
