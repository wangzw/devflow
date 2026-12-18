package scenarios

import (
	"errors"
	"fmt"
	"regexp"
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
