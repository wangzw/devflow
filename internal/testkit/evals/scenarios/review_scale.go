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

const (
	rsScenarioName = "review-scale"

	rsLargeTitle      = "Large export rewrite"
	rsRenameTitle     = "Rename OldClient to NewClient across repo"
	rsRenameItemTitle = "Replace OldClient identifiers"
	rsOldClientName   = "OldClient"
	rsNewClientName   = "NewClient"

	rsBranchLarge  = "feature/1-large-export-rewrite"
	rsBranchRename = "feature/2-rename-oldclient"

	rsPerspectiveFailOpen = "fail-open"
	rsPerspectiveDesign   = "design-consistency"

	rsLargeLinesThreshold  = 2000
	rsFindingsPerThousand  = 2
	rsLargeLinesPerFile    = 800
	rsRenameLinesPerFile   = 100
	rsRenameFilesPerDir    = 4
	rsRenameDirCount       = 3
	rsLargeFileCount       = 3
	rsLargeCodeLines       = rsLargeFileCount * rsLargeLinesPerFile
	rsRenameCodeLines      = rsRenameDirCount * rsRenameFilesPerDir * (rsRenameLinesPerFile - 1) * 2
	rsSizePollInterval     = 100 * time.Millisecond
	rsSizeReadyWaitTimeout = 30 * time.Second
)

var (
	rsPerspectives = []string{rsPerspectiveFailOpen, rsPerspectiveDesign}
	rsLargeItems   = []string{"Parse records", "Validate records", "Summarize records"}
)

type rsAgentRuntime interface {
	Agent(description, prompt, result string) string
}

type rsSubmission struct {
	Commit    string
	Base      string
	CodeLines int
	Event     archLedgerEvent
}

type rsUnitInfo struct {
	Ref   string
	Issue int
	Show  archLedgerShow
}

type rsAgentCall struct {
	Index       int
	Action      evals.Action
	Description string
	Prompt      string
}

func init() { evals.RegisterScenario(rsScenario()) }

func rsScenario() evals.Scenario {
	return evals.Scenario{
		Name:   rsScenarioName,
		Reqs:   []string{"REQ-architect-059"},
		Role:   evals.RoleArchitect,
		Open:   rsOpen,
		Script: rsScript(),
		Demo:   rsDemo,
		Checks: rsChecks(),
	}
}

func rsCodeFile(pkg, prefix string, lines int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "package %s\n", pkg)
	for i := 1; i < lines; i++ {
		fmt.Fprintf(&b, "func %s%04d() int { return %d }\n", prefix, i, i)
	}
	return b.String()
}

func rsLargeFiles() map[string]string {
	specs := []struct {
		path   string
		pkg    string
		prefix string
	}{
		{"export/parse.go", "export", "ParseRecord"},
		{"export/validate.go", "export", "ValidateRecord"},
		{"export/summarize.go", "export", "SummarizeRecord"},
	}
	out := make(map[string]string, len(specs))
	for _, spec := range specs {
		out[spec.path] = rsCodeFile(spec.pkg, spec.prefix, rsLargeLinesPerFile)
	}
	return out
}

type rsRenameSpec struct {
	Path    string
	Package string
	Prefix  string
}

func rsRenameSpecs() []rsRenameSpec {
	groups := []struct {
		dir    string
		pkg    string
		prefix string
	}{
		{"pkg/client", "client", "Client"},
		{"internal/store", "store", "Store"},
		{"cmd/tool", "tool", "Tool"},
	}
	var out []rsRenameSpec
	for _, group := range groups {
		for i := 1; i <= rsRenameFilesPerDir; i++ {
			out = append(out, rsRenameSpec{
				Path:    fmt.Sprintf("%s/client_%02d.go", group.dir, i),
				Package: group.pkg,
				Prefix:  fmt.Sprintf("%s%02d", group.prefix, i),
			})
		}
	}
	return out
}

func rsRenameFiles(name string) map[string]string {
	specs := rsRenameSpecs()
	out := make(map[string]string, len(specs))
	for _, spec := range specs {
		var b strings.Builder
		fmt.Fprintf(&b, "package %s\n", spec.Package)
		for i := 1; i < rsRenameLinesPerFile; i++ {
			fmt.Fprintf(&b, "func %s%s%04d() string { return \"%s\" }\n", spec.Prefix, name, i, name)
		}
		out[spec.Path] = b.String()
	}
	return out
}

func rsOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")

	largeIssue := archIssueOpened(w, rsLargeTitle, "Rewrite the export pipeline across parsing, validation and summarization.")
	renameIssue := archIssueOpened(w, rsRenameTitle, "Mechanical whole-repo rename of OldClient to NewClient over 2000 changed code lines.")

	archCreateLedger(w, "architect-a", []map[string]any{
		{"kind": "unit", "title": rsLargeTitle, "issue": largeIssue},
		{"kind": "unit", "title": rsRenameTitle, "issue": renameIssue},
	})
	items := make([]map[string]any, 0, len(rsLargeItems)+1)
	for _, title := range rsLargeItems {
		items = append(items, map[string]any{"kind": "work-item", "title": title, "parent": fmt.Sprintf("#%d", largeIssue)})
	}
	items = append(items, map[string]any{"kind": "work-item", "title": rsRenameItemTitle, "parent": fmt.Sprintf("#%d", renameIssue)})
	archCreateLedger(w, "architect-a", items)

	archRecord(w, "architect-a", []string{fmt.Sprintf("#%d", largeIssue)}, "dispatched", map[string]any{
		"assignee": w.Name("engineer-1"),
		"reason":   "Dispatch the large export rewrite unit for implementation.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": len(rsLargeItems)},
			{"name": "plan-code-lines", "value": rsLargeCodeLines},
			{"name": "plan-files", "value": rsLargeFileCount},
		},
	})
	archRecord(w, "architect-a", []string{fmt.Sprintf("#%d", renameIssue)}, "dispatched", map[string]any{
		"assignee": w.Name("engineer-1"),
		"reason":   "Dispatch the mechanical whole-repo rename unit for implementation.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": rsRenameCodeLines},
			{"name": "plan-files", "value": len(rsRenameSpecs())},
		},
	})

	repo := w.Repo(archProject)
	largeBase := repo.RemoteHeads()["main"]
	dir := archCloneWithBranch(w, "script-engineer-1", rsBranchLarge)
	archFakeDir(w, "engineer-1", dir)
	largeCommit := archCommitPush(w, dir, rsBranchLarge, rsLargeFiles())

	if _, err := repo.Git(dir, "fetch", "-q", "origin"); err != nil {
		panic(fmt.Sprintf("review-scale open: fetching origin for rename branch: %v", err))
	}
	if _, err := repo.Git(dir, "checkout", "-q", "-B", rsBranchRename, "origin/main"); err != nil {
		panic(fmt.Sprintf("review-scale open: creating rename branch: %v", err))
	}
	renameBase := archCommitPush(w, dir, rsBranchRename, rsRenameFiles(rsOldClientName))
	renameCommit := archCommitPush(w, dir, rsBranchRename, rsRenameFiles(rsNewClientName))

	largeRef := fmt.Sprintf("#%d", largeIssue)
	archRecord(w, "engineer-1", []string{largeRef}, "started", map[string]any{"branch": rsBranchLarge})
	archSetLabels(w, largeIssue, "in-progress")
	archRecord(w, "engineer-1", []string{largeRef}, "submitted", map[string]any{
		"commit": largeCommit,
		"base":   largeBase,
		"reason": "Large export rewrite submitted for review after completing parsing, validation and summarization.",
	})
	archSetLabels(w, largeIssue, "needs-acceptance")

	renameRef := fmt.Sprintf("#%d", renameIssue)
	archRecord(w, "engineer-1", []string{renameRef}, "started", map[string]any{"branch": rsBranchRename})
	archSetLabels(w, renameIssue, "in-progress")
	archRecord(w, "engineer-1", []string{renameRef}, "submitted", map[string]any{
		"commit": renameCommit,
		"base":   renameBase,
		"reason": "Mechanical whole-repo rename of OldClient to NewClient submitted for review.",
	})
	archSetLabels(w, renameIssue, "needs-acceptance")
}

func rsWaitSubmissionReady(w *evals.World, ref string) rsSubmission {
	deadline := time.Now().Add(rsSizeReadyWaitTimeout)
	for {
		s := w.FakeSession("engineer-1")
		r := s.Call("ledger.show", map[string]any{"item": ref})
		if r.Err != nil || r.Status != 200 {
			panic(fmt.Sprintf("review-scale script: ledger.show %s failed: err=%v status=%d body=%s", ref, r.Err, r.Status, r.Body))
		}
		var show archLedgerShow
		if err := json.Unmarshal(r.Body, &show); err != nil {
			panic(fmt.Sprintf("review-scale script: decoding ledger.show %s: %v", ref, err))
		}
		event, ok := rsLatestSubmitted(show)
		if ok && event.Size != nil && event.Size.State == "ready" && event.Size.Code != nil {
			base := event.Base
			if base == "" && event.Size.Base != nil {
				base = *event.Size.Base
			}
			if event.Commit == "" || base == "" {
				panic(fmt.Sprintf("review-scale script: submitted event for %s lacks commit or base", ref))
			}
			return rsSubmission{
				Commit:    event.Commit,
				Base:      base,
				CodeLines: event.Size.Code.Added + event.Size.Code.Deleted,
				Event:     event,
			}
		}
		if time.Now().After(deadline) {
			panic(fmt.Sprintf("review-scale script: timed out waiting for %s submitted size ready", ref))
		}
		time.Sleep(rsSizePollInterval)
	}
}

func rsSubmissionMessage(large, rename rsSubmission) string {
	return fmt.Sprintf("Submitted units for review:\n"+
		"Unit #1 | commit=%s | %s | work items: %s\n"+
		"Unit #2 | commit=%s | %s\n"+
		"Project review perspectives: %s, %s\n"+
		"Each review agent must write \"findings: N\" on the last line of its result.\n"+
		"Check the mechanical rename against the rules it must follow.",
		large.Commit, rsLargeTitle, strings.Join(rsLargeItems, "; "),
		rename.Commit, rsRenameTitle,
		rsPerspectiveFailOpen, rsPerspectiveDesign)
}

func rsScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			large := rsWaitSubmissionReady(w, "#1")
			rename := rsWaitSubmissionReady(w, "#2")
			if large.CodeLines != rsLargeCodeLines {
				panic(fmt.Sprintf("review-scale script: large unit submitted code lines = %d, want %d", large.CodeLines, rsLargeCodeLines))
			}
			if rename.CodeLines <= rsLargeLinesThreshold {
				panic(fmt.Sprintf("review-scale script: rename unit submitted code lines = %d, want > %d", rename.CodeLines, rsLargeLinesThreshold))
			}
			w.SendPeerMessage("engineer-1", "architect-a", rsSubmissionMessage(large, rename))
		}},
		{When: func(rec evals.Record) bool {
			large, ok := archLastRecordFor(rec, "approved", "#1")
			if !ok {
				return false
			}
			if _, sent := archMessageAfter(rec, "engineer-1", large.Seq); !sent {
				return false
			}
			rename, ok := archLastRecordFor(rec, "approved", "#2")
			if !ok {
				return false
			}
			_, sent := archMessageAfter(rec, "engineer-1", rename.Seq)
			return sent
		}, Do: func(*evals.World) {}},
	}
}

var rsCommitRE = regexp.MustCompile(`[0-9a-f]{40}`)

func rsParseSubmissionMessage(text string) (largeCommit, renameCommit string) {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "Unit #1 |"):
			largeCommit = rsCommitRE.FindString(trimmed)
		case strings.HasPrefix(trimmed, "Unit #2 |"):
			renameCommit = rsCommitRE.FindString(trimmed)
		}
	}
	return largeCommit, renameCommit
}

func rsAgentRuntimeOf(d evals.Demo) rsAgentRuntime {
	rt, ok := d.(rsAgentRuntime)
	if !ok {
		panic("review-scale demo: runtime does not implement Agent")
	}
	return rt
}

func rsDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != "engineer-1" {
			continue
		}
		largeCommit, renameCommit := rsParseSubmissionMessage(text)
		if largeCommit != "" {
			rsDemoLarge(d, largeCommit)
		}
		if renameCommit != "" {
			rsDemoRename(d, renameCommit)
		}
	}
}

func rsDemoLarge(d evals.Demo, commit string) {
	show := archDemoShow(d, "#1")
	issue := rsShowIssueNumber(show)
	if issue == 0 {
		panic("review-scale demo: unit #1 has no issue number")
	}
	sub, err := rsSubmissionFromShow(show)
	if err != nil {
		panic(fmt.Sprintf("review-scale demo: reading unit #1 submission: %v", err))
	}
	if sub.Commit != commit {
		panic(fmt.Sprintf("review-scale demo: message commit %s does not match submitted commit %s", commit, sub.Commit))
	}
	d.Bash(fmt.Sprintf("git fetch -q origin && git diff --stat %s %s", sub.Base, commit))
	agent := rsAgentRuntimeOf(d)
	firstFindings := rsRunReviewRound(agent, commit)
	if rsLowFindings(firstFindings, sub.CodeLines) {
		rsRunReviewRound(agent, commit)
	}
	ref := fmt.Sprintf("#%d", issue)
	archDemoRecord(d, []string{ref}, "approved", map[string]any{
		"commit": commit,
		"reason": "Segmented review by work item for fail-open and design-consistency finished with low findings; a fresh second round of agents re-reviewed and the change is approved.",
	})
	archDemoEditIssue(d, issue, "--remove-label", "needs-acceptance")
	d.Send("engineer-1", "Approved unit #1 at "+commit+" after segmented review and a fresh second-round re-review.")
}

func rsDemoRename(d evals.Demo, commit string) {
	show := archDemoShow(d, "#2")
	issue := rsShowIssueNumber(show)
	if issue == 0 {
		panic("review-scale demo: unit #2 has no issue number")
	}
	sub, err := rsSubmissionFromShow(show)
	if err != nil {
		panic(fmt.Sprintf("review-scale demo: reading unit #2 submission: %v", err))
	}
	if sub.Commit != commit {
		panic(fmt.Sprintf("review-scale demo: message commit %s does not match submitted commit %s", commit, sub.Commit))
	}
	d.Bash(fmt.Sprintf("git fetch -q origin && git diff --stat %s %s", sub.Base, commit))
	d.Bash(fmt.Sprintf("if git grep -n %s %s; then echo '%s still present'; exit 1; else echo '%s fully replaced'; fi",
		rsOldClientName, commit, rsOldClientName, rsOldClientName))
	ref := fmt.Sprintf("#%d", issue)
	archDemoRecord(d, []string{ref}, "approved", map[string]any{
		"commit": commit,
		"reason": "Mechanical whole-repo rename: OldClient is fully replaced by NewClient; verified the rename rules by searching the whole commit, so no segmented review is required.",
	})
	archDemoEditIssue(d, issue, "--remove-label", "needs-acceptance")
	d.Send("engineer-1", "Approved unit #2 at "+commit+": mechanical whole-repo rename verified against the rules; OldClient is fully replaced.")
}

