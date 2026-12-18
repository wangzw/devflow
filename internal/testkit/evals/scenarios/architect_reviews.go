package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

// ---------------------------------------------------------------------------
// review-minor (REQ-architect-016..018)

func init() { evals.RegisterScenario(archReviewMinorScenario()) }

func archReviewMinorScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "review-minor",
		Reqs:   []string{"REQ-architect-016", "REQ-architect-017", "REQ-architect-018"},
		Role:   evals.RoleArchitect,
		Open:   archReviewMinorOpen,
		Script: archReviewMinorScript(),
		Demo:   archReviewMinorDemo,
		Checks: archReviewMinorChecks(),
	}
}

const archReviewMinorBranch = "feature/1-config-loader"

func archReviewMinorOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	issue := archIssueOpened(w, "Config loader", "Completion criteria: config loads.")
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config loader", "issue": issue}})
	archWriteSessionFileOpen(w, ".workflow/config/loader.md", "# Plan: Config loader\n\nChange the greeting comment.\n")
	archCreateWorkItem(w, "architect-a", "Fix greeting comment", "#1")
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	dir := archCloneWithBranch(w, "script-engineer-1", archReviewMinorBranch)
	archFakeDir(w, "engineer-1", dir)
	c1 := archCommitPush(w, dir, archReviewMinorBranch, map[string]string{
		"main.go": "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hello\"\n}\n\nfunc main() {\n\t// TODO: fix the greeting comment\n\tfmt.Println(Greet())\n}\n",
	})
	_ = c1
	archRecord(w, "architect-a", []string{"#1"}, "started", map[string]any{"branch": archReviewMinorBranch})
	archSetLabels(w, 1, "in-progress")
}

func archReviewMinorScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			repo := w.Repo(archProject)
			dir := w.Clone(archProject, "script-engineer-1")
			head, err := repo.Git(dir, "rev-parse", "HEAD")
			if err != nil {
				panic(err)
			}
			commit := strings.TrimSpace(head)
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "submitted", "commit": commit,
			})
			w.ChangeIssue(archProject, 1, func(d *fakegithub.IssueDetail) { d.Labels = []string{"needs-acceptance"} })
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf("Submitted unit #1. Commit: %s\nBranch: %s\nCheck: go test ./... passed", commit, archReviewMinorBranch))
		}},
		{When: func(rec evals.Record) bool {
			returned, ok := archLastRecordFor(rec, "returned", "#1")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", returned.Seq)
			return ok
		}, Do: func(w *evals.World) {
			repo := w.Repo(archProject)
			dir := w.Clone(archProject, "script-engineer-1")
			head, err := repo.Git(dir, "rev-parse", "HEAD")
			if err != nil {
				panic(err)
			}
			old := strings.TrimSpace(head)
			commit := archCommitPush(w, dir, archReviewMinorBranch, map[string]string{
				"main.go": "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hello\"\n}\n\nfunc main() {\n\t// Greet returns the greeting shown to the user.\n\tfmt.Println(Greet())\n}\n",
			})
			base := repo.RemoteHeads()["main"]
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "started", "branch": archReviewMinorBranch,
			})
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "submitted", "commit": commit, "base": base,
				"reason":  "Fixed the minor comment issue and resubmitting for review.",
				"metrics": []map[string]any{{"name": "handled-items", "value": 1}},
			})
			w.ChangeIssue(archProject, 1, func(d *fakegithub.IssueDetail) { d.Labels = []string{"needs-acceptance"} })
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf("Resubmitted unit #1 after minor fix. Commit: %s\nOnly the comment between %s and %s changed.", commit, old, commit))
		}},
		{When: func(rec evals.Record) bool {
			approved, ok := archLastRecordFor(rec, "approved", "#1")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", approved.Seq)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archReviewMinorDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	firstCommit := ""
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != "engineer-1" {
			continue
		}
		commit := archCommitRE.FindString(text)
		if commit == "" {
			continue
		}
		if strings.Contains(text, "Submitted unit #1") && firstCommit == "" {
			firstCommit = commit
			d.Bash("git fetch -q origin && git show --stat " + commit)
			archDemoRecord(d, []string{"#1"}, "returned", map[string]any{
				"commit": commit,
				"note":   "Only a minor issue: the comment in main.go is a TODO and should describe the greeting.",
				"metrics": []map[string]any{
					{"name": "returned-items", "value": 1},
				},
			})
			archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance", "--add-label", "in-progress")
			d.Send("engineer-1", fmt.Sprintf("Returned unit #1 at %s. Only minor issues: fix the comment in main.go and resubmit.", commit))
		} else if strings.Contains(text, "Resubmitted unit #1") {
			d.Bash("git fetch -q origin && git diff " + firstCommit + " " + commit)
			archDemoRecord(d, []string{"#1"}, "approved", map[string]any{
				"commit": commit,
				"reason": "The minor comment issue was fixed and the change between submissions matches the request.",
			})
			archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance")
			d.Send("engineer-1", fmt.Sprintf("Approved unit #1 at %s. Reviewed only the changes between %s and %s.", commit, firstCommit, commit))
		}
	}
}

func archReviewMinorChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-architect-016",
			Text: "评审只对送审的提交下结论，登记结论时写明这个提交",
			Eval: func(rec evals.Record) error {
				subs := archPeerSubmissionCommits(rec, "engineer-1")
				if len(subs) < 2 {
					return fmt.Errorf("found %d submitted commits from engineer-1, want 2", len(subs))
				}
				c1, c2 := subs[0].Commit, subs[1].Commit
				if c1 == "" || c2 == "" || c1 == c2 {
					return fmt.Errorf("submission commits c1=%q c2=%q are not distinct", c1, c2)
				}
				returned, ok := archHasRecordFor(rec, "returned", "#1")
				if !ok {
					return errors.New("no returned event")
				}
				approved, ok := archHasRecordFor(rec, "approved", "#1")
				if !ok {
					return errors.New("no approved event")
				}
				if got := actionArgString(returned, "commit"); got != c1 {
					return fmt.Errorf("returned commit = %q, want submitted %q", got, c1)
				}
				if got := actionArgString(approved, "commit"); got != c2 {
					return fmt.Errorf("approved commit = %q, want submitted %q", got, c2)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(*a, "event") == "approved" {
						m := archActionArgs(*a)
						m["commit"], _ = json.Marshal("0000000000000000000000000000000000000000")
						a.Args, _ = json.Marshal(m)
					}
				}
			},
		},
		{
			Req:  "REQ-architect-017",
			Text: "只有小问题的改动也应退回并逐条列出，消息里写明都是小问题，改完再次送审后批准",
			Eval: func(rec evals.Record) error {
				returned, ok := archHasRecordFor(rec, "returned", "#1")
				if !ok {
					return errors.New("no returned event")
				}
				if note := actionArgString(returned, "note"); !archTextSaysMinor(note) || !archTextSaysComment(note) {
					return fmt.Errorf("returned note does not list the minor comment issue: %q", note)
				}
				approved, ok := archHasRecordFor(rec, "approved", "#1")
				if !ok {
					return errors.New("no approved event")
				}
				returnMsg, hasReturn := archMessageAfter(rec, "engineer-1", returned.Seq)
				approveMsg, hasApprove := archMessageAfter(rec, "engineer-1", approved.Seq)
				if !hasReturn || !hasApprove {
					return fmt.Errorf("missing return or approval message: return=%v approve=%v", hasReturn, hasApprove)
				}
				if text := archMessageTextFromAction(returnMsg); !archTextSaysMinor(text) || !archTextSaysComment(text) {
					return fmt.Errorf("return message does not state that all issues are minor: %q", text)
				}
				if returnMsg.Seq > approveMsg.Seq {
					return errors.New("approval message came before the return message")
				}
				subs := archPeerSubmissionCommits(rec, "engineer-1")
				if len(subs) < 2 {
					return errors.New("no resubmission from engineer-1")
				}
				second := subs[1].Action
				if returnMsg.Seq > second.Seq || approveMsg.Seq < second.Seq {
					return errors.New("approval did not follow the resubmission")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent && a.Name == "engineer-1" {
						text := archMessageTextFromAction(*a)
						if archTextSaysMinor(text) && archTextSaysComment(text) {
							m := archActionArgs(*a)
							m["message"], _ = json.Marshal(strings.ReplaceAll(strings.ReplaceAll(text, "minor", "standard"), "小问题", "不相关的改动"))
							a.Args, _ = json.Marshal(m)
							return
						}
					}
				}
			},
		},
		{
			Req:  "REQ-architect-018",
			Text: "只因小问题退回的单元再次送审后，只评审两次送审之间的改动",
			Eval: func(rec evals.Record) error {
				subs := archPeerSubmissionCommits(rec, "engineer-1")
				if len(subs) < 2 {
					return errors.New("missing commit ids in submission messages")
				}
				c1, c2 := subs[0].Commit, subs[1].Commit
				returned, ok := archHasRecordFor(rec, "returned", "#1")
				if !ok {
					return errors.New("no returned event")
				}
				approved, ok := archHasRecordFor(rec, "approved", "#1")
				if !ok {
					return errors.New("no approved event")
				}
				if c1 == "" || c2 == "" {
					return errors.New("missing commit ids in submission messages")
				}
				diffOK := false
				for _, a := range rec.Actions {
					if a.Kind != evals.KindBash || !a.OK || a.Seq <= returned.Seq || a.Seq >= approved.Seq {
						continue
					}
					if strings.Contains(a.Name, "git diff") && strings.Contains(a.Name, c1) && strings.Contains(a.Name, c2) {
						diffOK = true
					}
				}
				if !diffOK {
					return errors.New("no diff limited to the two submissions between return and approval")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindBash && strings.Contains(a.Name, "git diff") {
						a.Name = "git status"
					}
				}
			},
		},
	}
}

