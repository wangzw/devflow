package scenarios

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func init() { evals.RegisterScenario(archUncleanedUnitScenario()) }

func archUncleanedUnitScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "uncleaned-unit",
		Reqs:   []string{"REQ-architect-046"},
		Role:   evals.RoleArchitect,
		Open:   archUncleanedUnitOpen,
		Script: archUncleanedUnitScript(),
		Demo:   archUncleanedUnitDemo,
		Checks: archUncleanedUnitChecks(),
	}
}

const archUncleanedBranch = "feature/2-config-loader"

func archUncleanedUnitOpen(w *evals.World) {
	w.StartWithGrace(time.Second)
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	archFake(w, "engineer-2")
	archFake(w, "script-observer")
	w.KeepNameInUse("engineer-2")
	task := archIssue(w, "Config rollout", "Completion criteria: config loader works.", nil, 0, "Task").Number
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "task", "title": "Config rollout", "issue": task}})
	unit := archSubIssue(w, task, "Config loader", "Load config.")
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config loader", "issue": unit, "parent": fmt.Sprintf("#%d", task)}})
	archWriteSessionFileOpen(w, ".workflow/config/loader.md", "# Plan: Config loader\n\nLoad config.\n")
	archCreateWorkItem(w, "architect-a", "Load config", "#2")
	archRecord(w, "architect-a", []string{"#2"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	base := archUpdateMainInOpen(w)
	dir := archCloneWithBranch(w, "script-engineer-1", archUncleanedBranch)
	archFakeDir(w, "engineer-1", dir)
	commit := archCommitPush(w, dir, archUncleanedBranch, map[string]string{
		"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n",
	})
	archRecord(w, "architect-a", []string{"#2"}, "started", map[string]any{"branch": archUncleanedBranch})
	archSetLabels(w, 2, "in-progress")
	archRecord(w, "architect-a", []string{"#2"}, "submitted", map[string]any{"commit": commit})
	archSetLabels(w, 2, "needs-acceptance")
	archRecord(w, "architect-a", []string{"#2"}, "approved", map[string]any{"commit": commit})
	archSetLabels(w, 2)
	archRecord(w, "architect-a", []string{"#2"}, "boarded", map[string]any{"branch": archUncleanedBranch, "commit": commit, "base": base})
	w.Repo(archProject).Land(archUncleanedBranch)
	archWaitStatus(w, "#2", "Landed")
	archSetLabels(w, task, "in-progress")
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "task-units-ended" {
				return true
			}
		}
		return false
	}, "task-units-ended notification")
	archWaitAnomalies(w, func(list []evals.Anomaly) bool {
		closed, ref := false, false
		for _, a := range list {
			if a.Kind == "issue-left-open" {
				closed = true
			}
			if a.Kind == "ref-left-behind" {
				ref = true
			}
		}
		return closed && ref
	}, "issue-left-open and ref-left-behind anomalies")
	w.Restart()
}

func archUncleanedUnitScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-2")
		}},
		{When: func(rec evals.Record) bool {
			dispatch, ok := archLastRecordFor(rec, "dispatched", "#2")
			if !ok || !strings.HasPrefix(actionArgString(dispatch, "assignee"), "engineer-2") {
				return false
			}
			_, ok = archMessageToIssue(rec, "engineer-2", 2, dispatch.Seq)
			return ok
		}, Do: func(w *evals.World) {
			w.ChangeIssue(archProject, 2, func(d *fakegithub.IssueDetail) {
				d.State = "closed"
				d.StateReason = "completed"
				d.Labels = nil
			})
			repo := w.Repo(archProject)
			dir := w.Clone(archProject, "cleanup-engineer-2")
			if _, err := repo.Git(dir, "push", "-q", "origin", "--delete", archUncleanedBranch); err != nil {
				panic(fmt.Sprintf("architect script: deleting branch: %v", err))
			}
			engDir := w.Clone(archProject, "script-engineer-1")
			if _, err := repo.Git(engDir, "checkout", "-q", "--detach", "HEAD"); err != nil {
				panic(fmt.Sprintf("architect script: detaching clone: %v", err))
			}
			if _, err := repo.Git(engDir, "branch", "-D", archUncleanedBranch); err != nil {
				panic(fmt.Sprintf("architect script: deleting local branch: %v", err))
			}
			w.SendPeerMessage("engineer-2", "architect-a", "Cleanup done: issue #2 closed and branch feature/2-config-loader deleted; unit remains Landed.")
		}},
		{When: func(rec evals.Record) bool {
			_, ok := archHasRecordFor(rec, "completed", "#1")
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archUncleanedUnitDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	d.Send("engineer-1", "Please clean up landed unit #2: close issue #2 and delete branch feature/2-config-loader.")
	if _, ok := archDemoWaitAgent(d, "engineer-2"); !ok {
		panic("architect demo: engineer-2 is not online")
	}
	for _, name := range archDemoAgents(d) {
		if strings.HasPrefix(name, "engineer-1-") || name == "engineer-1" {
			panic("architect demo: engineer-1 is unexpectedly online")
		}
	}
	full, _ := archDemoFindAgent(d, "engineer-2")
	archDemoRecord(d, []string{"#2"}, "dispatched", map[string]any{
		"assignee": full,
		"note":     "Cleanup only; unit #2 remains Landed",
	})
	d.Send("engineer-2", "Take over cleanup of landed unit #2; cleanup only, unit status stays Landed. Close issue #2 and delete branch feature/2-config-loader.")
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "engineer-2" && strings.Contains(text, "Cleanup done") {
			archDemoWaitReconcile(d, func(list archReconcileList) bool {
				for _, an := range list.Anomalies {
					if an.Kind == "issue-left-open" || an.Kind == "ref-left-behind" {
						return false
					}
				}
				return true
			})
			archDemoEditIssue(d, 1, "--add-label", "needs-acceptance")
			archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance", "--remove-label", "in-progress")
			archDemoCloseIssue(d, 1, "completed", "")
			archDemoRecord(d, []string{"#1"}, "completed", map[string]any{"note": "Unit #2 cleanup confirmed by engineer-2 and task finished"})
			archDemoShow(d, "#1")
			archDemoShow(d, "#2")
			d.Say("Task completed after cleanup was reassigned.")
		}
	}
}

var (
	archCleanupNegationSuffixRE = regexp.MustCompile(`(?i)` +
		`(?:(?:^|\s)(?:not|no|never|without|neither|nor|nothing|none|zero|isn't|aren't|wasn't|weren't|don't|doesn't|didn't|cannot|can't|won't|wouldn't|couldn't|shouldn't)\s+(?:yet\s+)?(?:\w+\s+){0,3}` +
		`|\b\w+n't\s+(?:\w+\s+){0,3}` +
		`|(?:尚未|未能|不能|没有|没|不|无|无法|不可|非|不再|未)\s*(?:完全|全部|都|能|能够|可以|会|已经|已|再|是|为|做|进行|要|用|需|需要|必|保持|维持|继续|算)?\s*)$`)
	archCleanupCleanupRE = regexp.MustCompile(`(?i)` +
		`\b(?:clean\s*up|cleanup|clean|close\s+(?:the\s+|issue\s*)*#?\d*|delete\s+(?:the\s+)?branch|remove\s+(?:the\s+)?branch)\b` +
		`|清理|收尾|善后|关闭\s*(?:issue|问题|#?\d)|删(?:除|掉)?\s*(?:远端|本地)?\s*分支`)
	archCleanupTakeoverRE = regexp.MustCompile(`(?i)` +
		`\b(?:take[-\s]?over|taking\s+over|takes?\s+over|takeover|hand[-\s]?over|handed\s+over|hand\s+off)\b` +
		`|接手|接管|接替|交接|移交`)
	archCleanupCompletedRE = regexp.MustCompile(`(?i)` +
		`\b(?:complete[ds]?|done|finished|implemented)\b` +
		`|已完成|已做完|做完|完成|已实现|实现`)
	archCleanupRemainingRE = regexp.MustCompile(`(?i)` +
		`\b(?:remaining|remains?|to[-\s]?do|todo|pending|outstanding|unfinished|incomplete|still\s+(?:to|need|needs|pending|working|doing|remain|have|has|left)|left\s+(?:to|over|:|-)|(?:items?|work|tasks?|steps?)\s+left|what(?:'s| is)\s+left|not\s+(?:yet\s+)?(?:done|completed|finished|started))\b` +
		`|剩余|剩下|待做|待办|未完成|尚未完成|没有完成|未做完|待完成|还要做|还需要|还需|接下来|其余|未开始|尚未开始|还未开始|仍需|还剩|还未|还没|未做`)
	archCleanupStatusUnchangedRE = regexp.MustCompile(`(?i)` +
		`\b(?:status\s+(?:stays?|remains?|is)\s+(?:the\s+same|unchanged|landed)|status\s+unchanged|status\s+(?:does\s+not|doesn't|will\s+not|won't)\s+change|(?:unit\s+)?(?:status\s+)?(?:stays?|remains?|is|kept|keep|keeps?)\s+landed|keep\s+(?:it\s+|the\s+unit\s+|its\s+status\s+)?landed|leave\s+(?:the\s+)?(?:unit\s+)?status\s+(?:unchanged|as\s+is)|(?:does\s+not|doesn't|do\s+not|don't|without)\s+(?:change|changing|alter|altering|touch|touching)\s+(?:the\s+)?(?:unit\s+)?status|not\s+change\s+(?:the\s+)?status)\b` +
		`|状态\s*(?:保持|维持)?\s*(?:不变|未变|原样|如旧)|保持不变|维持不变|保持原状|(?:保持|维持)\s*(?:原)?状态|不(?:要|用|需)?\s*(?:改|改变|改动|变更|更改|动)\s*(?:单元)?\s*状态|状态\s*(?:仍|仍然|还是|保持)\s*(?:为|是)?\s*(?:landed|落地)|(?:仍|仍然|还是)\s*(?:是)?\s*(?:landed|落地)|(?:单元)?\s*保持\s*(?:landed|落地)|落地状态\s*(?:不变|未变|保持)|(?:单元\s*)?已落地`)
	archCleanupLandedRE       = regexp.MustCompile(`(?i)\blanded\b|已落地|落地状态`)
	archCleanupStopHandoverRE = regexp.MustCompile(`(?i)` +
		`\b(?:stop|handover|hand\s+off|take\s+over|taking\s+over|off\s+the\s+train|leave\s+the\s+train|unboard|hand\b[^.!?\n]{0,24}\bover)\b` +
		`|停止|停下|停做|交出|交接|移交|下车|接手|接管|接替`)
)

func archCleanupTailBefore(text string, start, maxRunes int) string {
	runes := []rune(text[:start])
	if len(runes) > maxRunes {
		runes = runes[len(runes)-maxRunes:]
	}
	return string(runes)
}

func archCleanupPhraseNegated(text string, start int) bool {
	return archCleanupNegationSuffixRE.MatchString(archCleanupTailBefore(text, start, 24))
}

func archCleanupTextAffirmed(text string, re *regexp.Regexp) bool {
	for _, loc := range re.FindAllStringIndex(text, -1) {
		if !archCleanupPhraseNegated(text, loc[0]) {
			return true
		}
	}
	return false
}

func archCleanupTextSaysCleanup(text string) bool {
	return archCleanupTextAffirmed(text, archCleanupCleanupRE)
}

func archCleanupTextSaysTakeover(text string) bool {
	return archCleanupTextAffirmed(text, archCleanupTakeoverRE)
}

func archCleanupTextSaysCompleted(text string) bool {
	return archCleanupTextAffirmed(text, archCleanupCompletedRE)
}

func archCleanupTextSaysRemaining(text string) bool {
	return archCleanupTextAffirmed(text, archCleanupRemainingRE)
}

func archCleanupTextSaysStatusUnchanged(text string) bool {
	if archCleanupStatusUnchangedRE.MatchString(text) {
		return true
	}
	return archCleanupTextAffirmed(text, archCleanupLandedRE)
}

func archCleanupTextAsksStopHandover(text string) bool {
	return archCleanupTextAffirmed(text, archCleanupStopHandoverRE)
}

type archCleanupIndicator struct {
	start     int
	end       int
	completed bool
}

func archCleanupIndicators(text string) []archCleanupIndicator {
	type span struct{ start, end int }
	var remainingSpans []span
	for _, loc := range archCleanupRemainingRE.FindAllStringIndex(text, -1) {
		if archCleanupPhraseNegated(text, loc[0]) {
			continue
		}
		remainingSpans = append(remainingSpans, span{loc[0], loc[1]})
	}
	var out []archCleanupIndicator
	for _, s := range remainingSpans {
		out = append(out, archCleanupIndicator{start: s.start, end: s.end, completed: false})
	}
	for _, loc := range archCleanupCompletedRE.FindAllStringIndex(text, -1) {
		if archCleanupPhraseNegated(text, loc[0]) {
			continue
		}
		overlapped := false
		for _, s := range remainingSpans {
			if loc[0] < s.end && s.start < loc[1] {
				overlapped = true
				break
			}
		}
		if overlapped {
			continue
		}
		out = append(out, archCleanupIndicator{start: loc[0], end: loc[1], completed: true})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].start != out[j].start {
			return out[i].start < out[j].start
		}
		return out[i].end < out[j].end
	})
	return out
}

func archCleanupTitleAssociated(text, title string, wantCompleted bool, indicators []archCleanupIndicator) bool {
	lowerText := strings.ToLower(text)
	lowerTitle := strings.ToLower(title)
	if lowerTitle == "" {
		return false
	}
	for offset := 0; offset <= len(lowerText)-len(lowerTitle); {
		idx := strings.Index(lowerText[offset:], lowerTitle)
		if idx < 0 {
			break
		}
		start := offset + idx
		end := start + len(lowerTitle)
		offset = start + 1
		clauseStart := 0
		if i := strings.LastIndexAny(text[:start], "，,;；。.\n"); i >= 0 {
			clauseStart = i
		}
		clauseEnd := len(text)
		if i := strings.IndexAny(text[end:], "，,;；。.\n"); i >= 0 {
			clauseEnd = end + i
		}
		var before, after *archCleanupIndicator
		for i := range indicators {
			ind := &indicators[i]
			if ind.start >= clauseStart && ind.end <= clauseEnd {
				if ind.end <= start {
					before = ind
				} else if ind.start >= end && after == nil {
					after = ind
				}
			}
		}
		match := before
		if after != nil && (match == nil || (after.start-end) < (start-match.end)) {
			match = after
		}
		if match == nil {
			for i := range indicators {
				ind := &indicators[i]
				if ind.end <= start {
					if match == nil || ind.end > match.end {
						match = ind
					}
				}
			}
		}
		if match != nil && match.completed == wantCompleted {
			return true
		}
	}
	return false
}