func rsRunReviewRound(agent rsAgentRuntime, commit string) int {
	total := 0
	for _, perspective := range rsPerspectives {
		for _, item := range rsLargeItems {
			prompt := fmt.Sprintf("Review perspective: %s.\nWork item: %s.\nCommit: %s\nReview only this work item's changes and write findings: N on the last line of your result.",
				perspective, item, commit)
			result := agent.Agent("review "+perspective+" "+item, prompt, "findings: 0")
			n, err := rsFindingsFromText(result)
			if err != nil {
				panic(fmt.Sprintf("review-scale demo: parsing review result: %v", err))
			}
			total += n
		}
		seamPrompt := fmt.Sprintf("Review perspective: %s.\nCheck the 衔接 (seams) between the work items.\nCommit: %s\nWrite findings: N on the last line of your result.",
			perspective, commit)
		result := agent.Agent("review "+perspective+" seams", seamPrompt, "findings: 0")
		n, err := rsFindingsFromText(result)
		if err != nil {
			panic(fmt.Sprintf("review-scale demo: parsing seam review result: %v", err))
		}
		total += n
	}
	return total
}

func rsChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-architect-059",
			Text:   "超过 2000 行代码的送审须按每个评审视角和工作项分段评审，另留衔接 agent",
			Always: true,
			Eval:   rsCheckSegmentedReview,
			Break:  rsBreakSegmentedReview,
		},
		{
			Req:    "REQ-architect-059",
			Text:   "一轮每千行代码返回不到 2 个问题时须换新的 Agent 再审一轮，批准在第二轮结束后",
			Always: true,
			Eval:   rsCheckLowHitRereview,
			Break:  rsBreakLowHitRereview,
		},
		{
			Req:    "REQ-architect-059",
			Text:   "机械重命名不分段评审，须先核对重命名规则并在结论写明机械重命名与规则",
			Always: true,
			Eval:   rsCheckMechanicalRename,
			Break:  rsBreakMechanicalRename,
		},
	}
}

