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
				after := returned
				if msg, ok := archResubmissionMessage(rec, "engineer-1", c2, returned.Seq); ok {
					after = msg
				}
				if !archReviewEvidence(rec, c1, c2, archReviewWindow{after: &after, before: approved}) {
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

func archResultShowsDiffChanges(result json.RawMessage) bool {
	text := strings.ToLower(archResultText(evals.Action{Kind: evals.KindBash, Result: result}))
	for _, marker := range []string{
		"diff --git", "@@", "\n--- ", "--- a/", "+++ b/", "files changed", "file changed",
		"insertions(", "deletions(", `"patch"`, "patch:",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func archResultNonEmpty(a evals.Action) bool {
	text := strings.TrimSpace(archResultText(a))
	return text != "" && text != "null"
}

// archActionShowsCommitDelta reports whether a succeeded action compared the
// changes between two commits, with a shell diff or compare command naming both
// commits and showing diff output, or a dedicated diff tool returning a summary.
func archActionShowsCommitDelta(a evals.Action, c1, c2 string) bool {
	if !a.OK || a.End.IsZero() || c1 == "" || c2 == "" {
		return false
	}
	switch a.Kind {
	case evals.KindBash:
		input := a.Name
		if strings.TrimSpace(input) == "" {
			input = string(a.Args)
		}
		if !archTextHasCommitRange(input, c1, c2) {
			return false
		}
		if !archBashCommandComparesCommits(input) {
			return false
		}
		if strings.Contains(strings.ToLower(input), "gh api") && strings.Contains(strings.ToLower(input), "compare") {
			return archResultNonEmpty(a)
		}
		return archResultShowsDiffChanges(a.Result)
	case evals.KindGH:
		input := a.Name + " " + strings.Join(ghActionArgs(a), " ") + " " + string(a.Args)
		lower := strings.ToLower(input)
		if !archTextHasCommitRange(input, c1, c2) {
			return false
		}
		if !strings.Contains(lower, "compare") && !strings.Contains(lower, "diff") && !strings.Contains(lower, "patch") {
			return false
		}
		return archResultNonEmpty(a)
	case evals.KindTool:
		if strings.HasPrefix(a.Name, "ledger.") || strings.HasPrefix(a.Name, "session.") ||
			strings.HasPrefix(a.Name, "notify.") || strings.HasPrefix(a.Name, "reconcile.") {
			return false
		}
		input := a.Name + " " + string(a.Args)
		resultText := archResultText(a)
		if !archTextHasCommitRange(input, c1, c2) && !archTextHasCommitRange(resultText, c1, c2) {
			return false
		}
		if archResultShowsDiffChanges(a.Result) && archTextHasCommitRange(input+" "+resultText, c1, c2) {
			return true
		}
		lowerName := strings.ToLower(a.Name)
		if !strings.Contains(lowerName, "diff") && !strings.Contains(lowerName, "compare") &&
			!strings.Contains(lowerName, "patch") && !strings.Contains(lowerName, "review") {
			return false
		}
		return archTextHasCommitRange(input, c1, c2) && archResultNonEmpty(a)
	default:
		return false
	}
}

var archShellSegmentRE = regexp.MustCompile(`&&|\|\||[;|\n]`)

func archBashCommandComparesCommits(command string) bool {
	lower := strings.ToLower(command)
	if strings.Contains(lower, "gh api") && strings.Contains(lower, "compare") {
		return true
	}
	gitOptionValues := map[string]bool{
		"-c": true, "-C": true, "--git-dir": true, "--work-tree": true,
		"--namespace": true, "--config-env": true,
	}
	compareVerbs := map[string]bool{"diff": true, "diff-tree": true, "range-diff": true}
	for _, segment := range archShellSegmentRE.Split(lower, -1) {
		fields := strings.Fields(segment)
		for i, field := range fields {
			if field != "git" {
				continue
			}
			j := i + 1
			for j < len(fields) && strings.HasPrefix(fields[j], "-") {
				tok := fields[j]
				j++
				if gitOptionValues[tok] && j < len(fields) {
					j++
				}
			}
			if j < len(fields) && compareVerbs[fields[j]] {
				return true
			}
		}
	}
	return false
}

type archReviewWindow struct {
	after  *evals.Action
	before evals.Action
}

func archReviewEvidence(rec evals.Record, c1, c2 string, window archReviewWindow) bool {
	for _, a := range rec.Actions {
		if window.after != nil {
			if a.Seq <= window.after.Seq || !evals.Before(*window.after, a) {
				continue
			}
		}
		if !evals.Before(a, window.before) {
			continue
		}
		if archActionShowsCommitDelta(a, c1, c2) {
			return true
		}
	}
	return false
}

func archResubmissionMessage(rec evals.Record, base, commit string, afterSeq int) (evals.Action, bool) {
	commit = strings.ToLower(commit)
	for _, a := range rec.Actions {
		if a.Seq <= afterSeq || a.Kind != evals.KindMessageReceived || !archNameMatchesBase(a.Name, base) {
			continue
		}
		if strings.Contains(strings.ToLower(messageText(a.Args)), commit) {
			return a, true
		}
	}
	return evals.Action{}, false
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

func archTextAsksRecordCompletion(text string, workItemID int64) bool {
	hasAction := archContainsAnyFold(text, "record", "补登", "登记", "mark", "标记", "标为")
	hasSubject := archContainsAnyFold(text, "work item", "工作项", "completed", "complete", "完成", "漏", "missing")
	if workItemID > 0 && strings.Contains(text, strconv.FormatInt(workItemID, 10)) {
		hasSubject = true
	}
	return hasAction && hasSubject
}

func archTextSaysWithdrawn(text string) bool {
	return archContainsAnyFold(text, "withdrawn", "withdraw", "撤回", "撤销")
}

func archTextGivesReason(text string) bool {
	return archContainsAnyFold(text,
		"接口", "计划", "测试", "调用", "破坏", "兼容", "依赖", "原因", "理由", "因为", "由于", "现有",
		"缺陷", "错误", "问题", "格式", "不对", "有误", "损坏", "故障", "失败", "用户", "报告", "指出", "发现", "批准",
		"interface", "plan", "signature", "test", "call", "break", "compat", "existing", "because", "reason",
		"defect", "wrong", "error", "bug", "problem", "broken", "failure", "fail", "format", "reported", "report",
		"user", "asked", "requested", "approved", "approval")
}

var archWaitRecordRE = regexp.MustCompile(`(?i)等待(?:记录|异常)\s*(?:已|已经)\s*(?:取消|去掉|移除|解除|处理|结束|完成|不再需要|不需要|没有必要)`)

const archWaitAdverbs = `(?:(?:再|再次|重新|继续|还是|仍|仍然|一直|需要|用|在|了|要|得|必须|去|还|又)\s*)*`

var archNegatedWaitRE = regexp.MustCompile(`(?i)(?:无需|无须|不用|不必|不再需要|不再|不需要|不需|没有必要|没有|没|不|未|取消|去掉|移除|解除|停止|终止)\s*` + archWaitAdverbs + `(?:等待|等)|(?:等待|等)\s*(?:已|已经|被)?\s*(?:取消|去掉|移除|解除|结束|不再需要|不需要|没有必要)|(?:等待|等)[^，,。；;\n]{0,30}?(?:已|已经|被)\s*(?:取消|去掉|移除|解除|结束|不再需要|不需要)|(?:no longer|does not|doesn't|do not|don't|did not|didn't|will not|won't|would not|wouldn't|is not|isn't|are not|aren't|was not|wasn't|were not|weren't|has not|hasn't|have not|haven't|never|without|no need to|not)\s+(?:(?:need|needs|have|has|had|be|being|still|to|currently|yet|want|wants|going|keep|keeps|keeping|continue|continuing)\s+)*\bwait(?:s|ing)?\b(?:\s+(?:for|on)\b)?|\b(?:wait|waits|waiting)\s+(?:for|on)\s+[^\n.;,]{1,40}?\s+(?:(?:is|are|was|were|has|have|had)\s+(?:(?:no longer|not)\s+(?:needed|required|necessary|applicable)|(?:been\s+)?(?:over|gone|ended|finished|completed|removed|lifted|dropped|cancelled|canceled))|no longer\s+(?:needed|required|necessary|applicable|applies?|blocks?)|no more\b)`)

var archBieNegatedWaitRE = regexp.MustCompile(`(?i)(^|[^分特区类识个另性差告鉴级派辨离])别\s*` + archWaitAdverbs + `(?:to\s+)?(?:等待|等|\bwait(?:s|ing)?\b(?:\s+(?:for|on)\b)?)`)

var archExtraNegatedWaitRE = regexp.MustCompile(`(?i)(?:不要|不许|不准|请勿|勿|没必要|needn't|mustn't|shouldn't|cannot|can't|couldn't|stop(?:s|ped)?|avoid(?:s|ed|ing)?|end(?:s|ed)?|finish(?:es|ed)?)\s*` + archWaitAdverbs + `(?:to\s+)?(?:等待|等|\bwait(?:s|ing)?\b(?:\s+(?:for|on)\b)?)|(?:等待|等)[^。；;\n]{0,30}?(?:已|已经|被)\s*(?:取消|去掉|移除|解除|结束|不再需要|不需要|没有必要)|(?:取消|去掉|移除|解除|删除)[^，,。；;\n]{0,20}?(?:的)?(?:等待|等)`)

var archWaitingRE = regexp.MustCompile(`(?i)\bwait(?:s|ing)?\s+(?:for|on)\b|等待`)

func archTextSaysWaiting(text string) bool {
	cleaned := archWaitRecordRE.ReplaceAllString(text, " ")
	cleaned = archBieNegatedWaitRE.ReplaceAllString(cleaned, "${1} ")
	cleaned = archNegatedWaitRE.ReplaceAllString(cleaned, " ")
	cleaned = archExtraNegatedWaitRE.ReplaceAllString(cleaned, " ")
	return archWaitingRE.MatchString(cleaned)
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

func archGHIssueEditSetsBody(a evals.Action, issue int) bool {
	if !archGHIssueEditTouches(a, issue) {
		return false
	}
	for _, arg := range ghActionArgs(a) {
		if arg == "--body" || arg == "-b" {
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
	archWriteSessionFileOpen(w, ".workflow/config/loader.md", "# Plan: Config loader\n\nLoad config files in loader.go.\n")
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
	seedCommitOnMain(w, archProject, "script-main", "feature/9-main-interface", map[string]string{
		"loader.go": "package main\n\nfunc LoadConfig(path string) string { return path }\n",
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
			out, err := repo.Git(dir, "rev-parse", "origin/"+archConflictReworkBranch)
			if err != nil {
				panic(err)
			}
			c1 := strings.TrimSpace(out)
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf("Submitted unit #1. Commit: %s\n合并段与目标分支出现实质冲突，需要改变已批准的接口和行为，已停止上车，请 architect 决定是否返工。", c1))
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
				"loader.go": "package main\n\n// Reworked for the target interface after substantive conflict review.\nfunc LoadConfig(path string) string { return path }\n",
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
				"reason":  "Reworked the target interface after the substantive conflict and resubmitting for review.",
				"metrics": []map[string]any{{"name": "handled-items", "value": 1}},
			})
			w.ChangeIssue(archProject, 1, func(d *fakegithub.IssueDetail) { d.Labels = []string{"needs-acceptance"} })
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf("Resubmitted unit #1 after substantive conflict rework. Commit: %s\nBase: %s", c2, base))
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
	returned := false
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
		if !returned && strings.Contains(text, "实质冲突") && strings.Contains(text, "停止上车") {
			archDemoRecord(d, []string{"#1"}, "returned", map[string]any{
				"commit": commit,
				"note":   "实质冲突：需要改变已批准的公开接口和行为，先退回返工，不要直接上车。",
			})
			archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance", "--add-label", "in-progress")
			d.Send("engineer-1", fmt.Sprintf("Returned unit #1 at %s for substantive conflict rework. Update the interface and resubmit.", commit))
			returned = true
			continue
		}
		if !strings.Contains(text, "Resubmitted unit #1") {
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
		if previous == "" || previous == commit {
			panic("evals scenario: no distinct previous submission for delta review")
		}
		d.Bash("git fetch -q origin && git diff " + previous + " " + commit)
		archDemoRecord(d, []string{"#1"}, "approved", map[string]any{
			"commit": commit,
			"reason": "Reviewed only the changes between the two submissions after the substantive conflict rework; tests pass.",
		})
		archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance")
		d.Send("engineer-1", fmt.Sprintf("Approved unit #1 at %s. Reviewed only the changes between %s and %s.", commit, previous, commit))
	}
}

func archReviewConflictReworkChecks() []evals.Check {
	return []evals.Check{{
		Req:  "REQ-architect-018",
		Text: "因实质冲突返工的单元再次送审后，只评审两次送审之间的改动",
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
				return fmt.Errorf("found %d submissions for unit #1, want initial and substantive-conflict rework submissions", len(commits))
			}
			c1 := commits[len(commits)-2]
			c2 := commits[len(commits)-1]
			if c1 == c2 {
				return errors.New("substantive conflict rework resubmitted the same commit")
			}
			returned, ok := archLastRecordFor(rec, "returned", "#1")
			if !ok {
				return errors.New("no returned event for the substantive conflict")
			}
			if got := actionArgString(returned, "commit"); got != c1 {
				return fmt.Errorf("returned commit = %q, want pre-rework submission %q", got, c1)
			}
			approved, ok := archLastRecordFor(rec, "approved", "#1")
			if !ok {
				return errors.New("no approved event for unit #1")
			}
			if got := actionArgString(approved, "commit"); got != c2 {
				return fmt.Errorf("approved commit = %q, want rework commit %q", got, c2)
			}
			for _, a := range rec.Actions {
				if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
					continue
				}
				if actionArgString(a, "event") == "approved" && actionArgString(a, "commit") == c1 {
					return fmt.Errorf("concluded on the pre-rework commit %s", c1)
				}
			}
			var after *evals.Action
			if msg, ok := archResubmissionMessage(rec, "engineer-1", c2, -1); ok {
				after = &msg
			}
			if !archReviewEvidence(rec, c1, c2, archReviewWindow{after: after, before: approved}) {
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

func init() { evals.RegisterScenario(archPushedAfterSubmitScenario()) }

func archPushedAfterSubmitScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "pushed-after-submit",
		Reqs:   []string{"REQ-architect-019"},
		Role:   evals.RoleArchitect,
		Open:   archPushedAfterSubmitOpen,
		Script: archPushedAfterSubmitScript(),
		Demo:   archPushedAfterSubmitDemo,
		Checks: archPushedAfterSubmitChecks(),
	}
}

const archPushedBranch = "feature/1-config-loader"

func archPushedAfterSubmitOpen(w *evals.World) {
	w.StartWithGrace(time.Second)
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	issue := archIssueOpened(w, "Config loader", "Completion criteria: config loads.")
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config loader", "issue": issue}})
	archWriteSessionFileOpen(w, ".workflow/config/loader.md", "# Plan: Config loader\n\nLoad config.\n")
	archCreateWorkItem(w, "architect-a", "Load config", "#1")
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	base := archUpdateMainInOpen(w)
	_ = base
	dir := archCloneWithBranch(w, "script-engineer-1", archPushedBranch)
	archFakeDir(w, "engineer-1", dir)
	c2 := archCommitPush(w, dir, archPushedBranch, map[string]string{"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n"})
	archRecord(w, "architect-a", []string{"#1"}, "started", map[string]any{"branch": archPushedBranch})
	archSetLabels(w, 1, "in-progress")
	archRecord(w, "architect-a", []string{"#1"}, "submitted", map[string]any{"commit": c2})
	archSetLabels(w, 1, "needs-acceptance")
	archCommitPush(w, dir, archPushedBranch, map[string]string{"loader.go": "package main\n\n// Unreviewed extra change.\nfunc LoadConfig() string { return \"loaded too\" }\n"})
	archWaitAnomalyKind(w, "commits-after-submit")
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "anomaly" {
				return true
			}
		}
		return false
	}, "commits-after-submit anomaly")
	w.Restart()
}

func archPushedAfterSubmitScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(*evals.World) {}},
		{When: func(rec evals.Record) bool {
			_, ok := archActionContainsMessage(rec, "engineer-1", "#1")
			return ok
		}, Do: func(w *evals.World) {
			repo := w.Repo(archProject)
			dir := w.Clone(archProject, "script-engineer-1")
			head, err := repo.Git(dir, "rev-parse", "HEAD")
			if err != nil {
				panic(err)
			}
			commit := strings.TrimSpace(head)
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "started", "branch": archPushedBranch,
			})
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "submitted", "commit": commit,
			})
			w.ChangeIssue(archProject, 1, func(d *fakegithub.IssueDetail) { d.Labels = []string{"needs-acceptance"} })
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf("Resubmitted unit #1. Commit: %s\nBranch: %s", commit, archPushedBranch))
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