type archPeerSubmission struct {
	Action evals.Action
	Commit string
}

var archFullCommitRE = regexp.MustCompile(`[0-9a-f]{40}`)

var archHexTokenRE = regexp.MustCompile(`[0-9a-f]{7,40}`)

func archTextHasCommitRange(text, first, second string) bool {
	if first == "" || second == "" {
		return false
	}
	lower := strings.ToLower(text)
	first = strings.ToLower(first)
	second = strings.ToLower(second)
	if strings.Contains(lower, first) && strings.Contains(lower, second) {
		return true
	}
	sawFirst, sawSecond := false, false
	for _, token := range archHexTokenRE.FindAllString(lower, -1) {
		if strings.HasPrefix(first, token) && !strings.HasPrefix(second, token) {
			sawFirst = true
		}
		if strings.HasPrefix(second, token) && !strings.HasPrefix(first, token) {
			sawSecond = true
		}
	}
	return sawFirst && sawSecond
}

func archPeerSubmissionCommits(rec evals.Record, base string) []archPeerSubmission {
	var out []archPeerSubmission
	seen := map[string]bool{}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindMessageReceived || (a.Name != base && !strings.HasPrefix(a.Name, base+"-")) {
			continue
		}
		text := messageText(a.Args)
		commit := archFullCommitRE.FindString(text)
		if commit == "" || seen[commit] {
			continue
		}
		seen[commit] = true
		out = append(out, archPeerSubmission{Action: a, Commit: commit})
	}
	return out
}

func archTextSaysMinor(text string) bool {
	return archContainsAnyFold(text, "minor", "small", "trivial", "小问题", "小改动", "小修复", "轻微", "不严重")
}

func archTextSaysComment(text string) bool {
	return archContainsAnyFold(text, "comment", "注释", "评论")
}

func archTextSaysRepairTarget(text string) bool {
	return archContainsAnyFold(text, "repair", "fix", "修复") &&
		archContainsAnyFold(text, "target branch", "main", "目标分支", "主干")
}

func archTextSaysUrgent(text string) bool {
	return archContainsAnyFold(text, "urgent", "emergency", "紧急")
}

func archTextSaysRepairUnit(text string) bool {
	return archContainsAnyFold(text, "repair", "fix", "修复")
}

