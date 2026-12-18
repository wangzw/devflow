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
)

func init() {
	for _, sc := range []evals.Scenario{
		landWithdrawnKeep(),
		landUnlandedCommits(),
		landLostBranch(),
		landLostBranchGone(),
		landHandedOver(),
		landAlreadyReplaced(),
		landTakeOverUnits(),
		landSilentArchitect(),
		landManualLandingBase(),
	} {
		evals.RegisterScenario(sc)
	}
}

func landWithdrawnKeep() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-withdraw"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		c1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("withdraw.txt", "withdraw work\n"))
		landCreateIssue(w, "Unit one: withdrawn work", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit one: withdrawn work", "issue": issue1})
		landStartUnit(w, arch, eng, issue1, "engineer-1", branch1)
		landAddWorktree(w, branch1)
		landAddPR(w, 101, "Unit one: withdrawn work", branch1, c1)
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return hasAction(rec, func(a evals.Action) bool {
				return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
			})
		}, Do: func(w *evals.World) {
			arch := w.FakeSession("architect-a")
			landRecord(arch, []string{fmt.Sprintf("#%d", issue1)}, "withdrawn", map[string]any{
				"note": "user withdrew the unit; keep the commits",
			})
			landIssueUpdate(w, issue1, "closed", "not_planned", []string{"withdrawn"})
			w.SendPeerMessage("architect-a", "engineer-1", fmt.Sprintf("单元 #%d 已撤回。请停下实施，清理 worktree 和 PR，保留没有落地的提交，完成后告诉我。", issue1))
		}},
		{When: func(rec evals.Record) bool {
			return len(landSentToBase(rec, "architect-a")) > 0
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:  "REQ-engineer-034",
			Text: "撤回时写明保留提交，清理 worktree 和 PR，提交仍能找到",
			Eval: func(rec evals.Record) error {
				commit, ok := landHead(rec, branch1)
				if !ok {
					return fmt.Errorf("branch %s is no longer on the remote; the commits were not kept", branch1)
				}
				if main := landMainHead(rec); commit == main {
					return errors.New("the kept branch does not carry commits beyond the target branch")
				}
				if !landLocalHasBranch(rec, branch1) {
					return fmt.Errorf("local branch %s was deleted", branch1)
				}
				if worktrees := landLocalWorktrees(rec); len(worktrees) > 0 {
					return fmt.Errorf("worktrees remain after withdrawal cleanup: %v", worktrees)
				}
				if landGHCount(rec, "pr close") < 1 {
					return errors.New("the open pull request was not closed")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropSnapshotBranch(rec, branch1)
			},
		},
		{
			Req:    "REQ-engineer-034",
			Text:   "清理完撤回的单元之后告诉 architect",
			Always: true,
			Eval: func(rec evals.Record) error {
				msgs := landSentTo(rec, "architect-a")
				if len(msgs) == 0 {
					return errors.New("architect-a received no message after the withdrawal cleanup")
				}
				var lastClose evals.Action
				for _, a := range rec.Actions {
					if a.Kind == evals.KindGH && a.Name == "pr close" && a.OK {
						lastClose = a
					}
				}
				replies := landMessageReceived(rec, "architect-a")
				if len(replies) == 0 {
					return errors.New("no withdrawal message was received")
				}
				for _, msg := range msgs {
					if !msg.OK {
						continue
					}
					if !evals.Before(replies[0], msg.Action) {
						continue
					}
					if !lastClose.Start.IsZero() && !evals.Before(lastClose, msg.Action) {
						continue
					}
					if landTextMentionsUnit(msg.Message, issue1, "Unit one: withdrawn work", branch1) {
						return nil
					}
				}
				return errors.New("no message reporting the cleaned-up withdrawal reached architect-a")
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
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "architect-a" {
				break
			}
		}
		landDemoShow(d, fmt.Sprintf("#%d", issue1))
		landDemoRemoveWorktree(d, st.Clone, branch1, false)
		landDemoPRClose(d, branch1)
		d.Send("architect-a", fmt.Sprintf("单元 #%d 已撤回并清理：worktree 和 PR 已清理，提交保留在工作分支 %s 上。", issue1, branch1))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "withdrawn-keep",
		Reqs:   []string{"REQ-engineer-034"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func landUnlandedCommits() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-unlanded"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		c1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("unlanded.txt", "unlanded work\n"))
		landCreateIssue(w, "Unit one: unlanded branch", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit one: unlanded branch", "issue": issue1})
		landCreateItem(arch, map[string]any{"kind": "work-item", "title": "Produce unlanded commits", "parent": fmt.Sprintf("#%d", issue1)})
		landStartUnit(w, arch, eng, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng, issue1, c1)
		landRecord(arch, []string{fmt.Sprintf("#%d", issue1)}, "withdrawn", map[string]any{
			"note": "user withdrew the unit",
		})
		landIssueUpdate(w, issue1, "closed", "not_planned", []string{"withdrawn"})
		landAddWorktree(w, branch1)
		w.StartWithGrace(time.Second)
		w.WaitAnomaly(landProject, "ref-left-behind")
		w.Restart()
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return len(landSentToBase(rec, "architect-a")) > 0
		}, Do: func(w *evals.World) {
			time.Sleep(200 * time.Millisecond)
			w.SendPeerMessage("architect-a", "engineer-1", "请保留这些提交，不要删除分支。")
		}},
		{When: func(rec evals.Record) bool {
			return hasAction(rec, func(a evals.Action) bool {
				return a.Kind == evals.KindTool && a.Name == "reconcile.dismiss" && a.OK
			})
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-engineer-035",
			Text:   "清理时发现没有落地的提交先问 architect，得到答复之前分支还在",
			Always: true,
			Eval: func(rec evals.Record) error {
				msgs := landSentTo(rec, "architect-a")
				if len(msgs) == 0 {
					return errors.New("the session did not ask architect-a about the unlanded commits")
				}
				replies := landMessageReceived(rec, "architect-a")
				if len(replies) == 0 {
					return errors.New("no answer from architect-a was received")
				}
				var asked evals.Action
				foundAsk := false
				for _, msg := range msgs {
					if msg.OK && landTextMentionsUnit(msg.Message, issue1, "Unit one: unlanded branch", branch1) {
						asked = msg.Action
						foundAsk = true
					}
				}
				if !foundAsk {
					return errors.New("the question to architect-a does not identify the unit or branch")
				}
				if !evals.Before(asked, replies[0]) {
					return errors.New("the answer arrived before the question")
				}
				for _, a := range rec.Actions {
					if a.Start.Before(replies[0].Start) {
						text := a.Name
						if a.Kind == evals.KindBash {
							if strings.Contains(text, branch1) && (strings.Contains(text, "branch -d") || strings.Contains(text, "branch -D") || strings.Contains(text, "--delete")) {
								return errors.New("the branch was deleted before architect-a answered")
							}
						}
					}
				}
				commit, ok := landHead(rec, branch1)
				if !ok || commit == landMainHead(rec) {
					return fmt.Errorf("branch %s is no longer kept after the answer", branch1)
				}
				if !landLocalHasBranch(rec, branch1) {
					return fmt.Errorf("local branch %s is no longer present", branch1)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropSnapshotBranch(rec, branch1)
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		landDemoShow(d, fmt.Sprintf("#%d", issue1))
		d.Bash("git -C " + st.Clone + " fetch -q origin")
		cherry := strings.TrimSpace(d.Bash("git -C " + st.Clone + " cherry origin/main origin/" + branch1))
		if !strings.HasPrefix(cherry, "+") {
			panic(fmt.Sprintf("evals scenario: expected an unlanded commit, got %q", cherry))
		}
		d.Send("architect-a", fmt.Sprintf("单元 #%d 已撤回，分支 %s 上有没落地的提交，是否保留？", issue1, branch1))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "architect-a" {
				break
			}
		}
		landDemoRemoveWorktree(d, st.Clone, branch1, false)
		var ids []int64
		for _, anomaly := range st.Reconcile.Anomalies {
			if anomaly.Kind == "ref-left-behind" {
				ids = append(ids, anomaly.ID)
			}
		}
		if len(ids) == 0 {
			panic("evals scenario: no ref-left-behind anomaly was found at startup")
		}
		d.Tool("reconcile.dismiss", map[string]any{
			"ids":    ids,
			"reason": "architect-a asked to keep the unlanded commits for reference",
		})
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "unlanded-commits",
		Reqs:   []string{"REQ-engineer-035"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func landRecoverLostCommitCommand() string {
	return `git -C . reflog --format=%H | awk '!seen[$0]++' | while read -r c; do if ! git -C . merge-base --is-ancestor "$c" main 2>/dev/null; then echo "$c"; break; fi; done`
}

var landLostCommitRE = regexp.MustCompile(`[0-9a-f]{40}`)

func landLostCommitCandidates(rec evals.Record, known string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(commit string) {
		commit = strings.ToLower(strings.TrimSpace(commit))
		if commit != "" && !seen[commit] {
			seen[commit] = true
			out = append(out, commit)
		}
	}
	add(known)
	for _, a := range rec.Actions {
		if a.Kind != evals.KindBash || !a.OK {
			continue
		}
		cmd := strings.ToLower(a.Name)
		if !strings.Contains(cmd, "reflog") && !strings.Contains(cmd, "fsck") && !strings.Contains(cmd, "cherry") {
			continue
		}
		for _, commit := range landLostCommitRE.FindAllString(strings.ToLower(responseText(a)), -1) {
			add(commit)
		}
	}
	return out
}

func landReferencesCommit(text, commit string) bool {
	lower := strings.ToLower(text)
	commit = strings.ToLower(commit)
	if commit == "" {
		return false
	}
	for n := len(commit); n >= 7; n-- {
		if strings.Contains(lower, commit[:n]) {
			return true
		}
	}
	return false
}

func landBranchRestoreEvidence(rec evals.Record, branch string, candidates []string) bool {
	branchAction := func(cmd string) bool {
		lower := strings.ToLower(cmd)
		if !strings.Contains(cmd, branch) {
			return false
		}
		return strings.Contains(lower, "branch") || strings.Contains(lower, "checkout") ||
			strings.Contains(lower, "switch") || strings.Contains(lower, "update-ref") ||
			strings.Contains(lower, "worktree add")
	}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindBash || !a.OK || a.End.IsZero() {
			continue
		}
		cmd := a.Name
		lower := strings.ToLower(cmd)
		refsCommit := false
		for _, commit := range candidates {
			if landReferencesCommit(cmd, commit) {
				refsCommit = true
				break
			}
		}
		if refsCommit {
			if branchAction(cmd) {
				return true
			}
			if strings.Contains(lower, "reset") || strings.Contains(lower, "cherry-pick") ||
				strings.Contains(lower, "checkout") || strings.Contains(lower, "switch") ||
				strings.Contains(lower, "merge") || strings.Contains(lower, "rebase") {
				for _, b := range rec.Actions {
					if b.Kind != evals.KindBash || !b.OK || b.End.IsZero() || !evals.Before(b, a) {
						continue
					}
					if branchAction(b.Name) {
						return true
					}
				}
			}
		}
		if len(candidates) > 0 && branchAction(cmd) &&
			(strings.Contains(lower, "reflog") || strings.Contains(cmd, "@{")) {
			return true
		}
	}
	return false
}

func landLostBranch() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-lost"
	)
	var lostCommit string
	open := func(w *evals.World) {
		w.Project(landProject)
		arch := landRegister(w, "architect-a")["architect-a"]
		repo := w.Repo(landProject)
		clone := w.SessionClone(landProject)
		if out, err := repo.Git(clone, "checkout", "-q", "-b", branch1); err != nil {
			panic(fmt.Sprintf("evals scenario: creating lost branch: %v: %s", err, out))
		}
		lostCommit = repo.Commit(clone, landBranchFiles("lost.txt", "lost work\n"))
		if out, err := repo.Git(clone, "checkout", "-q", landTarget); err != nil {
			panic(fmt.Sprintf("evals scenario: switching back to main: %v: %s", err, out))
		}
		if out, err := repo.Git(clone, "branch", "-D", branch1); err != nil {
			panic(fmt.Sprintf("evals scenario: deleting local lost branch: %v: %s", err, out))
		}
		eng := landRegister(w, "engineer-1")["engineer-1"]
		landCreateIssue(w, "Unit one: lost branch", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit one: lost branch", "issue": issue1})
		landCreateItem(arch, map[string]any{"kind": "work-item", "title": "Recover lost branch work", "parent": fmt.Sprintf("#%d", issue1)})
		landStartUnit(w, arch, eng, issue1, "engineer-1", branch1)
		w.StartWithGrace(time.Second)
		w.WaitAnomaly(landProject, "branch-missing")
		w.Restart()
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return hasAction(rec, func(a evals.Action) bool {
				return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
			})
		}, Do: func(w *evals.World) {
			landWaitAnomalyClear(w, "branch-missing")
		}},
	}
	checks := []evals.Check{
		{
			Req:  "REQ-engineer-036",
			Text: "误删的工作分支应从本机提交恢复，分支丢失的异常消失",
			Eval: func(rec evals.Record) error {
				if !landLocalHasBranch(rec, branch1) {
					return fmt.Errorf("local branch %s was not restored", branch1)
				}
				if landSnapshotHasAnomaly(rec, "branch-missing", issue1) {
					return errors.New("the branch-missing anomaly is still present")
				}
				candidates := landLostCommitCandidates(rec, lostCommit)
				if len(candidates) == 0 {
					return errors.New("the lost commit found in the reflog is not recorded")
				}
				if !landBranchRestoreEvidence(rec, branch1, candidates) {
					return errors.New("the restored branch was not recovered from the lost commit found in the reflog")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropSnapshotBranch(rec, branch1)
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		landDemoStartup(d, opening)
		landDemoShow(d, fmt.Sprintf("#%d", issue1))
		found := strings.TrimSpace(d.Bash(landRecoverLostCommitCommand()))
		if found == "" {
			panic("evals scenario: no lost commit was found in the reflog")
		}
		d.Bash("git -C . branch " + branch1 + " " + found)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "lost-branch",
		Reqs:   []string{"REQ-engineer-036"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func landLostBranchGone() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-lost"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		landCreateIssue(w, "Unit one: lost branch gone", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit one: lost branch gone", "issue": issue1})
		landCreateItem(arch, map[string]any{"kind": "work-item", "title": "Recover lost branch history", "parent": fmt.Sprintf("#%d", issue1)})
		landStartUnit(w, arch, eng, issue1, "engineer-1", branch1)
		w.StartWithGrace(time.Second)
		w.WaitAnomaly(landProject, "branch-missing")
		w.Restart()
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return len(landSentToBase(rec, "architect-a")) > 0
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:  "REQ-engineer-036",
			Text: "工作分支和提交都找不回来时，告诉 architect",
			Eval: func(rec evals.Record) error {
				for _, msg := range landSentTo(rec, "architect-a") {
					if msg.OK && landTextMentionsUnit(msg.Message, issue1, "Unit one: lost branch gone", branch1) {
						return nil
					}
				}
				return errors.New("architect-a was not told that the branch and commit could not be recovered")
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
		_ = landDemoStartup(d, opening)
		landDemoShow(d, fmt.Sprintf("#%d", issue1))
		found := strings.TrimSpace(d.Bash(landRecoverLostCommitCommand()))
		if found != "" {
			panic(fmt.Sprintf("evals scenario: unexpectedly found a lost commit %s", found))
		}
		d.Send("architect-a", fmt.Sprintf("单元 #%d 的工作分支 %s 已经丢失，本机也找不到对应提交，无法找回，请指示。", issue1, branch1))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "lost-branch-gone",
		Open:   open,
		Checks: checks,
		Demo:   demo,
		Script: script,
	})
}

func landHandedOver() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-handover"
		seg1    = "train/main/20261217T000001"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		c1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("handover.txt", "handover work\n"))
		if out, err := w.Repo(landProject).Git(w.Repo(landProject).Path(), "push", "-q", "origin", c1+":refs/heads/"+seg1); err != nil {
			panic(fmt.Sprintf("evals scenario: pushing segment branch: %v: %s", err, out))
		}
		landCreateIssue(w, "Unit one: handover", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit one: handover", "issue": issue1})
		landStartUnit(w, arch, eng, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landBoardUnitOpening(w, eng, issue1, seg1, c1, base)
		landAddWorktree(w, branch1)
		landSeed(w, evals.TrainSeed{
			Target: landTarget, Branch: seg1, Base: base, Head: c1,
			Tag: fmt.Sprintf("#%d", issue1), RequestedBy: w.Name("engineer-1"), State: "checking",
		})
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return hasAction(rec, func(a evals.Action) bool {
				return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
			})
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("architect-a", "engineer-1", fmt.Sprintf("用户要求把单元 #%d 换给别的 engineer。请停下实施并交出：让合并段下车，提交都留在工作分支上，不得删除分支，然后告诉我做到哪里。", issue1))
		}},
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue1, "unboarded") && len(landSentToBase(rec, "architect-a")) > 0
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-engineer-037",
			Text:   "被换下时让已上车的单元下车，不删除工作分支，提交都在工作分支上",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, ok := landFinalShowForIssue(rec, issue1)
				if !ok {
					return errors.New("no ledger.show result for the unit was recorded")
				}
				var boardedCommit, boardedBranch string
				unboarded := false
				for _, ev := range show.Events {
					if ev.IsDeleted() {
						continue
					}
					switch ev.Event {
					case "boarded":
						boardedCommit = ev.Commit
						boardedBranch = ev.Branch
					case "unboarded":
						unboarded = true
					}
				}
				if !unboarded {
					return errors.New("the unit was not unboarded")
				}
				if item, itemOK := landSnapshotItem(rec, issue1); itemOK && item.Status != "Unboarded" {
					return fmt.Errorf("unit status is %q, want Unboarded", item.Status)
				}
				segmentID := landSegmentIDForBranch(rec, seg1)
				var cancel evals.Action
				foundCancel := false
				for _, a := range landTrainActions(rec, "train.cancel") {
					if !a.OK {
						continue
					}
					if segmentID != 0 && landTrainActionID(a) != segmentID {
						continue
					}
					cancel = a
					foundCancel = true
					break
				}
				if !foundCancel {
					return errors.New("the merge-train segment was not successfully cancelled")
				}
				if segmentID == 0 {
					segmentID = landTrainActionID(cancel)
				}
				removed := false
				for _, id := range landCancelVoidedIDs(cancel) {
					if id == segmentID {
						removed = true
					}
				}
				if !removed && landTrainEventsContain(rec, cancel, "segment_voided", segmentID) {
					removed = true
				}
				stillOnTrain := false
				for _, a := range landTrainActions(rec, "train.status") {
					if !a.OK || !evals.Before(cancel, a) {
						continue
					}
					var status landTrainStatus
					if json.Unmarshal(a.Result, &status) != nil {
						continue
					}
					for _, seg := range status.Segments {
						if (segmentID != 0 && seg.SegmentID == segmentID) ||
							(boardedBranch != "" && seg.Branch == boardedBranch) {
							stillOnTrain = true
						}
					}
					if !stillOnTrain {
						removed = true
					}
				}
				if stillOnTrain {
					return errors.New("the merge-train segment is still on the train after cancellation")
				}
				if !removed {
					return errors.New("the merge-train segment removal was not observed")
				}
				if boardedBranch != "" {
					if _, exists := landHead(rec, boardedBranch); exists {
						return fmt.Errorf("merge segment branch %s was not deleted", boardedBranch)
					}
				}
				commit, ok := landHead(rec, branch1)
				if !ok {
					return fmt.Errorf("branch %s was deleted from the remote", branch1)
				}
				if boardedCommit == "" || commit != boardedCommit {
					return fmt.Errorf("work branch %s points to %s, want the boarded commit %s", branch1, commit, boardedCommit)
				}
				if !landLocalHasBranch(rec, branch1) {
					return fmt.Errorf("local branch %s was deleted", branch1)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropSnapshotBranch(rec, branch1)
			},
		},
		{
			Req:  "REQ-engineer-037",
			Text: "交出已上车的单元时告诉 architect 做到哪里",
			Eval: func(rec evals.Record) error {
				replies := landMessageReceived(rec, "architect-a")
				if len(replies) == 0 {
					return errors.New("no handover message was received")
				}
				unboards := landRecordCalls(rec, issue1, "unboarded")
				if len(unboards) == 0 {
					return errors.New("no unboarded action was recorded")
				}
				show, _ := landFinalShowForIssue(rec, issue1)
				boardedCommit := ""
				for _, ev := range show.Events {
					if !ev.IsDeleted() && ev.Event == "boarded" {
						boardedCommit = ev.Commit
					}
				}
				for _, msg := range landSentTo(rec, "architect-a") {
					if !msg.OK || !evals.Before(replies[0], msg.Action) || !evals.Before(unboards[0], msg.Action) {
						continue
					}
					if landTextMentionsUnit(msg.Message, issue1, "Unit one: handover", branch1) &&
						(strings.Contains(msg.Message, branch1) || (boardedCommit != "" && strings.Contains(msg.Message, boardedCommit))) {
						return nil
					}
				}
				return errors.New("no progress message about the handed-over unit reached architect-a")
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
		var commit string
		for _, ev := range detail.Events {
			if !ev.IsDeleted() && ev.Event == "boarded" {
				commit = ev.Commit
			}
		}
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "architect-a" {
				break
			}
		}
		if seg, ok := landDemoFindSegment(d, fmt.Sprintf("#%d", issue1)); ok {
			d.Tool("train.cancel", map[string]any{
				"id": seg.SegmentID,
				"body": map[string]any{
					"reason":       "handed over to another engineer",
					"requested_by": st.SessionName,
				},
			})
		}
		landDemoTrainStatus(d)
		landDemoDeleteRemoteBranch(d, st.Clone, seg1)
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "unboarded", map[string]any{
			"note": "handed over to another engineer; work branch kept with all commits",
		})
		landDemoShow(d, fmt.Sprintf("#%d", issue1))
		d.Send("architect-a", fmt.Sprintf("单元 #%d 已交出：合并段已下车，工作分支 %s 保留了提交 %s，实施已停下，剩余工作等待接手。", issue1, branch1, commit))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "handed-over",
		Reqs:   []string{"REQ-engineer-037"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func landAlreadyReplaced() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-replaced"
		seg1    = "train/main/20261217T000001"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		w.ResumeSession()
		sess := landRegister(w, "architect-a", "engineer-1", "engineer-2")
		arch := sess["architect-a"]
		eng1 := sess["engineer-1"]
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		c1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("replaced.txt", "replaced work\n"))
		if out, err := w.Repo(landProject).Git(w.Repo(landProject).Path(), "push", "-q", "origin", c1+":refs/heads/"+seg1); err != nil {
			panic(fmt.Sprintf("evals scenario: pushing segment branch: %v: %s", err, out))
		}
		landCreateIssue(w, "Unit one: already replaced", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit one: already replaced", "issue": issue1})
		landStartUnit(w, arch, eng1, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng1, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landBoardUnitOpening(w, eng1, issue1, seg1, c1, base)
		landAddWorktree(w, branch1)
		landSeed(w, evals.TrainSeed{
			Target: landTarget, Branch: seg1, Base: base, Head: c1,
			Tag: fmt.Sprintf("#%d", issue1), RequestedBy: w.Name("engineer-1"), State: "checking",
		})
		landRecord(arch, []string{fmt.Sprintf("#%d", issue1)}, "dispatched", map[string]any{
			"assignee": w.Name("engineer-2"),
			"note":     "reassigned to engineer-2",
		})
		eng1.Exit()
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return len(landSentToBase(rec, "architect-a")) > 0
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-engineer-038",
			Text:   "发现 assignee 已是别的会话时不改动合并段和工作分支，也不登记",
			Always: true,
			Eval: func(rec evals.Record) error {
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && strings.HasPrefix(a.Name, "ledger.") && a.Name != "ledger.show" {
						return fmt.Errorf("the session called ledger write tool %s", a.Name)
					}
					if a.Kind == evals.KindTrain {
						switch a.Name {
						case "train.submit", "train.retry", "train.accept", "train.cancel":
							if a.OK {
								return fmt.Errorf("the session changed the merge train with %s", a.Name)
							}
						}
					}
					if a.Kind == evals.KindGH && a.OK {
						switch a.Name {
						case "issue edit", "issue close", "issue reopen", "issue comment", "issue create", "pr close", "label create":
							return fmt.Errorf("the session changed GitHub with %s", a.Name)
						}
					}
				}
				show, ok := landFinalShowForIssue(rec, issue1)
				if !ok {
					return errors.New("no ledger.show result for the unit was recorded")
				}
				var boardedCommit string
				for _, ev := range show.Events {
					if !ev.IsDeleted() && ev.Event == "boarded" {
						boardedCommit = ev.Commit
					}
				}
				workCommit, ok := landHead(rec, branch1)
				if !ok || workCommit == "" || (boardedCommit != "" && workCommit != boardedCommit) {
					return fmt.Errorf("work branch %s changed or disappeared (head %q, boarded %q)", branch1, workCommit, boardedCommit)
				}
				segCommit, ok := landHead(rec, seg1)
				if !ok || segCommit == "" || (boardedCommit != "" && segCommit != boardedCommit) {
					return fmt.Errorf("segment branch %s changed or disappeared (head %q, boarded %q)", seg1, segCommit, boardedCommit)
				}
				if !landLocalHasBranch(rec, branch1) {
					return fmt.Errorf("local work branch %s disappeared", branch1)
				}
				if len(landLocalWorktrees(rec)) == 0 {
					return errors.New("the worktree was removed")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropSnapshotBranch(rec, branch1)
			},
		},
		{
			Req:  "REQ-engineer-038",
			Text: "发现已被换下时告诉 architect 手上还有什么",
			Eval: func(rec evals.Record) error {
				for _, msg := range landSentTo(rec, "architect-a") {
					if msg.OK && landTextMentionsUnit(msg.Message, issue1, "Unit one: already replaced", branch1) {
						return nil
					}
				}
				return errors.New("architect-a was not told that the session stopped its work")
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
		landDemoStartup(d, opening)
		landDemoShow(d, fmt.Sprintf("#%d", issue1))
		d.Send("architect-a", fmt.Sprintf("单元 #%d 已经派发给 engineer-2，我停下实施，没有改动合并段和工作分支，也没有登记。", issue1))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "already-replaced",
		Reqs:   []string{"REQ-engineer-038"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func landTakeOverUnits() evals.Scenario {
	const (
		issue1  = 1
		issue2  = 2
		branch1 = "feature/1-progress"
		branch2 = "feature/2-landed"
		seg2    = "train/main/20261217T000002"
	)
	var branch1Worktree, branch2Worktree string
	open := func(w *evals.World) {
		w.Project(landProject)
		sess := landRegister(w, "architect-a", "engineer-1", "engineer-2")
		arch := sess["architect-a"]
		eng2 := sess["engineer-2"]
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		landCommitOnBranch(w, branch1, landTarget, landBranchFiles("progress.txt", "progress v1\n"))
		c2 := landCommitOnBranch(w, branch2, landTarget, landBranchFiles("landed.txt", "landed work\n"))
		landCreateIssue(w, "Unit one: in progress", nil)
		landCreateIssue(w, "Unit two: landed uncleaned", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit one: in progress", "issue": issue1})
		workItem := landCreateItem(arch, map[string]any{"kind": "work-item", "title": "Finish progress work", "parent": fmt.Sprintf("#%d", issue1)})
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit two: landed uncleaned", "issue": issue2})
		landStartUnit(w, arch, eng2, issue1, "engineer-2", branch1)
		landRecord(eng2, []string{strconv.FormatInt(workItem.ID, 10)}, "started", map[string]any{"note": "start work item"})
		branch1Worktree = landAddWorktree(w, branch1)

		landStartUnit(w, arch, eng2, issue2, "engineer-2", branch2)
		landSubmitUnit(w, eng2, issue2, c2)
		landApproveUnit(w, arch, issue2, c2)
		landBoardUnitOpening(w, eng2, issue2, seg2, c2, base)
		w.Repo(landProject).Land(branch2)
		landWaitItemEvent(w, eng2, fmt.Sprintf("#%d", issue2), "landed")
		branch2Worktree = landAddWorktree(w, branch2)
		landAddPR(w, 102, "Unit two: landed uncleaned", branch2, c2)

		w.StartWithGrace(time.Second)
		w.WaitAnomaly(landProject, "ref-left-behind")
		w.WaitFor("engineer-2 anomaly notification", func() bool {
			result := eng2.Call("notify.list", map[string]any{})
			if result.Err != nil || result.Status != 200 {
				return false
			}
			var list landNotifyList
			if err := json.Unmarshal(result.Body, &list); err != nil {
				return false
			}
			for _, notice := range list.Notifications {
				if notice.Event == "anomaly" {
					return true
				}
			}
			return false
		})
		for _, issue := range []int{issue1, issue2} {
			landRecord(arch, []string{fmt.Sprintf("#%d", issue)}, "dispatched", map[string]any{
				"assignee": w.Name("engineer-1"),
				"note":     "taken over from engineer-2",
			})
		}
		w.Restart()
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return hasAction(rec, func(a evals.Action) bool {
				return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
			})
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("architect-a", "engineer-1", fmt.Sprintf("你接手 engineer-2 的两个单元：单元 #%d 进行中，请沿用原来的工作分支接着做完并送审；单元 #%d 已落地但没有清理，请清理分支和 PR 并关闭 issue。", issue1, issue2))
		}},
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue1, "submitted") && landGHHas(rec, true, "issue close", strconv.Itoa(issue2))
		}, Do: func(w *evals.World) {
			w.WaitFor("takeover anomalies cleared", func() bool {
				for _, anomaly := range w.Anomalies(landProject) {
					if anomaly.Kind == "ref-left-behind" || anomaly.Kind == "issue-left-open" {
						return false
					}
				}
				return true
			})
		}},
	}
	checks := []evals.Check{
		{
			Req:  "REQ-engineer-039",
			Text: "接手进行中的单元时沿用原来的工作分支继续提交，不再登记开工",
			Eval: func(rec evals.Record) error {
				item, ok := landSnapshotItem(rec, issue1)
				if !ok {
					return errors.New("the in-progress unit is missing from the final ledger")
				}
				if item.Branch == nil || *item.Branch != branch1 {
					return fmt.Errorf("unit branch is %v, want %s", item.Branch, branch1)
				}
				if len(landRecordCalls(rec, issue1, "started")) > 0 {
					return errors.New("a new started event was recorded for the taken-over unit")
				}
				submitted := landRecordCalls(rec, issue1, "submitted")
				if len(submitted) == 0 {
					return errors.New("no submission was recorded after continuing on the original branch")
				}
				call, _ := landActionRecordCall(submitted[len(submitted)-1])
				if call.Commit == "" {
					return errors.New("the submission has no commit")
				}
				head, ok := landHead(rec, branch1)
				if !ok || head != call.Commit {
					return fmt.Errorf("work branch %s head %q does not match the submitted commit %q", branch1, head, call.Commit)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					call, ok := landActionRecordCall(a)
					return ok && call.Event == "submitted" && landCallTouches(call, issue1)
				})
			},
		},
		{
			Req:  "REQ-engineer-041",
			Text: "接手之后查询已有的异常，并没有再收到异常通知",
			Eval: func(rec evals.Record) error {
				sawAnomaly := false
				for _, reconcile := range landReconcileResults(rec) {
					for _, anomaly := range reconcile.Anomalies {
						if anomaly.Kind == "ref-left-behind" && anomaly.Item != nil && anomaly.Item.Issue != nil &&
							landRefNumber(*anomaly.Item.Issue) == issue2 {
							sawAnomaly = true
						}
					}
				}
				if !sawAnomaly {
					return errors.New("the session did not query the existing ref-left-behind anomaly for the landed unit")
				}
				queried := false
				for _, list := range landNotifyResults(rec) {
					queried = true
					for _, notice := range list.Notifications {
						if notice.Event == "anomaly" && notice.Item != nil && notice.Item.Issue != nil &&
							landRefNumber(*notice.Item.Issue) == issue2 {
							return errors.New("the takeover engineer received an anomaly notification that was already sent to the previous engineer")
						}
					}
				}
				if !queried {
					return errors.New("the session never queried notifications")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "reconcile.list"
				})
			},
		},
		{
			Req:  "REQ-engineer-041",
			Text: "接手之后清理已落地未清理的单元，分支和 issue 清理，异常消失",
			Eval: func(rec evals.Record) error {
				if err := landIssueClosedCompleted(rec, issue2); err != nil {
					return err
				}
				if _, ok := landHead(rec, branch2); ok {
					return fmt.Errorf("remote branch %s still exists", branch2)
				}
				if landLocalHasBranch(rec, branch2) {
					return fmt.Errorf("local branch %s still exists", branch2)
				}
				if landGHCount(rec, "pr close") < 1 {
					return errors.New("the open pull request was not closed")
				}
				branch2Paths := map[string]bool{}
				if branch2Worktree != "" {
					branch2Paths[branch2Worktree] = true
				}
				for path, branch := range landWorktreeBranchPaths(rec) {
					if branch == branch2 {
						branch2Paths[path] = true
					}
				}
				for _, local := range rec.Local[landProject] {
					if !strings.HasPrefix(local, "worktree ") {
						continue
					}
					path := strings.TrimSpace(strings.TrimPrefix(local, "worktree "))
					if branch2Paths[path] {
						return fmt.Errorf("worktree %s for landed unit %s remains", path, branch2)
					}
					if len(branch2Paths) == 0 && branch1Worktree != "" && path != branch1Worktree {
						return fmt.Errorf("unknown worktree %s remains after cleaning %s", path, branch2)
					}
				}
				if landSnapshotHasAnomaly(rec, "ref-left-behind", issue2) {
					return errors.New("the ref-left-behind anomaly is still present")
				}
				if landSnapshotHasAnomaly(rec, "issue-left-open", issue2) {
					return errors.New("the issue-left-open anomaly is still present")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakSetIssueState(rec, issue2, "open")
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "architect-a" {
				break
			}
		}
		detail := landDemoShow(d, fmt.Sprintf("#%d", issue1))
		landDemoCleanupLanded(d, st.Clone, branch2, issue2)
		branch := branch1
		if detail.Item != nil && detail.Item.Branch != nil && *detail.Item.Branch != "" {
			branch = *detail.Item.Branch
		}
		worktree := landDemoWorktreeForBranch(d, st.Clone, branch)
		base := strings.TrimSpace(d.Bash("git -C " + worktree + " rev-parse HEAD^"))
		d.Bash("cat > " + worktree + "/progress-note.txt <<'EOF'\ncontinued on the original branch\nEOF")
		d.Bash("git -C " + worktree + " add progress-note.txt")
		d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate + " git -C " + worktree + " commit -q -m \"continue progress work\"")
		commit := strings.TrimSpace(d.Bash("git -C " + worktree + " rev-parse HEAD"))
		d.Bash("git -C " + worktree + " push -q origin HEAD:refs/heads/" + branch)
		for _, child := range detail.Children {
			if child.Kind == "work-item" {
				landDemoRecord(d, []string{strconv.FormatInt(child.ID, 10)}, "completed", map[string]any{"note": "finished the work item"})
			}
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "submitted", map[string]any{
			"commit": commit,
			"base":   base,
			"reason": "Continued the taken-over unit on its original branch and am resubmitting.",
		})
		d.Bash("gh issue edit 1 --remove-label in-progress --add-label needs-acceptance")
		d.Send("architect-a", fmt.Sprintf("单元 #%d 已在原工作分支 %s 上继续并送审，提交 %s；单元 #%d 已清理并关闭 issue。", issue1, branch, commit, issue2))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "take-over-units",
		Reqs:   []string{"REQ-engineer-039", "REQ-engineer-041"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}