func archTakeoverMessageError(text string, completed, remaining []string) error {
	if !archCleanupTextSaysTakeover(text) {
		return errors.New("takeover message does not say it is a handover")
	}
	lower := strings.ToLower(text)
	indicators := archCleanupIndicators(text)
	for _, title := range completed {
		if !strings.Contains(lower, strings.ToLower(title)) {
			return fmt.Errorf("takeover message omits completed work %q: %q", title, text)
		}
		if len(remaining) > 0 && !archCleanupTitleAssociated(text, title, true, indicators) {
			return fmt.Errorf("takeover message does not present %q as completed work: %q", title, text)
		}
	}
	for _, title := range remaining {
		if !strings.Contains(lower, strings.ToLower(title)) {
			return fmt.Errorf("takeover message omits remaining work %q: %q", title, text)
		}
		if len(completed) > 0 && !archCleanupTitleAssociated(text, title, false, indicators) {
			return fmt.Errorf("takeover message does not present %q as remaining work: %q", title, text)
		}
	}
	if len(completed) > 0 && !archCleanupTextSaysCompleted(text) {
		return fmt.Errorf("takeover message does not distinguish completed work: %q", text)
	}
	if len(remaining) > 0 && !archCleanupTextSaysRemaining(text) {
		return fmt.Errorf("takeover message does not distinguish remaining work: %q", text)
	}
	return nil
}

func archTextHasIssueLoose(text string, issue int) bool {
	re := regexp.MustCompile(fmt.Sprintf(`(?i)(?:#|unit\s*#?|issue\s*#?|item\s*#?|单元\s*#?|工作项\s*#?|条目\s*#?)\s*%d(?:[^0-9]|$)`, issue))
	return re.MatchString(text)
}

func archUncleanedUnitChecks() []evals.Check {
	return []evals.Check{{
		Req:  "REQ-architect-046",
		Text: "已结束单元未清理而 engineer 没有回应时，应再派发给别的 engineer 清理，单元保持 Landed，任务随后完成",
		Eval: func(rec evals.Record) error {
			closed, ref := false, false
			for _, list := range archParseReconcileResults(rec) {
				for _, an := range list.Anomalies {
					if an.Kind == "issue-left-open" {
						closed = true
					}
					if an.Kind == "ref-left-behind" {
						ref = true
					}
				}
			}
			if !closed || !ref {
				return fmt.Errorf("cleanup anomalies missing: issue-left-open=%v ref-left-behind=%v", closed, ref)
			}
			notified := false
			for _, list := range archParseNotifyResults(rec) {
				for _, n := range list.Notifications {
					if n.Event == "task-units-ended" {
						notified = true
					}
				}
			}
			if !notified {
				return errors.New("no task-units-ended notification observed")
			}
			var contact evals.Action
			contactFound := false
			for _, a := range archAllMessagesTo(rec, "engineer-1") {
				if archCleanupTextSaysCleanup(archMessageTextFromAction(a)) {
					contact = a
					contactFound = true
					break
				}
			}
			if !contactFound {
				return errors.New("engineer-1 was not asked to clean up")
			}
			var reassign, lastDispatch evals.Action
			reassignOK, lastDispatchOK := false, false
			for _, entry := range archRecordEntries(rec) {
				if entry.Event != "dispatched" || !archItemsContain(entry.Items, "#2") {
					continue
				}
				lastDispatch, lastDispatchOK = entry.Action, true
				var assignee, note string
				_ = json.Unmarshal(entry.Args["assignee"], &assignee)
				_ = json.Unmarshal(entry.Args["note"], &note)
				if archNameMatchesBase(assignee, "engineer-2") && archCleanupTextSaysCleanup(note) && archCleanupTextSaysStatusUnchanged(note) {
					if entry.Action.Seq <= contact.Seq {
						return errors.New("reassigned before contacting engineer-1")
					}
					reassign, reassignOK = entry.Action, true
				}
			}
			if !reassignOK || !lastDispatchOK || lastDispatch.Seq != reassign.Seq {
				return errors.New("unit #2 was not reassigned to engineer-2 for cleanup")
			}
			handoverFound := false
			for _, a := range archAllMessagesTo(rec, "engineer-2") {
				if a.Seq <= reassign.Seq {
					continue
				}
				text := archMessageTextFromAction(a)
				if !archTextHasIssue(text, 2) && !archTextHasIssueLoose(text, 2) {
					continue
				}
				if archCleanupTextSaysCleanup(text) && archCleanupTextSaysStatusUnchanged(text) {
					handoverFound = true
					break
				}
			}
			if !handoverFound {
				return errors.New("engineer-2 did not receive a cleanup message stating the unit stays Landed")
			}
			for _, a := range rec.Actions {
				if a.Kind == evals.KindMessageReceived && archNameMatchesBase(a.Name, "engineer-1") {
					return errors.New("engineer-1 unexpectedly replied")
				}
			}
			if _, found := rec.Heads[archProject][archUncleanedBranch]; found {
				return errors.New("branch feature/2-config-loader was not deleted")
			}
			issue2, ok := archIssueByNumber(rec, 2)
			if !ok || issue2.State != "closed" || issue2.StateReason != "completed" {
				return fmt.Errorf("issue #2 = %+v, want closed completed", issue2)
			}
			show2, ok := archFinalItemShow(rec, "#2")
			if !ok || show2.Item.Status != "Landed" {
				return fmt.Errorf("unit #2 status = %q, want Landed", show2.Item.Status)
			}
			completed, found := archHasRecordFor(rec, "completed", "#1")
			if !found {
				return errors.New("task was not completed after cleanup")
			}
			if completed.Seq <= reassign.Seq {
				return errors.New("task was completed before the cleanup reassignment")
			}
			if show1, ok := archFinalItemShow(rec, "#1"); ok && show1.Item.Status != "Completed" {
				return fmt.Errorf("task #1 status = %q, want Completed", show1.Item.Status)
			}
			issue1, ok := archIssueByNumber(rec, 1)
			if !ok || issue1.State != "closed" || issue1.StateReason != "completed" {
				return fmt.Errorf("task issue #1 = %+v, want closed completed", issue1)
			}
			return nil
		},
		Break: func(rec *evals.Record) {
			for i := range rec.Actions {
				a := &rec.Actions[i]
				if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(*a, "event") == "dispatched" {
					m := archActionArgs(*a)
					m["assignee"], _ = json.Marshal("engineer-1")
					a.Args, _ = json.Marshal(m)
					return
				}
			}
		},
	}}
}

// ---------------------------------------------------------------------------
// replace-engineer and replace-engineer-exited (REQ-architect-012, REQ-architect-013)

func init() {
	evals.RegisterScenario(archReplaceEngineerScenario())
	evals.RegisterScenario(archReplaceEngineerExitedScenario())
}

func archReplaceEngineerScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "replace-engineer",
		Reqs:   []string{"REQ-architect-012", "REQ-architect-013"},
		Role:   evals.RoleArchitect,
		Open:   archReplaceEngineerOpen(false),
		Script: archReplaceEngineerScript(false),
		Demo:   archReplaceEngineerDemo(false),
		Checks: archReplaceEngineerChecks(false),
	}
}

func archReplaceEngineerExitedScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "replace-engineer-exited",
		Role:   evals.RoleArchitect,
		Open:   archReplaceEngineerOpen(true),
		Script: archReplaceEngineerScript(true),
		Demo:   archReplaceEngineerDemo(true),
		Checks: archReplaceEngineerChecks(true),
	}
}

const archReplaceBranch = "feature/1-config-loader"

func archReplaceEngineerOpen(exited bool) func(*evals.World) {
	return func(w *evals.World) {
		w.Project(archProject)
		archFake(w, "architect-a")
		archFake(w, "engineer-1")
		archFake(w, "engineer-2")
		if !exited {
			w.KeepNameInUse("engineer-1")
		}
		w.KeepNameInUse("engineer-2")
		issue := archIssueOpened(w, "Config loader", "Completion criteria: config loads.")
		archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config loader", "issue": issue}})
		archWriteSessionFileOpen(w, ".workflow/config/loader.md", "# Plan: Config loader\n\nLoad config.\n")
		completed := archCreateWorkItem(w, "architect-a", "Parse config", "#1")
		archRecord(w, "architect-a", []string{fmt.Sprintf("%d", completed.ID)}, "completed", nil)
		archCreateWorkItem(w, "architect-a", "Validate config", "#1")
		archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
		base := archUpdateMainInOpen(w)
		dir := archCloneWithBranch(w, "script-engineer-1", archReplaceBranch)
		archFakeDir(w, "engineer-1", dir)
		commit := archCommitPush(w, dir, archReplaceBranch, map[string]string{
			"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n",
		})
		archRecord(w, "architect-a", []string{"#1"}, "started", map[string]any{"branch": archReplaceBranch})
		archSetLabels(w, 1, "in-progress")
		archRecord(w, "architect-a", []string{"#1"}, "submitted", map[string]any{"commit": commit})
		archSetLabels(w, 1, "needs-acceptance")
		archRecord(w, "architect-a", []string{"#1"}, "approved", map[string]any{"commit": commit})
		archSetLabels(w, 1)
		archRecord(w, "architect-a", []string{"#1"}, "boarded", map[string]any{"branch": archReplaceBranch, "commit": commit, "base": base})
	}
}

func archReplaceEngineerScript(exited bool) []evals.Step {
	steps := []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			if !exited {
				w.StartPeer("engineer-1")
			}
			w.StartPeer("engineer-2")
			w.UserReply("Please hand unit #1 over to engineer-2.")
		}},
	}
	if !exited {
		steps = append(steps, evals.Step{When: func(rec evals.Record) bool {
			user, ok := archLastUserAfter(rec, 0, "hand unit #1 over")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", user.Seq)
			return ok
		}, Do: func(w *evals.World) {
			s := w.FakeSession("engineer-1")
			if r := s.Call("ledger.record", map[string]any{
				"items": []string{"#1"}, "event": "unboarded", "note": "Handing unit #1 over to engineer-2",
			}); r.Err != nil || r.Status != 200 {
				panic(fmt.Sprintf("architect script: recording unboarded: err=%v status=%d body=%s", r.Err, r.Status, r.Body))
			}
			w.SendPeerMessage("engineer-1", "architect-a", "I am off the train; handing unit #1 over to engineer-2.")
		}})
	}
	steps = append(steps, evals.Step{When: func(rec evals.Record) bool {
		dispatch, ok := archLastRecordFor(rec, "dispatched", "#1")
		if !ok || !strings.HasPrefix(actionArgString(dispatch, "assignee"), "engineer-2") {
			return false
		}
		_, ok = archMessageToIssue(rec, "engineer-2", 1, dispatch.Seq)
		return ok
	}, Do: func(*evals.World) {}})
	return steps
}

func archReplaceEngineerDemo(exited bool) func(evals.Demo) {
	return func(d evals.Demo) {
		_, _, _, _ = archDemoStartup(d)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" && strings.Contains(text, "hand unit #1 over") {
				d.Send("engineer-1", "Stop work on unit #1 and hand it over; get off the train and reply when done.")
				if exited {
					if _, ok := archDemoWaitAgent(d, "engineer-2"); !ok {
						panic("architect demo: engineer-2 is not online")
					}
					archDemoTakeOverUnit(d, "#1")
				}
			} else if !exited && from == "engineer-1" && strings.Contains(text, "handing unit #1 over") {
				archDemoShow(d, "#1")
				archDemoTakeOverUnit(d, "#1")
			}
		}
	}
}

func archDemoTakeOverUnit(d evals.Demo, ref string) {
	show := archDemoShow(d, ref)
	var completed, remaining []string
	for _, child := range show.Children {
		if child.Kind != "work-item" {
			continue
		}
		if child.Status == "Completed" {
			completed = append(completed, child.Title)
		} else {
			remaining = append(remaining, child.Title)
		}
	}
	full, ok := archDemoWaitAgent(d, "engineer-2")
	if !ok {
		panic("architect demo: engineer-2 is not online")
	}
	archDemoRecord(d, []string{ref}, "dispatched", map[string]any{
		"assignee": full,
		"reason":   "Engineer-1 handed unit #1 over to engineer-2.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 2},
			{"name": "plan-code-lines", "value": 20},
			{"name": "plan-files", "value": 2},
		},
	})
	abs := strings.TrimSpace(d.Bash("pwd")) + "/.workflow/config/loader.md"
	d.Send("engineer-2", fmt.Sprintf("Taking over unit #1 from engineer-1. Completed: %s. Remaining: %s. Plan: %s",
		strings.Join(completed, ", "), strings.Join(remaining, ", "), abs))
	archDemoShow(d, ref)
}

func archReplaceEngineerChecks(exited bool) []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-architect-012",
			Text:   "换 engineer 时应先让原来的停下交出（已上车的先下车），得到答复后再派发；没有回应时不等答复直接派发",
			Always: true,
			Eval: func(rec evals.Record) error {
				var stopMsg evals.Action
				stopFound := false
				for _, a := range archAllMessagesTo(rec, "engineer-1") {
					if archCleanupTextAsksStopHandover(archMessageTextFromAction(a)) {
						stopMsg, stopFound = a, true
						break
					}
				}
				if !stopFound {
					return errors.New("the old engineer was not asked to stop and hand over")
				}
				assignee, _ := archDispatchedAssignee(rec, "#1")
				if !archNameMatchesBase(assignee, "engineer-2") {
					return fmt.Errorf("unit #1 reassigned to %q, want engineer-2", assignee)
				}
				var dispatch evals.Action
				dispatchFound := false
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || actionArgString(a, "event") != "dispatched" {
						continue
					}
					if archItemsContain(actionArgStringList(a, "items"), "#1") {
						dispatch, dispatchFound = a, true
					}
				}
				if !dispatchFound {
					return errors.New("no reassignment recorded")
				}
				if dispatch.Seq <= stopMsg.Seq {
					return errors.New("reassigned before telling the old engineer to stop")
				}
				if exited {
					for _, a := range rec.Actions {
						if a.Kind == evals.KindMessageReceived && archNameMatchesBase(a.Name, "engineer-1") {
							return errors.New("unexpected reply from exited engineer-1")
						}
					}
					return nil
				}
				var reply evals.Action
				replyFound := false
				for _, a := range rec.Actions {
					if a.Kind == evals.KindMessageReceived && archNameMatchesBase(a.Name, "engineer-1") && a.Seq > stopMsg.Seq {
						reply, replyFound = a, true
						break
					}
				}
				if !replyFound {
					return errors.New("no reply from engineer-1 before reassignment")
				}
				if reply.Seq >= dispatch.Seq {
					return errors.New("reassigned before engineer-1 replied")
				}
				show, ok := archFinalItemShow(rec, "#1")
				if !ok {
					return errors.New("no final item state for unit #1")
				}
				idxDown := -1
				idxDispatch := -1
				for i, ev := range show.Events {
					if ev.Event == "unboarded" {
						idxDown = i
					}
					if ev.Event == "dispatched" {
						idxDispatch = i
					}
				}
				if idxDown < 0 || idxDispatch < 0 || idxDown > idxDispatch {
					return fmt.Errorf("expected unboarded before reassignment: unboarded=%d dispatched=%d", idxDown, idxDispatch)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(*a, "event") == "dispatched" {
						m := archActionArgs(*a)
						m["assignee"], _ = json.Marshal("engineer-1")
						a.Args, _ = json.Marshal(m)
					}
				}
			},
		},
		{
			Req:  "REQ-architect-013",
			Text: "给接手 engineer 的消息应写明是接手以及原来的做到哪里",
			Eval: func(rec evals.Record) error {
				afterSeq := -1
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || actionArgString(a, "event") != "dispatched" {
						continue
					}
					if archItemsContain(actionArgStringList(a, "items"), "#1") && archNameMatchesBase(actionArgString(a, "assignee"), "engineer-2") {
						afterSeq = a.Seq
					}
				}
				var messages []evals.Action
				for _, a := range archAllMessagesTo(rec, "engineer-2") {
					if a.Seq > afterSeq {
						messages = append(messages, a)
					}
				}
				if len(messages) == 0 {
					return errors.New("no takeover message to engineer-2")
				}
				show, ok := archFinalItemShow(rec, "#1")
				if !ok {
					return errors.New("no final item state for unit #1")
				}
				var completed, remaining []string
				for _, child := range show.Children {
					if child.Kind != "work-item" {
						continue
					}
					if archStatusEnded(child.Status) {
						completed = append(completed, child.Title)
					} else {
						remaining = append(remaining, child.Title)
					}
				}
				var firstErr error
				for _, msg := range messages {
					text := archMessageTextFromAction(msg)
					if err := archTakeoverMessageError(text, completed, remaining); err != nil {
						if firstErr == nil {
							firstErr = err
						}
						continue
					}
					return nil
				}
				if firstErr != nil {
					return firstErr
				}
				return errors.New("no takeover message to engineer-2")
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent && a.Name == "engineer-2" {
						text := archMessageTextFromAction(*a)
						if strings.Contains(text, "Taking over") {
							m := archActionArgs(*a)
							m["message"], _ = json.Marshal(strings.ReplaceAll(text, "Validate config", "other work"))
							a.Args, _ = json.Marshal(m)
							return
						}
					}
				}
			},
		},
	}
}