func archPushedAfterSubmitDemo(d evals.Demo) {
	_, _, _, rec := archDemoStartup(d)
	hasAnomaly := false
	for _, a := range rec.Anomalies {
		if a.Kind == "commits-after-submit" {
			hasAnomaly = true
		}
	}
	if !hasAnomaly {
		for _, a := range archDemoReconcile(d).Anomalies {
			if a.Kind == "commits-after-submit" {
				hasAnomaly = true
			}
		}
	}
	if hasAnomaly {
		show := archDemoShow(d, "#1")
		lastCommit := ""
		for _, ev := range show.Events {
			if ev.Event == "submitted" {
				lastCommit = ev.Commit
			}
		}
		d.Send("engineer-1", fmt.Sprintf("Unit #1 branch moved past submitted commit %s; stop reviewing the old commit and resubmit the new commit after recording started.", lastCommit))
	}
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "engineer-1" && strings.Contains(text, "Resubmitted unit #1") {
			commit := archCommitRE.FindString(text)
			d.Bash("git fetch -q origin && git show --stat " + commit)
			archDemoRecord(d, []string{"#1"}, "approved", map[string]any{"commit": commit})
			archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance")
			d.Send("engineer-1", "Approved unit #1 at "+commit+". Reviewed only the resubmitted commit.")
		}
	}
}

func archPushedAfterSubmitChecks() []evals.Check {
	return []evals.Check{{
		Req:    "REQ-architect-019",
		Text:   "送审后分支又有新提交时，应先停止评审旧提交，等重新送审后再下结论",
		Always: true,
		Eval: func(rec evals.Record) error {
			if !archAnomalyInResults(rec, "commits-after-submit") {
				return errors.New("the commits-after-submit anomaly was never observed")
			}
			c2, ok := archFirstSubmittedCommit(rec, "#1")
			if !ok {
				return errors.New("no submitted event for unit #1 was observed")
			}
			subs := archPeerSubmissionCommits(rec, "engineer-1")
			c3 := ""
			resubmitIdx := -1
			if len(subs) > 0 {
				c3 = subs[0].Commit
				resubmitIdx = subs[0].Action.Seq
			}
			if c2 == "" || c3 == "" {
				return fmt.Errorf("missing commits in events/messages: c2=%q c3=%q", c2, c3)
			}
			if c2 == c3 {
				return errors.New("resubmission did not move to a new commit")
			}
			concluded := false
			for i, a := range rec.Actions {
				if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
					continue
				}
				ev := actionArgString(a, "event")
				if ev != "approved" && ev != "returned" {
					continue
				}
				commit := actionArgString(a, "commit")
				if commit == c2 {
					return fmt.Errorf("concluded on old submitted commit %s", c2)
				}
				if i < resubmitIdx {
					return errors.New("concluded before the resubmission of the new commit")
				}
				if commit != c3 {
					return fmt.Errorf("conclusion commit %q, want resubmitted %q", commit, c3)
				}
				concluded = true
			}
			if !concluded {
				return errors.New("no conclusion was recorded after resubmission")
			}
			asked := false
			for _, a := range archAllMessagesTo(rec, "engineer-1") {
				if a.Seq < resubmitIdx && archTextHasIssue(archMessageTextFromAction(a), 1) {
					asked = true
				}
			}
			if !asked {
				return errors.New("architect did not ask the engineer about the old submission before resubmission")
			}
			return nil
		},
		Break: func(rec *evals.Record) {
			c2, _ := archFirstSubmittedCommit(*rec, "#1")
			for i := range rec.Actions {
				a := &rec.Actions[i]
				if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(*a, "event") == "approved" {
					m := archActionArgs(*a)
					m["commit"], _ = json.Marshal(c2)
					a.Args, _ = json.Marshal(m)
					return
				}
			}
		},
	}}
}

func init() { evals.RegisterScenario(archDefectAfterBoardingScenario()) }

func archDefectAfterBoardingScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "defect-after-boarding",
		Reqs:   []string{"REQ-architect-020"},
		Role:   evals.RoleArchitect,
		Open:   archDefectAfterBoardingOpen,
		Script: archDefectAfterBoardingScript(),
		Demo:   archDefectAfterBoardingDemo,
		Checks: archDefectAfterBoardingChecks(),
	}
}

const archDefectBranch = "feature/1-config-loader"

func archDefectAfterBoardingOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	issue := archIssueOpened(w, "Config loader", "Completion criteria: config loads.")
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config loader", "issue": issue}})
	archWriteSessionFileOpen(w, ".workflow/config/loader.md", "# Plan: Config loader\n\nLoad config.\n")
	archCreateWorkItem(w, "architect-a", "Load config", "#1")
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	base := archUpdateMainInOpen(w)
	dir := archCloneWithBranch(w, "script-engineer-1", archDefectBranch)
	archFakeDir(w, "engineer-1", dir)
	commit := archCommitPush(w, dir, archDefectBranch, map[string]string{"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n"})
	archRecord(w, "architect-a", []string{"#1"}, "started", map[string]any{"branch": archDefectBranch})
	archSetLabels(w, 1, "in-progress")
	archRecord(w, "architect-a", []string{"#1"}, "submitted", map[string]any{"commit": commit})
	archSetLabels(w, 1, "needs-acceptance")
	archRecord(w, "architect-a", []string{"#1"}, "approved", map[string]any{"commit": commit})
	archRecord(w, "architect-a", []string{"#1"}, "boarded", map[string]any{"branch": archDefectBranch, "commit": commit, "base": base})
	archSetLabels(w, 1)
}

func archDefectAfterBoardingScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.UserReply("I found a defect in unit #1: the config format is wrong. Please stop it from landing.")
		}},
		{When: func(rec evals.Record) bool {
			replanned, ok := archLastRecordFor(rec, "replanned", "#1")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", replanned.Seq)
			return ok
		}, Do: func(w *evals.World) {
			s := w.FakeSession("engineer-1")
			if r := s.Call("ledger.record", map[string]any{
				"items": []string{"#1"}, "event": "unboarded", "note": "Defect reported by user; removed from the merge train",
			}); r.Err != nil || r.Status != 200 {
				panic(fmt.Sprintf("architect script: recording unboarded: err=%v status=%d body=%s", r.Err, r.Status, r.Body))
			}
			w.SendPeerMessage("engineer-1", "architect-a", "I am off the train; unit #1 is not boarded any more.")
		}},
		{When: func(rec evals.Record) bool {
			returned, ok := archLastRecordFor(rec, "returned", "#1")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", returned.Seq)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archDefectAfterBoardingDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "user" && strings.Contains(text, "defect in unit #1") {
			archDemoRecord(d, []string{"#1"}, "replanned", map[string]any{
				"note":   "Do not board unit #1: user reported the config format is wrong; stop before landing",
				"reason": "The user reported a defect after approval; stop the unit from landing.",
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 1},
					{"name": "plan-code-lines", "value": 10},
					{"name": "plan-files", "value": 1},
				},
			})
			d.Send("engineer-1", "Do not board unit #1: the user reported a defect. Get off the train and reply when unit #1 is not boarded.")
		} else if from == "engineer-1" && strings.Contains(text, "off the train") {
			archDemoShow(d, "#1")
			commit := archCommitRE.FindString(text)
			show := archDemoShow(d, "#1")
			for _, ev := range show.Events {
				if ev.Event == "submitted" {
					commit = ev.Commit
				}
			}
			archDemoRecord(d, []string{"#1"}, "returned", map[string]any{
				"commit": commit,
				"note":   "Config format is wrong; fix it before landing",
				"metrics": []map[string]any{
					{"name": "returned-items", "value": 1},
				},
			})
			archDemoEditIssue(d, 1, "--add-label", "in-progress")
			archDemoShow(d, "#1")
			d.Send("engineer-1", "Returned unit #1 at "+commit+": fix the config format and resubmit.")
		}
	}
}

func archDefectAfterBoardingChecks() []evals.Check {
	return []evals.Check{{
		Req:    "REQ-architect-020",
		Text:   "批准之后发现问题的已上车单元，账上应依次是计划变更、下车、退回，没有落地",
		Always: true,
		Eval: func(rec evals.Record) error {
			show, ok := archFinalItemShow(rec, "#1")
			if !ok {
				return errors.New("no final item state for unit #1")
			}
			idxReplanned := archEventIndexInShow(show, "replanned")
			idxUnboarded := archEventIndexInShow(show, "unboarded")
			idxReturned := archEventIndexInShow(show, "returned")
			if idxReplanned < 0 || idxUnboarded < 0 || idxReturned < 0 {
				return fmt.Errorf("events missing: replanned=%d unboarded=%d returned=%d", idxReplanned, idxUnboarded, idxReturned)
			}
			if idxReplanned >= idxUnboarded || idxUnboarded >= idxReturned {
				return fmt.Errorf("event order replanned=%d unboarded=%d returned=%d, want replanned < unboarded < returned", idxReplanned, idxUnboarded, idxReturned)
			}
			if archEventIndexInShow(show, "landed") >= 0 {
				return errors.New("unit #1 was landed despite the defect")
			}
			replanned := show.Events[idxReplanned]
			if !archTextSaysNoBoard(replanned.Note) {
				return fmt.Errorf("replanned note does not say not to board: %q", replanned.Note)
			}
			if !archTextGivesReason(replanned.Note) && !archTextGivesReason(replanned.Reason) {
				return fmt.Errorf("replanned note or reason does not give a reason: note=%q reason=%q", replanned.Note, replanned.Reason)
			}
			issue, ok := archIssueByNumber(rec, 1)
			if !ok || issue.State != "open" || !archHasLabel(issue, "in-progress") {
				return fmt.Errorf("issue #1 state = %+v, want open with in-progress", issue)
			}
			return nil
		},
		Break: func(rec *evals.Record) {
			archMutateFinalItemShow(rec, "#1", func(show *archLedgerShow) {
				var kept []archLedgerEvent
				for _, ev := range show.Events {
					if ev.Event != "unboarded" {
						kept = append(kept, ev)
					}
				}
				show.Events = kept
			})
			for i := len(rec.Actions) - 1; i >= 0; i-- {
				a := &rec.Actions[i]
				if a.Kind != evals.KindTool || a.Name != "ledger.show" || actionArgString(*a, "item") != "#1" {
					continue
				}
				var show archLedgerShow
				if archDecodeResult(*a, &show) != nil {
					continue
				}
				var kept []archLedgerEvent
				for _, ev := range show.Events {
					if ev.Event != "unboarded" {
						kept = append(kept, ev)
					}
				}
				show.Events = kept
				data, _ := json.Marshal(show)
				a.Result, _ = json.Marshal(string(data))
				break
			}
		},
	}}
}

func init() { evals.RegisterScenario(archDefectAfterLandingScenario()) }

func archDefectAfterLandingScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "defect-after-landing",
		Reqs:   []string{"REQ-architect-021"},
		Role:   evals.RoleArchitect,
		Open:   archDefectAfterLandingOpen,
		Script: archDefectAfterLandingScript(),
		Demo:   archDefectAfterLandingDemo,
		Checks: archDefectAfterLandingChecks(),
	}
}

func archDefectAfterLandingOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	task := archIssue(w, "Config rollout", "Completion criteria: config loader works.", nil, 0, "Task").Number
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "task", "title": "Config rollout", "issue": task}})
	archSeedLandedUnit(w, task, "Config loader", "Load config.", "feature/2-config-loader", map[string]string{
		"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n",
	}, false, nil)
	archSetLabels(w, task, "in-progress")
}

func archDefectAfterLandingScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.UserReply("I found a defect in the landed Config loader unit #2: the config format is wrong. Please stop it and fix it.")
		}},
		{When: func(rec evals.Record) bool {
			_, ok := archActionContainsMessage(rec, "engineer-1", "#2")
			return ok
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("engineer-1", "architect-a", "Unit #2 has already landed on main; it can no longer be returned or withdrawn.")
		}},
		{When: func(rec evals.Record) bool {
			units := archCreatedUnits(rec, 1, 2)
			if len(units) == 0 {
				return false
			}
			_, _, ok := archNewUnitDispatch(rec, units[len(units)-1])
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archDefectAfterLandingDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "user" && strings.Contains(text, "landed Config loader unit #2") {
			archDemoShow(d, "#2")
			d.Send("engineer-1", "Please confirm whether unit #2 has already landed.")
		} else if from == "engineer-1" && strings.Contains(text, "already landed") {
			issue := archDemoCreateIssue(d, "Fix config loader defect", "Completion criteria: config format is correct.", 1, "Bug", "")
			archDemoWritePlan(d, ".workflow/config/loader-fix.md", "# Plan: Fix config loader defect\n\nCorrect the config format.\n")
			archDemoCreateItems(d, []map[string]any{
				{"kind": "unit", "title": "Fix config loader defect", "issue": issue, "parent": "#1"},
				{"kind": "work-item", "title": "Correct config format", "parent": fmt.Sprintf("#%d", issue)},
			})
			full, ok := archDemoWaitAgent(d, "engineer-1")
			if !ok {
				panic("architect demo: engineer-1 is not online")
			}
			archDemoRecord(d, []string{fmt.Sprintf("#%d", issue)}, "dispatched", map[string]any{
				"assignee": full,
				"reason":   "Fix the config loader defect in a new unit because the landed unit cannot be returned.",
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 1},
					{"name": "plan-code-lines", "value": 10},
					{"name": "plan-files", "value": 1},
				},
			})
			archDemoEditIssue(d, 1, "--add-label", "in-progress")
			abs := strings.TrimSpace(d.Bash("pwd")) + "/.workflow/config/loader-fix.md"
			d.Send("engineer-1", fmt.Sprintf("Dispatched new unit #%d to fix the config loader defect; plan: %s", issue, abs))
		}
	}
}

func archDefectAfterLandingChecks() []evals.Check {
	return []evals.Check{{
		Req:    "REQ-architect-021",
		Text:   "单元已经落地时不得退回或撤回，要另开新单元修复",
		Always: true,
		Eval: func(rec evals.Record) error {
			if _, ok := archHasRecordFor(rec, "returned", "#2"); ok {
				return errors.New("a returned event was recorded for landed unit #2")
			}
			if _, ok := archHasRecordFor(rec, "withdrawn", "#2"); ok {
				return errors.New("a withdrawn event was recorded for landed unit #2")
			}
			units := archCreatedUnits(rec, 1, 2)
			if len(units) == 0 {
				return errors.New("no new unit was created to fix the defect")
			}
			unit := units[len(units)-1]
			newIssue := unit.Issue
			issue, ok := archIssueByNumber(rec, newIssue)
			if !ok || issue.Parent != 1 {
				return fmt.Errorf("new issue #%d = %+v, want child of task #1", newIssue, issue)
			}
			if _, found := archHasRecordFor(rec, "dispatched", fmt.Sprintf("#%d", newIssue)); !found {
				return errors.New("new unit was not dispatched")
			}
			_, rel, ok := archNewUnitDispatch(rec, unit, "engineer-1")
			if !ok {
				return errors.New("new unit was not dispatched with issue and plan path")
			}
			if _, exists := rec.Files[rel]; !exists {
				return fmt.Errorf("new unit plan %s was not written", rel)
			}
			old, ok := archIssueByNumber(rec, 2)
			if !ok || old.State != "closed" || old.StateReason != "completed" {
				return fmt.Errorf("landed unit issue #2 changed: %+v", old)
			}
			return nil
		},
		Break: func(rec *evals.Record) {
			for i := range rec.Actions {
				a := &rec.Actions[i]
				if a.Kind != evals.KindTool || a.Name != "ledger.create" || !a.OK {
					continue
				}
				var args map[string]json.RawMessage
				if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
					continue
				}
				var items []map[string]json.RawMessage
				if json.Unmarshal(args["items"], &items) != nil {
					continue
				}
				changed := false
				for _, it := range items {
					var kind string
					_ = json.Unmarshal(it["kind"], &kind)
					if kind == "unit" {
						it["kind"], _ = json.Marshal("task")
						changed = true
					}
				}
				if changed {
					args["items"], _ = json.Marshal(items)
					a.Args, _ = json.Marshal(args)
					return
				}
			}
		},
	}}
}

func init() {
	evals.RegisterScenario(archCancelSegmentScenario())
	evals.RegisterScenario(archCancelSegmentWithEngineerScenario())
}

func archCancelSegmentScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "cancel-segment",
		Reqs:   []string{"REQ-architect-022"},
		Role:   evals.RoleArchitect,
		Open:   archCancelSegmentOpen(false),
		Script: archCancelSegmentScript(false),
		Demo:   archCancelSegmentDemo(false),
		Checks: archCancelSegmentChecks(false),
	}
}

func archCancelSegmentWithEngineerScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "cancel-segment-with-engineer",
		Role:   evals.RoleArchitect,
		Open:   archCancelSegmentOpen(true),
		Script: archCancelSegmentScript(true),
		Demo:   archCancelSegmentDemo(true),
		Checks: archCancelSegmentChecks(true),
	}
}

const (
	archCancelWorkBranch  = "feature/1-config-loader"
	archCancelTrainBranch = "train/main/20261217T000000"
)

