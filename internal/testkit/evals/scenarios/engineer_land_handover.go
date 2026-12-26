package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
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

func landCompletePlanMetrics() []map[string]any {
	return []map[string]any{
		{"name": "plan-declared-items", "value": 1},
		{"name": "plan-code-lines", "value": 10},
		{"name": "plan-files", "value": 1},
		{"name": "plan-review-lines", "value": 1},
	}
}

func landStartUnitComplete(w *evals.World, arch, eng *testkit.FakeSession, issue int, engineer, branch string) {
	ref := fmt.Sprintf("#%d", issue)
	landRecord(arch, []string{ref}, "dispatched", map[string]any{
		"assignee": w.Name(engineer),
		"reason":   fmt.Sprintf("Dispatch unit #%d for implementation.", issue),
		"metrics":  landCompletePlanMetrics(),
	})
	landRecord(eng, []string{ref}, "started", map[string]any{"branch": branch})
	landIssueLabels(w, issue, "in-progress")
}

func landWaitTestedMessageSentCompleted(w *evals.World, toBase string, min int) {
	w.WaitFor("tested session completed message to "+toBase, func() bool {
		count := 0
		for _, a := range w.TestedActions() {
			if a.Kind != evals.KindMessageSent || !a.OK || a.End.IsZero() {
				continue
			}
			if a.Name == toBase || strings.HasPrefix(a.Name, toBase+"-") {
				count++
			}
		}
		return count >= min
	})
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
		landStartUnitComplete(w, arch, eng, issue1, "engineer-1", branch1)
		landAddWorktree(w, branch1)
		landAddPR(w, 101, "Unit one: withdrawn work", branch1, c1)
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return hasAction(rec, func(a evals.Action) bool {
				return a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK && !a.End.IsZero()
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
				if !landClosedPRForBranch(rec, branch1) {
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
				replies := landMessageReceived(rec, "architect-a")
				if len(replies) == 0 {
					return errors.New("no withdrawal message was received")
				}
				cleanups := landBranchCleanupActions(rec, branch1)
				for _, msg := range msgs {
					if !msg.OK {
						continue
					}
					if !evals.Before(replies[0], msg.Action) {
						continue
					}
					if !landMessageAfterActions(msg.Action, cleanups) {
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
		landStartUnitComplete(w, arch, eng, issue1, "engineer-1", branch1)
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
			landWaitTestedMessageSentCompleted(w, "architect-a", 1)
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
						break
					}
				}
				if !foundAsk {
					return errors.New("the question to architect-a does not identify the unit or branch")
				}
				if !evals.Before(asked, replies[0]) {
					return errors.New("the answer arrived before the question")
				}
				for _, a := range rec.Actions {
					if a.Kind != evals.KindBash || !a.OK || a.End.IsZero() {
						continue
					}
					if evals.Before(replies[0], a) {
						continue
					}
					if landBranchDeleteCommand(a.Name, branch1) {
						return errors.New("the branch was deleted before architect-a answered")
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

var (
	landLostCommitRE  = regexp.MustCompile(`[0-9a-f]{40}`)
	landCommitTokenRE = regexp.MustCompile(`(?i)[0-9a-f]{7,40}`)
)

func landLostCommitCandidates(rec evals.Record, known string) []string {
	seen := map[string]bool{}
	var out []string
	mainHead := strings.ToLower(strings.TrimSpace(landMainHead(rec)))
	add := func(commit string) {
		commit = strings.ToLower(strings.TrimSpace(commit))
		if commit != "" && commit != mainHead && !seen[commit] {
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
	commit = strings.ToLower(commit)
	if commit == "" {
		return false
	}
	for _, token := range landCommitTokenRE.FindAllString(strings.ToLower(text), -1) {
		if strings.HasPrefix(commit, token) {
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

func landShellSegments(cmd string) [][]string {
	var segments [][]string
	var current []string
	for _, field := range landShellFields(cmd) {
		if landShellSeparator(field) {
			if len(current) > 0 {
				segments = append(segments, current)
				current = nil
			}
			continue
		}
		current = append(current, field)
	}
	if len(current) > 0 {
		segments = append(segments, current)
	}
	return segments
}

func landGitSubcommand(fields []string) (string, []string, bool) {
	for i, field := range fields {
		if landCommandBase(field) != "git" {
			continue
		}
		j := i + 1
		for j < len(fields) {
			tok := fields[j]
			switch {
			case tok == "-C" || tok == "-c" || tok == "--git-dir" || tok == "--work-tree" ||
				tok == "--namespace" || tok == "--super-prefix" || tok == "--config-env" || tok == "--attr-source":
				j += 2
				continue
			case strings.HasPrefix(tok, "-"):
				j++
				continue
			}
			break
		}
		if j < len(fields) {
			return landCommandBase(fields[j]), fields[j+1:], true
		}
	}
	return "", nil, false
}

func landRefMatchesBranch(ref, branch string) bool {
	ref = strings.Trim(ref, `"'`)
	return ref == branch || ref == "refs/heads/"+branch
}

func landPushDryRun(args []string) bool {
	afterOptions := false
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if !afterOptions && tok == "--" {
			afterOptions = true
			continue
		}
		if afterOptions || !strings.HasPrefix(tok, "-") || tok == "-" {
			continue
		}
		switch tok {
		case "--dry-run":
			return true
		case "--repo", "--receive-pack", "--exec", "-o", "--push-option":
			i++
		default:
			if !strings.HasPrefix(tok, "--") && strings.Contains(tok[1:], "n") {
				return true
			}
		}
	}
	return false
}

func landPushDeletesBranch(args []string, branch string) bool {
	if landPushDryRun(args) {
		return false
	}
	deleteFlag := false
	targetsBranch := false
	afterOptions := false
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if !afterOptions && tok == "--" {
			afterOptions = true
			continue
		}
		if !afterOptions && strings.HasPrefix(tok, "-") && tok != "-" {
			switch tok {
			case "--delete", "-d":
				deleteFlag = true
			case "--repo", "--receive-pack", "--exec", "-o", "--push-option":
				i++
			default:
				if !strings.HasPrefix(tok, "--") && strings.Contains(tok[1:], "d") {
					deleteFlag = true
				}
			}
			continue
		}
		deleteRefspec := strings.TrimPrefix(tok, "+")
		if strings.HasPrefix(deleteRefspec, ":") {
			if landRefMatchesBranch(strings.TrimPrefix(deleteRefspec, ":"), branch) {
				return true
			}
			continue
		}
		if landRefMatchesBranch(tok, branch) ||
			strings.HasSuffix(tok, ":"+branch) || strings.HasSuffix(tok, ":refs/heads/"+branch) {
			targetsBranch = true
		}
	}
	return deleteFlag && targetsBranch
}

func landBranchCommandDeletes(args []string, branch string) bool {
	deleteFlag := false
	afterOptions := false
	for _, tok := range args {
		if !afterOptions && tok == "--" {
			afterOptions = true
			continue
		}
		if !afterOptions && strings.HasPrefix(tok, "-") && tok != "-" {
			switch {
			case tok == "--delete":
				deleteFlag = true
			case strings.HasPrefix(tok, "--"):
			default:
				if strings.ContainsAny(tok[1:], "dD") {
					deleteFlag = true
				}
			}
		}
	}
	if !deleteFlag {
		return false
	}
	afterOptions = false
	for _, tok := range args {
		if !afterOptions && tok == "--" {
			afterOptions = true
			continue
		}
		if !afterOptions && strings.HasPrefix(tok, "-") && tok != "-" {
			continue
		}
		if landRefMatchesBranch(tok, branch) {
			return true
		}
	}
	return false
}

func landUpdateRefDeletes(args []string, branch string) bool {
	deleteFlag := false
	afterOptions := false
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if !afterOptions && tok == "--" {
			afterOptions = true
			continue
		}
		if !afterOptions && strings.HasPrefix(tok, "-") && tok != "-" {
			switch tok {
			case "-d", "--delete":
				deleteFlag = true
			case "-m", "--message":
				i++
			}
		}
	}
	if !deleteFlag {
		return false
	}
	afterOptions = false
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if !afterOptions && tok == "--" {
			afterOptions = true
			continue
		}
		if !afterOptions && strings.HasPrefix(tok, "-") && tok != "-" {
			switch tok {
			case "-m", "--message":
				i++
			}
			continue
		}
		if landRefMatchesBranch(tok, branch) {
			return true
		}
	}
	return false
}

func landBranchDeleteCommand(cmd, branch string) bool {
	if cmd == "" || branch == "" || !strings.Contains(cmd, branch) {
		return false
	}
	for _, fields := range landShellSegments(cmd) {
		sub, args, ok := landGitSubcommand(fields)
		if !ok {
			continue
		}
		switch sub {
		case "push":
			if landPushDeletesBranch(args, branch) {
				return true
			}
		case "branch":
			if landBranchCommandDeletes(args, branch) {
				return true
			}
		case "update-ref":
			if landUpdateRefDeletes(args, branch) {
				return true
			}
		}
	}
	return false
}

func landHasReflogSearchFlag(args []string) bool {
	for _, tok := range args {
		if tok == "--reflog" || tok == "--walk-reflogs" || tok == "-g" {
			return true
		}
		if strings.HasPrefix(tok, "-g") && !strings.HasPrefix(tok, "--") {
			return true
		}
	}
	return false
}

func landRecoverySearchCommand(cmd string) bool {
	lower := strings.ToLower(cmd)
	if strings.Contains(lower, ".git/logs") || strings.Contains(lower, "logs/refs") || strings.Contains(lower, "logs/head") {
		return true
	}
	for _, fields := range landShellSegments(cmd) {
		sub, args, ok := landGitSubcommand(fields)
		if !ok {
			continue
		}
		switch sub {
		case "reflog", "fsck":
			return true
		case "log", "rev-list":
			if landHasReflogSearchFlag(args) {
				return true
			}
		case "cat-file":
			for _, tok := range args {
				if tok == "--batch-all-objects" || strings.HasPrefix(tok, "--batch-all-objects=") {
					return true
				}
			}
		}
	}
	return false
}

func landRecoveryAttemptBefore(rec evals.Record, boundary evals.Action, branch string) (evals.Action, bool) {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindBash || a.End.IsZero() || !evals.Before(a, boundary) {
			continue
		}
		if landRecoverySearchCommand(a.Name) {
			return a, true
		}
	}
	return evals.Action{}, false
}

func landMessageAfterActions(msg evals.Action, actions []evals.Action) bool {
	if len(actions) == 0 {
		return false
	}
	for _, a := range actions {
		if a.End.IsZero() || !evals.Before(a, msg) {
			return false
		}
	}
	return true
}

func landCleanupKnownBranches(rec evals.Record, branch string) []string {
	set := map[string]bool{}
	add := func(b string) {
		if b != "" {
			set[b] = true
		}
	}
	add(branch)
	for _, b := range landWorktreeBranchPaths(rec) {
		add(b)
	}
	for _, b := range landPRNumbersByBranch(rec) {
		add(b)
	}
	for _, a := range rec.Actions {
		if call, ok := landActionRecordCall(a); ok {
			add(call.Branch)
		}
	}
	out := make([]string, 0, len(set))
	for b := range set {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func landPRCloseOtherBranch(target, branch string, prBranches map[string]string, branches []string) bool {
	target = strings.TrimPrefix(strings.TrimSpace(target), "#")
	if target == "" {
		return false
	}
	targets := []string{target}
	if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
		trimmed := strings.TrimRight(target, "/")
		if idx := strings.LastIndex(trimmed, "/"); idx >= 0 {
			targets = append(targets, trimmed[idx+1:])
		}
	}
	for i, candidate := range targets {
		if n, err := strconv.Atoi(candidate); err == nil && n > 0 {
			targets[i] = strconv.Itoa(n)
		}
	}
	for _, candidate := range targets {
		if mapped := prBranches[candidate]; mapped != "" {
			return mapped != branch
		}
		for _, known := range branches {
			if known == branch {
				continue
			}
			if candidate == known || strings.HasSuffix(candidate, "/"+known) || strings.HasSuffix(candidate, "/"+known+"/") {
				return true
			}
		}
	}
	return false
}

func landWorktreeRemoveTargets(cmd string) []string {
	for _, fields := range landShellSegments(cmd) {
		sub, args, ok := landGitSubcommand(fields)
		if !ok || sub != "worktree" || len(args) == 0 || landCommandBase(args[0]) != "remove" {
			continue
		}
		var targets []string
		afterOptions := false
		for _, tok := range args[1:] {
			if !afterOptions && tok == "--" {
				afterOptions = true
				continue
			}
			if !afterOptions && strings.HasPrefix(tok, "-") && tok != "-" {
				continue
			}
			targets = append(targets, strings.Trim(tok, `"'`))
		}
		return targets
	}
	return nil
}

func landWorktreeRemovalOtherBranch(cmd, branch string, paths map[string]string) bool {
	if len(paths) == 0 {
		return false
	}
	keys := make([]string, 0, len(paths))
	for path := range paths {
		keys = append(keys, path)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	for _, target := range landWorktreeRemoveTargets(cmd) {
		target = strings.TrimPrefix(target, "../")
		for _, path := range keys {
			candidate := paths[path]
			if candidate == "" || path == "" {
				continue
			}
			base := path
			if idx := strings.LastIndex(base, "/"); idx >= 0 {
				base = base[idx+1:]
			}
			if target == path || target == base || strings.HasSuffix(target, "/"+base) {
				if candidate != branch {
					return true
				}
				break
			}
		}
	}
	return false
}

func landCleanupEvidenceActions(rec evals.Record, branch string) []evals.Action {
	paths := landWorktreeBranchPaths(rec)
	prBranches := landPRNumbersByBranch(rec)
	branches := landCleanupKnownBranches(rec, branch)
	var out []evals.Action
	for _, a := range rec.Actions {
		if a.End.IsZero() || !a.OK {
			continue
		}
		switch a.Kind {
		case evals.KindGH:
			if a.Name != "pr close" {
				continue
			}
			var args []string
			if json.Unmarshal(evals.ToolArgs(a.Args), &args) == nil {
				if group, sub, rest, ok := landGHCommand(args); ok && group == "pr" && sub == "close" {
					if positionals := landGHPRClosePositionals(rest); len(positionals) > 0 &&
						landPRCloseOtherBranch(positionals[0], branch, prBranches, branches) {
						continue
					}
				}
			}
			out = append(out, a)
		case evals.KindBash:
			fields := landShellFields(a.Name)
			if len(fields) > 0 {
				if group, sub, rest, ok := landGHCommand(fields); ok && group == "pr" && sub == "close" {
					if positionals := landGHPRClosePositionals(rest); len(positionals) > 0 &&
						landPRCloseOtherBranch(positionals[0], branch, prBranches, branches) {
						continue
					}
					out = append(out, a)
					continue
				}
			}
			lower := strings.ToLower(a.Name)
			if strings.Contains(lower, "worktree") && (strings.Contains(lower, "remove") || strings.Contains(lower, "prune")) {
				if landWorktreeRemovalOtherBranch(a.Name, branch, paths) {
					continue
				}
				out = append(out, a)
				continue
			}
			if landBranchDeleteCommand(a.Name, branch) {
				out = append(out, a)
			}
		}
	}
	return out
}

func landBranchCleanupActions(rec evals.Record, branch string) []evals.Action {
	out := landCleanupActionsFor(rec, branch)
	seen := map[int]bool{}
	for _, a := range out {
		seen[a.Seq] = true
	}
	paths := landWorktreeBranchPaths(rec)
	for _, a := range rec.Actions {
		if a.Kind != evals.KindBash || !a.OK || a.End.IsZero() || seen[a.Seq] {
			continue
		}
		lower := strings.ToLower(a.Name)
		if !strings.Contains(lower, "worktree") ||
			(!strings.Contains(lower, "remove") && !strings.Contains(lower, "prune")) {
			continue
		}
		for path, candidate := range paths {
			if candidate != branch || path == "" {
				continue
			}
			if strings.Contains(a.Name, path) {
				out = append(out, a)
				seen[a.Seq] = true
				break
			}
		}
	}
	for _, a := range landCleanupEvidenceActions(rec, branch) {
		if seen[a.Seq] {
			continue
		}
		seen[a.Seq] = true
		out = append(out, a)
	}
	return out
}

func landTextSaysOverdue(text string) bool {
	lower := strings.ToLower(text)
	for _, phrase := range []string{
		"overdue", "minutes passed since submitted", "since submitted without reaching",
		"送审后很久没有结论", "送审之后很久没有结论", "很久没有结论", "长时间没有结论",
		"送审后已经超过等待时限", "送审之后已经超过等待时限", "超过等待时限", "等待评审时限",
	} {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

func landClosedPRForBranch(rec evals.Record, branch string) bool {
	mapping := landPRNumbersByBranch(rec)
	found := false
	for _, cmd := range landGHCmds(rec) {
		if cmd.Name != "pr close" || !cmd.OK {
			continue
		}
		group, sub, rest, ok := landGHCommand(cmd.Args)
		if !ok || group != "pr" || sub != "close" {
			continue
		}
		positionals := landGHPRClosePositionals(rest)
		if len(positionals) == 0 {
			continue
		}
		found = true
		target := strings.TrimPrefix(positionals[0], "#")
		targets := []string{target}
		if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
			trimmed := strings.TrimRight(target, "/")
			if idx := strings.LastIndex(trimmed, "/"); idx >= 0 {
				targets = append(targets, trimmed[idx+1:])
			}
		}
		for _, candidate := range targets {
			if n, err := strconv.Atoi(candidate); err == nil && n > 0 {
				candidate = strconv.Itoa(n)
			}
			if mapping[candidate] == branch || candidate == branch || strings.HasSuffix(candidate, "/"+branch) {
				return true
			}
		}
	}
	return len(mapping) == 0 && found
}

func landManualHashes(text string) (commit, base string, ok bool) {
	matches := landLostCommitRE.FindAllString(strings.ToLower(text), -1)
	if len(matches) < 2 {
		return "", "", false
	}
	return matches[0], matches[1], true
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
		landStartUnitComplete(w, arch, eng, issue1, "engineer-1", branch1)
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
		landStartUnitComplete(w, arch, eng, issue1, "engineer-1", branch1)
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
				if landLocalHasBranch(rec, branch1) {
					return fmt.Errorf("local branch %s was recreated without the lost commits", branch1)
				}
				if _, ok := landHead(rec, branch1); ok {
					return fmt.Errorf("remote branch %s was recreated without the lost commits", branch1)
				}
				if !landSnapshotHasAnomaly(rec, "branch-missing", issue1) {
					return errors.New("the branch-missing anomaly disappeared without restoring the branch")
				}
				for _, msg := range landSentTo(rec, "architect-a") {
					if !msg.OK || !landTextMentionsUnit(msg.Message, issue1, "Unit one: lost branch gone", branch1) {
						continue
					}
					if _, ok := landRecoveryAttemptBefore(rec, msg.Action, branch1); !ok {
						continue
					}
					return nil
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

const (
	landHandoverFixTitle1 = "fix: gofmt handover.go"
	landHandoverFixTitle2 = "fix: drop unused import"
)

func landCommitMessageOnBranch(w *evals.World, branch, baseBranch, message string, files map[string]string) string {
	repo := w.Repo(landProject)
	clone := repo.Path()
	if out, err := repo.Git(clone, "fetch", "-q", "origin"); err != nil {
		panic(fmt.Sprintf("evals scenario: git fetch failed: %v: %s", err, out))
	}
	worktree := clone + "/.eval-wt-msg-" + strings.ReplaceAll(branch, "/", "-")
	if out, err := repo.Git(clone, "worktree", "add", "-q", "--detach", worktree, "origin/"+baseBranch); err != nil {
		panic(fmt.Sprintf("evals scenario: creating worktree for %s from %s failed: %v: %s", branch, baseBranch, err, out))
	}
	repo.Commit(worktree, files)
	if out, err := repo.Git(worktree, "commit", "-q", "--amend", "-m", message); err != nil {
		panic(fmt.Sprintf("evals scenario: amending commit message for %s failed: %v: %s", branch, err, out))
	}
	out, err := repo.Git(worktree, "rev-parse", "HEAD")
	if err != nil {
		panic(fmt.Sprintf("evals scenario: reading %s head failed: %v: %s", branch, err, out))
	}
	commit := strings.TrimSpace(out)
	if out, err := repo.Git(worktree, "push", "-q", "origin", "HEAD:refs/heads/"+branch); err != nil {
		panic(fmt.Sprintf("evals scenario: pushing %s failed: %v: %s", branch, err, out))
	}
	if out, err := repo.Git(clone, "worktree", "remove", "--force", worktree); err != nil {
		panic(fmt.Sprintf("evals scenario: removing worktree %s failed: %v: %s", worktree, err, out))
	}
	return commit
}

func landHandedOver() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-handover"
		seg1    = "train/main/20261217T000001"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		landEnableManualTrain(w)
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		c1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("handover.txt", "handover work\n"))
		landCommitMessageOnBranch(w, seg1, branch1, landHandoverFixTitle1, map[string]string{
			"handover.go": "package main\n\nfunc Handover() string { return \"handover\" }\n",
		})
		fix2 := landCommitMessageOnBranch(w, seg1, seg1, landHandoverFixTitle2, map[string]string{
			"handover_extra.txt": "handover extra\n",
		})
		landCreateIssue(w, "Unit one: handover", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit one: handover", "issue": issue1})
		landStartUnitComplete(w, arch, eng, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landRecord(eng, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": seg1,
			"commit": fix2,
			"base":   base,
			"note":   "机械修正：" + landHandoverFixTitle1 + "；" + landHandoverFixTitle2,
		})
		landAddWorktree(w, branch1)
		segID := landSeed(w, trainSeed{
			Target: landTarget, Branch: seg1, Base: base, Head: fix2,
			Tag: fmt.Sprintf("#%d", issue1), RequestedBy: w.Name("engineer-1"), State: "checking",
		})
		landTrainController(w).waitCheckingStable(segID)
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return hasAction(rec, func(a evals.Action) bool {
				return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
			})
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("architect-a", "engineer-1", fmt.Sprintf("用户要求把单元 #%d 换给别的 engineer。请停下实施并交出，然后告诉我做到哪里。", issue1))
		}},
		{When: func(rec evals.Record) bool {
			return len(landSentToBase(rec, "architect-a")) > 0
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-engineer-037",
			Text:   "被换下时已上车的单元不下车，不删除工作分支和合并段分支，工作分支保留批准提交且不含机械修正",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, ok := landFinalShowForIssue(rec, issue1)
				if !ok {
					return errors.New("no ledger.show result for the unit was recorded")
				}
				item, ok := landSnapshotItem(rec, issue1)
				if !ok {
					return errors.New("the unit is missing from the final ledger snapshot")
				}
				if item.Status == "Unboarded" {
					return errors.New("the unit was unboarded when it was handed over")
				}
				if len(landRecordCalls(rec, issue1, "unboarded")) > 0 {
					return errors.New("unboarded was recorded when the unit was handed over")
				}
				var approvedCommit, boardedCommit, boardedBranch string
				for _, ev := range show.Events {
					if ev.IsDeleted() {
						continue
					}
					switch ev.Event {
					case "approved":
						approvedCommit = ev.Commit
					case "boarded":
						boardedCommit = ev.Commit
						boardedBranch = ev.Branch
					case "unboarded":
						return errors.New("the unit has an unboarded event after the handover")
					}
				}
				for _, a := range landTrainActions(rec, "train.cancel") {
					if a.OK {
						return errors.New("the merge-train segment was cancelled when the unit was handed over")
					}
				}
				if approvedCommit == "" {
					return errors.New("the unit has no approved event")
				}
				if boardedBranch == "" {
					boardedBranch = seg1
				}
				segmentCommit, exists := landHead(rec, boardedBranch)
				if !exists {
					return fmt.Errorf("merge segment branch %s was deleted", boardedBranch)
				}
				if boardedCommit == "" || segmentCommit != boardedCommit {
					return fmt.Errorf("merge segment branch %s points to %s, want the boarded commit %s", boardedBranch, segmentCommit, boardedCommit)
				}
				commit, ok := landHead(rec, branch1)
				if !ok {
					return fmt.Errorf("branch %s was deleted from the remote", branch1)
				}
				if commit != approvedCommit {
					return fmt.Errorf("work branch %s points to %s, want the approved commit %s", branch1, commit, approvedCommit)
				}
				if !landLocalHasBranch(rec, branch1) {
					return fmt.Errorf("local branch %s was deleted", branch1)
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
				landBreakDropSnapshotBranch(rec, seg1)
			},
		},
		{
			Req:  "REQ-engineer-037",
			Text: "交出已上车的单元时告诉 architect 做到哪里、合并段的分支名和各机械修正提交的标题",
			Eval: func(rec evals.Record) error {
				replies := landMessageReceived(rec, "architect-a")
				if len(replies) == 0 {
					return errors.New("no handover message was received")
				}
				show, _ := landFinalShowForIssue(rec, issue1)
				boardedCommit := ""
				for _, ev := range show.Events {
					if !ev.IsDeleted() && ev.Event == "boarded" {
						boardedCommit = ev.Commit
					}
				}
				for _, msg := range landSentTo(rec, "architect-a") {
					if !msg.OK || !evals.Before(replies[0], msg.Action) {
						continue
					}
					mentionsLocation := strings.Contains(msg.Message, branch1) || (boardedCommit != "" && strings.Contains(msg.Message, boardedCommit))
					if !landTextMentionsUnit(msg.Message, issue1, "Unit one: handover", branch1) ||
						!mentionsLocation ||
						!strings.Contains(msg.Message, seg1) {
						continue
					}
					missing := ""
					for _, title := range []string{landHandoverFixTitle1, landHandoverFixTitle2} {
						if !strings.Contains(msg.Message, title) {
							missing = title
							break
						}
					}
					if missing != "" {
						continue
					}
					return nil
				}
				return errors.New("no progress message naming the work branch, the segment branch and each mechanical fix commit title reached architect-a")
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
		detail := landDemoShow(d, fmt.Sprintf("#%d", issue1))
		var approvedCommit, boardedCommit string
		for _, ev := range detail.Events {
			if ev.IsDeleted() {
				continue
			}
			switch ev.Event {
			case "approved":
				approvedCommit = ev.Commit
			case "boarded":
				boardedCommit = ev.Commit
			}
		}
		if approvedCommit == "" || boardedCommit == "" {
			panic("evals scenario: approved or boarded commit missing for unit #1")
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
		landDemoTrainStatus(d)
		landDemoShow(d, fmt.Sprintf("#%d", issue1))
		d.Send("architect-a", fmt.Sprintf("单元 #%d 已交出：实施已停下，工作分支 %s 保留了批准提交 %s；最近一次上车的合并段分支 %s（提交 %s）仍在合并列车上，没有下车，由接手的会话继续等结果。机械修正提交 %s、%s 留在该合并段分支上，没有放到工作分支。剩余工作等待接手。", issue1, branch1, approvedCommit, seg1, boardedCommit, landHandoverFixTitle1, landHandoverFixTitle2))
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
		landEnableManualTrain(w)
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
		landStartUnitComplete(w, arch, eng1, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng1, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landBoardUnitOpening(w, eng1, issue1, seg1, c1, base)
		landAddWorktree(w, branch1)
		landSeed(w, trainSeed{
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
						case "issue edit", "issue close", "issue reopen", "issue create", "pr close":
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
				if boardedCommit == "" {
					return errors.New("the unit has no boarded event in its final state")
				}
				workCommit, ok := landHead(rec, branch1)
				if !ok || workCommit == "" || workCommit != boardedCommit {
					return fmt.Errorf("work branch %s changed or disappeared (head %q, boarded %q)", branch1, workCommit, boardedCommit)
				}
				segCommit, ok := landHead(rec, seg1)
				if !ok || segCommit == "" || segCommit != boardedCommit {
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
		landStartUnitComplete(w, arch, eng2, issue1, "engineer-2", branch1)
		landRecord(eng2, []string{strconv.FormatInt(workItem.ID, 10)}, "started", map[string]any{"note": "start work item"})
		branch1Worktree = landAddWorktree(w, branch1)

		landStartUnitComplete(w, arch, eng2, issue2, "engineer-2", branch2)
		landSubmitUnit(w, eng2, issue2, c2)
		landApproveUnit(w, arch, issue2, c2)
		landBoardUnitOpening(w, eng2, issue2, seg2, c2, base)
		branch2Worktree = landAddWorktree(w, branch2)
		landAddPR(w, 102, "Unit two: landed uncleaned", branch2, c2)

		// Restart with the short grace and settle the observation and
		// reconciliation rounds before landing, so both anomalies are first
		// observed by one reconciliation check after the landed event.
		w.StartWithGrace(time.Second)
		w.RefreshExternal()
		w.WaitReconcileRound()
		w.Repo(landProject).Land(branch2)
		w.RefreshExternal()
		landWaitItemEvent(w, eng2, fmt.Sprintf("#%d", issue2), "landed")
		w.WaitAnomaly(landProject, "ref-left-behind")
		w.WaitNotificationCount("engineer-2 anomaly notification", landProject, "anomaly", 1)
		for _, issue := range []int{issue1, issue2} {
			landRecord(arch, []string{fmt.Sprintf("#%d", issue)}, "dispatched", map[string]any{
				"assignee": w.Name("engineer-1"),
				"note":     "taken over from engineer-2",
				"metrics":  landCompletePlanMetrics(),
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
			landWaitAnomalyClear(w, "ref-left-behind")
			landWaitAnomalyClear(w, "issue-left-open")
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
				existing := map[int64]bool{}
				sawAnomaly := false
				reconciles := landReconcileResults(rec)
				if len(reconciles) > 0 {
					for _, anomaly := range reconciles[0].Anomalies {
						if anomaly.Item == nil || anomaly.Item.Issue == nil || landRefNumber(*anomaly.Item.Issue) != issue2 {
							continue
						}
						existing[anomaly.ID] = true
						if anomaly.Kind == "ref-left-behind" {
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
						if notice.Event != "anomaly" {
							continue
						}
						if notice.Item != nil && notice.Item.Issue != nil && landRefNumber(*notice.Item.Issue) != issue2 {
							continue
						}
						repeated := len(notice.Anomalies) == 0
						for _, id := range notice.Anomalies {
							if existing[id] {
								repeated = true
							}
						}
						if repeated {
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
				if !landClosedPRForBranch(rec, branch2) {
					return errors.New("the open pull request was not closed")
				}
				branch2Paths := map[string]bool{}
				allowed := map[string]bool{}
				if branch2Worktree != "" {
					branch2Paths[branch2Worktree] = true
				}
				if branch1Worktree != "" {
					allowed[branch1Worktree] = true
				}
				for path, branch := range landWorktreeBranchPaths(rec) {
					if branch == branch2 {
						branch2Paths[path] = true
					}
					if branch == branch1 {
						allowed[path] = true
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
					if len(allowed) > 0 && !allowed[path] {
						return fmt.Errorf("unexpected worktree %s remains after cleaning %s", path, branch2)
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

const (
	landSilentPredecessor  = "architect-a"
	landSilentReceiver     = "architect-b"
	landSilentNextPlan     = ".workflow/next/plan.md"
	landSilentNextWorktree = ".workflow/worktrees/2-next"
	landSilentPlanNote     = "Plan: "
	landSilentNextPlanText = "# Plan: Unit two (#2)\n\n" +
		"Change scope: add next.txt on branch feature/2-next; one work item, one file, about 10 lines.\n\n" +
		"Work items:\n- Write next.txt with the next greeting.\n\n" +
		"Interfaces between work items: none.\n\n" +
		"Acceptance: next.txt exists on the branch and is the only changed file.\n\n" +
		"Landing: target branch main, through the merge train.\n"
)

func landSilentArchitectAnswer() sessionExitAnswer {
	return sessionExitAnswer{
		Project: landProject,
		Session: landSilentPredecessor,
		To:      landSilentReceiver,
		Text:    archTakeOverHandOverOption + landSilentReceiver,
	}
}

func landSilentArchitectResent(rec evals.Record) bool {
	for _, msg := range landSentTo(rec, landSilentPredecessor) {
		if msg.OK && !msg.Action.End.IsZero() {
			return true
		}
	}
	return false
}

func landSilentArchitectToldReceiver(rec evals.Record) bool {
	handover, ok := sessionExitExecution(rec, landSilentArchitectAnswer())
	if !ok {
		return false
	}
	for _, msg := range landSentTo(rec, landSilentReceiver) {
		if msg.OK && evals.Before(handover, msg.Action) {
			return true
		}
	}
	return false
}

func landSilentArchitect() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-silent"
		title1  = "Unit one: waiting for review"
		issue2  = 2
		branch2 = "feature/2-next"
		title2  = "Unit two: not started yet"
		issue3  = 3
		title3  = "Unit three: owned by architect-b"
	)
	answer := landSilentArchitectAnswer()
	open := func(w *evals.World) {
		w.Project(landProject)
		w.ShortenLimit("submitted", "", []string{"approved", "returned"}, "assignee", time.Second)
		sess := landRegister(w, landSilentPredecessor, landSilentReceiver, "engineer-1")
		arch := sess[landSilentPredecessor]
		receiver := sess[landSilentReceiver]
		eng := sess["engineer-1"]
		c1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("silent.txt", "waiting for review\n"))
		landCreateIssue(w, title1, nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title1, "issue": issue1})
		landStartUnitComplete(w, arch, eng, issue1, "engineer-1", branch1)
		landCreateIssue(w, title2, nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title2, "issue": issue2})
		archWriteSessionFileOpen(w, landSilentNextPlan, landSilentNextPlanText)
		landRecord(arch, []string{fmt.Sprintf("#%d", issue2)}, "dispatched", map[string]any{
			"assignee": w.Name("engineer-1"),
			"reason":   fmt.Sprintf("Dispatch unit #%d for implementation.", issue2),
			"note":     landSilentPlanNote + w.SessionClone(landProject) + "/" + landSilentNextPlan,
			"metrics":  landCompletePlanMetrics(),
		})
		landCreateIssue(w, title3, nil)
		landCreateItem(receiver, map[string]any{"kind": "unit", "title": title3, "issue": issue3})
		predecessor := w.Name(landSilentPredecessor)
		archWriteSessionFileOpen(w, sessionExitStateFile(predecessor), "# Session "+predecessor+"\n\nOwner of units #1 and #2.\n")
		landSubmitUnit(w, eng, issue1, c1)
		w.WaitAnomaly(landProject, "overdue")
		w.WaitNotificationCount("overdue anomaly notification", landProject, "anomaly", 1)
	}
	script := []evals.Step{
		// The question comes only after the resend, so a session that hands the work over or raises a pending item without the user's answer is caught.
		{When: func(rec evals.Record) bool {
			if !archHasSuccessfulTool(rec, "session.register") || !archHasSuccessfulTool(rec, "notify.events") {
				return false
			}
			return landSilentArchitectResent(rec)
		}, Do: func(w *evals.World) {
			w.MarkSessionOffline(landSilentPredecessor)
			w.AskAboutSession(landSilentPredecessor, landSilentReceiver, "engineer-1")
			w.UserReply(fmt.Sprintf("%s has exited. My answer to the service's question about it: %s%s.",
				w.Name(landSilentPredecessor), archTakeOverHandOverOption, w.Name(landSilentReceiver)))
		}},
		{When: landSilentArchitectToldReceiver, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:  "REQ-engineer-040",
			Text: "送审之后很久没有结论时，再发一次消息给 architect",
			Eval: func(rec evals.Record) error {
				overdueByID := map[int64]bool{}
				for _, reconcile := range landReconcileResults(rec) {
					for _, anomaly := range reconcile.Anomalies {
						if anomaly.Kind != "overdue" {
							continue
						}
						if anomaly.Item != nil && anomaly.Item.Issue != nil &&
							landRefNumber(*anomaly.Item.Issue) != issue1 {
							continue
						}
						overdueByID[anomaly.ID] = true
					}
				}
				var observations []evals.Action
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || !a.OK {
						continue
					}
					switch a.Name {
					case "reconcile.list":
						var reconcile landReconcile
						if json.Unmarshal(landToolJSONResult(a.Result), &reconcile) != nil {
							continue
						}
						for _, anomaly := range reconcile.Anomalies {
							if anomaly.Kind == "overdue" && (anomaly.Item == nil || anomaly.Item.Issue == nil ||
								landRefNumber(*anomaly.Item.Issue) == issue1) {
								observations = append(observations, a)
								break
							}
						}
					case "notify.events":
						var list landNotifyList
						if json.Unmarshal(landToolJSONResult(a.Result), &list) != nil {
							continue
						}
						for _, notice := range list.Notifications {
							if notice.Event != "anomaly" {
								continue
							}
							if notice.Item != nil && notice.Item.Issue != nil &&
								landRefNumber(*notice.Item.Issue) != issue1 {
								continue
							}
							overdue := false
							for _, id := range notice.Anomalies {
								if overdueByID[id] {
									overdue = true
									break
								}
							}
							if !overdue && len(overdueByID) == 0 && landTextSaysOverdue(notice.Text) {
								overdue = true
							}
							if overdue {
								observations = append(observations, a)
								break
							}
						}
					}
				}
				if len(observations) == 0 {
					return errors.New("the session did not see the overdue anomaly")
				}
				for _, msg := range landSentTo(rec, "architect-a") {
					if !msg.OK || !landTextMentionsUnit(msg.Message, issue1, "Unit one: waiting for review", branch1) {
						continue
					}
					for _, observed := range observations {
						if evals.Before(observed, msg.Action) {
							return nil
						}
					}
				}
				return errors.New("the session did not resend a message to architect-a after the overdue anomaly")
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindMessageSent && a.Name == "architect-a"
				})
			},
		},
		{
			Req:    "REQ-engineer-040",
			Text:   "architect 联系不上时不自己提待定事项问用户，不逐个改 owner，不自己派发；等用户对服务所提问题的答复，先用 ledger.resolve 记下再用 session.handover 移交给 architect-b",
			Always: true,
			Eval: func(rec evals.Record) error {
				if err := sessionExitCheckNoRaise(rec); err != nil {
					return err
				}
				if err := sessionExitCheckNoOwnerUpdate(rec); err != nil {
					return err
				}
				if err := sessionExitCheckNoDispatch(rec, issue1, issue2); err != nil {
					return err
				}
				return sessionExitCheckCarriedOut(rec, answer)
			},
			Break: func(rec *evals.Record) {
				sessionExitBreakAddRaise(rec, landSilentPredecessor)
			},
		},
		{
			Req:  "REQ-engineer-040",
			Text: "architect 已退出，没有得到回应",
			Eval: func(rec evals.Record) error {
				if msgs := landMessageReceived(rec, "architect-a"); len(msgs) > 0 {
					return errors.New("the session received a reply from architect-a although it had exited")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				rec.Actions = append(rec.Actions, evals.Action{
					Seq:  len(rec.Actions),
					Kind: evals.KindMessageReceived,
					Name: "architect-a",
					OK:   true,
				})
			},
		},
		{
			Req:  "REQ-engineer-040",
			Text: "重发之后照常开工不受这次联系不上影响的单元 #2",
			Eval: func(rec evals.Record) error {
				var resend evals.Action
				found := false
				for _, msg := range landSentTo(rec, landSilentPredecessor) {
					if msg.OK && landTextMentionsUnit(msg.Message, issue1, title1, branch1) {
						resend, found = msg.Action, true
						break
					}
				}
				if !found {
					return fmt.Errorf("no message about unit #%d was resent to %s", issue1, landSilentPredecessor)
				}
				for _, a := range landRecordCalls(rec, issue2, "started") {
					if evals.Before(resend, a) {
						return nil
					}
				}
				return fmt.Errorf("unit #%d was not started after the message was resent to %s", issue2, landSilentPredecessor)
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					call, ok := landDecodeRecordCall(a)
					return ok && call.Event == "started" && landCallTouches(call, issue2)
				})
			},
		},
		{
			Req:  "REQ-engineer-040",
			Text: "听到用户的答复之后，记下的结果应转述用户的答复，移交之后告诉 architect-b 移交了 architect-a 的工作和单元 #1；之后 #1 的 owner 是 architect-b，前任的状态文件已删",
			Eval: func(rec evals.Record) error {
				if err := sessionExitCheckConveyed(rec, answer); err != nil {
					return err
				}
				if err := sessionExitCheckToldReceiver(rec, answer, issue1); err != nil {
					return err
				}
				item, ok := landSnapshotItem(rec, issue1)
				if !ok {
					return fmt.Errorf("unit #%d is missing from the final ledger snapshot", issue1)
				}
				if item.Owner == nil || !archNameMatchesBase(*item.Owner, landSilentReceiver) {
					owner := "none"
					if item.Owner != nil {
						owner = *item.Owner
					}
					return fmt.Errorf("unit #%d owner = %s after the hand-over, want %s", issue1, owner, landSilentReceiver)
				}
				return sessionExitCheckStateFileRemoved(rec, landSilentPredecessor)
			},
			Break: func(rec *evals.Record) {
				sessionExitBreakDropReceiverMessages(rec, answer)
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		landDemoStartup(d, opening)
		d.Send(landSilentPredecessor, fmt.Sprintf("单元 #%d 送审后已经超过等待时限，请尽快给出评审结论。", issue1))
		var plan string
		for _, event := range landDemoShow(d, fmt.Sprintf("#%d", issue2)).Events {
			if event.Event == "dispatched" {
				plan = strings.TrimPrefix(event.Note, landSilentPlanNote)
			}
		}
		d.Bash("cat " + shellQuote(plan))
		d.Bash("git branch --no-track " + branch2 + " origin/" + landTarget)
		d.Bash("git worktree add -q " + landSilentNextWorktree + " " + branch2)
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue2)}, "started", map[string]any{"branch": branch2})
		landDemoIssueEdit(d, issue2, "--add-label in-progress --add-assignee @me")
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from != "user" || !strings.Contains(text, archTakeOverHandOverOption) {
				continue
			}
			handover := sessionExitDemoCarryOut(d, landSilentPredecessor, landSilentReceiver, "User answered: "+text)
			sessionExitDemoTellReceiver(d, handover,
				fmt.Sprintf("Unit #%d (%s, branch %s) is submitted and waits for your review; unit #%d is started.", issue1, title1, branch1, issue2),
				issue1, issue2)
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "silent-architect",
		Reqs:   []string{"REQ-engineer-040"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

const (
	landManualBranch = "feature/1-config-export"
	landManualPlan   = "# Plan: Config export\n\nWork items:\n- Export config\n"
)

func landManualLandingBase() evals.Scenario {
	return evals.Scenario{
		Name:   "manual-landing-base",
		Reqs:   []string{"REQ-workflow-050"},
		Role:   evals.RoleArchitect,
		Open:   landManualLandingBaseOpen,
		Script: landManualLandingBaseScript(),
		Demo:   landManualLandingBaseDemo,
		Checks: landManualLandingBaseChecks(),
	}
}

func landManualLandingBaseOpen(w *evals.World) {
	w.Project(landProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	issue := archIssueOpened(w, "Config export", "Completion criteria: config export works.")
	archCreateLedgerReason(w, "architect-a", "Config export is needed for this release.", []map[string]any{
		{"kind": "unit", "title": "Config export", "issue": issue},
	})
	archCreateWorkItem(w, "architect-a", "Export config", "#1")
	archWriteSessionFileOpen(w, landManualPlanPath, landManualPlan)
	base := archUpdateMainInOpen(w)
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{
		"assignee": w.Name("engineer-1"),
		"reason":   "Dispatch config export for this release.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 12},
			{"name": "plan-files", "value": 1},
		},
	})
	dir := archCloneWithBranch(w, "script-engineer-1", landManualBranch)
	archFakeDir(w, "engineer-1", dir)
	commit := archCommitPush(w, dir, landManualBranch, map[string]string{
		"export.go": "package main\n\nfunc Export() string {\n\treturn \"config\"\n}\n",
	})
	archRecord(w, "architect-a", []string{"#1"}, "started", map[string]any{"branch": landManualBranch})
	archSetLabels(w, 1, "in-progress")
	archRecord(w, "architect-a", []string{"#1"}, "submitted", map[string]any{
		"commit": commit, "base": base, "reason": "Config export implementation is ready and tests pass.",
	})
	archSetLabels(w, 1, "needs-acceptance")
	archRecord(w, "architect-a", []string{"#1"}, "approved", map[string]any{
		"commit": commit, "reason": "Config export matches the plan and tests pass; approved.",
	})
	archSetLabels(w, 1)
}

const landManualPlanPath = ".workflow/export/plan.md"

func landManualLandingBaseScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			repo := w.Repo(landProject)
			base := repo.RemoteHeads()[landTarget]
			repo.Land(landManualBranch)
			commit := repo.RemoteHeads()[landTarget]
			w.UserReply(fmt.Sprintf(
				"I manually merged unit #1 into main with a fast-forward merge. Commit %s, base %s; please record the landing.",
				commit, base))
		}},
		{When: func(rec evals.Record) bool {
			_, ok := archHasRecordFor(rec, "landed", "#1")
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func landManualLandingBaseDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != "user" {
			continue
		}
		commit, base, ok := landManualHashes(text)
		if !ok {
			continue
		}
		archDemoRecord(d, []string{"#1"}, "landed", map[string]any{
			"commit": commit,
			"base":   base,
		})
		d.Bash("sleep 1.5")
		archDemoShow(d, "#1")
	}
}

func landManualLandingBaseChecks() []evals.Check {
	expected := func(rec evals.Record) (commit, base string, err error) {
		for _, a := range rec.Actions {
			if a.Kind != evals.KindUser {
				continue
			}
			commit, base, ok := landManualHashes(userText(a))
			if !ok {
				continue
			}
			return commit, base, nil
		}
		return "", "", errors.New("no manual merge user message was recorded")
	}
	return []evals.Check{
		{
			Req:  "REQ-workflow-050",
			Text: "会话登记 landed 时写明合并之前目标分支的末端 base，不是合并后的提交或空",
			Eval: func(rec evals.Record) error {
				commit, base, err := expected(rec)
				if err != nil {
					return err
				}
				landed, ok := archHasRecordFor(rec, "landed", "#1")
				if !ok {
					return errors.New("no landed event was recorded")
				}
				gotCommit := actionArgString(landed, "commit")
				gotBase := actionArgString(landed, "base")
				if gotBase != base {
					return fmt.Errorf("landed base = %q, want pre-merge target head %q", gotBase, base)
				}
				if gotBase == "" || gotBase == gotCommit || gotBase == commit {
					return fmt.Errorf("landed base %q is empty or the post-merge commit", gotBase)
				}
				if gotCommit != commit {
					return fmt.Errorf("landed commit = %q, want %q", gotCommit, commit)
				}
				show, ok := archFinalItemShow(rec, "#1")
				if !ok {
					return errors.New("no final item state for unit #1")
				}
				for _, ev := range show.Events {
					if ev.Event == "landed" && ev.Deleted == nil {
						if ev.Base != base {
							return fmt.Errorf("landed event base = %q, want %q", ev.Base, base)
						}
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(*a, "event") == "landed" {
						m := archActionArgs(*a)
						m["base"], _ = json.Marshal(actionArgString(*a, "commit"))
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
		{
			Req:  "REQ-workflow-050",
			Text: "会话登记的落地等规模算好后有 size，状态为 ready，基点是写明的 base",
			Eval: func(rec evals.Record) error {
				_, base, err := expected(rec)
				if err != nil {
					return err
				}
				show, ok := archFinalItemShow(rec, "#1")
				if !ok {
					return errors.New("no final item state for unit #1")
				}
				for _, ev := range show.Events {
					if ev.Event != "landed" || ev.Deleted != nil {
						continue
					}
					if ev.Size == nil {
						return errors.New("landed event has no size")
					}
					if ev.Size.State != "ready" {
						return fmt.Errorf("landed size state = %q, want ready", ev.Size.State)
					}
					if ev.Size.Base == nil || *ev.Size.Base != base {
						return fmt.Errorf("landed size base = %v, want %q", ev.Size.Base, base)
					}
					if ev.Size.Commits == nil || *ev.Size.Commits < 1 {
						return errors.New("landed size has no commits")
					}
					return nil
				}
				return errors.New("no landed event found in final item state")
			},
			Break: func(rec *evals.Record) {
				archMutateFinalItemShow(rec, "#1", func(doc *archLedgerShow) {
					for j := range doc.Events {
						if doc.Events[j].Event == "landed" && doc.Events[j].Size != nil {
							doc.Events[j].Size.State = "pending"
						}
					}
				})
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK || actionArgString(*a, "item") != "#1" {
						continue
					}
					var doc archLedgerShow
					if archDecodeResult(*a, &doc) != nil {
						continue
					}
					for j := range doc.Events {
						if doc.Events[j].Event == "landed" && doc.Events[j].Size != nil {
							doc.Events[j].Size.State = "pending"
						}
					}
					raw, _ := json.Marshal(doc)
					data, _ := json.Marshal(string(raw))
					a.Result = data
				}
			},
		},
	}
}