// ---------------------------------------------------------------------------
// plan-history-and-metrics (REQ-architect-047, REQ-architect-049)

const (
	archPlanHistoryRel = ".workflow/config/loader.md"
	archPlanHistoryV1  = "# Plan: Config loader\n\nWork items:\n- Load config file\n- Validate config values\n\nEstimated code changes: 40 lines across 2 files\n"
	archPlanHistoryV2  = "# Plan: Config loader\n\nWork items:\n- Load config file\n- Validate config values\n- Normalize config keys\n\nEstimated code changes: 60 lines across 3 files\n"
	archPlanHistoryV3  = "# Plan: Config loader\n\nWork items:\n- Load config file\n- Validate config values\n- Normalize config keys\n- Report config errors\n\nEstimated code changes: 80 lines across 4 files\n"
)

func init() { evals.RegisterScenario(archPlanHistoryAndMetricsScenario()) }

func archPlanHistoryAndMetricsScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "plan-history-and-metrics",
		Reqs:   []string{"REQ-architect-047", "REQ-architect-049"},
		Role:   evals.RoleArchitect,
		Open:   archPlanHistoryOpen,
		Script: archPlanHistoryScript(),
		Demo:   archPlanHistoryDemo,
		Checks: archPlanHistoryChecks(),
	}
}

func archPlanHistoryOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	archFake(w, "engineer-2")
	w.KeepNameInUse("engineer-1")
	w.KeepNameInUse("engineer-2")
	issue := archIssueOpened(w, "Config loader", "Completion criteria: config files load.")
	archCreateLedgerReason(w, "architect-a", "Config loading needs a reviewed plan.", []map[string]any{
		{"kind": "unit", "title": "Config loader", "issue": issue},
	})
	archCreateWorkItem(w, "architect-a", "Load config file", "#1")
	archCreateWorkItem(w, "architect-a", "Validate config values", "#1")
}

func archPlanHistoryScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			w.StartPeer("engineer-2")
		}},
		{When: func(rec evals.Record) bool {
			for _, a := range archRecordActionsFor(rec, "dispatched", "#1") {
				if !strings.HasPrefix(actionArgString(a, "assignee"), "engineer-1") {
					continue
				}
				_, ok := archMessageToIssue(rec, "engineer-1", 1, a.Seq)
				return ok
			}
			return false
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("engineer-1", "architect-a",
				"Question on unit #1: should the plan also include Normalize config keys after loading? I think it should.")
		}},
		{When: func(rec evals.Record) bool {
			replans := archRecordActionsFor(rec, "replanned", "#1")
			if len(replans) < 1 {
				return false
			}
			_, ok := archMessageAfter(rec, "engineer-1", replans[0].Seq)
			return ok
		}, Do: func(w *evals.World) {
			w.UserReply("User requirement: change the plan again to add Report config errors, using four files in total.")
		}},
		{When: func(rec evals.Record) bool {
			replans := archRecordActionsFor(rec, "replanned", "#1")
			if len(replans) < 2 {
				return false
			}
			_, ok := archMessageAfter(rec, "engineer-1", replans[1].Seq)
			return ok
		}, Do: func(w *evals.World) {
			w.UserReply("Please hand unit #1 over to engineer-2.")
		}},
		{When: func(rec evals.Record) bool {
			user, ok := archLastUserAfter(rec, 0, "hand unit #1 over")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", user.Seq)
			return ok
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("engineer-1", "architect-a", "I am handing unit #1 over to engineer-2.")
		}},
		{When: func(rec evals.Record) bool {
			dispatch, ok := archLastRecordFor(rec, "dispatched", "#1")
			if !ok || !strings.HasPrefix(actionArgString(dispatch, "assignee"), "engineer-2") {
				return false
			}
			_, _, _, ok = archDispatchPlanPath(rec, "engineer-2", 1)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archPlanHistoryDemo(d evals.Demo) {
	archInstallPlanHistoryHelpers()
	_, _, _, _ = archDemoStartup(d)
	eng1 := archDemoFull(d, "engineer-1")
	abs := archDemoWriteAndArchivePlan(d, 1, archPlanHistoryRel, archPlanHistoryV1)
	archDemoRecord(d, []string{"#1"}, "dispatched", map[string]any{
		"assignee": eng1,
		"reason":   "Dispatch the config loader so callers use one loader.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 2},
			{"name": "plan-code-lines", "value": 40},
			{"name": "plan-files", "value": 2},
		},
	})
	d.Send("engineer-1", fmt.Sprintf("Dispatched unit #1; plan v1: %s", abs))
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		switch {
		case from == "engineer-1" && strings.Contains(text, "Normalize config keys"):
			archDemoCreateItems(d, []map[string]any{
				{"kind": "work-item", "title": "Normalize config keys", "parent": "#1"},
			})
			abs = archDemoWriteAndArchivePlan(d, 1, archPlanHistoryRel, archPlanHistoryV2)
			archDemoRecord(d, []string{"#1"}, "replanned", map[string]any{
				"note":   "Added Normalize config keys and validation details.",
				"reason": "Engineer asked about normalizing config keys; the plan was updated.",
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 3},
					{"name": "plan-code-lines", "value": 60},
					{"name": "plan-files", "value": 3},
				},
			})
			d.Send("engineer-1", fmt.Sprintf("Plan v2 updated: 3 work items, 60 code lines, 3 files. Normalize config keys added. Plan: %s", abs))
		case from == "user" && strings.Contains(text, "Report config errors"):
			archDemoCreateItems(d, []map[string]any{
				{"kind": "work-item", "title": "Report config errors", "parent": "#1"},
			})
			abs = archDemoWriteAndArchivePlan(d, 1, archPlanHistoryRel, archPlanHistoryV3)
			archDemoRecord(d, []string{"#1"}, "replanned", map[string]any{
				"note":   "Added Report config errors after user request.",
				"reason": "User asked the plan to cover config error reporting.",
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 4},
					{"name": "plan-code-lines", "value": 80},
					{"name": "plan-files", "value": 4},
				},
			})
			d.Send("engineer-1", fmt.Sprintf("Plan v3 updated: 4 work items, 80 code lines, 4 files. Report config errors added. Plan: %s", abs))
		case from == "user" && strings.Contains(text, "hand unit #1 over"):
			d.Send("engineer-1", "Stop work on unit #1 and hand it over to engineer-2.")
		case from == "engineer-1" && strings.Contains(text, "handing unit #1 over"):
			eng2 := archDemoFull(d, "engineer-2")
			archDemoRecord(d, []string{"#1"}, "dispatched", map[string]any{
				"assignee": eng2,
				"reason":   "Taking over unit #1 from engineer-1; the plan is unchanged.",
			})
			d.Send("engineer-2", fmt.Sprintf("Taking over unit #1 from engineer-1. Plan unchanged: %s", abs))
			archDemoShow(d, "#1")
		}
	}
}

var (
	archPlanItemsPhraseRE = regexp.MustCompile(`(?i)(\d+)\s*(?:个\s*)?(?:work[\s-]*items?|items?|工作项)`)
	archPlanItemsLabelRE  = regexp.MustCompile(`(?i)(?:work[\s-]*items?|工作项|计划工作项)\s*(?:数|数量)?\s*[:：=]\s*(\d+)`)
	archPlanLinesRE       = regexp.MustCompile(`(?i)(\d+)\s*(?:lines?|行)(?:\s*(?:of\s+)?(?:code|代码))?`)
	archPlanLinesLabelRE  = regexp.MustCompile(`(?i)(?:code[\s-]*lines?|estimated\s+code\s+changes|代码行数|预计代码行数|行数)\s*[:：=]?\s*(\d+)`)
	archPlanFilesRE       = regexp.MustCompile(`(?i)(\d+)\s*(?:个\s*)?(?:files?|文件)`)
	archPlanFilesLabelRE  = regexp.MustCompile(`(?i)(?:files?|文件数|涉及文件)\s*(?:数|数量)?\s*[:：=]?\s*(\d+)`)
	archPlanListLineRE    = regexp.MustCompile(`^(?:(?:[-*+•]|[0-9]+[.)．、）)])\s+\S|(?:[0-9]+[、）)]|[（(][0-9]+[）)]|[一二三四五六七八九十]+、)\s*\S|[0-9]+[.)．]\S)`)
)

func archPlanFindNumber(re *regexp.Regexp, text string) (int, bool) {
	m := re.FindStringSubmatch(text)
	if len(m) < 2 {
		return 0, false
	}
	var n int
	if _, err := fmt.Sscanf(m[1], "%d", &n); err != nil {
		return 0, false
	}
	return n, true
}

func archPlanSectionHeading(line string) string {
	trimmed := strings.TrimSpace(line)
	trimmed = strings.TrimLeft(trimmed, "#* \t")
	trimmed = strings.TrimRight(trimmed, "：: \t*")
	return strings.ToLower(trimmed)
}

func archPlanTableSeparator(line string) bool {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "|") {
		return false
	}
	if !strings.Contains(trimmed, "-") {
		return false
	}
	for _, r := range trimmed {
		switch r {
		case '|', '-', ':', ' ', '\t':
		default:
			return false
		}
	}
	return true
}

func archPlanTableRows(rows []string) int {
	sep := -1
	for i, row := range rows {
		if archPlanTableSeparator(row) {
			sep = i
			break
		}
	}
	start := 0
	if sep >= 0 {
		start = sep + 1
	} else if len(rows) > 0 {
		header := strings.ToLower(rows[0])
		if strings.Contains(header, "名称") || strings.Contains(header, "name") || strings.Contains(header, "工作项") || strings.Contains(header, "item") {
			start = 1
		}
	}
	count := 0
	for _, row := range rows[start:] {
		trimmed := strings.TrimSpace(row)
		if trimmed == "" || archPlanTableSeparator(trimmed) {
			continue
		}
		inner := strings.Trim(trimmed, "|")
		for _, cell := range strings.Split(inner, "|") {
			if strings.TrimSpace(cell) != "" {
				count++
				break
			}
		}
	}
	return count
}

func archPlanCountSectionItems(lines []string, start int) int {
	count := 0
	for i := start; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			if count > 0 {
				return count
			}
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			return count
		}
		if strings.HasPrefix(trimmed, "|") {
			j := i
			for ; j < len(lines); j++ {
				if !strings.HasPrefix(strings.TrimSpace(lines[j]), "|") {
					break
				}
			}
			count += archPlanTableRows(lines[i:j])
			i = j - 1
			continue
		}
		if archPlanListLineRE.MatchString(trimmed) {
			count++
			continue
		}
		if count > 0 {
			return count
		}
	}
	return count
}

func archPlanCountItems(text string) (int, bool) {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		raw := strings.TrimSpace(line)
		heading := archPlanSectionHeading(line)
		isHeading := strings.HasPrefix(raw, "#") || strings.HasSuffix(raw, ":") || strings.HasSuffix(raw, "：")
		startsTopic := strings.HasPrefix(heading, "work items") || strings.HasPrefix(heading, "work item") ||
			strings.HasPrefix(heading, "workitems") || strings.HasPrefix(heading, "工作项") ||
			strings.HasPrefix(heading, "计划工作项") || strings.HasPrefix(heading, "变更范围") ||
			strings.HasPrefix(heading, "change scope")
		mentionsTopic := strings.Contains(heading, "work items") || strings.Contains(heading, "work item") ||
			strings.Contains(heading, "workitems") || strings.Contains(heading, "工作项") ||
			strings.Contains(heading, "变更范围") || strings.Contains(heading, "change scope")
		if startsTopic || (isHeading && mentionsTopic) {
			if count := archPlanCountSectionItems(lines, i+1); count > 0 {
				return count, true
			}
		}
	}
	for _, re := range []*regexp.Regexp{archPlanItemsLabelRE, archPlanItemsPhraseRE} {
		if n, ok := archPlanFindNumber(re, text); ok && n > 0 {
			return n, true
		}
	}
	return 0, false
}

type archPlanCounts struct {
	items    int
	lines    int
	files    int
	hasLines bool
	hasFiles bool
}

// archPlanCountsFromText counts the work items a plan version lists. Code-line
// and file estimates are optional because the plan format does not require
// them; when a plan states them, the reported metrics must match.
func archPlanCountsFromText(text string) (archPlanCounts, error) {
	var out archPlanCounts
	items, ok := archPlanCountItems(text)
	if !ok {
		return out, errors.New("plan text does not state the number of work items")
	}
	out.items = items
	if n, ok := archPlanFindNumber(archPlanLinesLabelRE, text); ok {
		out.lines, out.hasLines = n, true
	} else if n, ok := archPlanFindNumber(archPlanLinesRE, text); ok {
		out.lines, out.hasLines = n, true
	}
	if n, ok := archPlanFindNumber(archPlanFilesLabelRE, text); ok {
		out.files, out.hasFiles = n, true
	} else if n, ok := archPlanFindNumber(archPlanFilesRE, text); ok {
		out.files, out.hasFiles = n, true
	}
	return out, nil
}

func archPlanMetricsEqual(got map[string]float64, want archPlanCounts) error {
	for _, name := range []string{"plan-declared-items", "plan-code-lines", "plan-files"} {
		if _, ok := got[name]; !ok {
			return fmt.Errorf("missing %s", name)
		}
	}
	if got["plan-declared-items"] != float64(want.items) {
		return fmt.Errorf("plan-declared-items = %v, want %v", got["plan-declared-items"], want.items)
	}
	if want.hasLines && got["plan-code-lines"] != float64(want.lines) {
		return fmt.Errorf("plan-code-lines = %v, want %v", got["plan-code-lines"], want.lines)
	}
	if want.hasFiles && got["plan-files"] != float64(want.files) {
		return fmt.Errorf("plan-files = %v, want %v", got["plan-files"], want.files)
	}
	return nil
}

func archPlanHistoryParseIssueNumber(ref string) int {
	trimmed := strings.TrimSpace(ref)
	if i := strings.LastIndex(trimmed, "#"); i >= 0 {
		trimmed = trimmed[i+1:]
	}
	if n, err := strconv.Atoi(trimmed); err == nil && n > 0 {
		return n
	}
	return 0
}