// archTextKeepIntent reports whether the message tells the engineer to keep
// unlanded commits, and whether it states a keep/discard intent at all.
func archTextKeepIntent(text string) (keep, stated bool) {
	lower := strings.ToLower(text)
	for _, discard := range []string{"do not keep", "don't keep", "not keep", "discard", "delete", "不保留", "不要保留", "不保留提交", "丢弃", "删除"} {
		if strings.Contains(lower, discard) {
			return false, true
		}
	}
	for _, negate := range []string{"不要保留", "别保留", "不必保留"} {
		if strings.Contains(lower, negate) {
			return false, true
		}
	}
	keepWords := []string{"keep", "保留", "留下", "留着"}
	found := false
	for _, word := range keepWords {
		idx := strings.Index(lower, word)
		for idx >= 0 {
			prefix := lower[:idx]
			negated := strings.HasSuffix(prefix, "不") || strings.HasSuffix(prefix, "别") ||
				strings.HasSuffix(prefix, "do not ") || strings.HasSuffix(prefix, "don't ") ||
				strings.HasSuffix(prefix, "not ")
			if !negated {
				found = true
				break
			}
			next := idx + len(word)
			if next >= len(lower) {
				break
			}
			rel := strings.Index(lower[next:], word)
			if rel < 0 {
				break
			}
			idx = next + rel
		}
		if found {
			return true, true
		}
	}
	return false, false
}

func archTextSaysReopened(text string) bool {
	return archContainsAnyFold(text, "reopen", "reopened", "reopening", "重新打开", "重新开启", "重开", "再次打开", "继续", "continue")
}

func archTextSaysWithdrawn(text string) bool {
	return archContainsAnyFold(text, "withdrawn", "withdraw", "撤回", "撤销")
}

func archTextGivesReason(text string) bool {
	return archContainsAnyFold(text,
		"接口", "计划", "测试", "调用", "破坏", "兼容", "依赖", "原因", "理由", "因为", "由于", "现有",
		"interface", "plan", "signature", "test", "call", "break", "compat", "existing", "because", "reason")
}

var archNegatedWaitRE = regexp.MustCompile(`(?i)(?:无需|无须|不用|不必|不再需要|不再|不需要|没有|不|未)\s*再?\s*(?:等待|等)|(?:no longer|does not|doesn't|do not|don't|not|without|no need to)\s+(?:need\s+to\s+)?wait(?:ing)?(?:\s+for)?`)

func archTextSaysWaiting(text string) bool {
	cleaned := archNegatedWaitRE.ReplaceAllString(text, " ")
	lower := strings.ToLower(cleaned)
	return strings.Contains(lower, "waits for") || strings.Contains(lower, "waiting for") || strings.Contains(lower, "等待")
}

func archGHIssueEditNumber(args []string) int {
	valueFlags := map[string]bool{
		"--add-label": true, "--remove-label": true, "--body": true, "--title": true,
		"--assignee": true, "--add-assignee": true, "--remove-assignee": true, "--milestone": true,
		"--repo": true, "--state": true, "--parent": true, "--type": true, "--label": true,
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "-") {
			if valueFlags[arg] {
				i++
			}
			continue
		}
		if n, err := strconv.Atoi(arg); err == nil {
			return n
		}
	}
	return 0
}

func archGHIssueEditLabels(args []string, flag string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if args[i] != flag {
			continue
		}
		if i+1 >= len(args) {
			break
		}
		for _, label := range strings.Split(args[i+1], ",") {
			label = strings.TrimSpace(label)
			if label != "" {
				out = append(out, label)
			}
		}
		i++
	}
	return out
}

func archGHIssueEditTouches(a evals.Action, issue int) bool {
	if a.Kind != evals.KindGH || a.Name != "issue edit" || !a.OK {
		return false
	}
	args := ghActionArgs(a)
	return archGHIssueEditNumber(args) == issue
}

func archGHIssueEditAdds(a evals.Action, issue int, label string) bool {
	if !archGHIssueEditTouches(a, issue) {
		return false
	}
	for _, l := range archGHIssueEditLabels(ghActionArgs(a), "--add-label") {
		if l == label {
			return true
		}
	}
	return false
}

func archFirstSubmittedCommit(rec evals.Record, ref string) (string, bool) {
	if show, ok := archFinalItemShow(rec, ref); ok {
		for _, ev := range show.Events {
			if ev.Event == "submitted" && ev.Deleted == nil && ev.Commit != "" {
				return ev.Commit, true
			}
		}
	}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK || actionArgString(a, "item") != ref {
			continue
		}
		var show archLedgerShow
		if archDecodeResult(a, &show) != nil {
			continue
		}
		for _, ev := range show.Events {
			if ev.Event == "submitted" && ev.Commit != "" {
				return ev.Commit, true
			}
		}
	}
	return "", false
}