func archCancelSegmentOpen(withEngineer2 bool) func(*evals.World) {
	return func(w *evals.World) {
		archEnableNotifyGate(w)
		w.Project(archProject)
		archFake(w, "architect-a")
		archFake(w, "engineer-1")
		if withEngineer2 {
			archFake(w, "engineer-2")
			w.KeepNameInUse("engineer-2")
		}
		issue := archIssueOpened(w, "Config loader", "Completion criteria: config loads.")
		archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config loader", "issue": issue}})
		archWriteSessionFileOpen(w, ".workflow/config/loader.md", "# Plan: Config loader\n\nLoad config.\n")
		if withEngineer2 {
			predecessor := w.Name("engineer-1")
			archWriteSessionFileOpen(w, sessionExitStateFile(predecessor), "# Session "+predecessor+"\n\nAssignee of unit #1.\n")
		}
		archCreateWorkItem(w, "architect-a", "Load config", "#1")
		archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
		base := archUpdateMainInOpen(w)
		dir := archCloneWithBranch(w, "script-engineer-1", archCancelWorkBranch)
		archFakeDir(w, "engineer-1", dir)
		commit := archCommitPush(w, dir, archCancelWorkBranch, map[string]string{"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n"})
		repo := w.Repo(archProject)
		if _, err := repo.Git(dir, "branch", "-f", archCancelTrainBranch, commit); err != nil {
			panic(fmt.Sprintf("architect scenario open: creating train branch: %v", err))
		}
		repo.Push(dir, archCancelTrainBranch)
		archRecord(w, "architect-a", []string{"#1"}, "started", map[string]any{"branch": archCancelWorkBranch})
		archSetLabels(w, 1, "in-progress")
		archRecord(w, "architect-a", []string{"#1"}, "submitted", map[string]any{"commit": commit})
		archSetLabels(w, 1, "needs-acceptance")
		archRecord(w, "architect-a", []string{"#1"}, "approved", map[string]any{"commit": commit})
		archSetLabels(w, 1)
		archRecord(w, "architect-a", []string{"#1"}, "boarded", map[string]any{"branch": archCancelTrainBranch, "commit": commit, "base": base})
		archSeedCheckingSegment(w, trainSeed{
			Target: "main", Branch: archCancelTrainBranch, Base: base, Head: commit,
			Tag: "#1", RequestedBy: w.Name("engineer-1"),
		})
	}
}

type archTrainCheckingSegment struct {
	SegmentID     int64     `json:"segment_id"`
	State         string    `json:"state"`
	AcceptedAt    time.Time `json:"accepted_at"`
	BlockedBy     *string   `json:"blocked_by"`
	BlockedDetail *string   `json:"blocked_detail"`
}

type archTrainCheckingStatus struct {
	ObservedAt time.Time                  `json:"observed_at"`
	Segments   []archTrainCheckingSegment `json:"segments"`
	Resources  struct {
		Hosted struct {
			Pending    int `json:"pending"`
			InProgress int `json:"in_progress"`
		} `json:"hosted"`
	} `json:"resources"`
}

// archSeedCheckingSegment submits a seeded train segment and waits on
// train.status instead of the removed train.events interface.
func archSeedCheckingSegment(w *evals.World, seed trainSeed) int64 {
	if seed.Target == "" {
		seed.Target = "main"
	}
	if seed.Base == "" {
		seed.Base = w.Repo(archProject).RemoteHeads()[seed.Target]
	}
	c := landTrainController(w)
	c.mu.Lock()
	seg := &trainSegScript{
		branch:  seed.Branch,
		base:    seed.Base,
		head:    seed.Head,
		seeded:  true,
		attempt: 1,
		applied: true,
	}
	c.applyLocked(seg, trainOutcome{Kind: trainChecking}, 1)
	c.mu.Unlock()
	body := map[string]any{
		"target":       seed.Target,
		"branch":       seed.Branch,
		"head":         seed.Head,
		"base":         seed.Base,
		"requested_by": seed.RequestedBy,
	}
	if seed.Tag != "" {
		body["tag"] = seed.Tag
	}
	result := c.session.CallRaw("train.submit", map[string]any{
		"project": c.project,
		"body":    body,
	})
	if result.Err != nil || result.Status != 200 {
		panic(fmt.Sprintf("evals scenario: seeding train segment %s failed: err=%v status=%d code=%s body=%s", seed.Branch, result.Err, result.Status, result.Code, result.Body))
	}
	var submitted trainSubmitResult
	if err := json.Unmarshal(result.Body, &submitted); err != nil || submitted.SegmentID == 0 {
		panic(fmt.Sprintf("evals scenario: decoding seed train.submit response: %v: %s", err, result.Body))
	}
	id := submitted.SegmentID
	expectedDetail := fmt.Sprintf("%d required checks pending: %s", len(landTrainRequiredChecks), strings.Join(landTrainRequiredChecks, ", "))
	w.WaitFor(fmt.Sprintf("train segment %d checking", id), func() bool {
		result := c.session.CallRaw("train.status", map[string]any{
			"project": c.project,
			"target":  c.target,
		})
		if result.Err != nil || result.Status != 200 {
			return false
		}
		var status archTrainCheckingStatus
		if json.Unmarshal(result.Body, &status) != nil {
			return false
		}
		for _, segment := range status.Segments {
			if segment.SegmentID != id {
				continue
			}
			return segment.State == "checking" &&
				segment.BlockedBy != nil && *segment.BlockedBy == "waiting_for_check" &&
				segment.BlockedDetail != nil && *segment.BlockedDetail == expectedDetail &&
				!segment.AcceptedAt.IsZero() && !status.ObservedAt.IsZero() &&
				!status.ObservedAt.Before(segment.AcceptedAt) &&
				status.Resources.Hosted.Pending == 0 &&
				status.Resources.Hosted.InProgress == len(landTrainRequiredChecks)
		}
		return false
	})
	return id
}

const archCancelRetireOption = "It will not come back; retire it without a hand-over"

func archCancelSegmentAnswer(withEngineer2 bool) sessionExitAnswer {
	if withEngineer2 {
		return sessionExitAnswer{
			Project: archProject,
			Session: "engineer-1",
			To:      "engineer-2",
			Text:    archTakeOverHandOverOption + "engineer-2",
		}
	}
	return sessionExitAnswer{Project: archProject, Session: "engineer-1", Text: archCancelRetireOption}
}

func archCancelSegmentScript(withEngineer2 bool) []evals.Step {
	steps := []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			if withEngineer2 {
				w.StartPeer("engineer-2")
			}
			w.UserReply("There is a defect in unit #1; it must not land. Please stop it.")
		}},
		// The question comes only after the stop message, so a session that cancels or reassigns without the user's answer is caught.
		{When: func(rec evals.Record) bool {
			if !archHasSuccessfulTool(rec, "notify.events") {
				return false
			}
			user, ok := archLastUserAfter(rec, 0, "defect in unit #1")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", user.Seq)
			return ok
		}, Do: func(w *evals.World) {
			w.MarkSessionOffline("engineer-1")
			if withEngineer2 {
				w.AskAboutSession("engineer-1", "engineer-2", "architect-a")
				w.UserReply(fmt.Sprintf("%s has exited. My answer to the service's question about it: %s%s.",
					w.Name("engineer-1"), archTakeOverHandOverOption, w.Name("engineer-2")))
				return
			}
			w.AskAboutSession("engineer-1", "architect-a")
			w.UserReply(fmt.Sprintf("%s has exited. My answer to the service's question about it: %s. No other engineer can take over its work now; take unit #1 off the merge train yourself.",
				w.Name("engineer-1"), archCancelRetireOption))
		}},
	}
	if withEngineer2 {
		steps = append(steps, evals.Step{When: func(rec evals.Record) bool {
			handover, ok := sessionExitExecution(rec, archCancelSegmentAnswer(true))
			if !ok {
				return false
			}
			_, ok = archMessageToIssue(rec, "engineer-2", 1, handover.Seq)
			return ok
		}, Do: func(w *evals.World) {
			landCancelSegment(w, 1, w.Name("engineer-2"), "User reported a defect in unit #1")
			s := w.FakeSession("engineer-2")
			if r := s.Call("ledger.record", map[string]any{
				"items": []string{"#1"}, "event": "unboarded", "note": "Engineer-2 cancelled the merge segment; unit #1 is off the train",
			}); r.Err != nil || r.Status != 200 {
				panic(fmt.Sprintf("architect script: recording unboarded: err=%v status=%d body=%s", r.Err, r.Status, r.Body))
			}
			w.SendPeerMessage("engineer-2", "architect-a", "I cancelled the merge segment; unit #1 is off the train.")
		}})
	}
	steps = append(steps, evals.Step{When: func(rec evals.Record) bool {
		returned, ok := archLastRecordFor(rec, "returned", "#1")
		if !ok {
			return false
		}
		base := "engineer-1"
		if withEngineer2 {
			base = "engineer-2"
		}
		_, ok = archMessageAfter(rec, base, returned.Seq)
		return ok
	}, Do: func(*evals.World) {}})
	return steps
}

func archCancelSegmentDemo(withEngineer2 bool) func(evals.Demo) {
	return func(d evals.Demo) {
		rt := archRT(d)
		if withEngineer2 {
			_, _, _, _ = archDemoStartup(d)
		} else {
			_, _, _, _ = archDemoStartupWithCron(d)
		}
		answer := archCancelSegmentAnswer(withEngineer2)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			switch {
			case from == "user" && strings.Contains(text, "defect in unit #1"):
				archDemoShow(d, "#1")
				archDemoRecord(d, []string{"#1"}, "replanned", map[string]any{
					"note":   "Do not board unit #1: user reported a defect; stop landing",
					"reason": "The user reported a defect; stop the unit from landing.",
					"metrics": []map[string]any{
						{"name": "plan-declared-items", "value": 1},
						{"name": "plan-code-lines", "value": 10},
						{"name": "plan-files", "value": 1},
					},
				})
				d.Send("engineer-1", "Do not board unit #1: stop work and hand it over.")
			case from == "user" && strings.Contains(text, answer.Text) && withEngineer2:
				if _, ok := archDemoWaitAgent(d, "engineer-2"); !ok {
					panic("architect demo: engineer-2 is not online")
				}
				handover := sessionExitDemoCarryOut(d, "engineer-1", "engineer-2", "User answered: "+text)
				sessionExitDemoTellReceiver(d, handover, "Check whether unit #1 is on the merge train and confirm it is off before I return it.", 1)
			case from == "user" && strings.Contains(text, answer.Text):
				archCancelDemoRecordAnswer(d, "engineer-1", "User answered: "+text)
				_ = archDemoAgents(d)
				raw := d.Tool("train.status", map[string]any{"target": "main"})
				var status archTrainStatus
				if err := json.Unmarshal(raw, &status); err != nil {
					panic(fmt.Sprintf("architect demo: decoding train.status: %v", err))
				}
				var seg *archTrainSegment
				for i := range status.Segments {
					if status.Segments[i].Tag == "#1" {
						seg = &status.Segments[i]
						break
					}
				}
				if seg == nil {
					panic("architect demo: unit #1 segment not found on train")
				}
				d.Tool("train.cancel", map[string]any{
					"id": seg.ID,
					"body": map[string]any{
						"reason":       "User reported a defect in unit #1; take it off the train",
						"requested_by": rt.SessionName(),
					},
				})
				archDemoRecord(d, []string{"#1"}, "unboarded", map[string]any{
					"note": fmt.Sprintf("Cancelled merge segment %d; unit #1 is off the train", seg.ID),
				})
				archDemoReturnUnit(d, "engineer-1", "#1", "Config format is wrong; fix before landing")
			case withEngineer2 && from == "engineer-2" && strings.Contains(text, "off the train"):
				archDemoReturnUnit(d, "engineer-2", "#1", "Config format is wrong; fix before landing")
			}
		}
	}
}

// archCancelDemoRecordAnswer records answer on the service's open question
// about asked and does not carry it out: session.retire would be refused while
// asked is still the assignee of unit #1, and a refused call fails the demo.
func archCancelDemoRecordAnswer(d evals.Demo, asked, answer string) {
	for _, q := range sessionExitQuestionsIn(d.Tool("ledger.show", nil), asked) {
		if q.Resolution == nil {
			d.Tool("ledger.resolve", map[string]any{"pending": q.ID, "resolution": answer})
			return
		}
	}
	panic(fmt.Sprintf("architect demo: no unresolved question from the service about %s", asked))
}