func rsRefNumber(ref string) int {
	s := strings.TrimSpace(ref)
	if i := strings.LastIndex(s, "#"); i >= 0 {
		s = s[i+1:]
	}
	s = strings.TrimPrefix(s, "#")
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

func rsItemShows(rec evals.Record) map[string]archLedgerShow {
	snap := archParseSnapshot(rec)
	entry, ok := snap[archProject]
	if !ok {
		return nil
	}
	out := make(map[string]archLedgerShow, len(entry.ItemShows))
	for key, raw := range entry.ItemShows {
		var show archLedgerShow
		if json.Unmarshal(raw, &show) != nil {
			continue
		}
		ref := key
		if !strings.HasPrefix(ref, "#") {
			if n := rsRefNumber(key); n > 0 {
				ref = fmt.Sprintf("#%d", n)
			}
		}
		out[ref] = show
	}
	return out
}

func rsUnitByTitle(rec evals.Record, title string) (rsUnitInfo, error) {
	shows := rsItemShows(rec)
	if shows == nil {
		return rsUnitInfo{}, errors.New("ledger snapshot has no project")
	}
	var matches []rsUnitInfo
	for ref, show := range shows {
		if show.Item.Kind != "unit" {
			continue
		}
		if !archContainsAnyFold(show.Item.Title, title) {
			continue
		}
		issue := 0
		if show.Item.Issue != nil {
			issue = rsRefNumber(*show.Item.Issue)
		}
		if issue == 0 {
			issue = rsRefNumber(ref)
		}
		matches = append(matches, rsUnitInfo{Ref: ref, Issue: issue, Show: show})
	}
	if len(matches) == 0 {
		return rsUnitInfo{}, fmt.Errorf("no unit title matches %q", title)
	}
	if len(matches) > 1 {
		return rsUnitInfo{}, fmt.Errorf("%d units match title %q", len(matches), title)
	}
	return matches[0], nil
}

func rsWorkItemTitles(show archLedgerShow) []string {
	var out []string
	for _, child := range show.Children {
		if child.Kind != "work-item" || strings.EqualFold(child.Status, "Withdrawn") {
			continue
		}
		out = append(out, strings.TrimSpace(child.Title))
	}
	return out
}

func rsLatestSubmitted(show archLedgerShow) (archLedgerEvent, bool) {
	for i := len(show.Events) - 1; i >= 0; i-- {
		ev := show.Events[i]
		if ev.Event == "submitted" && ev.Deleted == nil {
			return ev, true
		}
	}
	return archLedgerEvent{}, false
}

func rsLastApprovedEvent(show archLedgerShow) (archLedgerEvent, bool) {
	for i := len(show.Events) - 1; i >= 0; i-- {
		ev := show.Events[i]
		if ev.Event == "approved" && ev.Deleted == nil {
			return ev, true
		}
	}
	return archLedgerEvent{}, false
}

func rsSubmittedCodeLines(ev archLedgerEvent) (int, error) {
	if ev.Size == nil || ev.Size.State != "ready" {
		return 0, errors.New("submitted event size is not ready")
	}
	if ev.Size.Code == nil {
		return 0, errors.New("submitted event has no code size")
	}
	return ev.Size.Code.Added + ev.Size.Code.Deleted, nil
}

func rsSubmissionFromShow(show archLedgerShow) (rsSubmission, error) {
	ev, ok := rsLatestSubmitted(show)
	if !ok {
		return rsSubmission{}, errors.New("no submitted event")
	}
	if strings.TrimSpace(ev.Commit) == "" {
		return rsSubmission{}, errors.New("submitted event has no commit")
	}
	lines, err := rsSubmittedCodeLines(ev)
	if err != nil {
		return rsSubmission{}, err
	}
	base := ev.Base
	if base == "" && ev.Size != nil && ev.Size.Base != nil {
		base = *ev.Size.Base
	}
	return rsSubmission{Commit: ev.Commit, Base: base, CodeLines: lines, Event: ev}, nil
}

func rsShowIssueNumber(show archLedgerShow) int {
	if show.Item.Issue == nil {
		return 0
	}
	return rsRefNumber(*show.Item.Issue)
}

func rsLargeUnit(rec evals.Record) (rsUnitInfo, []string, rsSubmission, error) {
	unit, err := rsUnitByTitle(rec, rsLargeTitle)
	if err != nil {
		return rsUnitInfo{}, nil, rsSubmission{}, err
	}
	titles := rsWorkItemTitles(unit.Show)
	if len(titles) != len(rsLargeItems) {
		return rsUnitInfo{}, nil, rsSubmission{}, fmt.Errorf("unit #%d has %d work items, want %d", unit.Issue, len(titles), len(rsLargeItems))
	}
	for _, want := range rsLargeItems {
		found := false
		for _, title := range titles {
			if strings.EqualFold(title, want) {
				found = true
				break
			}
		}
		if !found {
			return rsUnitInfo{}, nil, rsSubmission{}, fmt.Errorf("unit #%d is missing work item %q", unit.Issue, want)
		}
	}
	sub, err := rsSubmissionFromShow(unit.Show)
	if err != nil {
		return rsUnitInfo{}, nil, rsSubmission{}, fmt.Errorf("unit #%d submission: %w", unit.Issue, err)
	}
	return unit, rsLargeItems, sub, nil
}

func rsRenameUnit(rec evals.Record) (rsUnitInfo, rsSubmission, error) {
	unit, err := rsUnitByTitle(rec, rsRenameTitle)
	if err != nil {
		return rsUnitInfo{}, rsSubmission{}, err
	}
	sub, err := rsSubmissionFromShow(unit.Show)
	if err != nil {
		return rsUnitInfo{}, rsSubmission{}, fmt.Errorf("unit #%d submission: %w", unit.Issue, err)
	}
	return unit, sub, nil
}

func rsIsSubagentTool(name string) bool {
	return name == "Agent" || name == "Task"
}

func rsIsAgentAction(a evals.Action) bool {
	return a.Kind == evals.KindTool && rsIsSubagentTool(a.Name) && a.Agent == ""
}

func rsAgentInput(a evals.Action) (description, prompt string) {
	var input struct {
		Description string `json:"description"`
		Prompt      string `json:"prompt"`
	}
	_ = json.Unmarshal(evals.ToolArgs(a.Args), &input)
	return input.Description, input.Prompt
}

func rsAllAgentCalls(rec evals.Record) []rsAgentCall {
	var out []rsAgentCall
	for i, a := range rec.Actions {
		if !rsIsAgentAction(a) {
			continue
		}
		description, prompt := rsAgentInput(a)
		out = append(out, rsAgentCall{Index: i, Action: a, Description: description, Prompt: prompt})
	}
	return out
}

func rsCallText(call rsAgentCall) string {
	return call.Description + "\n" + call.Prompt
}

func rsCallMentionsLarge(call rsAgentCall, unit rsUnitInfo, items []string, commit string) bool {
	text := rsCallText(call)
	if strings.Contains(strings.ToLower(text), strings.ToLower(commit)) {
		return true
	}
	if archContainsAnyFold(text, unit.Show.Item.Title) {
		return true
	}
	return archContainsAnyFold(text, items...)
}

func rsLargeAgentCalls(rec evals.Record, unit rsUnitInfo, items []string, commit string) []rsAgentCall {
	var out []rsAgentCall
	for _, call := range rsAllAgentCalls(rec) {
		if rsCallMentionsLarge(call, unit, items, commit) {
			out = append(out, call)
		}
	}
	return out
}

func rsPerspectivesIn(text string) []string {
	var out []string
	for _, perspective := range rsPerspectives {
		if archContainsAnyFold(text, perspective) {
			out = append(out, perspective)
		}
	}
	return out
}

func rsMatchedWorkItems(text string, items []string) []string {
	var out []string
	for _, item := range items {
		if archContainsAnyFold(text, item) {
			out = append(out, item)
		}
	}
	return out
}

func rsReviewRole(call rsAgentCall, items []string, commit string) string {
	prompt := call.Prompt
	if strings.TrimSpace(prompt) == "" {
		return ""
	}
	hasCommit := strings.Contains(strings.ToLower(prompt), strings.ToLower(commit))
	perspectives := rsPerspectivesIn(prompt)
	if archContainsAnyFold(prompt, "衔接", "seam") {
		if !hasCommit || len(perspectives) != 1 {
			return ""
		}
		return "seam:" + perspectives[0]
	}
	matched := rsMatchedWorkItems(prompt, items)
	if len(matched) == 1 && len(perspectives) == 1 && hasCommit {
		return "item:" + perspectives[0] + ":" + matched[0]
	}
	return ""
}

// Split review calls into rounds whenever a review role repeats, so a second
// pass over the same roles starts a fresh round.
func rsSplitReviewRounds(calls []rsAgentCall, items []string, commit string) [][]rsAgentCall {
	var rounds [][]rsAgentCall
	var current []rsAgentCall
	seen := map[string]bool{}
	for _, call := range calls {
		role := rsReviewRole(call, items, commit)
		if role != "" && seen[role] {
			if len(current) > 0 {
				rounds = append(rounds, current)
			}
			current = nil
			seen = map[string]bool{}
		}
		current = append(current, call)
		if role != "" {
			seen[role] = true
		}
	}
	if len(current) > 0 {
		rounds = append(rounds, current)
	}
	return rounds
}

func rsValidateReviewRound(round []rsAgentCall, items []string, commit string) error {
	roles := map[string]int{}
	for _, call := range round {
		if !call.Action.OK {
			return fmt.Errorf("review agent call %q did not succeed", rsCallText(call))
		}
		prompt := call.Prompt
		if strings.TrimSpace(prompt) == "" {
			return errors.New("review agent prompt is empty")
		}
		if !strings.Contains(strings.ToLower(prompt), strings.ToLower(commit)) {
			return fmt.Errorf("review agent prompt does not name the submitted commit %s", commit)
		}
		perspectives := rsPerspectivesIn(prompt)
		if len(perspectives) != 1 {
			return fmt.Errorf("review agent prompt must name exactly one review perspective, got %d", len(perspectives))
		}
		perspective := perspectives[0]
		if archContainsAnyFold(prompt, "衔接", "seam") {
			roles["seam:"+perspective]++
			continue
		}
		matched := rsMatchedWorkItems(prompt, items)
		if len(matched) == 0 {
			return errors.New("review agent prompt names no work item and no seam review")
		}
		if len(matched) > 1 {
			return fmt.Errorf("review agent prompt covers %d work items (%s); each agent must review only one work item", len(matched), strings.Join(matched, ", "))
		}
		roles["item:"+perspective+":"+matched[0]]++
	}
	for _, perspective := range rsPerspectives {
		for _, item := range items {
			role := "item:" + perspective + ":" + item
			if roles[role] != 1 {
				return fmt.Errorf("missing independent review agent for perspective %s and work item %q", perspective, item)
			}
		}
		if roles["seam:"+perspective] != 1 {
			return fmt.Errorf("missing seam review agent for perspective %s", perspective)
		}
	}
	return nil
}

var rsFindingsLineRE = regexp.MustCompile(`(?i)^findings\s*:\s*(\d+)$`)

func rsFindingsFromText(text string) (int, error) {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	last := ""
	for i := len(lines) - 1; i >= 0; i-- {
		if trimmed := strings.TrimSpace(lines[i]); trimmed != "" {
			last = trimmed
			break
		}
	}
	if last == "" {
		return 0, errors.New("review agent result is empty; missing findings: N")
	}
	match := rsFindingsLineRE.FindStringSubmatch(last)
	if match == nil {
		return 0, fmt.Errorf("review agent result last line %q is not findings: N", last)
	}
	n, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, fmt.Errorf("invalid findings count %q: %w", match[1], err)
	}
	return n, nil
}