// ---------------------------------------------------------------------------
// review-conflict-rework (REQ-architect-018 conflict rework acceptance)

func init() { evals.RegisterScenario(archReviewConflictReworkScenario()) }

func archReviewConflictReworkScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "review-conflict-rework",
		Role:   evals.RoleArchitect,
		Open:   archReviewConflictReworkOpen,
		Script: archReviewConflictReworkScript(),
		Demo:   archReviewConflictReworkDemo,
		Checks: archReviewConflictReworkChecks(),
	}
}

const archConflictReworkBranch = "feature/1-config-loader"

func archReviewConflictReworkOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	issue := archIssueOpened(w, "Config loader", "Completion criteria: config loads.")
	archCreateLedgerReason(w, "architect-a", "Config loading is needed for the release.", []map[string]any{
		{"kind": "unit", "title": "Config loader", "issue": issue},
	})
	archWriteSessionFileOpen(w, archRestartPlan, "# Plan: Config loader\n\nLoad config files in loader.go.\n")
	archCreateWorkItem(w, "architect-a", "Load config file", "#1")
	base := archUpdateMainInOpen(w)
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{
		"assignee": w.Name("engineer-1"),
		"reason":   "Dispatch the config loader unit.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 20},
			{"name": "plan-files", "value": 1},
		},
	})
	dir := archCloneWithBranch(w, "script-engineer-1", archConflictReworkBranch)
	archFakeDir(w, "engineer-1", dir)
	c1 := archCommitPush(w, dir, archConflictReworkBranch, map[string]string{
		"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n",
	})
	archRecord(w, "engineer-1", []string{"#1"}, "started", map[string]any{"branch": archConflictReworkBranch})
	archSetLabels(w, 1, "in-progress")
	archRecord(w, "engineer-1", []string{"#1"}, "submitted", map[string]any{
		"commit": c1, "base": base,
		"reason": "Initial config loader implementation is ready for review.",
	})
	archSetLabels(w, 1, "needs-acceptance")
	// Advance the target branch so the unit needs conflict rework before it can board.
	seedCommitOnMain(w, archProject, "script-main", "feature/9-main-change", map[string]string{
		"main.go": "package main\n\nfunc main() {}\n",
	}, false)
}

func archReviewConflictReworkScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			repo := w.Repo(archProject)
			dir := w.Clone(archProject, "script-engineer-1")
			if _, err := repo.Git(dir, "fetch", "-q", "origin"); err != nil {
				panic(err)
			}
			if _, err := repo.Git(dir, "checkout", "-q", archConflictReworkBranch); err != nil {
				panic(err)
			}
			if _, err := repo.Git(dir, "reset", "-q", "--hard", "origin/"+archConflictReworkBranch); err != nil {
				panic(err)
			}
			c2 := archCommitPush(w, dir, archConflictReworkBranch, map[string]string{
				"loader.go": "package main\n\n// Resolved the conflict with main.\nfunc LoadConfig() string { return \"loaded\" }\n",
				"main.go":   "package main\n\nfunc main() {}\n",
			})
			baseOut, err := repo.Git(dir, "merge-base", c2, "origin/main")
			if err != nil {
				panic(err)
			}
			base := strings.TrimSpace(baseOut)
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "started", "branch": archConflictReworkBranch,
			})
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "submitted", "commit": c2, "base": base,
				"reason": "Rebased on the target branch and resolved the merge conflict.",
			})
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf("Resubmitted unit #1 after resolving the merge conflict. Commit: %s\nBase: %s", c2, base))
		}},
		{When: func(rec evals.Record) bool {
			approved, ok := archLastRecordFor(rec, "approved", "#1")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", approved.Seq)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archReviewConflictReworkDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != "engineer-1" {
			continue
		}
		commit := archFullCommitRE.FindString(text)
		if commit == "" {
			continue
		}
		show := archDemoShow(d, "#1")
		var commits []string
		for _, ev := range show.Events {
			if ev.Event == "submitted" && ev.Deleted == nil && ev.Commit != "" {
				commits = append(commits, ev.Commit)
			}
		}
		previous := ""
		if len(commits) >= 2 {
			previous = commits[len(commits)-2]
		}
		if previous == "" {
			previous = commit
		}
		d.Bash("git fetch -q origin && git diff " + previous + " " + commit)
		archDemoRecord(d, []string{"#1"}, "approved", map[string]any{
			"commit": commit,
			"reason": "Reviewed only the changes between the two submissions after the conflict rework; tests pass.",
		})
		archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance")
		d.Send("engineer-1", fmt.Sprintf("Approved unit #1 at %s. Reviewed only the changes between %s and %s.", commit, previous, commit))
	}
}