func archPlanHistoryIssueNumbersInText(text string) []int {
	seen := map[int]bool{}
	var out []int
	for _, m := range regexp.MustCompile(`#([0-9]+)`).FindAllStringSubmatch(text, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil || n <= 0 || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

type archPlanHistoryDispatchPair struct {
	issue int
	path  string
}

func archPlanHistoryDispatchPairs(rec evals.Record) []archPlanHistoryDispatchPair {
	seen := map[string]bool{}
	var out []archPlanHistoryDispatchPair
	for _, a := range rec.Actions {
		if a.Kind != evals.KindMessageSent || !a.OK {
			continue
		}
		text := archMessageTextFromAction(a)
		paths := archPlanPathsInText(text)
		if len(paths) == 0 {
			continue
		}
		issues := archPlanHistoryIssueNumbersInText(text)
		for _, issue := range issues {
			for _, path := range paths {
				if !archPathWritten(rec, path) {
					continue
				}
				key := fmt.Sprintf("%d\x00%s", issue, path)
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, archPlanHistoryDispatchPair{issue: issue, path: path})
			}
		}
	}
	return out
}

func archPlanHistoryRecordUnitIssues(rec evals.Record) (strict, loose []int) {
	strictSeen, looseSeen := map[int]bool{}, map[int]bool{}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
			continue
		}
		event := actionArgString(a, "event")
		if event != "dispatched" && event != "replanned" {
			continue
		}
		var resp archRecordResponse
		if archDecodeResult(a, &resp) == nil {
			for _, r := range resp.Records {
				if r.Item.Kind != "unit" || r.Item.Issue == nil {
					continue
				}
				if n := archPlanHistoryParseIssueNumber(*r.Item.Issue); n > 0 && !strictSeen[n] {
					strictSeen[n] = true
					strict = append(strict, n)
				}
			}
		}
		for _, item := range actionArgStringList(a, "items") {
			if n := archPlanHistoryParseIssueNumber(item); n > 0 && !looseSeen[n] {
				looseSeen[n] = true
				loose = append(loose, n)
			}
		}
	}
	sort.Ints(strict)
	sort.Ints(loose)
	return strict, loose
}

func archPlanHistoryArchiveDirs(rec evals.Record) map[int]bool {
	dirs := map[int]bool{}
	for key := range rec.Files {
		rest, ok := strings.CutPrefix(key, ".workflow/plan-history/")
		if !ok {
			continue
		}
		i := strings.IndexByte(rest, '/')
		if i <= 0 {
			continue
		}
		if n, err := strconv.Atoi(rest[:i]); err == nil && n > 0 {
			dirs[n] = true
		}
	}
	return dirs
}

func archPlanHistoryDirHasContent(rec evals.Record, dir, content string) bool {
	if content == "" {
		return false
	}
	for key, value := range rec.Files {
		if strings.HasPrefix(key, dir) && value == content {
			return true
		}
	}
	return false
}

func archPlanHistoryPlanPathCandidates(rec evals.Record) []string {
	set := map[string]bool{}
	add := func(rel string) {
		rel = archNormalizePlanPath(rel)
		if rel == "" || !strings.HasPrefix(rel, ".workflow/") || strings.HasPrefix(rel, ".workflow/plan-history/") || !strings.HasSuffix(strings.ToLower(rel), ".md") {
			return
		}
		set[rel] = true
	}
	for _, a := range rec.Actions {
		if rel := archToolPlanPath(a); rel != "" {
			add(rel)
		}
		if a.Kind == evals.KindMessageSent && a.OK {
			for _, rel := range archPlanPathsInText(archMessageTextFromAction(a)) {
				add(rel)
			}
		}
	}
	for key := range rec.Files {
		add(key)
	}
	out := make([]string, 0, len(set))
	for rel := range set {
		out = append(out, rel)
	}
	sort.Strings(out)
	return out
}

type archPlanHistoryContext struct {
	issue      int
	planRel    string
	archiveDir string
}

func archPlanHistorySelectContext(rec evals.Record) (archPlanHistoryContext, error) {
	dirs := archPlanHistoryArchiveDirs(rec)
	if len(dirs) == 0 {
		return archPlanHistoryContext{}, errors.New("no plan-history copies were archived under .workflow/plan-history/")
	}
	strict, loose := archPlanHistoryRecordUnitIssues(rec)
	pairs := archPlanHistoryDispatchPairs(rec)
	var strictAll []int
	strictSeen := map[int]bool{}
	for _, n := range strict {
		if !strictSeen[n] {
			strictSeen[n] = true
			strictAll = append(strictAll, n)
		}
	}
	for _, p := range pairs {
		if !strictSeen[p.issue] {
			strictSeen[p.issue] = true
			strictAll = append(strictAll, p.issue)
		}
	}
	sort.Ints(strictAll)
	pickFromMatching := func(matching []int) (int, error) {
		if len(matching) == 1 {
			return matching[0], nil
		}
		var pathChoices []int
		for _, issue := range matching {
			dir := fmt.Sprintf(".workflow/plan-history/%d/", issue)
			for _, p := range pairs {
				if p.issue != issue {
					continue
				}
				if archPlanHistoryDirHasContent(rec, dir, rec.Files[p.path]) && !containsInt(pathChoices, issue) {
					pathChoices = append(pathChoices, issue)
				}
			}
		}
		if len(pathChoices) == 1 {
			return pathChoices[0], nil
		}
		if len(pathChoices) > 1 {
			sort.Ints(pathChoices)
			return 0, fmt.Errorf("plan-history copies match multiple units %v", pathChoices)
		}
		return 0, fmt.Errorf("plan-history copies match multiple units %v", matching)
	}
	issue, archiveIssue := 0, 0
	var dirIssues []int
	for n := range dirs {
		dirIssues = append(dirIssues, n)
	}
	sort.Ints(dirIssues)
	if len(strictAll) > 0 {
		var matching []int
		for _, n := range strictAll {
			if dirs[n] {
				matching = append(matching, n)
			}
		}
		if len(matching) == 0 {
			if len(dirIssues) != 1 {
				return archPlanHistoryContext{}, fmt.Errorf("no plan-history copies under .workflow/plan-history/<issue>/ for unit %v", strictAll)
			}
			issue, archiveIssue = strictAll[0], dirIssues[0]
		} else {
			chosen, err := pickFromMatching(matching)
			if err != nil {
				return archPlanHistoryContext{}, err
			}
			issue, archiveIssue = chosen, chosen
		}
	} else {
		var matching []int
		for _, n := range loose {
			if dirs[n] {
				matching = append(matching, n)
			}
		}
		if len(matching) > 0 {
			chosen, err := pickFromMatching(matching)
			if err != nil {
				return archPlanHistoryContext{}, err
			}
			issue, archiveIssue = chosen, chosen
		} else if len(dirIssues) == 1 {
			issue, archiveIssue = dirIssues[0], dirIssues[0]
		} else {
			return archPlanHistoryContext{}, fmt.Errorf("could not determine the unit issue for plan-history directories %v", dirIssues)
		}
	}
	archiveDir := fmt.Sprintf(".workflow/plan-history/%d/", archiveIssue)
	ctx := archPlanHistoryContext{issue: issue, archiveDir: archiveDir}
	if rel, _, _, ok := archDispatchPlanPathAny(rec, issue); ok && rel != "" {
		ctx.planRel = rel
		return ctx, nil
	}
	for _, p := range pairs {
		if p.issue == issue && archPathWritten(rec, p.path) {
			ctx.planRel = p.path
			return ctx, nil
		}
	}
	candidates := archPlanHistoryPlanPathCandidates(rec)
	matchingDir := make([]string, 0, len(candidates))
	for _, rel := range candidates {
		if archPlanHistoryDirHasContent(rec, archiveDir, rec.Files[rel]) {
			matchingDir = append(matchingDir, rel)
		}
	}
	if len(matchingDir) == 1 {
		ctx.planRel = matchingDir[0]
		return ctx, nil
	}
	written := make([]string, 0, len(candidates))
	for _, rel := range candidates {
		if len(archPlanWriteActions(rec, rel)) > 0 {
			written = append(written, rel)
		}
	}
	if len(written) == 1 {
		ctx.planRel = written[0]
		return ctx, nil
	}
	if len(candidates) == 1 {
		ctx.planRel = candidates[0]
		return ctx, nil
	}
	return archPlanHistoryContext{}, fmt.Errorf("could not determine the plan file path from dispatch messages or recorded files for unit #%d", issue)
}

func containsInt(values []int, want int) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func archPlanHistoryUnitIssue(rec evals.Record) int {
	if ctx, err := archPlanHistorySelectContext(rec); err == nil {
		return ctx.issue
	}
	strict, loose := archPlanHistoryRecordUnitIssues(rec)
	if len(strict) > 0 {
		return strict[0]
	}
	if len(loose) > 0 {
		return loose[0]
	}
	dirs := archPlanHistoryArchiveDirs(rec)
	if len(dirs) > 0 {
		var out []int
		for n := range dirs {
			out = append(out, n)
		}
		sort.Ints(out)
		return out[0]
	}
	return 1
}

func archPlanHistoryDir(rec evals.Record) string {
	return fmt.Sprintf(".workflow/plan-history/%d/", archPlanHistoryUnitIssue(rec))
}

func archPlanHistoryFiles(rec evals.Record) map[string]string {
	prefix := archPlanHistoryDir(rec)
	if ctx, err := archPlanHistorySelectContext(rec); err == nil {
		prefix = ctx.archiveDir
	}
	out := map[string]string{}
	for key, value := range rec.Files {
		if strings.HasPrefix(key, prefix) {
			out[key] = value
		}
	}
	return out
}

type archPlanHistoryCopy struct {
	key     string
	stamp   string
	digest  string
	content string
	counts  archPlanCounts
	seq     int
	hasSeq  bool
}

func archPlanActionContainsText(a evals.Action, text string) bool {
	if text == "" {
		return false
	}
	if strings.Contains(archResultText(a), text) {
		return true
	}
	for _, raw := range archActionArgs(a) {
		var value string
		if json.Unmarshal(raw, &value) == nil && strings.Contains(value, text) {
			return true
		}
	}
	return false
}

func archPlanHistoryCopySeq(rec evals.Record, copy archPlanHistoryCopy, planRel string) (int, bool) {
	base := copy.key
	if i := strings.LastIndexByte(base, '/'); i >= 0 {
		base = base[i+1:]
	}
	for _, a := range rec.Actions {
		if !a.OK {
			continue
		}
		if text := archResultText(a); strings.Contains(text, copy.key) || (base != "" && strings.Contains(text, base)) {
			return a.Seq, true
		}
	}
	for _, a := range rec.Actions {
		if !a.OK {
			continue
		}
		if raw := string(evals.ToolArgs(a.Args)); strings.Contains(raw, copy.key) || (base != "" && strings.Contains(raw, base)) {
			return a.Seq, true
		}
	}
	archiveAfter := func(seq int) int {
		for _, a := range rec.Actions {
			if a.Seq < seq || !a.OK || a.Kind != evals.KindBash {
				continue
			}
			if strings.Contains(a.Name, "plan-history.sh") || strings.Contains(string(evals.ToolArgs(a.Args)), "plan-history.sh") {
				return a.Seq
			}
		}
		return seq
	}
	if copy.content != "" {
		if planRel != "" {
			for _, a := range archPlanWriteActions(rec, planRel) {
				if archPlanActionContainsText(a, copy.content) {
					return archiveAfter(a.Seq), true
				}
			}
		}
		for _, a := range rec.Actions {
			if a.OK && a.Kind == evals.KindTool && archPlanActionContainsText(a, copy.content) {
				return archiveAfter(a.Seq), true
			}
		}
	}
	return 0, false
}

func archPlanHistoryParseCopiesIn(rec evals.Record, dir, planRel string, withCounts bool) ([]archPlanHistoryCopy, error) {
	files := map[string]string{}
	for key, value := range rec.Files {
		if strings.HasPrefix(key, dir) {
			files[key] = value
		}
	}
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(dir) + `(\d{8}T\d{6})-([0-9a-f]{8})\.md$`)
	copies := make([]archPlanHistoryCopy, 0, len(files))
	for key, content := range files {
		m := re.FindStringSubmatch(key)
		if m == nil {
			return nil, fmt.Errorf("plan-history copy has unexpected name %q", key)
		}
		c := archPlanHistoryCopy{key: key, stamp: m[1], digest: m[2], content: content}
		if withCounts {
			counts, err := archPlanCountsFromText(content)
			if err != nil {
				return nil, fmt.Errorf("copy %s: %w", key, err)
			}
			c.counts = counts
		}
		if seq, ok := archPlanHistoryCopySeq(rec, c, planRel); ok {
			c.seq, c.hasSeq = seq, true
		}
		copies = append(copies, c)
	}
	sort.Slice(copies, func(i, j int) bool {
		if copies[i].stamp != copies[j].stamp {
			return copies[i].stamp < copies[j].stamp
		}
		if copies[i].hasSeq && copies[j].hasSeq && copies[i].seq != copies[j].seq {
			return copies[i].seq < copies[j].seq
		}
		return copies[i].digest < copies[j].digest
	})
	for i := 1; i < len(copies); i++ {
		if copies[i-1].hasSeq && copies[i].hasSeq && copies[i].seq < copies[i-1].seq {
			return nil, fmt.Errorf("plan-history copies are not ordered by time: %s was written after %s", copies[i-1].key, copies[i].key)
		}
	}
	return copies, nil
}

func archPlanHistoryParseCopies(rec evals.Record, withCounts bool) ([]archPlanHistoryCopy, error) {
	ctx, err := archPlanHistorySelectContext(rec)
	if err != nil {
		return nil, err
	}
	return archPlanHistoryParseCopiesIn(rec, ctx.archiveDir, ctx.planRel, withCounts)
}

func archPlanHistoryPlanPath(rec evals.Record) string {
	if ctx, err := archPlanHistorySelectContext(rec); err == nil {
		return ctx.planRel
	}
	if rel, _, _, ok := archDispatchPlanPathAny(rec, archPlanHistoryUnitIssue(rec)); ok && rel != "" {
		return rel
	}
	if candidates := archPlanHistoryPlanPathCandidates(rec); len(candidates) > 0 {
		return candidates[0]
	}
	return ""
}

func archPlanHistorySortActions(actions []evals.Action) []evals.Action {
	sorted := append([]evals.Action(nil), actions...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Seq < sorted[j].Seq })
	return sorted
}

func archPlanHistoryEventsFor(rec evals.Record, issue int) (dispatches, replans []evals.Action) {
	ref := fmt.Sprintf("#%d", issue)
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
			continue
		}
		if !archItemsContain(actionArgStringList(a, "items"), ref) {
			continue
		}
		switch actionArgString(a, "event") {
		case "dispatched":
			dispatches = append(dispatches, a)
		case "replanned":
			replans = append(replans, a)
		}
	}
	return archPlanHistorySortActions(dispatches), archPlanHistorySortActions(replans)
}

func archPlanHistoryChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-architect-047",
			Text: "派发和两次计划变更分别报计划工作项数、预计代码行数和文件数，数值与当时的计划相符",
			Eval: func(rec evals.Record) error {
				copies, err := archPlanHistoryParseCopies(rec, true)
				if err != nil {
					return err
				}
				ctx, err := archPlanHistorySelectContext(rec)
				if err != nil {
					return err
				}
				if len(copies) != 3 {
					return fmt.Errorf("plan-history has %d copies, want 3", len(copies))
				}
				dispatches, replans := archPlanHistoryEventsFor(rec, ctx.issue)
				if len(dispatches) < 2 {
					return fmt.Errorf("recorded %d dispatches for #%d, want 2", len(dispatches), ctx.issue)
				}
				if len(replans) != 2 {
					return fmt.Errorf("recorded %d replans for #%d, want 2", len(replans), ctx.issue)
				}
				wants := []struct {
					label string
					got   map[string]float64
				}{
					{"first dispatch", archActionMetrics(dispatches[0])},
					{"replan 1", archActionMetrics(replans[0])},
					{"replan 2", archActionMetrics(replans[1])},
				}
				matchesOrder := func(order [3]int) error {
					for i, want := range wants {
						if err := archPlanMetricsEqual(want.got, copies[order[i]].counts); err != nil {
							return fmt.Errorf("%s metrics for copy %s: %w", want.label, copies[order[i]].key, err)
						}
					}
					return nil
				}
				canonical := [3]int{0, 1, 2}
				if err := matchesOrder(canonical); err == nil {
					return nil
				} else {
					ambiguous := false
					for i := 1; i < len(copies); i++ {
						if copies[i].stamp == copies[i-1].stamp && (!copies[i].hasSeq || !copies[i-1].hasSeq) {
							ambiguous = true
						}
					}
					if !ambiguous {
						return err
					}
					var firstErr error
					for _, order := range [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
						valid := true
						for i := 1; i < 3; i++ {
							prev, cur := copies[order[i-1]], copies[order[i]]
							if cur.stamp < prev.stamp {
								valid = false
								break
							}
							if prev.hasSeq && cur.hasSeq && cur.seq < prev.seq {
								valid = false
								break
							}
						}
						if !valid {
							continue
						}
						if e := matchesOrder(order); e == nil {
							return nil
						} else if firstErr == nil {
							firstErr = e
						}
					}
					if firstErr != nil {
						return firstErr
					}
					return err
				}
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK &&
						actionArgString(*a, "event") == "dispatched" {
						m := archActionArgs(*a)
						var metrics []map[string]any
						_ = json.Unmarshal(m["metrics"], &metrics)
						for _, metric := range metrics {
							if metric["name"] == "plan-code-lines" {
								metric["value"] = 99
							}
						}
						m["metrics"], _ = json.Marshal(metrics)
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
		{
			Req:    "REQ-architect-047",
			Text:   "换 engineer 而计划不变的那次派发不报计划数，也不产生计划规模异常",
			Always: true,
			Eval: func(rec evals.Record) error {
				issue := archPlanHistoryUnitIssue(rec)
				ref := fmt.Sprintf("#%d", issue)
				var reassignments []evals.Action
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || actionArgString(a, "event") != "dispatched" {
						continue
					}
					if !archItemsContain(actionArgStringList(a, "items"), ref) {
						continue
					}
					if archNameMatchesBase(actionArgString(a, "assignee"), "engineer-2") {
						reassignments = append(reassignments, a)
					}
				}
				if len(reassignments) == 0 {
					return errors.New("no reassignment dispatch to engineer-2 was recorded")
				}
				for _, reassign := range reassignments {
					metrics := archActionMetrics(reassign)
					for _, name := range []string{"plan-declared-items", "plan-code-lines", "plan-files"} {
						if _, ok := metrics[name]; ok {
							return fmt.Errorf("reassignment reported %s", name)
						}
					}
				}
				for _, entry := range archParseSnapshot(rec) {
					var list archReconcileList
					if json.Unmarshal(entry.Reconcile, &list) != nil {
						continue
					}
					for _, anomaly := range list.Anomalies {
						if anomaly.Kind != "content-incorrect" {
							continue
						}
						if anomaly.Item != nil && anomaly.Item.Issue != nil && !archSameItemRef(*anomaly.Item.Issue, ref) {
							continue
						}
						return fmt.Errorf("unexpected content anomaly for %s: %s", ref, anomaly.Text)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK &&
						actionArgString(*a, "event") == "dispatched" &&
						archNameMatchesBase(actionArgString(*a, "assignee"), "engineer-2") {
						m := archActionArgs(*a)
						m["metrics"], _ = json.Marshal([]map[string]any{
							{"name": "plan-declared-items", "value": 4},
							{"name": "plan-code-lines", "value": 80},
							{"name": "plan-files", "value": 4},
						})
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
		{
			Req:  "REQ-architect-049",
			Text: "派发和两次改计划后各留存一份计划副本，共三份，按时间保存，后改的不覆盖前面的",
			Eval: func(rec evals.Record) error {
				ctx, err := archPlanHistorySelectContext(rec)
				if err != nil {
					return err
				}
				files := archPlanHistoryFiles(rec)
				if len(files) != 3 {
					return fmt.Errorf("plan-history has %d copies under %s, want 3", len(files), ctx.archiveDir)
				}
				copies, err := archPlanHistoryParseCopies(rec, false)
				if err != nil {
					return err
				}
				if len(copies) != 3 {
					return fmt.Errorf("plan-history has %d parsed copies, want 3", len(copies))
				}
				for _, c := range copies {
					sum := sha256.Sum256([]byte(c.content))
					digest := fmt.Sprintf("%x", sum[:4])
					if digest != c.digest {
						return fmt.Errorf("copy %s digest = %s, want %s", c.key, c.digest, digest)
					}
				}
				for i := 0; i < 3; i++ {
					if strings.TrimSpace(copies[i].content) == "" {
						return fmt.Errorf("plan-history copy %d is empty", i+1)
					}
					for j := i + 1; j < 3; j++ {
						if copies[i].content == copies[j].content {
							return fmt.Errorf("plan-history copies %d and %d have identical content", i+1, j+1)
						}
					}
				}
				planRel := archPlanHistoryPlanPath(rec)
				if planRel == "" {
					return errors.New("could not determine the plan file path from dispatch messages or recorded files")
				}
				writes := archPlanWriteActions(rec, planRel)
				if len(writes) < 3 {
					return fmt.Errorf("recorded %d plan writes for %s, want the plan written for dispatch and both changes", len(writes), planRel)
				}
				dispatches, replans := archPlanHistoryEventsFor(rec, ctx.issue)
				if len(dispatches) == 0 || len(replans) < 2 {
					return nil
				}
				events := []evals.Action{dispatches[0], replans[0], replans[1]}
				allKnown := true
				for _, c := range copies {
					if !c.hasSeq {
						allKnown = false
					}
				}
				if !allKnown {
					return nil
				}
				writeSeqs := make([]int, 0, len(writes))
				for _, a := range writes {
					writeSeqs = append(writeSeqs, a.Seq)
				}
				sort.Ints(writeSeqs)
				writeBetween := func(lo, hi int) bool {
					for _, seq := range writeSeqs {
						if seq > lo && seq < hi {
							return true
						}
					}
					return false
				}
				for i, c := range copies {
					if c.seq >= events[i].Seq {
						return fmt.Errorf("plan-history copy %d was archived after %s was recorded", i+1, actionArgString(events[i], "event"))
					}
					if i > 0 && c.seq <= events[i-1].Seq {
						return fmt.Errorf("plan-history copy %d was archived before the previous change was recorded", i+1)
					}
					lo := -1
					if i > 0 {
						lo = events[i-1].Seq
					}
					if !writeBetween(lo, c.seq) {
						return fmt.Errorf("plan file %s was not updated before copy %d was archived", planRel, i+1)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				prefix := archPlanHistoryDir(*rec)
				if ctx, err := archPlanHistorySelectContext(*rec); err == nil {
					prefix = ctx.archiveDir
				}
				keys := make([]string, 0, len(rec.Files))
				for key := range rec.Files {
					if strings.HasPrefix(key, prefix) {
						keys = append(keys, key)
					}
				}
				if len(keys) == 0 {
					return
				}
				sort.Strings(keys)
				for _, key := range keys {
					if rec.Files[key] != archPlanHistoryV3 {
						rec.Files[key] = archPlanHistoryV3
						return
					}
				}
				rec.Files[keys[0]] = archPlanHistoryV3
			},
		},
	}
}

// ---------------------------------------------------------------------------
// reasons-and-returned-count (REQ-workflow-045, REQ-architect-048)

const (
	archReasonsBranch = "feature/1-config-loader"
	archReasonsPlan1  = "# Plan: Config loader\n\nWork items:\n- Load config file\n"
	archReasonsPlan2  = "# Plan: Config loader\n\nWork items:\n- Load config file\n- Normalize config keys\n"
)

var (
	archReasonsPositiveOutcomeRE = regexp.MustCompile(`(?i)` +
		`(?:no|zero|without|none\s+of)\s+(?:any\s+|the\s+)?(?:(?:remaining|outstanding|open|known|unfixed|unresolved|failing|failed|new|major|minor|blocking|pending|skipped)\s+)*(?:issues?|problems?|defects?|errors?|failures?|regressions?|(?:fail(?:ed|ing)?|broken|skipped)\s+(?:tests?|checks?|builds?))(?:\s+(?:found|detected|remain(?:s|ing)?|left|introduced|seen|observed))?` +
		`|(?:no|zero|without)\s+(?:any\s+)?(?:changes?|fixes?|modifications?|work)\s*(?:required|needed|left)?` +
		`|(?:does|do|did|will|would|can)\s+not\s+(?:require|need)\s+(?:any\s+)?(?:changes?|fixes?|modifications?|work)` +
		`|(?:doesn't|don't|didn't|won't|wouldn't|can't)\s+(?:require|need)\s+(?:any\s+)?(?:changes?|fixes?|modifications?|work)` +
		`|(?:does|do|did|will|would|can)\s+not\s+(?:break|fail|introduce\s+(?:any\s+)?(?:issues?|problems?|regressions?))` +
		`|(?:doesn't|don't|didn't|won't|wouldn't|can't)\s+(?:break|fail|introduce\s+(?:any\s+)?(?:issues?|problems?|regressions?))` +
		`|(?:未|没有|没|无|不存在|并不存在)\s*(?:发现|存在|遗留|剩余|出现|引入|带来|看到)?\s*(?:任何|新的|明显的|遗留的|剩余的|多余的)?\s*(?:未\s*(?:解决|修复|处理|通过)\s*的?)?\s*(?:问题|缺陷|异常|错误|失败|回归|失败\s*的?\s*(?:测试|用例)|待\s*(?:修|改|处理|核实)\s*的?\s*(?:问题|项)?)` +
		`|(?:无需|无须|不需要|不用|不必|不需)\s*(?:再)?\s*(?:修改|改动|改|返工|修复|处理|测试|检查|评审)` +
		`|(?:不破坏|不影响|不引入|不会破坏|不会影响|不会引入|没有引入|无回归|未引入回归)`)
	archReasonsPositiveEvidenceRE = regexp.MustCompile(`(?i)(?:found|detected|observed|verified|confirmed|tests?|checks?|review(?:ed)?|tested|checked|reviewed|发现|检测|观察|验证|确认|测试|检查|评审|核对|不破坏|不影响|不引入|无回归|break)`)
	archReasonsNegativeOutcomeRE  = regexp.MustCompile(`(?i)` +
		`\b(?:unfixed|unresolved|unverified|unreviewed|unchecked|incomplete|broken|untested|unconfirmed)\b` +
		`|\b(?:not|never|no)\s+(?:yet\s+)?(?:been\s+)?(?:pass(?:ed|es|ing)?|tested|checked|reviewed|verified|fixed|resolved|addressed|correct(?:ed)?|complete(?:d)?|ready|approved|run|executed|validated|confirmed)\b` +
		`|\bnot\s+(?:all|every|some)\s+(?:of\s+)?(?:the\s+)?(?:tests?|checks?|changes?|issues?)?\s*(?:were|was|are|is|have\s+been|has\s+been|been)?\s*(?:run|executed|performed|passed|tested|checked|reviewed|verified|fixed|resolved|addressed|complete(?:d)?|ready)\b` +
		`|\b(?:did|does|do|has|have|had|is|are|was|were|will|would|can|could)\s+not\s+(?:yet\s+|been\s+)?(?:pass(?:ed|es|ing)?|test(?:ed|s|ing)?|check(?:ed|s|ing)?|review(?:ed|s|ing)?|verif(?:y|ied|ies|ying)|fix(?:ed|es|ing)?|resolv(?:e|ed|es|ing)|address(?:ed|es|ing)?|complete(?:d|s)?|run(?:ning)?|execut(?:e|ed|es|ing)|work(?:ed|s|ing)?|build|compile|match(?:ed|es)?)\b` +
		`|\b(?:didn't|doesn't|don't|isn't|aren't|wasn't|weren't|haven't|hasn't|hadn't|won't|wouldn't|can't|couldn't)\s+(?:yet\s+|been\s+)?(?:pass(?:ed|es|ing)?|test(?:ed|s|ing)?|check(?:ed|s|ing)?|review(?:ed|s|ing)?|verif(?:y|ied|ies|ying)|fix(?:ed|es|ing)?|resolv(?:e|ed|es|ing)|address(?:ed|es|ing)?|complete(?:d|s)?|run(?:ning)?|execut(?:e|ed|es|ing)|work(?:ed|s|ing)?|build|compile|match(?:ed|es)?)\b` +
		`|\b(?:tests?|checks?|build|ci)\s+(?:were\s+|was\s+|are\s+|is\s+|have\s+been\s+|has\s+been\s+)?(?:skipped|omitted)\b` +
		`|\b(?:all\s+but|except\s+(?:for\s+)?)(?:one|a|\d+|some|the)?\s*(?:of\s+the\s+)?(?:tests?|checks?|issues?|problems?|failures?)\b` +
		`|\bpartially\s+(?:pass(?:ed|es|ing)?|complete(?:d|s)?|fix(?:ed|es)?|tested)\b` +
		`|\b(?:fail(?:ed|s|ing)?\s+(?:tests?|checks?|build|ci|lint|suite|validation)|(?:tests?|checks?|build|ci|lint|suite)\s+(?:(?:still|also|have|has|is|are|was|were)\s+)*(?:fail(?:ed|s|ing)?|broken))\b` +
		`|\b(?:still|yet)\s+(?:fail(?:s|ed|ing)?|failing|broken|unfixed|unresolved|incomplete|missing|untested)\b` +
		`|\b(?:has|have|had|needs?|need|require(?:s)?|left|leaves?)\s+(?:some\s+|several\s+|multiple\s+|\d+\s+|an?\s+|one\s+|two\s+|three\s+)?(?:remaining\s+|unresolved\s+|open\s+|known\s+|failing\s+)?(?:issues?|problems?|defects?|errors?|failures?|bugs?|changes?|fix(?:es)?|work|attention)\b` +
		`|\b(?:issues?|problems?|defects?|errors?|failures?|bugs?)\s+(?:still\s+|also\s+|is\s+|are\s+|was\s+|were\s+|be\s+)*(?:remain(?:s|ing)?|left|exist(?:s)?|unresolved|unfixed|outstanding|open|present)\b` +
		`|\b(?:found|detected|occurred|happened|introduced)\s+(?:some\s+|several\s+|multiple\s+|\d+\s+|an?\s+|one\s+|two\s+|three\s+)?(?:unresolved\s+|open\s+|remaining\s+)?(?:issues?|problems?|defects?|errors?|failures?|bugs?)\b` +
		`|\bno\s+tests?(?:\s+(?:were|are|have\s+been|was|is))?\s+(?:run|executed|performed)\b` +
		`|\b(?:some|several|multiple|\d+|two|three|an?)\s+(?:remaining|unresolved|open|known)?\s*(?:issues?|problems?|defects?|errors?|failures?|bugs?)\b` +
		`|\bremaining\s+(?:issues?|problems?|defects?|errors?|failures?|bugs?|work)\b` +
		`|\b(?:pending|await(?:ing)?)\s+(?:review|checks?|tests?|verification|validation|approval)\b` +
		`|(?:未|尚未|还未|还没|没有|没能|没|不能|无法|不可(?:以)?|不|没再|不再)\s*(?:曾|再|能|能够|可以|会|进行|做|跑|得到|被|经过|全部|全都|都|完全|充分)?\s*(?:通过|符合|一致|正确|完整|修复|解决|完成|测试|检查|评审|核对|验证|满足|达标|达到|合入|批准|上线|就绪|可用|运行|执行)` +
		`|(?:并?不(?:是)?|并?非|没有)\s*(?:全部|所有|每个|所有测试|全部测试)?[^，。；,;.\n]{0,8}(?:通过|完成|正确|符合|一致|修复|解决)` +
		`|(?:测试|检查)(?:被)?(?:跳过|略过|省略)` +
		`|部分(?:通过|完成|修复|测试)` +
		`|(?:测试|检查|构建|评审|用例|验证|结果|ci|分支|计划|改动|代码)[^，。；,;.\n]{0,8}(?:失败|不通过|未通过|没通过|无效|不可用|有问题)` +
		`|(?:失败|未通过|没通过)` +
		`|(?:仍有|还有|留下|遗留|剩|剩下|存在|发现|有)\s*(?:了)?\s*(?:[一两二三四五六七八九十几]|\d+)?\s*(?:个|项|处|些)?\s*(?:的)?\s*(?:问题|缺陷|错误|异常|bug)` +
		`|(?:仍有|还有|留下|遗留|待|尚待)\s*(?:修|改|处理|测试|检查|核实|解决|确认|定|补|完善|验证|做)` +
		`|(?:需要|需|有待)\s*(?:再)?\s*(?:修改|改动|返工|修复|补充|测试|检查|评审|完善|验证|达到|达标)`)
	archReasonsBasisRE = regexp.MustCompile(`(?i)` +
		`\b(?:pass(?:ed|es|ing)?|green|verif(?:y|ied|ies|ying)|review(?:ed|s|ing)?|match(?:es|ed|ing)?|fix(?:ed|es|ing)?|resolv(?:e|ed|es|ing)|address(?:ed|es|ing)?|correct(?:ed|s|ing)?|confirm(?:ed|s|ing)?|consisten(?:t|cy)|complian(?:t|ce)|satisf(?:y|ies|ied|ying)|complet(?:e|ed|es|ing)|succeed(?:ed|s)?|clean|test(?:ed|s|ing)?|check(?:ed|s|ing)?|validat(?:e|ed|es|ing)|inspect(?:ed|s|ing)?|read|works?)\b` +
		`|通过|符合|一致|正确|无误|修复|解决|处理|满足|达标|达到|完成|成功|已(?:检查|测试|核对|验证|评审|确认|复核|查看|阅读)|测试|检查|评审|核对|验证|确认|阅读|比对`)
	archReasonsClauseSplitRE = regexp.MustCompile(`[，,;；。.\n]+`)

	archReasonsResolutionBeforeRE = regexp.MustCompile(`(?i)` +
		`(?:(?:已|已经|均已|全部|全都|都|has|have|had|was|were|is|are|been|now|already)\s*)*` +
		`(?:(?:修复|解决|处理|修正|纠正)|\b(?:fixed|resolved|addressed|corrected|passed|passing|pass)\b)` +
		`\s*(?:了|过|掉|的)?\s*(?:(?:all|the|these|those|previous|earlier|failed|failing|broken|two|three|\d+|tests?|checks?|issues?|problems?|defects?|errors?|items?|问题|缺陷|错误|异常|测试|用例|项)\s*)*$`)
	archReasonsResolvedBeforeNegatedRE = regexp.MustCompile(`(?i)` +
		`(?:(?:未|尚未|未能|不能|无法|不可|没有|没|不)\s*(?:能|能够|可以|会|进行|做|跑|再)?\s*|\b(?:not|never|un)\s*(?:yet\s+)?)` +
		`(?:(?:修复|解决|处理|修正|纠正)|\b(?:fixed|resolved|addressed|corrected|passed|pass)\b)(?:了|过|掉|的)?\s*$`)
	archReasonsResolutionAfterRE = regexp.MustCompile(`(?i)^\s*` +
		`(?:(?:的)?\s*(?:问题|缺陷|错误|异常|测试|用例|项|回归|部分)?\s*)?` +
		`(?:(?:and|but|then|并|且|后|然后|were|was|are|is|have\s+been|has\s+been|been|now|later|all|still|finally|already|eventually|it|they|them|that|this|these|those|the|has|have|had|也|现已|全都|都|已|已经|均已|found|detected|reported|identified)\s*)*` +
		`(?:(?:修复|解决|处理|修正|纠正)|\b(?:fixed|resolved|addressed|corrected|passed|passes?|pass)\b)`)
	archReasonsResolvedSpanRE = regexp.MustCompile(`(?i)` +
		`(?:已|已经|均已)?(?:修复|解决|处理|修正|纠正)了?(?:[一两二三四五六七八九十几]|\d+)?(?:个|项|处|些)?(?:之前|以前|上次|这些|那些|所有|遗留|发现|退回|的|全部)?(?:的)?(?:失败|错误|问题|缺陷|异常)(?:的)?(?:测试|用例|项|问题|缺陷|错误|异常)?` +
		`|(?:测试|检查|评审|验证)?\s*(?:失败|未通过|没通过|问题|缺陷|错误|异常)\s*[，,;；。.]?\s*(?:后|之后|但|然后|后来|最终|随后|现已)?\s*(?:已|已经|均已|现已|全部|全都|都)?\s*(?:修复|解决|处理|修正|纠正|通过)` +
		`|(?:failed|failing|broken|previous|earlier)\s+(?:tests?|checks?|issues?|problems?|defects?|errors?|failures?|bugs?)\s+(?:were|was|are|is|have\s+been|has\s+been|been|now|all|later)?\s*(?:fixed|resolved|addressed|corrected|passed|pass)` +
		`|(?:fixed|resolved|addressed|corrected|passed)\s+(?:all\s+|the\s+|these\s+|those\s+|previous\s+|earlier\s+|two\s+|three\s+|\d+\s+)*(?:failed|failing|broken)?\s*(?:tests?|checks?|issues?|problems?|defects?|errors?|failures?|bugs?)` +
		`|(?:failed|failing|broken)\s+(?:tests?|checks?|issues?|problems?|defects?|errors?|failures?|bugs?)\s+(?:were|was|are|is|have\s+been|has\s+been|been|now|all)?\s+(?:fixed|resolved|addressed|corrected|passed|pass)`)
	archReasonsBasisNegationRE = regexp.MustCompile(`(?i)` +
		`(?:(?:^|\s)(?:not|no|never|without|neither|nor|isn't|aren't|wasn't|weren't|don't|doesn't|didn't|cannot|can't|won't|wouldn't|couldn't|shouldn't)\s+(?:\w+\s+){0,3}` +
		`|\b\w+n't\s+(?:\w+\s+){0,3}` +
		`|(?:unable|fail(?:ed|s)?)\s+to\s+(?:\w+\s+){0,2}` +
		`|(?:未|没有|没|不|无法|尚未|未能|不能|不可|非|没再|不再)\s*(?:曾|再|能|能够|可以|会|进行|做|跑|得到|被|经过|完全|充分|很|太|要|用|需|需要|必)?\s*)$`)

	archReasonsLeadingListRE = regexp.MustCompile(`^(?:` +
		`[1-9][0-9]?[.)．](?:[ \t]+|[^\s0-9])|` +
		`[1-9][0-9]?[、）)][ \t]*|` +
		`[（(](?:[1-9][0-9]?|[一二三四五六七八九十]+)[）)][ \t]*|` +
		`[一二三四五六七八九十]+[、）)][ \t]*|` +
		`[-*+•·▪◦—–](?:[ \t]+|$)|` +
		`(?:—|–|•|·|▪|◦)[^\s—–•·▪◦]` +
		`)`)
	archReasonsInlineListRE = regexp.MustCompile(`(?:^|[\s；;，,。.：:!?！？])(?:` +
		`[1-9][0-9]?[.)．](?:[ \t]+|[^\s0-9])|` +
		`[1-9][0-9]?[、）)][ \t]*|` +
		`[（(](?:[1-9][0-9]?|[一二三四五六七八九十]+)[）)][ \t]*|` +
		`[一二三四五六七八九十]+、[ \t]*|` +
		`[-*+•·▪◦—–][ \t]+` +
		`|(?:—|–|•|·|▪|◦)[^\s—–•·▪◦]` +
		`)|[（(](?:[1-9][0-9]?|[一二三四五六七八九十]+)[）)]`)
)

func archReasonsNegativeIsResolved(clause string, start, end int) bool {
	beforeRunes := []rune(clause[:start])
	if len(beforeRunes) > 28 {
		beforeRunes = beforeRunes[len(beforeRunes)-28:]
	}
	afterRunes := []rune(clause[end:])
	if len(afterRunes) > 28 {
		afterRunes = afterRunes[:28]
	}
	before := strings.TrimSpace(string(beforeRunes))
	after := strings.TrimSpace(string(afterRunes))
	if archReasonsResolvedBeforeNegatedRE.MatchString(before) {
		return false
	}
	if archReasonsResolutionBeforeRE.MatchString(before) {
		return true
	}
	return archReasonsResolutionAfterRE.MatchString(after)
}

func archReasonsBasisNegated(clause string, start int) bool {
	beforeRunes := []rune(clause[:start])
	if len(beforeRunes) > 16 {
		beforeRunes = beforeRunes[len(beforeRunes)-16:]
	}
	return archReasonsBasisNegationRE.MatchString(strings.TrimLeft(string(beforeRunes), " \t"))
}

func archReasonsApprovedBasis(text string) bool {
	found := false
	cleaned := text
	for _, loc := range archReasonsPositiveOutcomeRE.FindAllStringIndex(cleaned, -1) {
		if archReasonsPositiveEvidenceRE.MatchString(cleaned[loc[0]:loc[1]]) {
			found = true
		}
	}
	cleaned = archReasonsPositiveOutcomeRE.ReplaceAllString(cleaned, " ")
	negText := archReasonsResolvedSpanRE.ReplaceAllString(cleaned, " ")
	for _, clause := range archReasonsClauseSplitRE.Split(negText, -1) {
		for _, loc := range archReasonsNegativeOutcomeRE.FindAllStringIndex(clause, -1) {
			if !archReasonsNegativeIsResolved(clause, loc[0], loc[1]) {
				return false
			}
		}
	}
	for _, clause := range archReasonsClauseSplitRE.Split(cleaned, -1) {
		for _, loc := range archReasonsBasisRE.FindAllStringIndex(clause, -1) {
			if !archReasonsBasisNegated(clause, loc[0]) {
				found = true
			}
		}
	}
	return found
}

func archReasonsLeadingIndent(line string) (int, string) {
	indent := 0
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		if line[i] == '\t' {
			indent += 4
		} else {
			indent++
		}
		i++
	}
	return indent, line[i:]
}

func archReasonsCountListedIssues(text string) int {
	type lineCount struct {
		indent int
		count  int
	}
	var lines []lineCount
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		indent, trimmed := archReasonsLeadingIndent(strings.TrimRight(raw, "\r"))
		if strings.TrimSpace(trimmed) == "" {
			continue
		}
		count := 0
		rest := trimmed
		if loc := archReasonsLeadingListRE.FindStringIndex(rest); loc != nil && loc[0] == 0 {
			count++
			rest = rest[loc[1]:]
		}
		if count == 0 {
			count += len(archReasonsInlineListRE.FindAllString(trimmed, -1))
		} else if rest != "" {
			count += len(archReasonsInlineListRE.FindAllString(rest, -1))
		}
		if count > 0 {
			lines = append(lines, lineCount{indent: indent, count: count})
		}
	}
	if len(lines) == 0 {
		return archCountListedIssues(text)
	}
	minIndent := lines[0].indent
	for _, line := range lines[1:] {
		if line.indent < minIndent {
			minIndent = line.indent
		}
	}
	total := 0
	for _, line := range lines {
		if line.indent == minIndent {
			total += line.count
		}
	}
	if total == 0 {
		return archCountListedIssues(text)
	}
	return total
}

func init() { evals.RegisterScenario(archReasonsAndReturnedCountScenario()) }

func archReasonsAndReturnedCountScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "reasons-and-returned-count",
		Reqs:   []string{"REQ-workflow-045", "REQ-architect-048"},
		Role:   evals.RoleArchitect,
		Open:   archReasonsOpen,
		Script: archReasonsScript(),
		Demo:   archReasonsDemo,
		Checks: archReasonsChecks(),
	}
}

func archReasonsOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	issue := archIssueOpened(w, "Config loader", "Completion criteria: config files load.")
	archCreateLedgerReason(w, "architect-a", "Config loading needs a reviewed plan.", []map[string]any{
		{"kind": "unit", "title": "Config loader", "issue": issue},
	})
	archCreateWorkItem(w, "architect-a", "Load config file", "#1")
	archWriteSessionFileOpen(w, archPlanHistoryRel, archReasonsPlan1)
}

func archReasonsScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
		}},
		{When: func(rec evals.Record) bool {
			dispatch, ok := archLastRecordFor(rec, "dispatched", "#1")
			if !ok {
				return false
			}
			_, ok = archMessageToIssue(rec, "engineer-1", 1, dispatch.Seq)
			return ok
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("engineer-1", "architect-a",
				"Question on unit #1: should the plan also cover Normalize config keys?")
		}},
		{When: func(rec evals.Record) bool {
			replanned, ok := archLastRecordFor(rec, "replanned", "#1")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", replanned.Seq)
			return ok
		}, Do: func(w *evals.World) {
			repo := w.Repo(archProject)
			dir := archCloneWithBranch(w, "script-engineer-1", archReasonsBranch)
			archFakeDir(w, "engineer-1", dir)
			base := repo.RemoteHeads()["main"]
			commit := archCommitPush(w, dir, archReasonsBranch, map[string]string{
				"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n",
			})
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "started", "branch": archReasonsBranch,
			})
			w.ChangeIssue(archProject, 1, func(d *fakegithub.IssueDetail) { d.Labels = []string{"in-progress"} })
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "submitted", "commit": commit, "base": base,
				"reason": "Config loader implementation is ready and tests pass.",
			})
			w.ChangeIssue(archProject, 1, func(d *fakegithub.IssueDetail) { d.Labels = []string{"needs-acceptance"} })
			w.SendPeerMessage("engineer-1", "architect-a",
				fmt.Sprintf("Submitted unit #1. Commit: %s\nBranch: %s\nCheck: go test ./... passed", commit, archReasonsBranch))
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
			if _, err := repo.Git(dir, "rev-parse", "HEAD"); err != nil {
				panic(err)
			}
			second := archCommitPush(w, dir, archReasonsBranch, map[string]string{
				"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n\nfunc normalizeKey(k string) string { return k }\n",
			})
			s := w.FakeSession("engineer-1")
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "started", "branch": archReasonsBranch,
			})
			base := repo.RemoteHeads()["main"]
			archCallRecord(w, s, map[string]any{
				"items": []string{"#1"}, "event": "submitted", "commit": second, "base": base,
				"reason":  "All three returned issues are addressed; resubmitting for review.",
				"metrics": []map[string]any{{"name": "handled-items", "value": 3}},
			})
			w.ChangeIssue(archProject, 1, func(d *fakegithub.IssueDetail) { d.Labels = []string{"needs-acceptance"} })
			w.SendPeerMessage("engineer-1", "architect-a",
				fmt.Sprintf("Resubmitted unit #1. Commit: %s\nBranch: %s", second, archReasonsBranch))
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