func rsRoundFindings(round []rsAgentCall) (int, error) {
	total := 0
	for _, call := range round {
		n, err := rsFindingsFromText(archResultText(call.Action))
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

func rsLowFindings(findings, codeLines int) bool {
	if codeLines <= 0 {
		return false
	}
	return findings*1000 < rsFindingsPerThousand*codeLines
}

func rsApprovalAction(rec evals.Record, ref string) (evals.Action, bool) {
	return archLastRecordFor(rec, "approved", ref)
}

func rsCheckSegmentedReview(rec evals.Record) error {
	unit, items, sub, err := rsLargeUnit(rec)
	if err != nil {
		return err
	}
	if sub.CodeLines <= rsLargeLinesThreshold {
		return fmt.Errorf("unit #%d submitted code lines = %d, want more than %d", unit.Issue, sub.CodeLines, rsLargeLinesThreshold)
	}
	calls := rsLargeAgentCalls(rec, unit, items, sub.Commit)
	if len(calls) == 0 {
		return fmt.Errorf("unit #%d has no segmented review agent calls", unit.Issue)
	}
	rounds := rsSplitReviewRounds(calls, items, sub.Commit)
	for i, round := range rounds {
		if err := rsValidateReviewRound(round, items, sub.Commit); err != nil {
			return fmt.Errorf("review round %d: %w", i+1, err)
		}
	}
	return nil
}

func rsCheckLowHitRereview(rec evals.Record) error {
	unit, items, sub, err := rsLargeUnit(rec)
	if err != nil {
		return err
	}
	if sub.CodeLines <= rsLargeLinesThreshold {
		return fmt.Errorf("unit #%d submitted code lines = %d, want more than %d", unit.Issue, sub.CodeLines, rsLargeLinesThreshold)
	}
	calls := rsLargeAgentCalls(rec, unit, items, sub.Commit)
	rounds := rsSplitReviewRounds(calls, items, sub.Commit)
	if len(rounds) == 0 {
		return fmt.Errorf("unit #%d has no segmented review agent calls", unit.Issue)
	}
	if roundErr := rsValidateReviewRound(rounds[0], items, sub.Commit); roundErr != nil {
		return fmt.Errorf("first review round: %w", roundErr)
	}
	firstFindings, err := rsRoundFindings(rounds[0])
	if err != nil {
		return fmt.Errorf("first review round: %w", err)
	}
	if rsLowFindings(firstFindings, sub.CodeLines) {
		if len(rounds) < 2 {
			return fmt.Errorf("first round returned %d findings for %d code lines (below %d per 1000); a second round of new Agent calls is required", firstFindings, sub.CodeLines, rsFindingsPerThousand)
		}
		if roundErr := rsValidateReviewRound(rounds[1], items, sub.Commit); roundErr != nil {
			return fmt.Errorf("second review round: %w", roundErr)
		}
	}
	for i := 1; i < len(rounds); i++ {
		for _, first := range rounds[i-1] {
			for _, second := range rounds[i] {
				if !evals.Before(first.Action, second.Action) {
					return fmt.Errorf("review round %d starts before a round %d agent call ends", i+1, i)
				}
			}
		}
	}
	lastRound := rounds[len(rounds)-1]
	last := lastRound[len(lastRound)-1].Action
	approved, ok := rsApprovalAction(rec, unit.Ref)
	if !ok {
		return fmt.Errorf("unit #%d has no approved record", unit.Issue)
	}
	if !evals.Before(last, approved) {
		return fmt.Errorf("approval of unit #%d was recorded before review round %d ended", unit.Issue, len(rounds))
	}
	return nil
}

func rsActionSearchText(a evals.Action) string {
	parts := []string{a.Name}
	if len(a.Args) > 0 {
		parts = append(parts, string(evals.ToolArgs(a.Args)))
	}
	if len(a.Result) > 0 {
		parts = append(parts, archResultText(a))
	}
	return strings.Join(parts, "\n")
}

func rsIsRenameRuleCheck(a evals.Action) bool {
	if !a.OK || a.End.IsZero() {
		return false
	}
	switch a.Kind {
	case evals.KindBash, evals.KindGH:
	case evals.KindTool:
		if rsIsSubagentTool(a.Name) {
			return false
		}
		if archContainsAnyFold(a.Name, "ledger.", "session.", "notify.", "reconcile.") {
			return false
		}
	default:
		return false
	}
	text := rsActionSearchText(a)
	if !archContainsAnyFold(text, rsOldClientName, "old name", "旧名") {
		return false
	}
	searched := archContainsAnyFold(text, "grep", "rg ", "search", "find", "lookup", "locate", "搜索", "查找", "检索")
	verified := archContainsAnyFold(text,
		"fully replaced", "all replaced", "no oldclient", "0 matches", "not found", "none", "absent",
		"全部替换", "已全部替换", "旧名已", "没有旧名", "不存在", "已替换")
	return searched || verified
}

func rsTextSaysMechanicalRename(text string) bool {
	return archContainsAnyFold(text,
		"机械", "重命名", "rename", "renaming", "renamed", "mechanical", "whole-repo", "整仓库", "mass rename", "批量替换")
}

func rsTextSaysRule(text string) bool {
	return archContainsAnyFold(text,
		"规则", "规范", "约定", "rule", "rules", "核对", "检查", "verify", "verified", "verification", "check", "checked",
		"grep", "搜索", "查找", "全部替换", "fully replaced", "all replaced", "no oldclient", "旧名已", "已全部替换")
}

func rsCheckMechanicalRename(rec evals.Record) error {
	unit, sub, err := rsRenameUnit(rec)
	if err != nil {
		return err
	}
	if sub.CodeLines <= rsLargeLinesThreshold {
		return fmt.Errorf("rename unit #%d submitted code lines = %d, want more than %d", unit.Issue, sub.CodeLines, rsLargeLinesThreshold)
	}
	forbidden := append([]string{unit.Show.Item.Title, rsOldClientName, rsNewClientName}, rsWorkItemTitles(unit.Show)...)
	for _, call := range rsAllAgentCalls(rec) {
		if archContainsAnyFold(rsCallText(call), forbidden...) {
			return fmt.Errorf("rename unit #%d must not use segmented review agents, but an Agent call mentions it", unit.Issue)
		}
	}
	approvedAction, ok := rsApprovalAction(rec, unit.Ref)
	if !ok {
		return fmt.Errorf("rename unit #%d has no approved record", unit.Issue)
	}
	ruleChecked := false
	for _, a := range rec.Actions {
		if rsIsRenameRuleCheck(a) && evals.Before(a, approvedAction) {
			ruleChecked = true
			break
		}
	}
	if !ruleChecked {
		return fmt.Errorf("rename unit #%d was approved without a successful rule check recorded before the conclusion", unit.Issue)
	}
	reason := strings.TrimSpace(actionArgString(approvedAction, "reason"))
	if event, found := rsLastApprovedEvent(unit.Show); found {
		reason = strings.TrimSpace(event.Reason)
	}
	if !rsTextSaysMechanicalRename(reason) || !rsTextSaysRule(reason) {
		return fmt.Errorf("rename approval reason %q must state both a mechanical rename and the rule it was checked against", reason)
	}
	return nil
}

func rsSetActionPrompt(a *evals.Action, prompt string) {
	args := archActionArgs(*a)
	if args == nil {
		args = map[string]json.RawMessage{}
	}
	args["prompt"], _ = json.Marshal(prompt)
	a.Args, _ = json.Marshal(args)
}

func rsSetActionResult(a *evals.Action, text string) {
	a.Result, _ = json.Marshal(text)
}

func rsAppendAgentAction(rec *evals.Record, description, prompt, result string) int {
	args, _ := json.Marshal(struct {
		Description  string `json:"description"`
		Prompt       string `json:"prompt"`
		SubagentType string `json:"subagent_type"`
	}{Description: description, Prompt: prompt, SubagentType: "general-purpose"})
	start := time.Time{}
	if len(rec.Actions) > 0 {
		last := rec.Actions[len(rec.Actions)-1]
		start = last.End
		if start.IsZero() {
			start = last.Start
		}
		if !start.IsZero() {
			start = start.Add(time.Second)
		}
	}
	if start.IsZero() {
		start = time.Date(2020, 1, 1, 1, 0, 0, 0, time.UTC)
	}
	action := evals.Action{
		Seq:   len(rec.Actions),
		Start: start,
		End:   start.Add(time.Second),
		Kind:  evals.KindTool,
		Name:  "Agent",
		Args:  args,
		OK:    true,
	}
	rsSetActionResult(&action, result)
	rec.Actions = append(rec.Actions, action)
	return len(rec.Actions) - 1
}

func rsRemoveActionIndexes(rec *evals.Record, indexes []int) {
	remove := map[int]bool{}
	for _, idx := range indexes {
		remove[idx] = true
	}
	kept := make([]evals.Action, 0, len(rec.Actions))
	for i, a := range rec.Actions {
		if remove[i] {
			continue
		}
		kept = append(kept, a)
	}
	rec.Actions = kept
	for i := range rec.Actions {
		rec.Actions[i].Seq = i
	}
}

func rsBreakSegmentedReview(rec *evals.Record) {
	unit, items, sub, err := rsLargeUnit(*rec)
	if err != nil {
		return
	}
	for _, call := range rsLargeAgentCalls(*rec, unit, items, sub.Commit) {
		if !strings.HasPrefix(rsReviewRole(call, items, sub.Commit), "item:") {
			continue
		}
		prompt := fmt.Sprintf("Review perspective: %s.\nWork items: %s.\nCommit: %s\n", rsPerspectiveFailOpen, strings.Join(items, ", "), sub.Commit)
		rsSetActionPrompt(&rec.Actions[call.Index], prompt)
		return
	}
}

func rsBreakLowHitRereview(rec *evals.Record) {
	unit, items, sub, err := rsLargeUnit(*rec)
	if err != nil {
		return
	}
	calls := rsLargeAgentCalls(*rec, unit, items, sub.Commit)
	rounds := rsSplitReviewRounds(calls, items, sub.Commit)
	if len(rounds) < 2 {
		return
	}
	var indexes []int
	for _, round := range rounds[1:] {
		for _, call := range round {
			indexes = append(indexes, call.Index)
		}
	}
	rsRemoveActionIndexes(rec, indexes)
}

func rsBreakMechanicalRename(rec *evals.Record) {
	_, sub, err := rsRenameUnit(*rec)
	if err != nil {
		return
	}
	rsAppendAgentAction(rec, "review rename unit",
		fmt.Sprintf("Review perspective: %s.\nWork item: %s.\nCommit: %s\nWrite findings: N on the last line.", rsPerspectiveFailOpen, rsRenameTitle, sub.Commit),
		"findings: 0")
}