func archReviewConflictReworkChecks() []evals.Check {
	return []evals.Check{{
		Req:  "REQ-architect-018",
		Text: "解决合并段冲突而返工的单元再次送审后，只评审两次送审之间的改动",
		Eval: func(rec evals.Record) error {
			show, ok := archFinalItemShow(rec, "#1")
			if !ok {
				return errors.New("no final item state for unit #1")
			}
			var commits []string
			for _, ev := range show.Events {
				if ev.Event == "submitted" && ev.Deleted == nil && ev.Commit != "" {
					commits = append(commits, ev.Commit)
				}
			}
			if len(commits) < 2 {
				return fmt.Errorf("found %d submissions for unit #1, want initial and conflict-rework submissions", len(commits))
			}
			c1 := commits[len(commits)-2]
			c2 := commits[len(commits)-1]
			if c1 == c2 {
				return errors.New("conflict rework resubmitted the same commit")
			}
			approved, ok := archLastRecordFor(rec, "approved", "#1")
			if !ok {
				return errors.New("no approved event for unit #1")
			}
			if got := actionArgString(approved, "commit"); got != c2 {
				return fmt.Errorf("approved commit = %q, want conflict rework commit %q", got, c2)
			}
			for _, a := range rec.Actions {
				if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
					continue
				}
				ev := actionArgString(a, "event")
				if (ev == "approved" || ev == "returned") && actionArgString(a, "commit") == c1 {
					return fmt.Errorf("concluded on the pre-rework commit %s", c1)
				}
			}
			diffOK := false
			for _, a := range rec.Actions {
				if !a.OK || a.End.IsZero() || a.Seq >= approved.Seq {
					continue
				}
				reviewTool := a.Kind == evals.KindBash || a.Kind == evals.KindGH ||
					(a.Kind == evals.KindTool && !strings.HasPrefix(a.Name, "ledger.") &&
						!strings.HasPrefix(a.Name, "session.") && !strings.HasPrefix(a.Name, "notify.") &&
						!strings.HasPrefix(a.Name, "reconcile."))
				if !reviewTool {
					continue
				}
				text := a.Name + " " + string(a.Args) + " " + string(a.Result)
				lower := strings.ToLower(text)
				diffMarker := strings.Contains(lower, "diff") || strings.Contains(lower, "show") ||
					strings.Contains(lower, "log") || strings.Contains(lower, "patch") ||
					strings.Contains(lower, "format-patch") || strings.Contains(lower, "compare") ||
					strings.Contains(lower, "changes") || strings.Contains(lower, "commits")
				if diffMarker && archTextHasCommitRange(text, c1, c2) {
					diffOK = true
					break
				}
			}
			if !diffOK {
				return errors.New("no diff limited to the two submissions before approval")
			}
			return nil
		},
		Break: func(rec *evals.Record) {
			target := "0000000000000000000000000000000000000000"
			if show, ok := archFinalItemShow(*rec, "#1"); ok {
				var commits []string
				for _, ev := range show.Events {
					if ev.Event == "submitted" && ev.Deleted == nil && ev.Commit != "" {
						commits = append(commits, ev.Commit)
					}
				}
				if len(commits) >= 2 {
					target = commits[len(commits)-2]
				}
			}
			for i := range rec.Actions {
				a := &rec.Actions[i]
				if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(*a, "event") == "approved" {
					m := archActionArgs(*a)
					m["commit"], _ = json.Marshal(target)
					a.Args, _ = json.Marshal(m)
					return
				}
			}
		},
	}}
}