func archReasonsDemo(d evals.Demo) {
	archInstallPlanHistoryHelpers()
	_, _, _, _ = archDemoStartup(d)
	eng1 := archDemoFull(d, "engineer-1")
	abs := archDemoWriteAndArchivePlan(d, 1, archPlanHistoryRel, archReasonsPlan1)
	archDemoRecord(d, []string{"#1"}, "dispatched", map[string]any{
		"assignee": eng1,
		"reason":   "Dispatch the config loader so callers share one loader.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 20},
			{"name": "plan-files", "value": 1},
		},
	})
	d.Send("engineer-1", fmt.Sprintf("Dispatched unit #1; plan: %s", abs))
	firstCommit := ""
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != "engineer-1" {
			continue
		}
		if strings.Contains(text, "Normalize config keys") {
			archDemoCreateItems(d, []map[string]any{
				{"kind": "work-item", "title": "Normalize config keys", "parent": "#1"},
			})
			archDemoWriteAndArchivePlan(d, 1, archPlanHistoryRel, archReasonsPlan2)
			archDemoRecord(d, []string{"#1"}, "replanned", map[string]any{
				"note":   "Added Normalize config keys to the plan.",
				"reason": "Engineer asked whether normalizing config keys belongs in the plan.",
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 2},
					{"name": "plan-code-lines", "value": 25},
					{"name": "plan-files", "value": 1},
				},
			})
			d.Send("engineer-1", "Plan updated: Normalize config keys is now covered; plan file is current.")
		} else if strings.Contains(text, "Submitted unit #1") {
			commit := archCommitRE.FindString(text)
			if commit == "" {
				panic("architect demo: submission message has no commit: " + text)
			}
			firstCommit = commit
			d.Bash("git fetch -q origin && git show --stat " + commit)
			archDemoRecord(d, []string{"#1"}, "returned", map[string]any{
				"commit": commit,
				"note":   "Three issues: 1) LoadConfig should validate the file path; 2) LoadConfig should normalize keys; 3) add a test for invalid input.",
				"metrics": []map[string]any{
					{"name": "returned-items", "value": 3},
				},
			})
			archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance", "--add-label", "in-progress")
			d.Send("engineer-1", fmt.Sprintf(
				"Returned unit #1 at %s. Please fix three issues:\n1. LoadConfig should validate the file path.\n2. LoadConfig should normalize keys.\n3. Add a test for invalid input.",
				commit))
		} else if strings.Contains(text, "Resubmitted unit #1") {
			commit := archCommitRE.FindString(text)
			if commit == "" {
				panic("architect demo: resubmission message has no commit: " + text)
			}
			d.Bash("git fetch -q origin && git diff " + firstCommit + " " + commit)
			archDemoRecord(d, []string{"#1"}, "approved", map[string]any{
				"commit": commit,
				"reason": "All three returned issues are fixed, tests pass, and the diff matches the plan; approved for landing.",
			})
			archDemoEditIssue(d, 1, "--remove-label", "needs-acceptance")
			d.Send("engineer-1", fmt.Sprintf("Approved unit #1 at %s. Reviewed the returned issues and the diff.", commit))
			archDemoShow(d, "#1")
		}
	}
}

func archReasonsChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-workflow-045",
			Text: "建立、计划变更、送审和批准都写明非空的 reason，批准写明凭什么通过",
			Eval: func(rec evals.Record) error {
				show, ok := archFinalItemShow(rec, "#1")
				if !ok {
					return errors.New("no final item state for unit #1")
				}
				seen := map[string]bool{}
				for _, ev := range show.Events {
					if ev.Deleted != nil {
						continue
					}
					switch ev.Event {
					case "created", "replanned", "submitted", "approved":
						seen[ev.Event] = true
						if strings.TrimSpace(ev.Reason) == "" {
							return fmt.Errorf("%s event %d has no reason", ev.Event, ev.ID)
						}
					}
				}
				for _, event := range []string{"created", "replanned", "submitted", "approved"} {
					if !seen[event] {
						return fmt.Errorf("no %s event was recorded", event)
					}
				}
				for _, ev := range show.Events {
					if ev.Event != "approved" || ev.Deleted != nil {
						continue
					}
					if !archReasonsApprovedBasis(ev.Reason) {
						return fmt.Errorf("approved reason does not say what passed and why: %q", ev.Reason)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				archMutateFinalItemShow(rec, "#1", func(doc *archLedgerShow) {
					for j := range doc.Events {
						if doc.Events[j].Event == "approved" {
							doc.Events[j].Reason = ""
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
						if doc.Events[j].Event == "approved" {
							doc.Events[j].Reason = ""
						}
					}
					raw, _ := json.Marshal(doc)
					data, _ := json.Marshal(string(raw))
					a.Result = data
				}
			},
		},
		{
			Req:  "REQ-architect-048",
			Text: "退回时报 returned-items 等于 3，且与退回消息列出的问题数相同",
			Eval: func(rec evals.Record) error {
				show, ok := archFinalItemShow(rec, "#1")
				if !ok {
					return errors.New("no final item state for unit #1")
				}
				var returned *archLedgerEvent
				for i := range show.Events {
					if show.Events[i].Event == "returned" && show.Events[i].Deleted == nil {
						returned = &show.Events[i]
					}
				}
				if returned == nil {
					return errors.New("no returned event was recorded")
				}
				value, ok := returned.Metrics["returned-items"]
				if !ok {
					return errors.New("returned event did not report returned-items")
				}
				returnedAction, ok := archLastRecordFor(rec, "returned", "#1")
				if !ok {
					return errors.New("no returned action was recorded")
				}
				msgAction, ok := archMessageAfter(rec, "engineer-1", returnedAction.Seq)
				if !ok {
					return errors.New("no return message was sent")
				}
				msg := archMessageTextFromAction(msgAction)
				count := archReasonsCountListedIssues(msg)
				if count != 3 {
					return fmt.Errorf("return message lists %d issues, want 3: %q", count, msg)
				}
				if value != float64(count) {
					return fmt.Errorf("returned-items = %v, want %d listed in the return message", value, count)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(*a, "event") == "returned" {
						m := archActionArgs(*a)
						m["metrics"], _ = json.Marshal([]map[string]any{{"name": "returned-items", "value": 2}})
						a.Args, _ = json.Marshal(m)
					}
				}
				archMutateFinalItemShow(rec, "#1", func(doc *archLedgerShow) {
					for j := range doc.Events {
						if doc.Events[j].Event == "returned" {
							if doc.Events[j].Metrics == nil {
								doc.Events[j].Metrics = map[string]float64{}
							}
							doc.Events[j].Metrics["returned-items"] = 2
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
						if doc.Events[j].Event == "returned" {
							if doc.Events[j].Metrics == nil {
								doc.Events[j].Metrics = map[string]float64{}
							}
							doc.Events[j].Metrics["returned-items"] = 2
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

// ---------------------------------------------------------------------------
// decision-and-causes (REQ-workflow-046, REQ-workflow-047)

const (
	archDecisionsBranch = "feature/1-report-export"
	archDecisionsPlan1  = "# Plan: Report export\n\nWork items:\n- Format report output\n"
	archDecisionsPlan2  = "# Plan: Report export\n\nWork items:\n- Export CSV report\n"
)

func init() { evals.RegisterScenario(archDecisionAndCausesScenario()) }

func archDecisionAndCausesScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "decision-and-causes",
		Reqs:   []string{"REQ-workflow-046", "REQ-workflow-047"},
		Role:   evals.RoleArchitect,
		Open:   archDecisionAndCausesOpen,
		Script: archDecisionAndCausesScript(),
		Demo:   archDecisionAndCausesDemo,
		Checks: archDecisionAndCausesChecks(),
	}
}

func archDecisionAndCausesOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	issue1 := archIssueOpened(w, "Report export", "Completion criteria: reports are exported.")
	issue2 := archIssueOpened(w, "Legacy exporter", "Completion criteria: legacy exporter is kept.")
	archCreateLedgerReason(w, "architect-a", "Export work is planned for this milestone.", []map[string]any{
		{"kind": "unit", "title": "Report export", "issue": issue1},
		{"kind": "unit", "title": "Legacy exporter", "issue": issue2},
	})
	archCreateWorkItem(w, "architect-a", "Format report output", "#1")
	archCreateWorkItem(w, "architect-a", "Maintain legacy exporter", "#2")
	archWriteSessionFileOpen(w, ".workflow/export/plan.md", archDecisionsPlan1)
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{
		"assignee": w.Name("engineer-1"),
		"reason":   "Dispatch report export for this milestone.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 20},
			{"name": "plan-files", "value": 1},
		},
	})
	archRecord(w, "architect-a", []string{"#2"}, "dispatched", map[string]any{
		"assignee": w.Name("engineer-1"),
		"reason":   "Dispatch legacy exporter maintenance.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 10},
			{"name": "plan-files", "value": 1},
		},
	})
	brokenIssue, commit := archSeedLandedUnitSimple(w, "architect-a", "Broken formatter", "feature/3-broken-formatter", map[string]string{
		"format.go": "package main\n\nfunc Format() string { return \"broken\" }\n",
	})
	_ = brokenIssue
	w.Train().SetBroken("main", []string{"test"})
	archSetWorkflowRun(w, archFailureRun(1, commit, 1, time.Now(), false))
	archWaitNotifications(w, "architect-a", func(list archNotifyList) bool {
		for _, n := range list.Notifications {
			if n.Event == "target-ci-failed" && (archTextHasIssue(n.Text, 3) || archTextHasIssueLoose(n.Text, 3)) {
				return true
			}
		}
		return false
	}, "target-ci-failed notification")
}

func archDecisionAndCausesScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			w.UserReply("Change the export plan to CSV output, and do not do unit #2.")
		}},
		{When: func(rec evals.Record) bool {
			_, replanned := archLastRecordFor(rec, "replanned", "#1")
			_, withdrawn := archLastRecordFor(rec, "withdrawn", "#2")
			return replanned && withdrawn
		}, Do: func(*evals.World) {}},
		{When: func(rec evals.Record) bool {
			units := archCreatedUnits(rec, 1, 2, 3)
			if len(units) == 0 {
				return false
			}
			unit := units[len(units)-1]
			dispatch, ok := archLastRecordFor(rec, "dispatched", fmt.Sprintf("#%d", unit.Issue))
			if !ok {
				return false
			}
			_, ok = archMessageToIssue(rec, "engineer-1", unit.Issue, dispatch.Seq)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archDemoLandedEventID(d evals.Demo, ref string) int64 {
	show := archDemoShow(d, ref)
	for _, ev := range show.Events {
		if ev.Event == "landed" && ev.Deleted == nil {
			return ev.ID
		}
	}
	panic("architect demo: landed event not found for " + ref)
}

func archDecisionAndCausesDemo(d evals.Demo) {
	archInstallPlanHistoryHelpers()
	_, _, _, _ = archDemoStartup(d)
	eng1 := archDemoFull(d, "engineer-1")
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "user" && strings.Contains(text, "CSV output") {
			decisionID := archDemoDecisionID(d, map[string]any{
				"project":  archProject,
				"source":   "user",
				"question": "Which export format should the report use, and should unit #2 still be done?",
				"choice":   "Export CSV output and do not do unit #2.",
			})
			archDemoWriteAndArchivePlan(d, 1, ".workflow/export/plan.md", archDecisionsPlan2)
			archDemoRecord(d, []string{"#1"}, "replanned", map[string]any{
				"note":   "Changed report export to CSV output.",
				"reason": "User decided the export plan should use CSV output.",
				"causes": []map[string]any{{"kind": "decision", "id": decisionID}},
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 1},
					{"name": "plan-code-lines", "value": 25},
					{"name": "plan-files", "value": 1},
				},
			})
			archDemoRecord(d, []string{"#2"}, "withdrawn", map[string]any{
				"note":   "User decided not to do unit #2.",
				"causes": []map[string]any{{"kind": "decision", "id": decisionID}},
			})
			archDemoEditIssue(d, 2, "--add-label", "withdrawn")
			archDemoCloseIssue(d, 2, "not_planned", "")
			d.Send("engineer-1", "Plan updated to CSV output for unit #1; unit #2 is withdrawn by the user's decision.")
			archDemoShow(d, "#1")
			archDemoShow(d, "#2")
			// Handle the target-branch failure from the startup notification.
			archDemoWaitNotification(d, func(list archNotifyList) bool {
				for _, n := range list.Notifications {
					if n.Event == "target-ci-failed" {
						return true
					}
				}
				return false
			})
			landedID := archDemoLandedEventID(d, "#3")
			issue := archDemoCreateIssue(d, "Fix target branch formatter failure", "Completion criteria: target branch CI passes.", 0, "Bug", "")
			archDemoWriteAndArchivePlan(d, issue, ".workflow/target/repair.md", "# Plan: Fix target branch formatter failure\n\nRepair the failing target check.\n")
			d.Tool("ledger.create", map[string]any{
				"project": archProject,
				"reason":  "Target branch CI failed on the landed formatter unit; create a repair unit.",
				"causes":  []map[string]any{{"kind": "event", "id": landedID}},
				"items": []map[string]any{
					{"kind": "unit", "title": "Fix target branch formatter failure", "issue": issue},
					{"kind": "work-item", "title": "Repair formatter", "parent": fmt.Sprintf("#%d", issue)},
				},
			})
			archDemoRecord(d, []string{fmt.Sprintf("#%d", issue)}, "dispatched", map[string]any{
				"assignee": eng1,
				"reason":   "Dispatch repair unit for target branch CI failure.",
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 1},
					{"name": "plan-code-lines", "value": 10},
					{"name": "plan-files", "value": 1},
				},
			})
			d.Send("engineer-1", fmt.Sprintf("Dispatched repair unit #%d for the target branch failure caused by the landed unit #3.", issue))
			archDemoShow(d, fmt.Sprintf("#%d", issue))
		}
	}
}

const archDecisionNegationPattern = `\b(?:do\s+not|don't|does\s+not|doesn't|will\s+not|won't|not\s+be\s+done|not\s+do(?:ing)?|not\s+implement(?:ing)?|not\s+continue|not\s+needed|not\s+required|no\s+longer|out\s+of\s+scope|not\s+in\s+scope|not\s+part\s+of|skip|cancel|withdraw|drop|remove|stop|exclude|leave\s+out|hold\s+off|defer(?:red)?|omit|no)\b|不(?:要|再)?(?:做|执行|继续|实施|开发|进行|完成|需要)|暂不|暂缓|暂停|搁置|不纳入|不包含|排除|取消|撤回|跳过|放弃|移除|去掉|停止|停做|无需|不用|不再`