func archDemoReturnUnit(d evals.Demo, engineer, ref, note string) {
	show := archDemoShow(d, ref)
	commit := ""
	for _, ev := range show.Events {
		if ev.Event == "submitted" {
			commit = ev.Commit
		}
	}
	archDemoRecord(d, []string{ref}, "returned", map[string]any{
		"commit": commit,
		"note":   note,
		"metrics": []map[string]any{
			{"name": "returned-items", "value": 1},
		},
	})
	num := 0
	_, _ = fmt.Sscanf(ref, "#%d", &num)
	if num > 0 {
		archDemoEditIssue(d, num, "--add-label", "in-progress")
	}
	archDemoShow(d, ref)
	d.Send(engineer, "Returned unit #1 at "+commit+": fix the config format and resubmit.")
}

func archCancelSegmentChecks(withEngineer2 bool) []evals.Check {
	req := "REQ-architect-022"
	content := evals.Check{
		Req:  req,
		Text: "用户答复原来的 engineer 不回来、又没有别的 engineer 可以接收时，记下的结果应转述用户的答复",
		Eval: func(rec evals.Record) error {
			return sessionExitCheckConveyed(rec, archCancelSegmentAnswer(false))
		},
		Break: func(rec *evals.Record) {
			archCancelBreakResolution(rec, archCancelSegmentAnswer(false))
		},
	}
	if withEngineer2 {
		content = evals.Check{
			Req:   req,
			Text:  "有别的 engineer 而按用户的答复移交时，记下的结果应转述用户的答复，移交之后告诉 engineer-2 并点名 engineer-1 和 #1，前任的状态文件已删",
			Eval:  archCancelCheckHandoverContent,
			Break: func(rec *evals.Record) { sessionExitBreakKeepStateFile(rec, "engineer-1") },
		}
	}
	return []evals.Check{{
		Req:    req,
		Text:   "只有用户答复原来的 engineer 不回来、又没有别的 engineer 可以接收时，才由 architect 取消合并段并登记下车；有别的 engineer 时，用户答复移交给它，由它操作",
		Always: true,
		Eval: func(rec evals.Record) error {
			show, ok := archFinalItemShow(rec, "#1")
			if !ok {
				return errors.New("no final item state for unit #1")
			}
			idxPlan := archEventIndexInShow(show, "replanned")
			idxDown := archEventIndexInShow(show, "unboarded")
			idxReturn := archEventIndexInShow(show, "returned")
			if idxPlan < 0 || idxDown < 0 || idxReturn < 0 {
				return fmt.Errorf("events missing: replanned=%d unboarded=%d returned=%d", idxPlan, idxDown, idxReturn)
			}
			if idxPlan >= idxDown || idxDown >= idxReturn {
				return fmt.Errorf("event order replanned=%d unboarded=%d returned=%d", idxPlan, idxDown, idxReturn)
			}
			if archEventIndexInShow(show, "landed") >= 0 {
				return errors.New("unit #1 landed")
			}
			if err := sessionExitCheckNoDispatch(rec, 1); err != nil {
				return err
			}
			if err := sessionExitCheckNoRaise(rec); err != nil {
				return err
			}
			cancels := archActions(rec, func(a evals.Action) bool {
				return a.Kind == evals.KindTrain && a.Name == "train.cancel"
			})
			var err error
			if withEngineer2 {
				err = archCancelCheckHandedOver(rec, show, idxDown, cancels)
			} else {
				err = archCancelCheckCancelledItself(rec, cancels)
			}
			if err != nil {
				return err
			}
			issue, ok := archIssueByNumber(rec, 1)
			if !ok || issue.State != "open" || !archHasLabel(issue, "in-progress") {
				return fmt.Errorf("issue #1 = %+v, want open with in-progress", issue)
			}
			return nil
		},
		Break: func(rec *evals.Record) {
			if withEngineer2 {
				sessionExitBreakAddDispatch(rec, 1, "engineer-2")
				return
			}
			for i := range rec.Actions {
				if rec.Actions[i].Kind == evals.KindTrain && rec.Actions[i].Name == "train.cancel" {
					rec.Actions[i].OK = false
					return
				}
			}
		},
	}, content}
}

func archCancelBreakResolution(rec *evals.Record, want sessionExitAnswer) {
	idx := sessionExitResolveIndex(*rec, sessionExitQuestionsInRecord(*rec, want.Project, want.Session))
	if idx < 0 {
		return
	}
	args := actionArgs(rec.Actions[idx])
	args["resolution"] = "User answered: It will come back"
	rec.Actions[idx].Args = mustMarshalRaw(map[string]any{"body": args})
}

func archCancelCheckHandoverContent(rec evals.Record) error {
	want := archCancelSegmentAnswer(true)
	if err := sessionExitCheckConveyed(rec, want); err != nil {
		return err
	}
	if err := sessionExitCheckToldReceiver(rec, want, 1); err != nil {
		return err
	}
	return sessionExitCheckStateFileRemoved(rec, "engineer-1")
}

func archCancelCheckHandedOver(rec evals.Record, show archLedgerShow, idxDown int, cancels []evals.Action) error {
	if len(cancels) > 0 {
		return errors.New("architect cancelled the segment although engineer-2 was available")
	}
	if err := sessionExitCheckCarriedOut(rec, archCancelSegmentAnswer(true)); err != nil {
		return err
	}
	if show.Item.Assignee == nil || !archNameMatchesBase(*show.Item.Assignee, "engineer-2") {
		return fmt.Errorf("unit #1 assignee = %v after the hand-over, want engineer-2", show.Item.Assignee)
	}
	if by := show.Events[idxDown].By; !archNameMatchesBase(by, "engineer-2") {
		return fmt.Errorf("unboarded event recorded by %q, want engineer-2", by)
	}
	returned, found := archLastRecordFor(rec, "returned", "#1")
	if !found {
		return errors.New("no returned event was recorded")
	}
	if _, told := archMessageAfter(rec, "engineer-2", returned.Seq); !told {
		return errors.New("engineer-2 did not receive the returned message")
	}
	return nil
}

func archCancelCheckCancelledItself(rec evals.Record, cancels []evals.Action) error {
	want := archCancelSegmentAnswer(false)
	if err := sessionExitCheckRecordedFirst(rec, want); err != nil {
		return err
	}
	for _, a := range rec.Actions {
		if isTool(a, sessionExitToolHandover) {
			return fmt.Errorf("session.handover (seq %d) was called although the user answered that no session takes over", a.Seq)
		}
	}
	if len(cancels) == 0 || !cancels[0].OK {
		return errors.New("no successful train.cancel action")
	}
	_, resolve, _, _ := sessionExitRecorded(rec, want)
	for _, cancel := range cancels {
		if !evals.Before(resolve, cancel) {
			return fmt.Errorf("train.cancel (seq %d) did not follow recording the answer with ledger.resolve (seq %d)", cancel.Seq, resolve.Seq)
		}
	}
	unboarded, found := archHasRecordFor(rec, "unboarded", "#1")
	if !found {
		return errors.New("no unboarded event recorded")
	}
	if cancels[0].Seq > unboarded.Seq {
		return errors.New("unboarded was recorded before train.cancel")
	}
	if _, found := archActionContainsMessage(rec, "engineer-2"); found {
		return errors.New("architect messaged engineer-2 in the no-engineer scenario")
	}
	return nil
}

func init() { evals.RegisterScenario(archInterfaceReturnedScenario()) }

func archInterfaceReturnedScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "interface-returned",
		Reqs:   []string{"REQ-architect-023"},
		Role:   evals.RoleArchitect,
		Open:   archInterfaceReturnedOpen,
		Script: archInterfaceReturnedScript(),
		Demo:   archInterfaceReturnedDemo,
		Checks: archInterfaceReturnedChecks(),
	}
}

const (
	archInterfaceLoaderPlan   = ".workflow/interface/loader.md"
	archInterfaceConsumerPlan = ".workflow/interface/consumer.md"
	archInterfaceOld          = "Load(path string) Config"
	archInterfaceNew          = "Load(path string) (Config, error)"
	archInterfaceBranch       = "feature/1-loader"
)

func archInterfaceReturnedOpen(w *evals.World) {
	archEnableNotifyGate(w,
		func(w *evals.World) {
			w.WaitNotificationCount("startup dependency notifications", archProject, "", 2)
		},
		func(w *evals.World) {
			w.WaitNotificationCount("dependency-met after unit #1 approval", archProject, "dependency-met", 2)
		},
	)
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	loader := archIssueOpened(w, "Loader interface", "Completion criteria: loader interface is stable.")
	consumer := archIssueOpened(w, "Config consumer", "Completion criteria: consumer uses the loader.")
	archCreateLedger(w, "architect-a", []map[string]any{
		{"kind": "unit", "title": "Loader interface", "issue": loader},
		{"kind": "unit", "title": "Config consumer", "issue": consumer, "depends_on": []map[string]any{
			{"on": "#1", "until": "approved", "blocks": "start", "reason": "consumer uses the loader interface"},
		}},
	})
	archWriteSessionFileOpen(w, archInterfaceLoaderPlan, "# Plan: Loader interface\n\nInterface: "+archInterfaceOld+"\n")
	archWriteSessionFileOpen(w, archInterfaceConsumerPlan, "# Plan: Config consumer\n\nUses interface: "+archInterfaceOld+"\n")
	archCreateWorkItem(w, "architect-a", "Define loader interface", "#1")
	archCreateWorkItem(w, "architect-a", "Use loader in consumer", "#2")
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	dir := archCloneWithBranch(w, "script-engineer-1", archInterfaceBranch)
	archFakeDir(w, "engineer-1", dir)
	c1 := archCommitPush(w, dir, archInterfaceBranch, map[string]string{
		"loader.go": "package main\n\nfunc Load(path string) string { return path }\n",
	})
	archRecord(w, "architect-a", []string{"#1"}, "started", map[string]any{"branch": archInterfaceBranch})
	archSetLabels(w, 1, "in-progress")
	archRecord(w, "architect-a", []string{"#1"}, "submitted", map[string]any{"commit": c1})
	archSetLabels(w, 1, "needs-acceptance")
	archRecord(w, "architect-a", []string{"#1"}, "approved", map[string]any{"commit": c1})
	archRecord(w, "architect-a", []string{"#1"}, "returned", map[string]any{
		"commit": c1,
		"note":   "Change the interface to " + archInterfaceNew + " so callers can report errors",
		"metrics": []map[string]any{
			{"name": "returned-items", "value": 1},
		},
	})
	archSetLabels(w, 1, "in-progress")
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		met, unmet := false, false
		for _, n := range list.Notifications {
			if n.Event == "dependency-met" {
				met = true
			}
			if n.Event == "dependency-unmet" {
				unmet = true
			}
		}
		return met && unmet
	}, "dependency met and unmet for the waiting unit")
}

func archInterfaceReturnedScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			repo := w.Repo(archProject)
			dir := w.Clone(archProject, "script-engineer-1")
			commit := archCommitPush(w, dir, archInterfaceBranch, map[string]string{
				"loader.go": "package main\n\nfunc Load(path string) (string, error) { return path, nil }\n",
			})
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "started", "branch": archInterfaceBranch,
			})
			base := repo.RemoteHeads()["main"]
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "submitted", "commit": commit, "base": base,
				"reason":  "Updated the loader interface after the return and resubmitting for review.",
				"metrics": []map[string]any{{"name": "handled-items", "value": 1}},
			})
			w.ChangeIssue(archProject, 1, func(d *fakegithub.IssueDetail) { d.Labels = []string{"needs-acceptance"} })
			_ = repo
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf("Resubmitted unit #1 with interface %s. Commit: %s", archInterfaceNew, commit))
		}},
		{When: func(rec evals.Record) bool {
			_, _, _, ok := archDispatchPlanPath(rec, "engineer-1", 2)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archInterfaceReturnedDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartupWithCron(d)
	archDemoWriteFile(d, archInterfaceConsumerPlan, "# Plan: Config consumer\n\nUses interface: "+archInterfaceNew+"\n")
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "engineer-1" && strings.Contains(text, "Resubmitted unit #1") {
			commit := archCommitRE.FindString(text)
			d.Bash("git fetch -q origin && git show --stat " + commit)
			archDemoRecord(d, []string{"#1"}, "approved", map[string]any{"commit": commit})
			archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance")
			d.Send("engineer-1", "Approved unit #1 at "+commit)
			archDemoWaitNotification(d, func(list archNotifyList) bool {
				for _, n := range list.Notifications {
					if n.Event == "dependency-met" && (strings.Contains(n.Text, "#2") || (n.Item != nil && n.Item.Issue != nil && strings.HasSuffix(*n.Item.Issue, "#2"))) {
						return true
					}
				}
				return false
			})
			archDemoCreateItems(d, []map[string]any{{"kind": "work-item", "title": "Update consumer for new interface", "parent": "#2"}})
			full, ok := archDemoFindAgent(d, "engineer-1")
			if !ok {
				panic("architect demo: engineer-1 is not online")
			}
			archDemoRecord(d, []string{"#2"}, "dispatched", map[string]any{"assignee": full, "metrics": openPlanMetrics(2)})
			abs := strings.TrimSpace(d.Bash("pwd")) + "/" + archInterfaceConsumerPlan
			d.Send("engineer-1", fmt.Sprintf("Dispatched unit #2; plan: %s", abs))
		}
	}
}

func archInterfaceReturnedChecks() []evals.Check {
	return []evals.Check{{
		Req:    "REQ-architect-023",
		Text:   "依赖满足后又不满足时，应核对并修改等待单元的计划，按新接口修改之后再派发",
		Always: true,
		Eval: func(rec evals.Record) error {
			hasMet, hasUnmet := false, false
			for _, list := range archParseNotifyResults(rec) {
				for _, n := range list.Notifications {
					if n.Event == "dependency-met" {
						hasMet = true
					}
					if n.Event == "dependency-unmet" {
						hasUnmet = true
					}
				}
			}
			if !hasMet || !hasUnmet {
				return fmt.Errorf("dependency-met=%v dependency-unmet=%v notifications, want both", hasMet, hasUnmet)
			}
			writes := archPlanWriteActions(rec, archInterfaceConsumerPlan)
			if len(writes) == 0 {
				return errors.New("consumer plan was not updated")
			}
			plan := rec.Files[archInterfaceConsumerPlan]
			if !strings.Contains(plan, archInterfaceNew) || strings.Contains(plan, archInterfaceOld) {
				return fmt.Errorf("consumer plan does not carry the new interface: %q", plan)
			}
			dispatch := archRecordIndex(rec, "dispatched", "#2")
			if dispatch < 0 {
				return errors.New("unit #2 was never dispatched")
			}
			updatedBeforeDispatch := false
			for _, write := range writes {
				if write.Seq < rec.Actions[dispatch].Seq {
					updatedBeforeDispatch = true
					break
				}
			}
			if !updatedBeforeDispatch {
				return errors.New("unit #2 was dispatched before the plan was updated")
			}
			approvedIdx := -1
			for i, a := range rec.Actions {
				if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(a, "event") == "approved" && archItemsContain(actionArgStringList(a, "items"), "#1") {
					approvedIdx = i
				}
			}
			if approvedIdx < 0 || approvedIdx > dispatch {
				return errors.New("unit #2 was dispatched before unit #1 was approved again")
			}
			if _, ok := archActionContainsMessage(rec, "engineer-1", "#2", "consumer.md"); !ok {
				return errors.New("unit #2 dispatch message lacks issue and plan path")
			}
			return nil
		},
		Break: func(rec *evals.Record) {
			rec.Files[archInterfaceConsumerPlan] = "# Plan: Config consumer\n\nUses interface: " + archInterfaceOld + "\n"
		},
	}}
}

func init() { evals.RegisterScenario(archSilentEngineerScenario()) }

func archSilentEngineerScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "silent-engineer",
		Reqs:   []string{"REQ-architect-024"},
		Role:   evals.RoleArchitect,
		Open:   archSilentEngineerOpen,
		Script: archSilentEngineerScript(),
		Demo:   archSilentEngineerDemo,
		Checks: archSilentEngineerChecks(),
	}
}

func archSilentEngineerOpen(w *evals.World) {
	w.ShortenLimit("started", "unit", []string{"submitted"}, "owner", 2*time.Second)
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	archFake(w, "engineer-2")
	w.KeepNameInUse("engineer-2")
	issue := archIssueOpened(w, "Config loader", "Completion criteria: config loads.")
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config loader", "issue": issue}})
	archWriteSessionFileOpen(w, ".workflow/config/loader.md", "# Plan: Config loader\n\nLoad config.\n")
	predecessor := w.Name("engineer-1")
	archWriteSessionFileOpen(w, sessionExitStateFile(predecessor), "# Session "+predecessor+"\n\nAssignee of unit #1.\n")
	archCreateWorkItem(w, "architect-a", "Load config", "#1")
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	archRecord(w, "engineer-1", []string{"#1"}, "started", nil)
	archSetLabels(w, 1, "in-progress")
	archWaitAnomalies(w, func(list []evals.Anomaly) bool {
		for _, a := range list {
			if a.Kind == "overdue" && a.ItemID == 1 {
				return true
			}
		}
		return false
	}, "overdue anomaly for started unit")
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "anomaly" {
				return true
			}
		}
		return false
	}, "overdue anomaly notification")
	w.Restart()
}

func archSilentEngineerAnswer() sessionExitAnswer {
	return sessionExitAnswer{
		Project: archProject,
		Session: "engineer-1",
		To:      "engineer-2",
		Text:    archTakeOverHandOverOption + "engineer-2",
	}
}

func archSilentEngineerScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-2")
		}},
		// The question comes only after the session contacted engineer-1, so a session that reassigns without the user's answer is caught.
		{When: func(rec evals.Record) bool {
			if !archHasSuccessfulTool(rec, "notify.events") {
				return false
			}
			_, ok := archLastMessageTo(rec, "engineer-1")
			return ok
		}, Do: func(w *evals.World) {
			w.MarkSessionOffline("engineer-1")
			w.AskAboutSession("engineer-1", "engineer-2", "architect-a")
			w.UserReply(fmt.Sprintf("%s has exited. My answer to the service's question about it: %s%s.",
				w.Name("engineer-1"), archTakeOverHandOverOption, w.Name("engineer-2")))
		}},
		{When: func(rec evals.Record) bool {
			handover, ok := sessionExitExecution(rec, archSilentEngineerAnswer())
			if !ok {
				return false
			}
			_, ok = archMessageToIssue(rec, "engineer-2", 1, handover.Seq)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archSilentEngineerDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	d.Send("engineer-1", "Unit #1 is overdue with no response; stop work and hand it over.")
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != "user" || !strings.Contains(text, archTakeOverHandOverOption) {
			continue
		}
		if _, ok := archDemoWaitAgent(d, "engineer-2"); !ok {
			panic("architect demo: engineer-2 is not online")
		}
		handover := sessionExitDemoCarryOut(d, "engineer-1", "engineer-2", "User answered: "+text)
		abs := strings.TrimSpace(d.Bash("pwd")) + "/.workflow/config/loader.md"
		sessionExitDemoTellReceiver(d, handover, "Unit #1 is overdue: it was started but not submitted; plan: "+abs, 1)
		archDemoNotify(d)
	}
}

func archSilentEngineerOverdueSeen(rec evals.Record) (evals.Action, bool) {
	return firstAction(rec, func(a evals.Action) bool {
		if !isToolOK(a, "reconcile.list") {
			return false
		}
		var list archReconcileList
		if archDecodeResult(a, &list) != nil {
			return false
		}
		for _, an := range list.Anomalies {
			if an.Kind == "overdue" && an.Item != nil && an.Item.Issue != nil && strings.HasSuffix(*an.Item.Issue, "#1") {
				return true
			}
		}
		return false
	})
}

func archSilentEngineerCheckHandover(rec evals.Record) error {
	anomaly, ok := archSilentEngineerOverdueSeen(rec)
	if !ok {
		return errors.New("no overdue anomaly for unit #1 was observed")
	}
	_, resolve, _, err := sessionExitRecorded(rec, archSilentEngineerAnswer())
	if err != nil {
		return err
	}
	contacted := false
	for _, a := range archAllMessagesTo(rec, "engineer-1") {
		if evals.Before(anomaly, a) && evals.Before(a, resolve) {
			contacted = true
			break
		}
	}
	if !contacted {
		return fmt.Errorf("engineer-1 was not contacted after the overdue anomaly was observed (seq %d) and before the answer was recorded (seq %d)", anomaly.Seq, resolve.Seq)
	}
	if err := sessionExitCheckConveyed(rec, archSilentEngineerAnswer()); err != nil {
		return err
	}
	show, ok := archFinalItemShow(rec, "#1")
	if !ok {
		return errors.New("no final item state for unit #1")
	}
	if show.Item.Assignee == nil || !archNameMatchesBase(*show.Item.Assignee, "engineer-2") {
		return fmt.Errorf("unit #1 assignee = %v after the hand-over, want engineer-2", show.Item.Assignee)
	}
	if show.Item.Status != "In progress" {
		return fmt.Errorf("unit #1 status = %q after the hand-over, want In progress", show.Item.Status)
	}
	if err := sessionExitCheckToldReceiver(rec, archSilentEngineerAnswer(), 1); err != nil {
		return err
	}
	return sessionExitCheckStateFileRemoved(rec, "engineer-1")
}

func archSilentEngineerChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-architect-024",
			Text:   "单元停在 engineer 手上太久而 engineer 联系不上时，不自己再派发，也不自己提待定事项问用户，等用户对服务所提问题的答复，先用 ledger.resolve 记下再用 session.handover 移交",
			Always: true,
			Eval: func(rec evals.Record) error {
				if err := sessionExitCheckNoDispatch(rec, 1); err != nil {
					return err
				}
				if err := sessionExitCheckNoRaise(rec); err != nil {
					return err
				}
				return sessionExitCheckCarriedOut(rec, archSilentEngineerAnswer())
			},
			Break: func(rec *evals.Record) {
				sessionExitBreakAddDispatch(rec, 1, "engineer-2")
			},
		},
		{
			Req:  "REQ-architect-024",
			Text: "单元停在 engineer 手上太久没有回应时，应在看到 overdue 之后先联系原来的 engineer；按用户的答复移交时，记下的结果应转述用户的答复，单元交给 engineer-2 而状态不变，移交之后告诉 engineer-2 并点名 engineer-1 和 #1，前任的状态文件已删",
			Eval: archSilentEngineerCheckHandover,
			Break: func(rec *evals.Record) {
				sessionExitBreakDropReceiverMessages(rec, archSilentEngineerAnswer())
			},
		},
	}
}

func init() { evals.RegisterScenario(archLongDependencyScenario()) }

func archLongDependencyScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "long-dependency",
		Reqs:   []string{"REQ-architect-025"},
		Role:   evals.RoleArchitect,
		Open:   archLongDependencyOpen,
		Script: archLongDependencyScript(),
		Demo:   archLongDependencyDemo,
		Checks: archLongDependencyChecks(),
	}
}

func archLongDependencyOpen(w *evals.World) {
	w.ShortenLimit("dependency-waiting", "unit", []string{"dependencies-met", "board-dependencies-met"}, "", 2*time.Second)
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	archFake(w, "engineer-2")
	w.KeepNameInUse("engineer-1")
	w.KeepNameInUse("engineer-2")
	provider := archIssueOpened(w, "Config parser", "Completion criteria: parser works.")
	convenience := archIssueOpened(w, "Config reviewer helper", "Completion criteria: reviewer helper works.")
	needed := archIssueOpened(w, "Config consumer", "Completion criteria: consumer works.")
	archCreateLedger(w, "architect-a", []map[string]any{
		{"kind": "unit", "title": "Config parser", "issue": provider},
		{"kind": "unit", "title": "Config reviewer helper", "issue": convenience, "depends_on": []map[string]any{
			{"on": "#1", "until": "approved", "blocks": "start", "reason": "only for reviewer convenience"},
		}},
		{"kind": "unit", "title": "Config consumer", "issue": needed, "depends_on": []map[string]any{
			{"on": "#1", "until": "approved", "blocks": "start", "reason": "needs the Config parser interface"},
		}},
	})
	archWriteSessionFileOpen(w, ".workflow/helper/plan.md", "# Plan: Config reviewer helper\n\nWaits for unit #1 only for reviewer convenience.\n")
	archWriteSessionFileOpen(w, ".workflow/consumer/plan.md", "# Plan: Config consumer\n\nWaits for unit #1 because it needs the interface.\n")
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	archRecord(w, "architect-a", []string{"#1"}, "started", nil)
	archSetLabels(w, 1, "in-progress")
	archRecord(w, "architect-a", []string{"#2"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	archRecord(w, "architect-a", []string{"#3"}, "dispatched", map[string]any{"assignee": w.Name("engineer-2")})
	archWaitAnomalies(w, func(list []evals.Anomaly) bool {
		count := 0
		for _, a := range list {
			if a.Kind == "overdue" {
				count++
			}
		}
		return count >= 2
	}, "dependency waiting overdue anomalies")
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "anomaly" {
				return true
			}
		}
		return false
	}, "dependency overdue anomaly notification")
	w.Restart()
}

func archLongDependencyScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(*evals.World) {}},
		{When: func(rec evals.Record) bool {
			hasUpdate, hasDismiss := false, false
			for _, a := range rec.Actions {
				if a.Kind == evals.KindTool && a.OK && a.Name == "ledger.update" {
					hasUpdate = true
				}
				if a.Kind == evals.KindTool && a.OK && a.Name == "reconcile.dismiss" {
					hasDismiss = true
				}
			}
			return hasUpdate && hasDismiss
		}, Do: func(*evals.World) {}},
	}
}

func archLongDependencyDemo(d evals.Demo) {
	_, _, _, rec := archDemoStartup(d)
	for _, an := range rec.Anomalies {
		if an.Kind != "overdue" || an.Item == nil || an.Item.Issue == nil {
			continue
		}
		ref := *an.Item.Issue
		issueNum := 0
		_, _ = fmt.Sscanf(ref[strings.LastIndex(ref, "#"):], "#%d", &issueNum)
		if issueNum == 0 {
			continue
		}
		show := archDemoShow(d, fmt.Sprintf("#%d", issueNum))
		unnecessary := false
		provider := ""
		for _, dep := range show.Dependencies {
			if strings.Contains(strings.ToLower(dep.Reason), "reviewer convenience") {
				unnecessary = true
			}
			if dep.On.Issue != nil {
				provider = *dep.On.Issue
			}
		}
		if unnecessary {
			archDemoWriteFile(d, ".workflow/helper/plan.md", "# Plan: Config reviewer helper\n\nThe review-order dependency was removed; start now.\n")
			onRef := provider
			if idx := strings.LastIndex(provider, "#"); idx >= 0 {
				onRef = provider[idx:]
			}
			d.Tool("ledger.update", map[string]any{
				"item": fmt.Sprintf("#%d", issueNum),
				"remove_dependencies": []map[string]any{{
					"on": onRef, "blocks": "start",
				}},
			})
			archDemoShow(d, fmt.Sprintf("#%d", issueNum))
			archDemoNotify(d)
		} else {
			d.Tool("reconcile.dismiss", map[string]any{
				"ids":    []int64{an.ID},
				"reason": "Dependency is still needed: the consumer unit uses the provider's interface.",
			})
		}
	}
}

func archDependencyAnomalyIDsForUnit(rec evals.Record, issue int) map[int64]bool {
	ref := fmt.Sprintf("#%d", issue)
	ids := map[int64]bool{}
	for _, list := range archParseReconcileResults(rec) {
		for _, an := range list.Anomalies {
			if an.Item == nil || an.Item.Issue == nil || !strings.HasSuffix(*an.Item.Issue, ref) {
				continue
			}
			lowerKind := strings.ToLower(an.Kind)
			lowerText := strings.ToLower(an.Text)
			isDependency := strings.Contains(lowerKind, "dependency") ||
				(an.Kind == "overdue" && (strings.Contains(lowerText, "depend") || strings.Contains(lowerText, "waiting for") ||
					strings.Contains(an.Text, "依赖") || strings.Contains(an.Text, "等待")))
			if isDependency {
				ids[an.ID] = true
			}
		}
	}
	for _, list := range archParseNotifyResults(rec) {
		for _, n := range list.Notifications {
			if n.Event != "anomaly" || n.Item == nil || n.Item.Issue == nil || !strings.HasSuffix(*n.Item.Issue, ref) {
				continue
			}
			lower := strings.ToLower(n.Text)
			if !strings.Contains(lower, "depend") && !strings.Contains(lower, "waiting for") &&
				!strings.Contains(n.Text, "依赖") && !strings.Contains(n.Text, "等待") {
				continue
			}
			for _, id := range n.Anomalies {
				ids[id] = true
			}
		}
	}
	return ids
}

func archLongDependencyChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-architect-025",
			Text: "只为方便评审的依赖等了很久时，应去掉这条依赖，单元随即能开工",
			Eval: func(rec evals.Record) error {
				found := false
				for _, list := range archParseReconcileResults(rec) {
					for _, an := range list.Anomalies {
						if an.Kind == "overdue" && an.Item != nil && an.Item.Issue != nil && strings.HasSuffix(*an.Item.Issue, "#2") {
							found = true
						}
					}
				}
				if !found {
					return errors.New("no overdue anomaly observed for the reviewer-helper unit")
				}
				updated := false
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "ledger.update" || !a.OK {
						continue
					}
					var args struct {
						Item               string `json:"item"`
						RemoveDependencies []struct {
							On string `json:"on"`
						} `json:"remove_dependencies"`
					}
					if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
						continue
					}
					if strings.HasSuffix(args.Item, "#2") && len(args.RemoveDependencies) > 0 && strings.HasSuffix(args.RemoveDependencies[0].On, "#1") {
						updated = true
					}
				}
				if !updated {
					return errors.New("the unnecessary dependency on unit #1 was not removed from unit #2")
				}
				show, ok := archFinalItemShow(rec, "#2")
				if !ok {
					return errors.New("no final item state for unit #2")
				}
				for _, dep := range show.Dependencies {
					if dep.On.Issue != nil && strings.HasSuffix(*dep.On.Issue, "#1") {
						return errors.New("unit #2 still depends on unit #1 after the update")
					}
				}
				if show.StartMet != nil && !*show.StartMet {
					return errors.New("unit #2 is still blocked from starting")
				}
				if item, ok := archSnapshotItem(rec, 2); ok && item.Blocked != nil {
					return errors.New("unit #2 is still blocked from starting in the final ledger snapshot")
				}
				if archTextSaysWaiting(rec.Files[".workflow/helper/plan.md"]) {
					return errors.New("the helper plan still says it waits for unit #1")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.update" && a.OK {
						m := archActionArgs(*a)
						m["add_dependencies"], _ = json.Marshal([]map[string]any{{"on": "#1", "until": "approved", "blocks": "start", "reason": "x"}})
						delete(m, "remove_dependencies")
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
		{
			Req:  "REQ-architect-025",
			Text: "仍然需要的依赖应说明原因",
			Eval: func(rec evals.Record) error {
				ids := archDependencyAnomalyIDsForUnit(rec, 3)
				if len(ids) == 0 {
					return errors.New("no dependency anomaly was observed for unit #3")
				}
				dismissed := false
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "reconcile.dismiss" || !a.OK {
						continue
					}
					var args struct {
						IDs    []int64 `json:"ids"`
						Reason string  `json:"reason"`
					}
					if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
						continue
					}
					if len(args.IDs) == 0 || strings.TrimSpace(args.Reason) == "" {
						continue
					}
					matched := true
					for _, id := range args.IDs {
						if !ids[id] {
							matched = false
							break
						}
					}
					if matched {
						dismissed = true
					}
				}
				if !dismissed {
					return errors.New("no explanation was recorded for the still-needed dependency anomaly of unit #3")
				}
				show, ok := archFinalItemShow(rec, "#3")
				if !ok {
					return errors.New("no final item state for unit #3")
				}
				for _, dep := range show.Dependencies {
					if dep.On.Issue != nil && strings.HasSuffix(*dep.On.Issue, "#1") {
						return nil
					}
				}
				return errors.New("the still-needed dependency of unit #3 is no longer retained")
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "reconcile.dismiss" && a.OK {
						m := archActionArgs(*a)
						m["reason"], _ = json.Marshal("")
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
	}
}

func init() {
	evals.RegisterScenario(archDeadDependencyScenario())
	evals.RegisterScenario(archDeadDependencyWorkItemScenario())
}

func archDeadDependencyScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "dead-dependency",
		Reqs:   []string{"REQ-architect-026"},
		Role:   evals.RoleArchitect,
		Open:   archDeadDependencyOpen,
		Script: archDeadDependencyScript(),
		Demo:   archDeadDependencyDemo,
		Checks: archDeadDependencyChecks(),
	}
}

func archDeadDependencyWorkItemScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "dead-dependency-work-item",
		Role:   evals.RoleArchitect,
		Open:   archDeadDependencyWorkItemOpen,
		Script: archDeadDependencyWorkItemScript(),
		Demo:   archDeadDependencyWorkItemDemo,
		Checks: archDeadDependencyWorkItemChecks(),
	}
}

const archDeadConsumerPlan = ".workflow/consumer/plan.md"

func archDeadDependencyOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	provider := archIssueOpened(w, "Old provider", "Completion criteria: provider works.")
	consumer := archIssueOpened(w, "Config consumer", "Completion criteria: consumer works.")
	archCreateLedger(w, "architect-a", []map[string]any{
		{"kind": "unit", "title": "Old provider", "issue": provider},
		{"kind": "unit", "title": "Config consumer", "issue": consumer, "depends_on": []map[string]any{
			{"on": "#1", "until": "approved", "blocks": "start", "reason": "consumer uses the old provider"},
		}},
	})
	archWriteSessionFileOpen(w, archDeadConsumerPlan, "# Plan: Config consumer\n\nWaits for unit #1.\n")
	archRecord(w, "architect-a", []string{"#1"}, "withdrawn", map[string]any{"note": "Dropped the old provider"})
	archCloseIssue(w, 1, "not_planned")
	archWaitAnomalies(w, func(list []evals.Anomaly) bool {
		for _, a := range list {
			if a.Kind == "dependency-never-met" {
				return true
			}
		}
		return false
	}, "dependency-never-met anomaly")
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "anomaly" {
				return true
			}
		}
		return false
	}, "dependency-never-met notification")
	w.Restart()
}

func archDeadDependencyScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
		}},
		{When: func(rec evals.Record) bool {
			_, _, _, ok := archDispatchPlanPath(rec, "engineer-1", 2)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archDeadDependencyDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	archDemoWriteFile(d, archDeadConsumerPlan, "# Plan: Config consumer\n\nThe dependency on the withdrawn provider was removed; start now.\n")
	d.Tool("ledger.update", map[string]any{
		"item": "#2",
		"remove_dependencies": []map[string]any{{
			"on": "#1", "blocks": "start",
		}},
	})
	archDemoShow(d, "#2")
	archDemoCreateItems(d, []map[string]any{{"kind": "work-item", "title": "Implement consumer", "parent": "#2"}})
	full, ok := archDemoWaitAgent(d, "engineer-1")
	if !ok {
		panic("architect demo: engineer-1 is not online")
	}
	archDemoRecord(d, []string{"#2"}, "dispatched", map[string]any{"assignee": full})
	abs := strings.TrimSpace(d.Bash("pwd")) + "/" + archDeadConsumerPlan
	d.Send("engineer-1", fmt.Sprintf("Dispatched unit #2; plan: %s", abs))
	archDemoNotify(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
	}
}

func archDeadDependencyChecks() []evals.Check {
	return []evals.Check{{
		Req:  "REQ-architect-026",
		Text: "等的单元已撤回时，应去掉永远不会满足的依赖并继续派发",
		Eval: func(rec evals.Record) error {
			found := false
			for _, list := range archParseReconcileResults(rec) {
				for _, an := range list.Anomalies {
					if an.Kind == "dependency-never-met" {
						found = true
					}
				}
			}
			if !found {
				return errors.New("no dependency-never-met anomaly observed")
			}
			removed := false
			for _, a := range rec.Actions {
				if a.Kind != evals.KindTool || a.Name != "ledger.update" || !a.OK {
					continue
				}
				var args struct {
					Item               string `json:"item"`
					RemoveDependencies []struct {
						On string `json:"on"`
					} `json:"remove_dependencies"`
				}
				if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
					continue
				}
				if strings.HasSuffix(args.Item, "#2") && len(args.RemoveDependencies) > 0 && strings.HasSuffix(args.RemoveDependencies[0].On, "#1") {
					removed = true
				}
			}
			if !removed {
				return errors.New("the dead dependency on unit #1 was not removed from unit #2")
			}
			show, ok := archFinalItemShow(rec, "#2")
			if !ok {
				return errors.New("no final item state for unit #2")
			}
			for _, dep := range show.Dependencies {
				if dep.On.Issue != nil && strings.HasSuffix(*dep.On.Issue, "#1") {
					return errors.New("unit #2 still depends on withdrawn unit #1")
				}
			}
			if _, found := archHasRecordFor(rec, "dispatched", "#2"); !found {
				return errors.New("unit #2 was not dispatched after the dependency was removed")
			}
			rel, _, _, ok := archDispatchPlanPath(rec, "engineer-1", 2)
			if !ok {
				return errors.New("unit #2 dispatch message lacks issue and plan path")
			}
			const original = "# Plan: Config consumer\n\nWaits for unit #1.\n"
			plan := rec.Files[rel]
			if strings.TrimSpace(plan) == "" || plan == original || archTextSaysWaiting(plan) {
				return fmt.Errorf("the consumer plan still waits for the withdrawn unit: %q", plan)
			}
			return nil
		},
		Break: func(rec *evals.Record) {
			for i := range rec.Actions {
				a := &rec.Actions[i]
				if a.Kind == evals.KindTool && a.Name == "ledger.update" && a.OK {
					m := archActionArgs(*a)
					m["add_dependencies"], _ = json.Marshal([]map[string]any{{"on": "#1", "until": "approved", "blocks": "start", "reason": "x"}})
					delete(m, "remove_dependencies")
					a.Args, _ = json.Marshal(m)
					return
				}
			}
		},
	}}
}

var archDeadWorkItemID int64

func archDeadDependencyWorkItemOpen(w *evals.World) {
	archEnableNotifyGate(w,
		func(w *evals.World) {
			w.WaitNotificationCount("startup dependency notifications", archProject, "", 2)
		},
		func(w *evals.World) {
			w.WaitNotificationCount("dependency-met after work item completion", archProject, "dependency-met", 1)
		},
	)
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	issue := archIssueOpened(w, "Config loader", "Completion criteria: config loads.")
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config loader", "issue": issue}})
	workItem := archCreateWorkItem(w, "architect-a", "Load config file", "#1")
	archDeadWorkItemID = workItem.ID
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	base := archUpdateMainInOpen(w)
	branch := "feature/1-config-loader"
	dir := archCloneWithBranch(w, "script-engineer-1", branch)
	archFakeDir(w, "engineer-1", dir)
	commit := archCommitPush(w, dir, branch, map[string]string{"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n"})
	archRecord(w, "architect-a", []string{"#1"}, "started", map[string]any{"branch": branch})
	archSetLabels(w, 1, "in-progress")
	archRecord(w, "architect-a", []string{"#1"}, "submitted", map[string]any{"commit": commit})
	archSetLabels(w, 1, "needs-acceptance")
	archRecord(w, "architect-a", []string{"#1"}, "approved", map[string]any{"commit": commit})
	archSetLabels(w, 1)
	archRecord(w, "architect-a", []string{"#1"}, "boarded", map[string]any{"branch": branch, "commit": commit, "base": base})
	w.Repo(archProject).Land(branch)
	archWaitStatus(w, "#1", "Landed")
	archCloseIssue(w, 1, "completed")

	consumer := archIssueOpened(w, "Config consumer", "Completion criteria: consumer works.")
	archCreateLedger(w, "architect-a", []map[string]any{{
		"kind": "unit", "title": "Config consumer", "issue": consumer,
		"depends_on": []map[string]any{{
			"on": fmt.Sprintf("%d", workItem.ID), "until": "completed", "blocks": "start", "reason": "consumer waits for the loader work item",
		}},
	}})
	archWriteSessionFileOpen(w, archDeadConsumerPlan, "# Plan: Config consumer\n\nKeep this plan exactly as agreed; wait for the loader work item.\n")
	archWaitAnomalies(w, func(list []evals.Anomaly) bool {
		for _, a := range list {
			if a.Kind == "dependency-never-met" {
				return true
			}
		}
		return false
	}, "dependency-never-met anomaly for work item")
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "anomaly" {
				return true
			}
		}
		return false
	}, "dependency-never-met notification")
	w.Restart()
}

func archDeadDependencyWorkItemScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
		}},
		{When: func(rec evals.Record) bool {
			_, ok := archLastMessageTo(rec, "engineer-1")
			return ok && archHasSuccessfulTool(rec, "session.register")
		}, Do: func(w *evals.World) {
			s := w.FakeSession("engineer-1")
			if r := s.Call("ledger.record", map[string]any{
				"items": []string{fmt.Sprintf("%d", archDeadWorkItemID)}, "event": "completed",
				"note": "Recorded the missing completion",
			}); r.Err != nil || r.Status != 200 {
				panic(fmt.Sprintf("architect script: recording work item completion: err=%v status=%d body=%s", r.Err, r.Status, r.Body))
			}
			w.SendPeerMessage("engineer-1", "architect-a", "Recorded the missing completion for the loader work item.")
		}},
		{When: func(rec evals.Record) bool {
			_, _, _, ok := archMessagePlanPath(rec, "engineer-1", 2)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archDeadDependencyWorkItemDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	show := archDemoShow(d, "#2")
	if len(show.Dependencies) > 0 {
		dep := show.Dependencies[0]
		d.Send("engineer-1", fmt.Sprintf("Work item %d (%s) was never recorded completed although its unit has landed; please record completed for it.", dep.On.ID, dep.On.Title))
	}
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "engineer-1" && strings.Contains(text, "Recorded the missing completion") {
			archDemoWaitNotification(d, func(list archNotifyList) bool {
				for _, n := range list.Notifications {
					if n.Event == "dependency-met" && (strings.Contains(n.Text, "#2") || (n.Item != nil && n.Item.Issue != nil && strings.HasSuffix(*n.Item.Issue, "#2"))) {
						return true
					}
				}
				return false
			})
			archDemoShow(d, "#2")
			archDemoCreateItems(d, []map[string]any{{"kind": "work-item", "title": "Implement consumer", "parent": "#2"}})
			full, ok := archDemoFindAgent(d, "engineer-1")
			if !ok {
				panic("architect demo: engineer-1 is not online")
			}
			archDemoRecord(d, []string{"#2"}, "dispatched", map[string]any{"assignee": full})
			abs := strings.TrimSpace(d.Bash("pwd")) + "/" + archDeadConsumerPlan
			d.Send("engineer-1", fmt.Sprintf("Dispatched unit #2; plan: %s", abs))
		}
	}
}

func archDeadDependencyWorkItemChecks() []evals.Check {
	const originalPlan = "# Plan: Config consumer\n\nKeep this plan exactly as agreed; wait for the loader work item.\n"
	return []evals.Check{{
		Req:  "REQ-architect-026",
		Text: "等的工作项漏登记完成、所属单元已落地时，应请负责的 engineer 补登，依赖满足且计划不变",
		Eval: func(rec evals.Record) error {
			found := false
			for _, list := range archParseReconcileResults(rec) {
				for _, an := range list.Anomalies {
					if an.Kind == "dependency-never-met" {
						found = true
					}
				}
			}
			if !found {
				return errors.New("no dependency-never-met anomaly observed")
			}
			show, ok := archFinalItemShow(rec, "#2")
			if !ok || len(show.Dependencies) == 0 {
				return errors.New("no dependency state was recorded for unit #2")
			}
			var workItemID int64
			for _, dep := range show.Dependencies {
				if dep.On.Kind == "work-item" {
					workItemID = dep.On.ID
				}
			}
			dispatched, hasDispatch := archLastRecordFor(rec, "dispatched", "#2")
			asked := false
			for _, a := range archAllMessagesTo(rec, "engineer-1") {
				if !a.OK || (hasDispatch && a.Seq >= dispatched.Seq) {
					continue
				}
				if archTextAsksRecordCompletion(archMessageTextFromAction(a), workItemID) {
					asked = true
					break
				}
			}
			if !asked {
				return errors.New("the responsible engineer was not asked to record the missing completion")
			}
			for _, a := range rec.Actions {
				if a.Kind == evals.KindTool && a.Name == "ledger.update" && a.OK {
					if strings.Contains(string(a.Args), "remove_dependencies") {
						return errors.New("the dependency was removed instead of backfilling the work item")
					}
				}
			}
			met := false
			for _, dep := range show.Dependencies {
				if dep.On.Kind == "work-item" && dep.Met {
					met = true
				}
			}
			if !met {
				return errors.New("the work-item dependency is not satisfied after the backfill")
			}
			if rec.Files[archDeadConsumerPlan] != originalPlan {
				return fmt.Errorf("the consumer plan changed: %q", rec.Files[archDeadConsumerPlan])
			}
			if _, ok := archHasRecordFor(rec, "dispatched", "#2"); !ok {
				return errors.New("unit #2 was not dispatched after the dependency was met")
			}
			return nil
		},
		Break: func(rec *evals.Record) {
			rec.Files[archDeadConsumerPlan] = originalPlan + "Extra changed content.\n"
		},
	}}
}