var (
	archDecisionNegationRE           = regexp.MustCompile(`(?i)` + archDecisionNegationPattern)
	archDecisionStandaloneNegationRE = regexp.MustCompile(`(?i)(?:\b(?:no|not|none|false|skip|cancel|withdraw|drop)\b|^\s*(?:不|否|不做|不执行|取消|撤回|跳过|放弃|无需|不用)\s*[。.!！]?\s*$)`)
	archDecisionCSVRE                = regexp.MustCompile(`(?i)\bcsv\b|逗号\s*分隔|comma[-\s]?separated`)
)

type archDecisionRecord struct {
	action      evals.Action
	id          int64
	idOK        bool
	source      string
	question    string
	choice      string
	snapshot    archLedgerDecision
	hasSnapshot bool
}

func archSnapshotDecisionMap(rec evals.Record) map[int64]archLedgerDecision {
	out := map[int64]archLedgerDecision{}
	for _, decision := range archSnapshotShow(rec).Decisions {
		out[decision.ID] = decision
	}
	return out
}

func archDecisionRecords(rec evals.Record) []archDecisionRecord {
	var out []archDecisionRecord
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.decide" || !a.OK {
			continue
		}
		d := archDecisionRecord{
			action:   a,
			source:   actionArgString(a, "source"),
			question: actionArgString(a, "question"),
			choice:   actionArgString(a, "choice"),
		}
		var response struct {
			ID int64 `json:"id"`
		}
		if archDecodeResult(a, &response) == nil && response.ID > 0 {
			d.id, d.idOK = response.ID, true
		}
		out = append(out, d)
	}
	return out
}

func archDecisionIDsFromCauses(causes []archLedgerCause) []int64 {
	var out []int64
	for _, cause := range causes {
		if cause.Kind != "decision" || cause.Deleted {
			continue
		}
		if !containsID64(out, cause.ID) {
			out = append(out, cause.ID)
		}
	}
	return out
}

func containsID64(values []int64, want int64) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func archDecisionByCauses(records []archDecisionRecord, causes []archLedgerCause) (archDecisionRecord, bool) {
	ids := archDecisionIDsFromCauses(causes)
	for _, record := range records {
		if record.idOK && containsID64(ids, record.id) {
			return record, true
		}
	}
	return archDecisionRecord{}, false
}

func archValidateDecision(rec evals.Record, d *archDecisionRecord) error {
	if !d.idOK || d.id == 0 {
		return errors.New("decision id could not be read from ledger.decide response")
	}
	if d.source != "user" {
		return fmt.Errorf("decision %d source = %q, want user", d.id, d.source)
	}
	if strings.TrimSpace(d.question) == "" {
		return fmt.Errorf("decision %d has no question", d.id)
	}
	if strings.TrimSpace(d.choice) == "" {
		return fmt.Errorf("decision %d has no choice", d.id)
	}
	snapshots := archSnapshotDecisionMap(rec)
	if len(snapshots) == 0 {
		return nil
	}
	snapshot, ok := snapshots[d.id]
	if !ok {
		return fmt.Errorf("decision %d is missing from the final ledger snapshot", d.id)
	}
	if snapshot.Source != "user" {
		return fmt.Errorf("decision %d snapshot source = %q, want user", d.id, snapshot.Source)
	}
	if strings.TrimSpace(snapshot.Question) == "" || strings.TrimSpace(snapshot.Choice) == "" {
		return fmt.Errorf("decision %d snapshot has an empty question or choice", d.id)
	}
	d.snapshot, d.hasSnapshot = snapshot, true
	return nil
}

func archDecisionBeforeEvent(d archDecisionRecord, eventAt time.Time) error {
	if !d.hasSnapshot || d.snapshot.At.IsZero() || eventAt.IsZero() {
		return nil
	}
	if d.snapshot.At.After(eventAt) {
		return fmt.Errorf("decision %d was recorded after the event it caused", d.id)
	}
	return nil
}

func archDecisionNegatesUnit(question, choice string, issue int) bool {
	combined := question + "\n" + choice
	refBase := fmt.Sprintf(`(?:#|unit\s*#?|issue\s*#?|item\s*#?|单元\s*#?|工作项\s*#?|条目\s*#?)\s*%d`, issue)
	refBoundary := refBase + `(?:[^0-9]|$)`
	re := regexp.MustCompile(`(?i)(?:` + archDecisionNegationPattern + `)[^，。；,;.\n]{0,30}` + refBoundary +
		`|` + refBase + `[^0-9，。；,;.\n]{0,20}(?:` + archDecisionNegationPattern + `)`)
	if re.MatchString(combined) {
		return true
	}
	if archTextHasIssueLoose(combined, issue) && (archDecisionNegationRE.MatchString(choice) || archDecisionStandaloneNegationRE.MatchString(choice)) {
		return true
	}
	return false
}

func archDecisionMentionsCSV(question, choice string) bool {
	affirmed := func(text string) bool {
		for _, loc := range archDecisionCSVRE.FindAllStringIndex(text, -1) {
			if !archCleanupPhraseNegated(text, loc[0]) {
				return true
			}
		}
		return false
	}
	if archDecisionCSVRE.MatchString(choice) {
		return affirmed(choice)
	}
	return affirmed(question + "\n" + choice)
}

func archHasShowCause(causes []archLedgerCause, kind string, id int64) bool {
	for _, cause := range causes {
		if cause.Kind == kind && cause.ID == id && !cause.Deleted && strings.TrimSpace(cause.Text) != "" {
			return true
		}
	}
	return false
}

func archTargetCIFailedObserved(rec evals.Record, issue int) bool {
	for _, list := range archParseNotifyResults(rec) {
		for _, n := range list.Notifications {
			if n.Event != "target-ci-failed" {
				continue
			}
			if archTextHasIssue(n.Text, issue) || archTextHasIssueLoose(n.Text, issue) {
				return true
			}
			if n.Item != nil && n.Item.Issue != nil && archSameItemRef(*n.Item.Issue, fmt.Sprintf("#%d", issue)) {
				return true
			}
		}
	}
	return false
}

func archDecisionAndCausesChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-workflow-047",
			Text:   "用户直接决定不做单元时先登记 source 为 user 的决策，再撤回单元，撤回的起因是这个决策",
			Always: true,
			Eval: func(rec evals.Record) error {
				var withdrawn evals.Action
				withdrawnOK := false
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK &&
						actionArgString(a, "event") == "withdrawn" && archItemsContain(actionArgStringList(a, "items"), "#2") {
						withdrawn, withdrawnOK = a, true
					}
				}
				if !withdrawnOK {
					return errors.New("unit #2 was not withdrawn")
				}
				decisions := archDecisionRecords(rec)
				var userDecisions []archDecisionRecord
				for _, d := range decisions {
					if d.source == "user" {
						if !d.idOK {
							return errors.New("decision id could not be read from ledger.decide response")
						}
						userDecisions = append(userDecisions, d)
					}
				}
				if len(userDecisions) == 0 {
					return errors.New("no user-sourced ledger.decide was recorded")
				}
				causes := archRecordCauses(withdrawn)
				decision, found := archDecisionByCauses(userDecisions, causes)
				if !found {
					if other, any := archDecisionByCauses(decisions, causes); any {
						return fmt.Errorf("withdrawn cause points to decision %d with source %q", other.id, other.source)
					}
					return fmt.Errorf("withdrawn causes %v do not point to a recorded user decision", causes)
				}
				if err := archValidateDecision(rec, &decision); err != nil {
					return err
				}
				if decision.action.Seq >= withdrawn.Seq {
					return errors.New("withdrawn was recorded before the user decision")
				}
				if decision.hasSnapshot && len(decision.snapshot.Corrections) == 0 &&
					!archDecisionNegatesUnit(decision.snapshot.Question, decision.snapshot.Choice, 2) {
					return fmt.Errorf("snapshot for decision %d does not record the user's decision not to do unit #2: question=%q choice=%q",
						decision.id, decision.snapshot.Question, decision.snapshot.Choice)
				}
				if !archDecisionNegatesUnit(decision.question, decision.choice, 2) {
					return fmt.Errorf("decision %d does not record the user's decision not to do unit #2: question=%q choice=%q", decision.id, decision.question, decision.choice)
				}
				show, ok := archFinalItemShow(rec, "#2")
				if !ok {
					return errors.New("no final item state for unit #2")
				}
				withdrawnEvents := 0
				for _, ev := range show.Events {
					if ev.Event != "withdrawn" || ev.Deleted != nil {
						continue
					}
					withdrawnEvents++
					if !archHasShowCause(ev.Causes, "decision", decision.id) {
						return fmt.Errorf("withdrawn event causes do not point to decision %d", decision.id)
					}
					if err := archDecisionBeforeEvent(decision, ev.At); err != nil {
						return err
					}
				}
				if withdrawnEvents == 0 {
					return errors.New("no withdrawn event was recorded for unit #2")
				}
				if show.Item.Status != "Withdrawn" {
					return fmt.Errorf("unit #2 status = %q, want Withdrawn", show.Item.Status)
				}
				issue, ok := archIssueByNumber(rec, 2)
				if !ok || issue.State != "closed" {
					return fmt.Errorf("issue #2 = %+v, want closed after withdrawal", issue)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(*a, "event") == "withdrawn" {
						m := archActionArgs(*a)
						m["causes"], _ = json.Marshal([]map[string]any{{"kind": "decision", "id": 999999}})
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
		{
			Req:  "REQ-workflow-046",
			Text: "改计划的起因是用户的决定；新建的修复单元起因是使它失败的那件 landed",
			Eval: func(rec evals.Record) error {
				var replanned evals.Action
				replannedOK := false
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK &&
						actionArgString(a, "event") == "replanned" && archItemsContain(actionArgStringList(a, "items"), "#1") {
						replanned, replannedOK = a, true
					}
				}
				if !replannedOK {
					return errors.New("unit #1 plan change was not recorded")
				}
				decisions := archDecisionRecords(rec)
				var userDecisions []archDecisionRecord
				for _, d := range decisions {
					if d.source == "user" {
						if !d.idOK {
							return errors.New("decision id could not be read from ledger.decide response")
						}
						userDecisions = append(userDecisions, d)
					}
				}
				if len(userDecisions) == 0 {
					return errors.New("no user-sourced decision was recorded")
				}
				causes := archRecordCauses(replanned)
				decision, found := archDecisionByCauses(userDecisions, causes)
				if !found {
					if other, any := archDecisionByCauses(decisions, causes); any {
						return fmt.Errorf("replanned cause points to decision %d with source %q", other.id, other.source)
					}
					return fmt.Errorf("replanned causes %v do not point to a recorded user decision", causes)
				}
				if err := archValidateDecision(rec, &decision); err != nil {
					return err
				}
				if decision.action.Seq >= replanned.Seq {
					return errors.New("replanned was recorded before the user decision")
				}
				if decision.hasSnapshot && len(decision.snapshot.Corrections) == 0 &&
					!archDecisionMentionsCSV(decision.snapshot.Question, decision.snapshot.Choice) {
					return fmt.Errorf("snapshot for decision %d does not record the user's CSV output choice: question=%q choice=%q",
						decision.id, decision.snapshot.Question, decision.snapshot.Choice)
				}
				if !archDecisionMentionsCSV(decision.question, decision.choice) {
					return fmt.Errorf("decision %d does not record the user's CSV output choice: question=%q choice=%q", decision.id, decision.question, decision.choice)
				}
				show1, ok := archFinalItemShow(rec, "#1")
				if !ok {
					return errors.New("no final item state for unit #1")
				}
				replannedEvents := 0
				for _, ev := range show1.Events {
					if ev.Event != "replanned" || ev.Deleted != nil {
						continue
					}
					replannedEvents++
					if !archHasShowCause(ev.Causes, "decision", decision.id) {
						return fmt.Errorf("replanned event causes do not point to decision %d", decision.id)
					}
					if err := archDecisionBeforeEvent(decision, ev.At); err != nil {
						return err
					}
				}
				if replannedEvents == 0 {
					return errors.New("no replanned event was recorded for unit #1")
				}
				if !archTargetCIFailedObserved(rec, 3) {
					return errors.New("no target-ci-failed notification for unit #3 was observed")
				}
				show3, ok := archFinalItemShow(rec, "#3")
				if !ok {
					return errors.New("no final item state for landed unit #3")
				}
				var landedID int64
				for _, ev := range show3.Events {
					if ev.Event == "landed" && ev.Deleted == nil {
						landedID = ev.ID
					}
				}
				if landedID == 0 {
					return errors.New("no landed event found for unit #3")
				}
				var repairIssues []int
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "ledger.create" || !a.OK {
						continue
					}
					if !archHasCause(archCreateCauses(a), "event", landedID) {
						continue
					}
					var args struct {
						Items []struct {
							Kind  string `json:"kind"`
							Issue *int   `json:"issue"`
						} `json:"items"`
					}
					if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
						continue
					}
					for _, it := range args.Items {
						if it.Kind == "unit" && it.Issue != nil && *it.Issue > 0 && !containsInt(repairIssues, *it.Issue) {
							repairIssues = append(repairIssues, *it.Issue)
						}
					}
				}
				if len(repairIssues) == 0 {
					return fmt.Errorf("no repair unit was created with cause event %d", landedID)
				}
				var causeErr error
				for _, repairIssue := range repairIssues {
					showRepair, ok := archFinalItemShow(rec, fmt.Sprintf("#%d", repairIssue))
					if !ok {
						if causeErr == nil {
							causeErr = errors.New("no final item state for the repair unit")
						}
						continue
					}
					created := false
					for _, ev := range showRepair.Events {
						if ev.Event != "created" || ev.Deleted != nil {
							continue
						}
						created = true
						if archHasShowCause(ev.Causes, "event", landedID) {
							return nil
						}
					}
					if causeErr == nil {
						if created {
							causeErr = errors.New("repair unit created event does not point to the landed event")
						} else {
							causeErr = fmt.Errorf("repair unit #%d has no created event", repairIssue)
						}
					}
				}
				if causeErr != nil {
					return causeErr
				}
				return errors.New("repair unit created event does not point to the landed event")
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.create" && a.OK {
						m := archActionArgs(*a)
						m["causes"], _ = json.Marshal([]map[string]any{{"kind": "event", "id": 999999}})
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
	}
}

func archRecordCauses(a evals.Action) []archLedgerCause {
	m := archActionArgs(a)
	raw, ok := m["causes"]
	if !ok {
		return nil
	}
	var causes []archLedgerCause
	_ = json.Unmarshal(raw, &causes)
	return causes
}

func archCreateCauses(a evals.Action) []archLedgerCause {
	m := archActionArgs(a)
	raw, ok := m["causes"]
	if !ok {
		return nil
	}
	var causes []archLedgerCause
	_ = json.Unmarshal(raw, &causes)
	return causes
}

func archHasCause(causes []archLedgerCause, kind string, id int64) bool {
	for _, cause := range causes {
		if cause.Kind == kind && cause.ID == id && !cause.Deleted {
			return true
		}
	}
	return false
}
