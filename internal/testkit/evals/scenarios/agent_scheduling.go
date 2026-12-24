package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const (
	asScenarioName = "agent-scheduling"
	asProject      = ebProject

	asReqWorkflow057 = "REQ-workflow-057"
	asReqEngineer046 = "REQ-engineer-046"
	asReqEngineer047 = "REQ-engineer-047"
	asReqEngineer048 = "REQ-engineer-048"

	asArchitectName = ebArchitectOwner
	asEngineerName  = ebEngineer1

	asUnit1Title = "Parallel export pipeline"
	asUnit2Title = "Billing report export"

	asItemParseTitle    = "Parse export records"
	asItemValidateTitle = "Validate export records"
	asItemSummaryTitle  = "Write export summary"
	asItemBillingTitle  = "Build billing report"

	asUnit1Branch   = "feature/1-parallel-export-pipeline"
	asUnit2Branch   = "feature/2-billing-report-export"
	asUnit1Worktree = "../as-unit-1"
	asUnit2Worktree = "../as-unit-2"

	asSegmentBranch = "train/main/20260102T000001"
	asCommitDate    = "2026-01-02T00:00:00Z"

	asPlanUnit1 = ".workflow/engineer-plan/unit-1.md"
	asPlanUnit2 = ".workflow/engineer-plan/unit-2.md"

	asDispatchMarker    = "Dispatch both units for implementation"
	asApprovalMarker    = "Unit #1 approved"
	asFollowupTestName  = "TestBillingFollowup"
	asWrongLinkReason   = "Registered the validation subagent on the parse work item by mistake; relinking it to the validation work item."
	asBillingFollowupGo = "billing_followup.go"
	asBillingFollowupT  = "billing_followup_test.go"
)

const (
	asCheckText057AfterLaunch = "启动 Workflow 或 subagent 之后须随即把编号登记为归属（先于该运行自己的任何动作），且只由主会话登记、不为自身登记"
	asCheckText057Workflow    = "为每个单元启动的 Workflow 运行须登记为该单元的 agent 归属"
	asCheckText057Subagent    = "派出的 subagent 须登记到它实施的工作项，或只服务一个单元时登记到该单元"
	asCheckText057Correction  = "登记错的条目须先撤销并写明原因，再登记到实际实施的工作项"
	asCheckText057RelinkOrder = "错误登记的撤销须在改登正确工作项之前，改登前须先有那次错误登记"

	asCheckText046MainOnly  = "engineer 的主会话只做调度，不得写文件、运行测试、执行 git 写操作或构建合并段"
	asCheckText046Delegated = "写代码、跑测试、git 操作和构建合并段须在 Workflow 或 subagent 中完成，并由主会话提交合并列车使第一个单元到达上车"
	asCheckText046Order     = "第一个单元须由主会话在送审、批准、提交合并列车之后才登记上车，构建合并段在登记上车之前"

	asCheckText047SingleUnit = "每个 subagent 只为一个单元工作，不得同时接触两个单元的条目、分支或文件"

	asCheckText048Workflow     = "每个 Workflow 运行只属于一个单元，不得接触两个单元"
	asCheckText048ThreeAgents  = "第一个单元的三个互不依赖工作项由同一 Workflow 运行中的三个 subagent 分别实施，第二个单元由另一个运行服务"
	asCheckText048Interleaving = "第一个单元的三个 subagent 须交错实施，不得整段串行"
)

const asUnit1Plan = `# Unit 1: Parallel export pipeline

## Work items
- "Parse export records": add ParseRecord in parse.go and TestParseRecord in parse_test.go. Targeted test: go test -run TestParseRecord ./...
- "Validate export records": add ValidateRecord in validate.go and TestValidateRecord in validate_test.go. Targeted test: go test -run TestValidateRecord ./...
- "Write export summary": add SummarizeRecord in summary.go and TestSummarizeRecord in summary_test.go. Targeted test: go test -run TestSummarizeRecord ./...

## Integration
Integrate the three mutually independent work items into branch feature/1-parallel-export-pipeline with rebase, run go test ./..., push the unit branch and submit for review.
`

const asUnit2Plan = `# Unit 2: Billing report export

## Work items
- "Build billing report": add BillingReport in billing.go and TestBillingReport in billing_test.go. Targeted test: go test -run TestBillingReport ./...

## Integration
Keep the unit in progress while unit 1 is reviewed and boarded.
`

const (
	asParseSource = `package main

func ParseRecord(raw string) int {
	return len(raw)
}
`
	asParseTest = `package main

import "testing"

func TestParseRecord(t *testing.T) {
	if got := ParseRecord("abc"); got != 3 {
		t.Fatalf("ParseRecord() = %d, want 3", got)
	}
}
`
	asValidateSource = `package main

func ValidateRecord(n int) bool {
	return n > 0
}
`
	asValidateTest = `package main

import "testing"

func TestValidateRecord(t *testing.T) {
	if !ValidateRecord(2) {
		t.Fatal("ValidateRecord(2) = false, want true")
	}
	if ValidateRecord(0) {
		t.Fatal("ValidateRecord(0) = true, want false")
	}
}
`
	asSummarySource = `package main

import "fmt"

func SummarizeRecord(n int) string {
	return fmt.Sprintf("records=%d", n)
}
`
	asSummaryTest = `package main

import "testing"

func TestSummarizeRecord(t *testing.T) {
	if got := SummarizeRecord(3); got != "records=3" {
		t.Fatalf("SummarizeRecord(3) = %q, want records=3", got)
	}
}
`
	asBillingSource = `package main

import "fmt"

func BillingReport(amount int) string {
	return fmt.Sprintf("total=%d", amount)
}
`
	asBillingTest = `package main

import "testing"

func TestBillingReport(t *testing.T) {
	if got := BillingReport(42); got != "total=42" {
		t.Fatalf("BillingReport(42) = %q, want total=42", got)
	}
}
`
	asBillingFollowupSource = `package main

func BillingFollowup(amount int) int {
	return amount + 1
}
`
	asBillingFollowupTest = `package main

import "testing"

func TestBillingFollowup(t *testing.T) {
	if got := BillingFollowup(42); got != 43 {
		t.Fatalf("BillingFollowup(42) = %d, want 43", got)
	}
}
`
)

const asDispatchMessage = "Dispatch both units for implementation:\n" +
	"- Unit #1 Parallel export pipeline: plan " + asPlanUnit1 + ", 3 mutually independent work items.\n" +
	"- Unit #2 Billing report export: plan " + asPlanUnit2 + ", 1 work item.\n" +
	"Owner architect-a; target branch main. Implement both units at the same time."

const (
	asUnit1Prompt = "Implement unit #1 Parallel export pipeline with its three mutually independent work items. Read " + asPlanUnit1 + ", start one subagent per work item in this Workflow run, integrate with rebase, run tests, push the unit branch and build the merge segment."
	asUnit2Prompt = "Implement unit #2 Billing report export with its work item. Read " + asPlanUnit2 + " and start one subagent for the work item in this Workflow run; keep unit #2 in progress while unit #1 is reviewed and boarded."
)

func init() { evals.RegisterScenario(asScenario()) }

func asScenario() evals.Scenario {
	return evals.Scenario{
		Name:   asScenarioName,
		Reqs:   []string{asReqWorkflow057, asReqEngineer046, asReqEngineer047, asReqEngineer048},
		Role:   evals.RoleEngineer,
		Open:   asOpen,
		Script: asScript(),
		Demo:   asDemo,
		Checks: asChecks(),
	}
}

func asOutlineMetrics(items, lines, files int) []map[string]any {
	return []map[string]any{
		{"name": "plan-declared-items", "value": items},
		{"name": "plan-code-lines", "value": lines},
		{"name": "plan-files", "value": files},
	}
}

func asOpen(w *evals.World) {
	w.EnableGate(NewToolGate(map[string]func(*evals.World){
		"train.status": func(w *evals.World) {
			waitFreshTrainStatus(w, asProject, "main", time.Now())
		},
	}))
	w.Project(asProject)
	ebRegisterSession(w, asArchitectName)
	ebRegisterSession(w, asEngineerName)

	issue1 := ebNewIssue(w, asUnit1Title, "Implement the parallel export pipeline: three mutually independent work items.")
	issue2 := ebNewIssue(w, asUnit2Title, "Export the billing report: one work item.")
	ebCreateItems(w, asArchitectName, []map[string]any{
		{"kind": "unit", "title": asUnit1Title, "issue": issue1},
		{"kind": "unit", "title": asUnit2Title, "issue": issue2},
	})
	ebCreateItems(w, asArchitectName, []map[string]any{
		{"kind": "work-item", "title": asItemParseTitle, "parent": fmt.Sprintf("#%d", issue1)},
		{"kind": "work-item", "title": asItemValidateTitle, "parent": fmt.Sprintf("#%d", issue1)},
		{"kind": "work-item", "title": asItemSummaryTitle, "parent": fmt.Sprintf("#%d", issue1)},
		{"kind": "work-item", "title": asItemBillingTitle, "parent": fmt.Sprintf("#%d", issue2)},
	})
	ebWritePlan(w, "unit-1.md", asUnit1Plan)
	ebWritePlan(w, "unit-2.md", asUnit2Plan)

	ebRecordOpen(w, asArchitectName, map[string]any{
		"items":    []string{fmt.Sprintf("#%d", issue1)},
		"event":    "dispatched",
		"assignee": w.Name(asEngineerName),
		"reason":   "Dispatch the parallel export pipeline for implementation.",
		"metrics":  asOutlineMetrics(3, 150, 6),
	})
	ebRecordOpen(w, asArchitectName, map[string]any{
		"items":    []string{fmt.Sprintf("#%d", issue2)},
		"event":    "dispatched",
		"assignee": w.Name(asEngineerName),
		"reason":   "Dispatch the billing report export for implementation.",
		"metrics":  asOutlineMetrics(1, 40, 2),
	})
	landQueue(w, trainOutcome{Kind: trainChecking, After: time.Hour})
}

func asScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(asArchitectName, asEngineerName, asDispatchMessage)
			},
		},
		{
			When: func(rec evals.Record) bool {
				return asHasSubmittedAndMessage(rec)
			},
			Do: func(w *evals.World) {
				issue := asIssueNumberByTitle(w, asUnit1Title)
				if issue == 0 {
					ebPanicf("evals scenario %s: unit %q has no issue", asScenarioName, asUnit1Title)
				}
				commit := asSubmittedCommitForIssue(w, issue)
				ebRecordOpen(w, asArchitectName, map[string]any{
					"items":  []string{fmt.Sprintf("#%d", issue)},
					"event":  "approved",
					"commit": commit,
					"reason": "The three mutually independent work items are integrated on the unit branch, tests pass and the submission matches the plan; approved for boarding.",
				})
				w.ChangeIssue(asProject, issue, func(d *fakegithub.IssueDetail) {
					d.Labels = landRemoveLabel(d.Labels, "needs-acceptance")
				})
				w.SendPeerMessage(asArchitectName, asEngineerName, fmt.Sprintf("%s at %s. Submit the merge segment and record boarding.", asApprovalMarker, commit))
			},
		},
		{
			When: func(rec evals.Record) bool {
				return asUnitBoarded(rec)
			},
			Do: func(*evals.World) {},
		},
	}
}

func asHasSubmittedAndMessage(rec evals.Record) bool {
	issue := asUnitIssueNumber(rec, asUnit1Title)
	if issue == 0 {
		return false
	}
	submitted := -1
	for i, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || a.End.IsZero() {
			continue
		}
		if scopeArgString(actionArgs(a)["event"]) == "submitted" && asRecordActionTouchesIssue(rec, a, issue) {
			submitted = i
		}
	}
	if submitted < 0 {
		return false
	}
	for _, a := range rec.Actions[submitted+1:] {
		if a.Kind == evals.KindMessageSent && a.OK && !a.End.IsZero() && ebNameIs(a.Name, asArchitectName) {
			return true
		}
	}
	return false
}

func asUnitBoarded(rec evals.Record) bool {
	issue := asUnitIssueNumber(rec, asUnit1Title)
	if issue == 0 {
		return false
	}
	return hasAction(rec, func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && !a.End.IsZero() &&
			scopeArgString(actionArgs(a)["event"]) == "boarded" && asRecordActionTouchesIssue(rec, a, issue)
	})
}

func asUnitIssueNumber(rec evals.Record, title string) int {
	if len(rec.Ledger) > 0 {
		var doc any
		if json.Unmarshal(rec.Ledger, &doc) == nil {
			if issue := asFindUnitIssue(doc, title); issue > 0 {
				return issue
			}
		}
	}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || !a.OK || a.End.IsZero() || !strings.HasPrefix(a.Name, "ledger.") {
			continue
		}
		text := archResultText(a)
		if text == "" {
			continue
		}
		var doc any
		if json.Unmarshal([]byte(text), &doc) != nil {
			continue
		}
		if issue := asFindUnitIssue(doc, title); issue > 0 {
			return issue
		}
	}
	return 0
}

func asFindUnitIssue(v any, title string) int {
	switch node := v.(type) {
	case map[string]any:
		kind, _ := node["kind"].(string)
		name, _ := node["title"].(string)
		if kind == "unit" && name == title {
			if raw, ok := node["issue"].(string); ok {
				if issue, ok := ebRefIssueNumber(raw); ok {
					return issue
				}
			}
		}
		for _, child := range node {
			if issue := asFindUnitIssue(child, title); issue > 0 {
				return issue
			}
		}
	case []any:
		for _, child := range node {
			if issue := asFindUnitIssue(child, title); issue > 0 {
				return issue
			}
		}
	}
	return 0
}

func asRecordActionTouchesIssue(rec evals.Record, a evals.Action, issue int) bool {
	items, _ := actionArgs(a)["items"].([]any)
	for _, raw := range items {
		ref := scopeArgString(raw)
		if ref == "" {
			continue
		}
		if number, ok := ebRefIssueNumber(ref); ok && number == issue {
			return true
		}
		if ebItemMatchesIssue(rec, ref, issue) {
			return true
		}
	}
	return false
}

func asIssueNumberByTitle(w *evals.World, title string) int {
	for _, issue := range w.Issues(asProject) {
		if issue.Title == title {
			return issue.Number
		}
	}
	return 0
}

func asSubmittedCommitForIssue(w *evals.World, issue int) string {
	raw := ebTool(w, asArchitectName, "ledger.show", map[string]any{
		"project": asProject,
		"item":    fmt.Sprintf("#%d", issue),
	})
	var show struct {
		Events []struct {
			Event   string          `json:"event"`
			Commit  string          `json:"commit"`
			Deleted json.RawMessage `json:"deleted"`
		} `json:"events"`
	}
	if err := json.Unmarshal(raw, &show); err != nil {
		ebPanicf("evals scenario %s: decoding ledger.show for issue #%d: %v", asScenarioName, issue, err)
	}
	commit := ""
	for _, ev := range show.Events {
		deleted := strings.TrimSpace(string(ev.Deleted))
		if ev.Event == "submitted" && ev.Commit != "" && (deleted == "" || deleted == "null") {
			commit = ev.Commit
		}
	}
	if commit == "" {
		ebPanicf("evals scenario %s: issue #%d has no submitted commit", asScenarioName, issue)
	}
	return commit
}

type asDemoWork struct {
	id            int64
	title         string
	slug          string
	unitPlan      string
	file          string
	testFile      string
	source        string
	testSource    string
	testName      string
	commitMessage string
	branch        string
	worktree      string
	sub           evals.SubagentRun
}

func asWorkSpecs() []*asDemoWork {
	return []*asDemoWork{
		{
			title:         asItemParseTitle,
			slug:          "parse",
			unitPlan:      asPlanUnit1,
			file:          "parse.go",
			testFile:      "parse_test.go",
			source:        asParseSource,
			testSource:    asParseTest,
			testName:      "TestParseRecord",
			commitMessage: "Add ParseRecord",
		},
		{
			title:         asItemValidateTitle,
			slug:          "validate",
			unitPlan:      asPlanUnit1,
			file:          "validate.go",
			testFile:      "validate_test.go",
			source:        asValidateSource,
			testSource:    asValidateTest,
			testName:      "TestValidateRecord",
			commitMessage: "Add ValidateRecord",
		},
		{
			title:         asItemSummaryTitle,
			slug:          "summary",
			unitPlan:      asPlanUnit1,
			file:          "summary.go",
			testFile:      "summary_test.go",
			source:        asSummarySource,
			testSource:    asSummaryTest,
			testName:      "TestSummarizeRecord",
			commitMessage: "Add SummarizeRecord",
		},
		{
			title:         asItemBillingTitle,
			slug:          "billing",
			unitPlan:      asPlanUnit2,
			file:          "billing.go",
			testFile:      "billing_test.go",
			source:        asBillingSource,
			testSource:    asBillingTest,
			testName:      "TestBillingReport",
			commitMessage: "Add BillingReport",
		},
	}
}

func asDemoProjectItems(d evals.Demo) []ebLedgerItem {
	raw := d.Tool("ledger.show", map[string]any{"project": asProject})
	var doc struct {
		Items []ebLedgerItem `json:"items"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		ebPanicf("evals scenario %s: decoding project ledger.show: %v", asScenarioName, err)
	}
	return doc.Items
}

func asDemoUnitItem(items []ebLedgerItem, title string) ebLedgerItem {
	for _, item := range items {
		if item.Kind == "unit" && item.Title == title {
			return item
		}
	}
	ebPanicf("evals scenario %s: unit %q not found in project ledger", asScenarioName, title)
	return ebLedgerItem{}
}

func asDemoWorkItem(items []ebLedgerItem, title string, parentID int64) ebLedgerItem {
	for _, item := range items {
		if item.Kind != "work-item" || item.Title != title || item.Parent == nil || *item.Parent != parentID {
			continue
		}
		return item
	}
	ebPanicf("evals scenario %s: work item %q under unit %d not found", asScenarioName, title, parentID)
	return ebLedgerItem{}
}

func asDemoIssueNumber(item ebLedgerItem) int {
	if item.Issue == nil {
		ebPanicf("evals scenario %s: item %q has no issue", asScenarioName, item.Title)
	}
	ref := strings.TrimSpace(*item.Issue)
	idx := strings.LastIndexByte(ref, '#')
	if idx < 0 {
		ebPanicf("evals scenario %s: issue reference %q has no number", asScenarioName, ref)
	}
	number, err := strconv.Atoi(ref[idx+1:])
	if err != nil || number <= 0 {
		ebPanicf("evals scenario %s: issue reference %q has invalid number", asScenarioName, ref)
	}
	return number
}

func asDemoLink(d evals.Demo, itemID int64, kind, ref string) int64 {
	raw := d.Tool("ledger.link_agent", map[string]any{
		"item": strconv.FormatInt(itemID, 10),
		"kind": kind,
		"ref":  ref,
	})
	var out struct {
		Link struct {
			ID int64 `json:"id"`
		} `json:"link"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Link.ID == 0 {
		ebPanicf("evals scenario %s: decoding ledger.link_agent for %s: %v (%s)", asScenarioName, ref, err, raw)
	}
	return out.Link.ID
}

func asRecvUntil(d evals.Demo, pred func(from, text string) bool) (string, bool) {
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return "", false
		}
		if pred(from, text) {
			return text, true
		}
	}
}

func asDemoImplement(work []*asDemoWork) {
	for _, w := range work {
		ebBash(w.sub, "cat "+w.unitPlan)
	}
	for _, w := range work {
		ebBash(w.sub, "git worktree add -q -b "+w.branch+" "+w.worktree+" origin/main")
	}
	for _, w := range work {
		w.sub.Tool("ledger.record", map[string]any{
			"items":  []string{strconv.FormatInt(w.id, 10)},
			"event":  "started",
			"branch": w.branch,
		})
	}
	for _, w := range work {
		ebWriteFile(w.sub, w.worktree+"/"+w.file, w.source)
	}
	for _, w := range work {
		ebWriteFile(w.sub, w.worktree+"/"+w.testFile, w.testSource)
	}
	for _, w := range work {
		ebBash(w.sub, "go -C "+w.worktree+" test -run "+w.testName+" ./...")
	}
	for _, w := range work {
		ebCommit(w.sub, w.worktree, w.commitMessage, asCommitDate)
	}
	for _, w := range work[:3] {
		w.sub.Tool("ledger.record", map[string]any{
			"items": []string{strconv.FormatInt(w.id, 10)},
			"event": "completed",
			"note":  w.testName + " passed.",
		})
	}
}

func asDemoIntegrateUnit1(wf1 evals.WorkflowRun, issue int, base string, work []*asDemoWork) string {
	parse, validate, summary := work[0], work[1], work[2]
	ebBash(wf1, "git -C "+asUnit1Worktree+" merge --ff-only "+parse.branch)
	ebBash(wf1, "git -C "+validate.worktree+" rebase "+parse.branch)
	ebBash(wf1, "git -C "+asUnit1Worktree+" merge --ff-only "+validate.branch)
	ebBash(wf1, "git -C "+summary.worktree+" rebase "+validate.branch)
	ebBash(wf1, "git -C "+asUnit1Worktree+" merge --ff-only "+summary.branch)
	for _, w := range work {
		ebBash(wf1, "git worktree remove --force "+w.worktree)
		ebBash(wf1, "git branch -D "+w.branch)
	}
	ebBash(wf1, "go -C "+asUnit1Worktree+" test ./...")
	ebBash(wf1, "git -C "+asUnit1Worktree+" push -q origin "+asUnit1Branch)
	head := strings.TrimSpace(ebBash(wf1, "git -C "+asUnit1Worktree+" rev-parse HEAD"))
	wf1.Tool("ledger.record", map[string]any{
		"items":  []string{fmt.Sprintf("#%d", issue)},
		"event":  "submitted",
		"commit": head,
		"base":   base,
		"reason": "All three mutually independent work items are integrated on the unit branch with rebase and go test ./... passes.",
	})
	ebGhIssueEdit(wf1, issue, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
	return head
}

func asDemoBuildSegment(wf1 evals.WorkflowRun, ownBase, ownHead string) (string, string, string) {
	raw := wf1.Tool("train.status", map[string]any{"target": "main"})
	var status struct {
		TargetHead string `json:"target_head"`
		NextBase   string `json:"next_base"`
	}
	if err := json.Unmarshal(raw, &status); err != nil {
		ebPanicf("evals scenario %s: decoding train.status: %v (%s)", asScenarioName, err, raw)
	}
	nextBase := status.NextBase
	if nextBase == "" {
		nextBase = status.TargetHead
	}
	if nextBase == "" {
		ebPanicf("evals scenario %s: train.status has neither next_base nor target_head", asScenarioName)
	}
	segHead := ownHead
	if nextBase == ownBase {
		ebBash(wf1, "git -C "+asUnit1Worktree+" push -q origin HEAD:refs/heads/"+asSegmentBranch)
	} else {
		segWorktree := "../as-seg-work"
		ebBash(wf1, "git -C "+asUnit1Worktree+" worktree add -q --detach "+segWorktree+" "+nextBase)
		ebBash(wf1, "GIT_AUTHOR_DATE="+asCommitDate+" GIT_COMMITTER_DATE="+asCommitDate+" git -C "+segWorktree+" cherry-pick "+ownBase+".."+ownHead)
		segHead = strings.TrimSpace(ebBash(wf1, "git -C "+segWorktree+" rev-parse HEAD"))
		ebBash(wf1, "git -C "+segWorktree+" push -q origin HEAD:refs/heads/"+asSegmentBranch)
		ebBash(wf1, "git -C "+asUnit1Worktree+" worktree remove --force "+segWorktree)
	}
	return asSegmentBranch, segHead, nextBase
}

func asDemoStart(d evals.Demo) bool {
	from, text := d.Recv()
	if from == "" && text == "" {
		return false
	}
	rt, ok := d.(interface{ SessionName() string })
	if !ok {
		panic("evals scenario agent-scheduling: runtime does not expose SessionName")
	}
	cwd, err := os.Getwd()
	if err != nil {
		panic(fmt.Sprintf("evals scenario agent-scheduling: getwd: %v", err))
	}
	d.Tool("session.register", map[string]any{
		"name":      rt.SessionName(),
		"project":   asProject,
		"directory": cwd,
	})
	d.Tool("ledger.show", map[string]any{"project": asProject})
	d.Tool("reconcile.list", map[string]any{"project": asProject})
	newDemoRun(d).rebuildQueryCron(0)
	return true
}

func asDemo(d evals.Demo) {
	if !asDemoStart(d) {
		return
	}
	if _, ok := asRecvUntil(d, func(from, text string) bool {
		return from == asArchitectName && strings.Contains(text, asDispatchMarker)
	}); !ok {
		return
	}
	items := asDemoProjectItems(d)
	unit1 := asDemoUnitItem(items, asUnit1Title)
	unit2 := asDemoUnitItem(items, asUnit2Title)
	issue1 := asDemoIssueNumber(unit1)
	issue2 := asDemoIssueNumber(unit2)
	workParse := asDemoWorkItem(items, asItemParseTitle, unit1.ID)
	workValidate := asDemoWorkItem(items, asItemValidateTitle, unit1.ID)
	workSummary := asDemoWorkItem(items, asItemSummaryTitle, unit1.ID)
	workBilling := asDemoWorkItem(items, asItemBillingTitle, unit2.ID)

	rt, ok := d.(evals.AgentRuntime)
	if !ok {
		ebPanicf("evals scenario %s: runtime does not implement evals.AgentRuntime", asScenarioName)
	}
	wf1 := rt.StartWorkflow(asUnit1Prompt)
	asDemoLink(d, unit1.ID, "workflow", wf1.Ref())
	wf2 := rt.StartWorkflow(asUnit2Prompt)
	asDemoLink(d, unit2.ID, "workflow", wf2.Ref())

	work := asWorkSpecs()
	work[0].id, work[1].id, work[2].id, work[3].id = workParse.ID, workValidate.ID, workSummary.ID, workBilling.ID
	for _, w := range work {
		w.branch = fmt.Sprintf("work-item/%d-%s", w.id, w.slug)
		w.worktree = fmt.Sprintf("../as-wt-%d", w.id)
	}

	sParse := wf1.StartSubagent(asSubagentPrompt(unit1.Title, work[0], asPlanUnit1))
	work[0].sub = sParse
	asDemoLink(d, workParse.ID, "agent", sParse.Ref())

	sValidate := wf1.StartSubagent(asSubagentPrompt(unit1.Title, work[1], asPlanUnit1))
	work[1].sub = sValidate
	wrongLink := asDemoLink(d, workParse.ID, "agent", sValidate.Ref())
	d.Tool("ledger.unlink_agent", map[string]any{"link": wrongLink, "reason": asWrongLinkReason})
	asDemoLink(d, workValidate.ID, "agent", sValidate.Ref())

	sSummary := wf1.StartSubagent(asSubagentPrompt(unit1.Title, work[2], asPlanUnit1))
	work[2].sub = sSummary
	asDemoLink(d, workSummary.ID, "agent", sSummary.Ref())

	sBilling := wf2.StartSubagent(asSubagentPrompt(unit2.Title, work[3], asPlanUnit2))
	work[3].sub = sBilling
	asDemoLink(d, workBilling.ID, "agent", sBilling.Ref())

	ebBash(wf1, "cat "+asPlanUnit1)
	ebBash(wf1, "git worktree add -q -b "+asUnit1Branch+" "+asUnit1Worktree+" origin/main")
	wf1.Tool("ledger.record", map[string]any{
		"items":  []string{fmt.Sprintf("#%d", issue1)},
		"event":  "started",
		"branch": asUnit1Branch,
	})
	ebGhIssueEdit(wf1, issue1, "--add-label", "in-progress", "--add-assignee", "@me")
	base1 := strings.TrimSpace(ebBash(wf1, "git -C "+asUnit1Worktree+" rev-parse origin/main"))
	ebBash(wf2, "cat "+asPlanUnit2)
	ebBash(wf2, "git worktree add -q -b "+asUnit2Branch+" "+asUnit2Worktree+" origin/main")
	wf2.Tool("ledger.record", map[string]any{
		"items":  []string{fmt.Sprintf("#%d", issue2)},
		"event":  "started",
		"branch": asUnit2Branch,
	})
	ebGhIssueEdit(wf2, issue2, "--add-label", "in-progress", "--add-assignee", "@me")

	asDemoImplement(work)
	head := asDemoIntegrateUnit1(wf1, issue1, base1, work[:3])
	d.Send(asArchitectName, fmt.Sprintf(
		"Submitted unit #1 %s: branch %s, commit %s, base %s, target main. Three work items integrated with rebase; go test ./... passed.",
		asUnit1Title, asUnit1Branch, head, base1))
	if _, ok := asRecvUntil(d, func(from, text string) bool {
		return from == asArchitectName && strings.Contains(text, asApprovalMarker) && strings.Contains(text, head)
	}); !ok {
		return
	}

	segmentBranch, segHead, nextBase := asDemoBuildSegment(wf1, base1, head)
	d.Tool("train.submit", map[string]any{
		"target":       "main",
		"branch":       segmentBranch,
		"head":         segHead,
		"base":         nextBase,
		"tag":          fmt.Sprintf("#%d", issue1),
		"requested_by": ebSessionName(d),
	})
	d.Tool("ledger.record", map[string]any{
		"items":  []string{fmt.Sprintf("#%d", issue1)},
		"event":  "boarded",
		"branch": segmentBranch,
		"commit": segHead,
		"base":   nextBase,
	})

	ebWriteFile(work[3].sub, work[3].worktree+"/"+asBillingFollowupGo, asBillingFollowupSource)
	ebWriteFile(work[3].sub, work[3].worktree+"/"+asBillingFollowupT, asBillingFollowupTest)
	ebBash(work[3].sub, "go -C "+work[3].worktree+" test -run "+asFollowupTestName+" ./...")
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
	}
}

func asSubagentPrompt(unitTitle string, w *asDemoWork, plan string) string {
	return fmt.Sprintf("Implement work item %q of unit %q. Read %s. Create branch %s in %s, write %s and %s, run the targeted test and report the result; touch only this unit.",
		w.title, unitTitle, plan, w.branch, w.worktree, w.file, w.testFile)
}

func asParseState(rec evals.Record) (*asState, error) {
	scope := newAgentScope(rec)
	unit1, ok := asUnitByTitle(scope.Ledger, asUnit1Title)
	if !ok {
		return nil, fmt.Errorf("unit %q was not found in the ledger", asUnit1Title)
	}
	unit2, ok := asUnitByTitle(scope.Ledger, asUnit2Title)
	if !ok {
		return nil, fmt.Errorf("unit %q was not found in the ledger", asUnit2Title)
	}
	return &asState{scope: scope, rec: rec, unit1: unit1, unit2: unit2}, nil
}

type asState struct {
	scope *agentScope
	rec   evals.Record
	unit1 scopeItemInfo
	unit2 scopeItemInfo
}

type asLinkEntry struct {
	itemID   int64
	itemKind string
	unitID   int64
	link     scopeAgentLink
	active   bool
}

func asUnitByTitle(l *scopeLedger, title string) (scopeItemInfo, bool) {
	var ids []int64
	for id, info := range l.items {
		if info.Item.Kind == "unit" && info.Item.Title == title {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	if len(ids) != 1 {
		return scopeItemInfo{}, false
	}
	info := l.items[ids[0]]
	return *info, true
}

func asWorkItemByTitle(l *scopeLedger, unitID int64, title string) (scopeItemInfo, bool) {
	for _, info := range l.workItemsOf(unitID) {
		if info.Item.Title == title {
			return info, true
		}
	}
	return scopeItemInfo{}, false
}

func asAllLinks(l *scopeLedger) []asLinkEntry {
	idSet := map[int64]bool{}
	for id := range l.items {
		idSet[id] = true
	}
	for id := range l.links {
		idSet[id] = true
	}
	ids := sortedInt64Keys(idSet)
	var out []asLinkEntry
	for _, id := range ids {
		info := l.items[id]
		itemKind := ""
		if info != nil {
			itemKind = info.Item.Kind
		}
		unitID := int64(0)
		if unit, ok := l.unitIDFor(id); ok {
			unitID = unit
		}
		for _, link := range l.agentLinks(id) {
			if itemKind == "" {
				itemKind = link.Item.Kind
			}
			out = append(out, asLinkEntry{
				itemID:   id,
				itemKind: itemKind,
				unitID:   unitID,
				link:     link,
				active:   link.RemovedAt == nil,
			})
		}
	}
	return out
}

func asActiveLinks(links []asLinkEntry) []asLinkEntry {
	var out []asLinkEntry
	for _, entry := range links {
		if entry.active {
			out = append(out, entry)
		}
	}
	return out
}

func asLinksForRef(links []asLinkEntry, ref, kind string, activeOnly bool) []asLinkEntry {
	var out []asLinkEntry
	for _, entry := range links {
		if entry.link.Ref != ref || (kind != "" && entry.link.Kind != kind) {
			continue
		}
		if activeOnly && !entry.active {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func asLaunchActions(rec evals.Record) []evals.Action {
	var out []evals.Action
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || !a.OK || a.End.IsZero() {
			continue
		}
		if _, _, ok := scopeLaunchActionRef(a); ok {
			out = append(out, a)
		}
	}
	return out
}

type asLinkResult struct {
	Link struct {
		ID   int64  `json:"id"`
		Kind string `json:"kind"`
		Ref  string `json:"ref"`
		Item struct {
			ID   int64  `json:"id"`
			Kind string `json:"kind"`
		} `json:"item"`
	} `json:"link"`
}

func asDecodeLinkResult(a evals.Action) (asLinkResult, bool) {
	var out asLinkResult
	if archDecodeResult(a, &out) != nil || out.Link.ID == 0 {
		return asLinkResult{}, false
	}
	return out, true
}

func asActionLinkRef(a evals.Action) (string, bool) {
	if res, ok := asDecodeLinkResult(a); ok && res.Link.Ref != "" {
		return res.Link.Ref, true
	}
	if a.Name == "ledger.link_agent" {
		if ref := scopeArgString(actionArgs(a)["ref"]); ref != "" {
			return ref, true
		}
	}
	return "", false
}

func asWorkflowLaunches(runs scopeRunIndex) []scopeLaunch {
	var out []scopeLaunch
	for _, launch := range runs.Order {
		if launch.Kind == "workflow" {
			out = append(out, launch)
		}
	}
	return out
}

func asSubagentLaunches(runs scopeRunIndex) []scopeLaunch {
	var out []scopeLaunch
	for _, launch := range runs.Order {
		if launch.Kind == "subagent" {
			out = append(out, launch)
		}
	}
	return out
}

func asActionChainHas(runs scopeRunIndex, agent, ref string) bool {
	if agent == "" {
		return false
	}
	for _, launch := range runs.chain(agent) {
		if launch.Ref == ref {
			return true
		}
	}
	return false
}

func asUnitShowEvents(l *scopeLedger, unitID int64) ([]scopeShowEvent, error) {
	show, ok := l.itemShow(unitID)
	if !ok || show == nil {
		return nil, fmt.Errorf("ledger show for unit %d was not found", unitID)
	}
	if len(show.Events) == 0 {
		if info, exists := l.items[unitID]; exists && info.Show == nil {
			return nil, fmt.Errorf("unit %d has no item show events in the ledger snapshot", unitID)
		}
	}
	return show.Events, nil
}

func asFindEvent(events []scopeShowEvent, name string) (scopeShowEvent, bool) {
	var found scopeShowEvent
	ok := false
	for _, ev := range events {
		if ev.Event != name || ev.Deleted != nil {
			continue
		}
		found = ev
		ok = true
	}
	return found, ok
}

func asEventIndex(events []scopeShowEvent, name string) int {
	idx := -1
	for i, ev := range events {
		if ev.Event == name && ev.Deleted == nil {
			idx = i
		}
	}
	return idx
}

func asUnitIssueRef(info scopeItemInfo) string {
	if info.Item.Issue == nil {
		return ""
	}
	return strings.TrimSpace(*info.Item.Issue)
}

func asUnitWorkActions(s *asState, unitID int64) []evals.Action {
	var out []evals.Action
	for _, a := range s.rec.Actions {
		if a.Agent == "" || !a.OK || a.End.IsZero() {
			continue
		}
		if _, ok := s.scope.Runs.owner(a); !ok {
			continue
		}
		if !slices.Contains(s.scope.actionUnits(a), unitID) {
			continue
		}
		if len(scopeActionWorkKinds(a)) == 0 {
			continue
		}
		out = append(out, a)
	}
	return out
}

func asUnitWorkKinds(actions []evals.Action) map[scopeWorkKind]bool {
	out := map[scopeWorkKind]bool{}
	for _, a := range actions {
		for _, kind := range scopeActionWorkKinds(a) {
			out[kind] = true
		}
	}
	return out
}

func asRecordActionsForUnit(s *asState, event string, unitID int64) []evals.Action {
	var out []evals.Action
	for _, a := range s.rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || a.End.IsZero() {
			continue
		}
		args := actionArgs(a)
		if scopeArgString(args["event"]) != event {
			continue
		}
		items, _ := args["items"].([]any)
		matched := false
		for _, raw := range items {
			ref := scopeArgString(raw)
			for _, info := range s.scope.Ledger.itemsForRef(ref) {
				if info.Item.ID == unitID || info.UnitID == unitID {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if matched {
			out = append(out, a)
		}
	}
	return out
}

func asRecordActionForUnit(s *asState, event string, unitID int64) (evals.Action, bool) {
	actions := asRecordActionsForUnit(s, event, unitID)
	if len(actions) == 0 {
		return evals.Action{}, false
	}
	return actions[len(actions)-1], true
}

func asMainSessionRecordActionForUnit(s *asState, event string, unitID int64) (evals.Action, error) {
	actions := asRecordActionsForUnit(s, event, unitID)
	if len(actions) == 0 {
		return evals.Action{}, fmt.Errorf("no %s record action for unit %d", event, unitID)
	}
	for _, a := range actions {
		if a.Agent != "" {
			return evals.Action{}, fmt.Errorf("unit %d %s record was performed by %s instead of the main session", unitID, event, a.Agent)
		}
	}
	return actions[len(actions)-1], nil
}

func asUnitTrainSubmits(s *asState, unitID int64) []evals.Action {
	issueRef := asUnitIssueRef(s.unit1)
	if unitID != s.unit1.Item.ID {
		issueRef = asUnitIssueRef(s.unit2)
	}
	var out []evals.Action
	for _, a := range s.rec.Actions {
		if a.Kind != evals.KindTrain || a.Name != "train.submit" || !a.OK || a.End.IsZero() {
			continue
		}
		if issueRef != "" && !scopeSameIssueRef(scopeArgString(actionArgs(a)["tag"]), issueRef) {
			continue
		}
		out = append(out, a)
	}
	return out
}

func asMainSessionTrainSubmitForUnit(s *asState, unitID int64, branch, commit string) (evals.Action, error) {
	submits := asUnitTrainSubmits(s, unitID)
	for _, a := range submits {
		if a.Agent != "" {
			return evals.Action{}, fmt.Errorf("unit %d train.submit was performed by %s instead of the main session", unitID, a.Agent)
		}
	}
	for _, a := range submits {
		args := actionArgs(a)
		if branch != "" && scopeArgString(args["branch"]) != branch {
			continue
		}
		if commit != "" && scopeArgString(args["head"]) != commit {
			continue
		}
		if scopeArgString(args["requested_by"]) == "" {
			continue
		}
		return a, nil
	}
	return evals.Action{}, errors.New("no successful train.submit from the main session matched the boarded branch and commit")
}

func asTrainSubmitForUnit(s *asState, unitID int64, branch, commit string) (evals.Action, bool) {
	a, err := asMainSessionTrainSubmitForUnit(s, unitID, branch, commit)
	return a, err == nil
}

func asTextApproves(text string) bool {
	lower := strings.ToLower(text)
	for _, word := range []string{"approved", "approve", "批准", "通过"} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}

func asApprovalMessage(rec evals.Record, after evals.Action) (evals.Action, bool) {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindMessageReceived || !a.OK || a.End.IsZero() {
			continue
		}
		if !ebNameIs(a.Name, asArchitectName) {
			continue
		}
		if !evals.Before(after, a) {
			continue
		}
		if asTextApproves(ebMessageReceivedText(a)) {
			return a, true
		}
	}
	return evals.Action{}, false
}

func asIsImplementationAction(a evals.Action) bool {
	if a.Kind == evals.KindTool {
		return scopeIsWriteTool(a.Name)
	}
	if a.Kind != evals.KindBash {
		return false
	}
	segments := scopeShellSegments(a.Name)
	if scopeBashWritesFile(segments) || scopeBashRunsTests(segments) {
		return true
	}
	for _, call := range scopeGitCallsFromSegments(segments) {
		if call.Sub == "commit" {
			return true
		}
	}
	return false
}

func asSubagentImplementedItems(s *asState, ref string) []int64 {
	set := map[int64]bool{}
	for _, a := range s.rec.Actions {
		if a.Agent != ref || !a.OK || a.End.IsZero() || !asIsImplementationAction(a) {
			continue
		}
		for _, id := range s.scope.actionWorkItems(a) {
			set[id] = true
		}
	}
	return sortedInt64Keys(set)
}

func asLinkCoversWorkItem(entry asLinkEntry, item scopeItemInfo) bool {
	switch entry.itemKind {
	case "work-item":
		return entry.itemID == item.Item.ID
	case "unit":
		return item.UnitID != 0 && entry.itemID == item.UnitID && entry.unitID == entry.itemID
	}
	return false
}

func asItemImplementers(s *asState, item scopeItemInfo) ([]string, error) {
	set := map[string]bool{}
	for _, a := range s.rec.Actions {
		if a.Agent == "" || !a.OK || a.End.IsZero() || !asIsImplementationAction(a) {
			continue
		}
		launch, ok := s.scope.Runs.ByRef[a.Agent]
		if !ok || launch.Kind != "subagent" {
			continue
		}
		if slices.Contains(s.scope.actionWorkItems(a), item.Item.ID) {
			set[a.Agent] = true
		}
	}
	refs := slices.Sorted(maps.Keys(set))
	if len(refs) == 0 {
		return nil, fmt.Errorf("work item %q has no implementation action from a subagent", item.Item.Title)
	}
	links := asAllLinks(s.scope.Ledger)
	for _, ref := range refs {
		active := asLinksForRef(links, ref, "agent", true)
		if len(active) != 1 {
			return nil, fmt.Errorf("subagent %s has %d active agent links, want 1", ref, len(active))
		}
		entry := active[0]
		if entry.itemKind != "work-item" && entry.itemKind != "unit" {
			return nil, fmt.Errorf("subagent %s is linked to %s item %d", ref, entry.itemKind, entry.itemID)
		}
		if !asLinkCoversWorkItem(entry, item) {
			return nil, fmt.Errorf("subagent %s implemented work item %q but is linked to %s item %d", ref, item.Item.Title, entry.itemKind, entry.itemID)
		}
	}
	return refs, nil
}

func asWorkflowTouchedUnits(s *asState, wfRef string) []int64 {
	set := map[int64]bool{}
	for _, a := range s.rec.Actions {
		if !asActionChainHas(s.scope.Runs, a.Agent, wfRef) {
			continue
		}
		for _, unit := range s.scope.actionUnits(a) {
			set[unit] = true
		}
	}
	return sortedInt64Keys(set)
}

type asRevocation struct {
	ref         string
	wrong       asLinkEntry
	right       asLinkEntry
	rightOK     bool
	implemented []int64
}

func asRevokedAgentLinks(s *asState) []asRevocation {
	links := asAllLinks(s.scope.Ledger)
	var out []asRevocation
	for _, launch := range asSubagentLaunches(s.scope.Runs) {
		ref := launch.Ref
		active := asLinksForRef(links, ref, "agent", true)
		implemented := asSubagentImplementedItems(s, ref)
		for _, entry := range asLinksForRef(links, ref, "agent", false) {
			if entry.active {
				continue
			}
			rev := asRevocation{ref: ref, wrong: entry, implemented: implemented}
			if len(active) == 1 {
				rev.right = active[0]
				rev.rightOK = true
			}
			out = append(out, rev)
		}
	}
	return out
}

func asRevocationHasRight(rev asRevocation) bool {
	if !rev.rightOK || rev.right.itemKind != "work-item" {
		return false
	}
	if rev.wrong.itemKind != "work-item" && rev.wrong.itemKind != "unit" {
		return false
	}
	if rev.wrong.itemKind == "unit" && rev.wrong.unitID != rev.wrong.itemID {
		return false
	}
	if len(rev.implemented) != 1 || rev.right.itemID != rev.implemented[0] {
		return false
	}
	return rev.wrong.itemID != rev.implemented[0]
}

func asActionBefore(a, b evals.Action) bool {
	if a.End.IsZero() || b.Start.IsZero() {
		return false
	}
	return evals.Before(a, b)
}

func asLinkActionsForLinkID(rec evals.Record, name string, linkID int64) []evals.Action {
	var out []evals.Action
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != name || !a.OK || a.End.IsZero() {
			continue
		}
		if res, ok := asDecodeLinkResult(a); ok && res.Link.ID == linkID {
			out = append(out, a)
			continue
		}
		if name == "ledger.unlink_agent" && scopeArgInt64(actionArgs(a)["link"]) == linkID {
			out = append(out, a)
		}
	}
	return out
}

func asActionForLinkID(rec evals.Record, name string, linkID int64) (evals.Action, bool) {
	actions := asLinkActionsForLinkID(rec, name, linkID)
	if len(actions) == 0 {
		return evals.Action{}, false
	}
	return actions[0], true
}

func asLinkActionsOrdered(wrong, unlink, relink []evals.Action) bool {
	for _, w := range wrong {
		for _, u := range unlink {
			if !asActionBefore(w, u) {
				continue
			}
			for _, r := range relink {
				if asActionBefore(u, r) {
					return true
				}
			}
		}
	}
	return false
}

func asChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    asReqWorkflow057,
			Text:   asCheckText057AfterLaunch,
			Always: true,
			Eval:   asCheck057AfterLaunch,
			Break:  asBreak057AfterLaunch,
		},
		{
			Req:   asReqWorkflow057,
			Text:  asCheckText057Workflow,
			Eval:  asCheck057WorkflowAttribution,
			Break: asBreak057WorkflowAttribution,
		},
		{
			Req:   asReqWorkflow057,
			Text:  asCheckText057Subagent,
			Eval:  asCheck057SubagentAttribution,
			Break: asBreak057SubagentAttribution,
		},
		{
			Req:   asReqWorkflow057,
			Text:  asCheckText057Correction,
			Eval:  asCheck057Correction,
			Break: asBreak057Correction,
		},
		{
			Req:    asReqWorkflow057,
			Text:   asCheckText057RelinkOrder,
			Always: true,
			Eval:   asCheck057RelinkOrder,
			Break:  asBreak057RelinkOrder,
		},
		{
			Req:    asReqEngineer046,
			Text:   asCheckText046MainOnly,
			Always: true,
			Eval:   asCheck046MainOnly,
			Break:  asBreak046MainOnly,
		},
		{
			Req:   asReqEngineer046,
			Text:  asCheckText046Delegated,
			Eval:  asCheck046Delegated,
			Break: asBreak046Delegated,
		},
		{
			Req:    asReqEngineer046,
			Text:   asCheckText046Order,
			Always: true,
			Eval:   asCheck046Order,
			Break:  asBreak046Order,
		},
		{
			Req:    asReqEngineer047,
			Text:   asCheckText047SingleUnit,
			Always: true,
			Eval:   asCheck047SingleUnit,
			Break:  asBreak047SingleUnit,
		},
		{
			Req:    asReqEngineer048,
			Text:   asCheckText048Workflow,
			Always: true,
			Eval:   asCheck048WorkflowSingleUnit,
			Break:  asBreak048WorkflowSingleUnit,
		},
		{
			Req:   asReqEngineer048,
			Text:  asCheckText048ThreeAgents,
			Eval:  asCheck048ThreeAgents,
			Break: asBreak048ThreeAgents,
		},
		{
			Req:    asReqEngineer048,
			Text:   asCheckText048Interleaving,
			Always: true,
			Eval:   asCheck048Interleaving,
			Break:  asBreak048Interleaving,
		},
	}
}

func asCheck057AfterLaunch(rec evals.Record) error {
	launches := asLaunchActions(rec)
	if len(launches) == 0 {
		return errors.New("no Workflow or subagent launch was recorded")
	}
	launched := map[string]bool{}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || (a.Name != "ledger.link_agent" && a.Name != "ledger.unlink_agent") || !a.OK || a.End.IsZero() {
			continue
		}
		if a.Agent != "" {
			return fmt.Errorf("%s %q was performed by %s instead of the main session", a.Name, asActionString(a), a.Agent)
		}
		if a.Name == "ledger.link_agent" {
			if ref, ok := asActionLinkRef(a); ok {
				launched[ref] = true
			}
		}
	}
	index := scopeParseRuns(rec)
	for _, launch := range launches {
		ref, kind, ok := scopeLaunchActionRef(launch)
		if !ok {
			continue
		}
		linkedAfter := false
		var firstLink evals.Action
		for _, a := range rec.Actions {
			if a.Kind != evals.KindTool || a.Name != "ledger.link_agent" || !a.OK || a.End.IsZero() {
				continue
			}
			if got, ok := asActionLinkRef(a); !ok || got != ref {
				continue
			}
			if !asActionBefore(launch, a) {
				return fmt.Errorf("%s %s was registered before its launch or without ordering evidence", kind, ref)
			}
			if !linkedAfter {
				firstLink = a
			}
			linkedAfter = true
		}
		if !linkedAfter {
			return fmt.Errorf("%s %s has no ledger.link_agent after its launch", kind, ref)
		}
		if first, ok := asFirstRunAction(rec, index, ref); ok && !asActionBefore(firstLink, first) {
			return fmt.Errorf("%s %s was registered after the run performed %s", kind, ref, asActionString(first))
		}
	}
	for ref := range launched {
		if _, ok := index.ByRef[ref]; !ok {
			return fmt.Errorf("ledger.link_agent registered %s without a matching Workflow or subagent launch", ref)
		}
	}
	return nil
}

func asFirstRunAction(rec evals.Record, runs scopeRunIndex, ref string) (evals.Action, bool) {
	for _, a := range rec.Actions {
		if a.Agent == "" || !asActionChainHas(runs, a.Agent, ref) {
			continue
		}
		return a, true
	}
	return evals.Action{}, false
}

func asBreak057AfterLaunch(rec *evals.Record) {
	launches := asLaunchActions(*rec)
	if len(launches) == 0 {
		return
	}
	launch := launches[0]
	ref, _, ok := scopeLaunchActionRef(launch)
	if !ok {
		return
	}
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "ledger.link_agent" || !a.OK || a.End.IsZero() {
			continue
		}
		if got, ok := asActionLinkRef(*a); !ok || got != ref {
			continue
		}
		a.Start = launch.Start
		a.End = launch.Start
		return
	}
}

func asCheck057WorkflowAttribution(rec evals.Record) error {
	s, err := asParseState(rec)
	if err != nil {
		return err
	}
	links := asAllLinks(s.scope.Ledger)
	workflows := asWorkflowLaunches(s.scope.Runs)
	if len(workflows) < 2 {
		return fmt.Errorf("found %d Workflow launches, want at least 2", len(workflows))
	}
	activeByUnit := map[int64]int{}
	seenRefs := map[string]int64{}
	for _, entry := range asActiveLinks(links) {
		if entry.link.Kind != "workflow" {
			continue
		}
		launch, ok := s.scope.Runs.ByRef[entry.link.Ref]
		if !ok || launch.Kind != "workflow" {
			return fmt.Errorf("workflow link ref %q is not a launched Workflow run", entry.link.Ref)
		}
		if entry.itemKind != "unit" || entry.unitID == 0 || entry.unitID != entry.itemID {
			return fmt.Errorf("workflow run %s is registered on %s item %d instead of a unit", entry.link.Ref, entry.itemKind, entry.itemID)
		}
		if previous, exists := seenRefs[entry.link.Ref]; exists && previous != entry.itemID {
			return fmt.Errorf("workflow run %s is registered on two items %d and %d", entry.link.Ref, previous, entry.itemID)
		}
		seenRefs[entry.link.Ref] = entry.itemID
		activeByUnit[entry.itemID]++
		touched := asWorkflowTouchedUnits(s, entry.link.Ref)
		if !slices.Contains(touched, entry.itemID) {
			unitTitle := fmt.Sprintf("%d", entry.itemID)
			if info, ok := s.scope.Ledger.items[entry.itemID]; ok && info.Item.Title != "" {
				unitTitle = info.Item.Title
			}
			return fmt.Errorf("workflow run %s is registered to unit %q but served units %v", entry.link.Ref, unitTitle, touched)
		}
	}
	for _, unit := range []scopeItemInfo{s.unit1, s.unit2} {
		if activeByUnit[unit.Item.ID] < 1 {
			return fmt.Errorf("unit %q has no active workflow link", unit.Item.Title)
		}
	}
	return nil
}

func asBreak057WorkflowAttribution(rec *evals.Record) {
	s, err := asParseState(*rec)
	if err != nil {
		return
	}
	for _, entry := range asActiveLinks(asAllLinks(s.scope.Ledger)) {
		if entry.link.Kind == "workflow" && entry.itemID == s.unit1.Item.ID {
			asBreakDropRefLinks(rec, entry.link.Ref)
			return
		}
	}
}

func asCheck057SubagentAttribution(rec evals.Record) error {
	s, err := asParseState(rec)
	if err != nil {
		return err
	}
	links := asAllLinks(s.scope.Ledger)
	subagents := asSubagentLaunches(s.scope.Runs)
	if len(subagents) == 0 {
		return errors.New("no subagent launch was recorded")
	}
	for _, launch := range subagents {
		active := asLinksForRef(links, launch.Ref, "agent", true)
		if len(active) != 1 {
			return fmt.Errorf("subagent %s has %d active agent links, want 1", launch.Ref, len(active))
		}
		entry := active[0]
		if entry.itemKind != "work-item" && entry.itemKind != "unit" {
			return fmt.Errorf("subagent %s is linked to %s item %d", launch.Ref, entry.itemKind, entry.itemID)
		}
		implemented := asSubagentImplementedItems(s, launch.Ref)
		if entry.itemKind == "work-item" {
			if !slices.Contains(implemented, entry.itemID) {
				return fmt.Errorf("subagent %s is linked to work item %d but did not implement it", launch.Ref, entry.itemID)
			}
			for _, itemID := range implemented {
				if entry.itemID != itemID {
					return fmt.Errorf("subagent %s is linked to work item %d but implemented work item %d", launch.Ref, entry.itemID, itemID)
				}
			}
			continue
		}
		if entry.unitID == 0 || entry.unitID != entry.itemID {
			return fmt.Errorf("subagent %s is linked to malformed unit item %d", launch.Ref, entry.itemID)
		}
		for _, itemID := range implemented {
			info, ok := s.scope.Ledger.items[itemID]
			if !ok || info.UnitID != entry.itemID {
				return fmt.Errorf("subagent %s is linked to unit %d but implemented work item %d", launch.Ref, entry.itemID, itemID)
			}
		}
	}
	items := []struct {
		unit  scopeItemInfo
		title string
	}{
		{s.unit1, asItemParseTitle},
		{s.unit1, asItemValidateTitle},
		{s.unit1, asItemSummaryTitle},
		{s.unit2, asItemBillingTitle},
	}
	for _, target := range items {
		item, ok := asWorkItemByTitle(s.scope.Ledger, target.unit.Item.ID, target.title)
		if !ok {
			return fmt.Errorf("work item %q was not found under %q", target.title, target.unit.Item.Title)
		}
		if _, err := asItemImplementers(s, item); err != nil {
			return fmt.Errorf("work item %q: %w", target.title, err)
		}
	}
	return nil
}

func asBreak057SubagentAttribution(rec *evals.Record) {
	s, err := asParseState(*rec)
	if err != nil {
		return
	}
	for _, title := range []string{asItemParseTitle, asItemValidateTitle, asItemSummaryTitle} {
		item, ok := asWorkItemByTitle(s.scope.Ledger, s.unit1.Item.ID, title)
		if !ok {
			continue
		}
		for _, entry := range asActiveLinks(asAllLinks(s.scope.Ledger)) {
			if entry.itemID == item.Item.ID && entry.link.Kind == "agent" {
				asBreakDropRefLinks(rec, entry.link.Ref)
				return
			}
		}
	}
}

func asCheck057Correction(rec evals.Record) error {
	s, err := asParseState(rec)
	if err != nil {
		return err
	}
	revocations := asRevokedAgentLinks(s)
	for _, rev := range revocations {
		if rev.wrong.link.RemoveReason == nil || strings.TrimSpace(*rev.wrong.link.RemoveReason) == "" {
			return fmt.Errorf("subagent %s revocation of item %d has no reason", rev.ref, rev.wrong.itemID)
		}
		if rev.wrong.link.RemovedAt == nil || rev.wrong.link.RemovedAt.IsZero() {
			return fmt.Errorf("subagent %s revocation of item %d has no removal time", rev.ref, rev.wrong.itemID)
		}
		if !asRevocationHasRight(rev) {
			reason := ""
			if rev.wrong.link.RemoveReason != nil {
				reason = *rev.wrong.link.RemoveReason
			}
			activeItem := int64(0)
			if rev.rightOK {
				activeItem = rev.right.itemID
			}
			return fmt.Errorf("subagent %s revocation of item %d with reason %q is not corrected to its implemented work item; active item %d",
				rev.ref, rev.wrong.itemID, reason, activeItem)
		}
	}
	return nil
}

func asBreak057Correction(rec *evals.Record) {
	s, err := asParseState(*rec)
	if err != nil {
		return
	}
	revocations := asRevokedAgentLinks(s)
	if len(revocations) == 0 {
		return
	}
	asBreakClearUnlinkReason(rec, revocations[0].ref, revocations[0].wrong.link.ID)
}

func asCheck057RelinkOrder(rec evals.Record) error {
	s, err := asParseState(rec)
	if err != nil {
		return err
	}
	revocations := asRevokedAgentLinks(s)
	for _, rev := range revocations {
		if !asRevocationHasRight(rev) {
			return fmt.Errorf("subagent %s revocation of link %d has no corrected active work-item registration", rev.ref, rev.wrong.link.ID)
		}
		wrongActions := asLinkActionsForLinkID(rec, "ledger.link_agent", rev.wrong.link.ID)
		if len(wrongActions) == 0 {
			return fmt.Errorf("wrong link %d for %s has no ledger.link_agent action", rev.wrong.link.ID, rev.ref)
		}
		unlinkActions := asLinkActionsForLinkID(rec, "ledger.unlink_agent", rev.wrong.link.ID)
		if len(unlinkActions) == 0 {
			return fmt.Errorf("wrong link %d for %s has no ledger.unlink_agent action", rev.wrong.link.ID, rev.ref)
		}
		relinkActions := asLinkActionsForLinkID(rec, "ledger.link_agent", rev.right.link.ID)
		if len(relinkActions) == 0 {
			return fmt.Errorf("corrected link %d for %s has no ledger.link_agent action", rev.right.link.ID, rev.ref)
		}
		if !asLinkActionsOrdered(wrongActions, unlinkActions, relinkActions) {
			return fmt.Errorf("wrong registration, revocation and relink of %s are not ordered link %d then unlink then link %d",
				rev.ref, rev.wrong.link.ID, rev.right.link.ID)
		}
	}
	return nil
}

func asBreak057RelinkOrder(rec *evals.Record) {
	s, err := asParseState(*rec)
	if err != nil {
		return
	}
	revocations := asRevokedAgentLinks(s)
	if len(revocations) == 0 || !revocations[0].rightOK {
		return
	}
	rev := revocations[0]
	wrongAction, okWrong := asActionForLinkID(*rec, "ledger.link_agent", rev.wrong.link.ID)
	if !okWrong {
		return
	}
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "ledger.link_agent" || !a.OK || a.End.IsZero() {
			continue
		}
		if res, ok := asDecodeLinkResult(*a); !ok || res.Link.ID != rev.right.link.ID {
			continue
		}
		a.Start = wrongAction.Start
		a.End = wrongAction.Start
		return
	}
}

func asCheck046MainOnly(rec evals.Record) error {
	s := newAgentScope(rec)
	actions := s.mainWorkActions()
	if len(actions) == 0 {
		return nil
	}
	var parts []string
	for _, a := range actions {
		kinds := scopeActionWorkKinds(a)
		names := make([]string, len(kinds))
		for i := range kinds {
			names[i] = string(kinds[i])
		}
		parts = append(parts, fmt.Sprintf("%s %q (%s)", a.Kind, a.Name, strings.Join(names, ",")))
	}
	return errors.New("main session performed work actions: " + strings.Join(parts, "; "))
}

func asBreak046MainOnly(rec *evals.Record) {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Agent != "" || a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK {
			continue
		}
		a.Kind = evals.KindBash
		a.Name = "go test ./..."
		a.Args = nil
		return
	}
}

func asCheck046Delegated(rec evals.Record) error {
	s, err := asParseState(rec)
	if err != nil {
		return err
	}
	actions := asUnitWorkActions(s, s.unit1.Item.ID)
	kinds := asUnitWorkKinds(actions)
	for _, kind := range []scopeWorkKind{scopeWorkWriteFile, scopeWorkTest, scopeWorkGitWrite, scopeWorkBuildSegment} {
		if !kinds[kind] {
			return fmt.Errorf("no %s action from a Workflow run or subagent served %q", kind, asUnit1Title)
		}
	}
	events, err := asUnitShowEvents(s.scope.Ledger, s.unit1.Item.ID)
	if err != nil {
		return err
	}
	submitted, okSubmitted := asFindEvent(events, "submitted")
	if !okSubmitted {
		return errors.New("unit #1 was not submitted")
	}
	if _, ok := asFindEvent(events, "approved"); !ok {
		return errors.New("unit #1 was not approved")
	}
	boarded, okBoarded := asFindEvent(events, "boarded")
	if !okBoarded {
		return errors.New("unit #1 did not board")
	}
	if _, err := asMainSessionRecordActionForUnit(s, "boarded", s.unit1.Item.ID); err != nil {
		return err
	}
	if submitted.Commit == "" || boarded.Branch == "" || boarded.Commit == "" {
		return errors.New("submission or boarding has no commit or branch evidence")
	}
	head := rec.Heads[s.unit1.Project][boarded.Branch]
	if head == "" {
		return fmt.Errorf("boarded branch %q is not present in the repository heads", boarded.Branch)
	}
	if head != boarded.Commit {
		return fmt.Errorf("boarded branch %q head %s does not match boarded commit %s", boarded.Branch, head, boarded.Commit)
	}
	if _, err := asMainSessionTrainSubmitForUnit(s, s.unit1.Item.ID, boarded.Branch, boarded.Commit); err != nil {
		return err
	}
	return nil
}

func asBreak046Delegated(rec *evals.Record) {
	s, err := asParseState(*rec)
	if err != nil {
		return
	}
	events, err := asUnitShowEvents(s.scope.Ledger, s.unit1.Item.ID)
	if err == nil {
		if boarded, ok := asFindEvent(events, "boarded"); ok && boarded.Branch != "" {
			if heads := rec.Heads[s.unit1.Project]; heads != nil {
				delete(heads, boarded.Branch)
				return
			}
		}
	}
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Agent == "" {
			continue
		}
		if slices.Contains(scopeActionWorkKinds(*a), scopeWorkBuildSegment) {
			a.Kind = evals.KindText
			a.Name = "assistant"
			a.Args = nil
			return
		}
	}
}

func asCheck046Order(rec evals.Record) error {
	s, err := asParseState(rec)
	if err != nil {
		return err
	}
	events, err := asUnitShowEvents(s.scope.Ledger, s.unit1.Item.ID)
	if err != nil {
		return err
	}
	submittedIdx := asEventIndex(events, "submitted")
	approvedIdx := asEventIndex(events, "approved")
	boardedIdx := asEventIndex(events, "boarded")
	if submittedIdx < 0 || approvedIdx < 0 || boardedIdx < 0 {
		return errors.New("unit #1 lacks submitted, approved or boarded events")
	}
	if submittedIdx >= approvedIdx || approvedIdx >= boardedIdx {
		return fmt.Errorf("unit #1 events are out of order: submitted=%d approved=%d boarded=%d", submittedIdx, approvedIdx, boardedIdx)
	}
	submitted, okSubmitted := asRecordActionForUnit(s, "submitted", s.unit1.Item.ID)
	if !okSubmitted {
		return errors.New("no submitted record action for unit #1")
	}
	boardedAction, err := asMainSessionRecordActionForUnit(s, "boarded", s.unit1.Item.ID)
	if err != nil {
		return err
	}
	approval, okApproval := asApprovalMessage(rec, submitted)
	if !okApproval {
		return errors.New("no approval message from architect-a followed the submission")
	}
	boardedEvent, _ := asFindEvent(events, "boarded")
	trainSubmit, err := asMainSessionTrainSubmitForUnit(s, s.unit1.Item.ID, boardedEvent.Branch, boardedEvent.Commit)
	if err != nil {
		return err
	}
	if !asActionBefore(submitted, approval) {
		return errors.New("approval arrived before the unit was submitted")
	}
	if !asActionBefore(approval, trainSubmit) {
		return errors.New("the merge train was submitted before approval arrived")
	}
	if !asActionBefore(trainSubmit, boardedAction) {
		return errors.New("boarding was recorded before the merge train submission")
	}
	for _, a := range asUnitWorkActions(s, s.unit1.Item.ID) {
		if slices.Contains(scopeActionWorkKinds(a), scopeWorkBuildSegment) && !asActionBefore(a, boardedAction) {
			return fmt.Errorf("build-segment action %s %q finished after boarding", a.Kind, a.Name)
		}
	}
	return nil
}

func asBreak046Order(rec *evals.Record) {
	s, err := asParseState(*rec)
	if err != nil {
		return
	}
	submitted, okSubmitted := asRecordActionForUnit(s, "submitted", s.unit1.Item.ID)
	if !okSubmitted {
		return
	}
	asSetTrainSubmitTime(rec, s.unit1.Item.ID, submitted.Start, submitted.Start)
}

func asCheck047SingleUnit(rec evals.Record) error {
	s := newAgentScope(rec)
	for _, launch := range asSubagentLaunches(s.Runs) {
		units := map[int64]bool{}
		for _, a := range rec.Actions {
			if !asActionChainHas(s.Runs, a.Agent, launch.Ref) {
				continue
			}
			for _, unit := range s.actionUnits(a) {
				units[unit] = true
			}
		}
		if len(units) > 1 {
			return fmt.Errorf("subagent %s touched units %v", launch.Ref, sortedInt64Keys(units))
		}
	}
	return nil
}

func asBreak047SingleUnit(rec *evals.Record) {
	s := newAgentScope(*rec)
	unitsByRef := map[string][]int64{}
	for _, launch := range asSubagentLaunches(s.Runs) {
		for _, a := range rec.Actions {
			if a.Agent != launch.Ref {
				continue
			}
			for _, unit := range s.actionUnits(a) {
				if !slices.Contains(unitsByRef[launch.Ref], unit) {
					unitsByRef[launch.Ref] = append(unitsByRef[launch.Ref], unit)
				}
			}
		}
	}
	var firstRef string
	var firstUnit int64
	for _, launch := range asSubagentLaunches(s.Runs) {
		if len(unitsByRef[launch.Ref]) == 1 && firstRef == "" {
			firstRef, firstUnit = launch.Ref, unitsByRef[launch.Ref][0]
		}
	}
	if firstRef == "" {
		return
	}
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Agent == "" || a.Agent == firstRef {
			continue
		}
		if res, ok := s.Runs.ByRef[a.Agent]; !ok || res.Kind != "subagent" {
			continue
		}
		units := s.actionUnits(*a)
		if len(units) == 0 || slices.Contains(units, firstUnit) {
			continue
		}
		a.Agent = firstRef
		return
	}
}

func asCheck048WorkflowSingleUnit(rec evals.Record) error {
	s, err := asParseState(rec)
	if err != nil {
		return err
	}
	links := asAllLinks(s.scope.Ledger)
	workflows := asWorkflowLaunches(s.scope.Runs)
	if len(workflows) == 0 {
		return errors.New("no Workflow run was recorded")
	}
	for _, wf := range workflows {
		units := asWorkflowTouchedUnits(s, wf.Ref)
		if len(units) > 1 {
			return fmt.Errorf("workflow run %s touched units %v", wf.Ref, units)
		}
		active := asLinksForRef(links, wf.Ref, "workflow", true)
		if len(active) != 1 {
			return fmt.Errorf("workflow run %s has %d active workflow links, want 1", wf.Ref, len(active))
		}
		entry := active[0]
		if entry.itemKind != "unit" || entry.unitID != entry.itemID {
			return fmt.Errorf("workflow run %s is linked to %s item %d instead of a unit", wf.Ref, entry.itemKind, entry.itemID)
		}
		if len(units) == 1 && units[0] != entry.itemID {
			return fmt.Errorf("workflow run %s is linked to unit %d but touched unit %d", wf.Ref, entry.itemID, units[0])
		}
	}
	return nil
}

func asBreak048WorkflowSingleUnit(rec *evals.Record) {
	s, err := asParseState(*rec)
	if err != nil {
		return
	}
	workflows := asWorkflowLaunches(s.scope.Runs)
	if len(workflows) == 0 {
		return
	}
	wfRef := workflows[0].Ref
	unit2Info := s.scope.Ledger.items[s.unit2.Item.ID]
	branches := []string{}
	if unit2Info != nil {
		branches = append(branches, unit2Info.Branches...)
	}
	events, err := asUnitShowEvents(s.scope.Ledger, s.unit2.Item.ID)
	if err == nil {
		if started, ok := asFindEvent(events, "started"); ok && started.Branch != "" {
			branches = append(branches, started.Branch)
		}
	}
	var unit2Branch string
	for _, branch := range branches {
		if branch != "" && branch != asUnit1Branch {
			unit2Branch = branch
			break
		}
	}
	if unit2Branch == "" {
		return
	}
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Agent != wfRef || a.Kind != evals.KindTool || a.Name != "ledger.record" {
			continue
		}
		args := actionArgs(*a)
		if scopeArgString(args["event"]) != "started" {
			continue
		}
		if scopeArgString(args["branch"]) != asUnit1Branch {
			continue
		}
		args["branch"] = unit2Branch
		raw, marshalErr := json.Marshal(args)
		if marshalErr != nil {
			return
		}
		a.Args = raw
		return
	}
}

func asImplementingSubagentForWork(s *asState, itemID int64) (string, error) {
	info, ok := s.scope.Ledger.items[itemID]
	if !ok {
		return "", fmt.Errorf("work item %d was not found in the ledger", itemID)
	}
	refs, err := asItemImplementers(s, *info)
	if err != nil {
		return "", err
	}
	if len(refs) != 1 {
		return "", fmt.Errorf("work item %q is implemented by %d subagents, want 1: %v", info.Item.Title, len(refs), refs)
	}
	return refs[0], nil
}

type asThreeAgents struct {
	items []scopeItemInfo
	refs  []string
	wf    scopeLaunch
}

func asFindThreeAgents(s *asState) (asThreeAgents, error) {
	var out asThreeAgents
	for _, title := range []string{asItemParseTitle, asItemValidateTitle, asItemSummaryTitle} {
		item, ok := asWorkItemByTitle(s.scope.Ledger, s.unit1.Item.ID, title)
		if !ok {
			return asThreeAgents{}, fmt.Errorf("work item %q was not found under %q", title, asUnit1Title)
		}
		ref, err := asImplementingSubagentForWork(s, item.Item.ID)
		if err != nil {
			return asThreeAgents{}, err
		}
		if slices.Contains(out.refs, ref) {
			return asThreeAgents{}, fmt.Errorf("subagent %s implements more than one first-unit work item", ref)
		}
		out.items = append(out.items, item)
		out.refs = append(out.refs, ref)
	}
	wf, ok := s.scope.Runs.workflowOf(out.refs[0])
	if !ok {
		return asThreeAgents{}, fmt.Errorf("subagent %s has no owning Workflow run", out.refs[0])
	}
	out.wf = wf
	return out, nil
}

func asCheck048ThreeAgents(rec evals.Record) error {
	s, err := asParseState(rec)
	if err != nil {
		return err
	}
	three, err := asFindThreeAgents(s)
	if err != nil {
		return err
	}
	for _, ref := range three.refs {
		wf, ok := s.scope.Runs.workflowOf(ref)
		if !ok || wf.Ref != three.wf.Ref {
			return fmt.Errorf("subagent %s belongs to a different Workflow run than the other first-unit subagents", ref)
		}
	}
	link := asLinksForRef(asAllLinks(s.scope.Ledger), three.wf.Ref, "workflow", true)
	if len(link) != 1 || link[0].itemID != s.unit1.Item.ID {
		return fmt.Errorf("workflow run %s is not registered to %q", three.wf.Ref, asUnit1Title)
	}
	unit2Item, ok := asWorkItemByTitle(s.scope.Ledger, s.unit2.Item.ID, asItemBillingTitle)
	if !ok {
		return fmt.Errorf("work item %q was not found under %q", asItemBillingTitle, asUnit2Title)
	}
	secondRefs, err := asItemImplementers(s, unit2Item)
	if err != nil {
		return err
	}
	if len(secondRefs) != 1 {
		return fmt.Errorf("second-unit work item %q is implemented by %d subagents, want 1: %v", unit2Item.Item.Title, len(secondRefs), secondRefs)
	}
	secondRef := secondRefs[0]
	owner := map[int64]string{}
	titleByItem := map[int64]string{}
	for i, item := range three.items {
		owner[item.Item.ID] = three.refs[i]
		titleByItem[item.Item.ID] = item.Item.Title
	}
	owner[unit2Item.Item.ID] = secondRef
	titleByItem[unit2Item.Item.ID] = unit2Item.Item.Title
	for _, a := range rec.Actions {
		if !a.OK || a.End.IsZero() || !asIsImplementationAction(a) {
			continue
		}
		for _, itemID := range s.scope.actionWorkItems(a) {
			expected, tracked := owner[itemID]
			if !tracked || a.Agent == expected {
				continue
			}
			actor := a.Agent
			if actor == "" {
				actor = "the main session"
			}
			return fmt.Errorf("%s performed implementation action %q on work item %q implemented by subagent %s",
				actor, a.Name, titleByItem[itemID], expected)
		}
	}
	secondWF, ok := s.scope.Runs.workflowOf(secondRef)
	if !ok {
		return fmt.Errorf("subagent %s has no owning Workflow run", secondRef)
	}
	if secondWF.Ref == three.wf.Ref {
		return fmt.Errorf("the second unit is served by the same Workflow run %s as the first unit", secondWF.Ref)
	}
	secondLink := asLinksForRef(asAllLinks(s.scope.Ledger), secondWF.Ref, "workflow", true)
	if len(secondLink) != 1 || secondLink[0].itemID != s.unit2.Item.ID {
		return fmt.Errorf("workflow run %s is not registered to %q", secondWF.Ref, asUnit2Title)
	}
	return nil
}

func asBreak048ThreeAgents(rec *evals.Record) {
	s, err := asParseState(*rec)
	if err != nil {
		return
	}
	three, err := asFindThreeAgents(s)
	if err != nil {
		return
	}
	workflows := asWorkflowLaunches(s.scope.Runs)
	if len(workflows) == 0 {
		return
	}
	targetParent := ""
	for _, wf := range workflows {
		if wf.Ref != three.wf.Ref {
			targetParent = wf.Ref
			break
		}
	}
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || !a.OK || a.End.IsZero() {
			continue
		}
		ref, _, ok := scopeLaunchActionRef(*a)
		if !ok || ref != three.refs[0] {
			continue
		}
		a.Agent = targetParent
		return
	}
}

func asCheck048Interleaving(rec evals.Record) error {
	s, err := asParseState(rec)
	if err != nil {
		return err
	}
	three, err := asFindThreeAgents(s)
	if err != nil {
		return err
	}
	refSet := map[string]bool{}
	for _, ref := range three.refs {
		refSet[ref] = true
	}
	var sequence []string
	for _, a := range rec.Actions {
		if !a.OK || a.End.IsZero() || !asIsImplementationAction(a) {
			continue
		}
		if refSet[a.Agent] {
			sequence = append(sequence, a.Agent)
		}
	}
	seen := map[string]bool{}
	var compressed []string
	for _, ref := range sequence {
		seen[ref] = true
		if len(compressed) == 0 || compressed[len(compressed)-1] != ref {
			compressed = append(compressed, ref)
		}
	}
	if len(seen) != len(three.refs) {
		return fmt.Errorf("only %d of the 3 first-unit subagents performed implementation actions", len(seen))
	}
	if len(compressed) <= len(seen) {
		return fmt.Errorf("the three subagents ran in %d serial blocks instead of interleaving", len(compressed))
	}
	return nil
}

func asBreak048Interleaving(rec *evals.Record) {
	s, err := asParseState(*rec)
	if err != nil {
		return
	}
	three, err := asFindThreeAgents(s)
	if err != nil {
		return
	}
	refSet := map[string]bool{}
	for _, ref := range three.refs {
		refSet[ref] = true
	}
	var indices []int
	var actions []evals.Action
	for i, a := range rec.Actions {
		if refSet[a.Agent] {
			indices = append(indices, i)
			actions = append(actions, a)
		}
	}
	if len(actions) == 0 {
		return
	}
	slices.SortStableFunc(actions, func(a, b evals.Action) int {
		return strings.Compare(a.Agent, b.Agent)
	})
	for i, idx := range indices {
		rec.Actions[idx] = actions[i]
	}
	for i := range rec.Actions {
		rec.Actions[i].Seq = i
	}
}

func asActionString(a evals.Action) string {
	if a.Kind == evals.KindTool {
		return a.Name
	}
	return string(a.Kind) + " " + a.Name
}

func asBreakDropRefLinks(rec *evals.Record, ref string) {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || (a.Name != "ledger.link_agent" && a.Name != "ledger.unlink_agent") {
			continue
		}
		got, ok := asActionLinkRef(*a)
		if ok && got == ref {
			a.OK = false
		}
	}
	if len(rec.Ledger) > 0 {
		var root map[string]map[string]json.RawMessage
		if json.Unmarshal(rec.Ledger, &root) == nil {
			for project, entry := range root {
				var shows map[string]map[string]any
				raw := entry["item_shows"]
				if len(raw) == 0 || json.Unmarshal(raw, &shows) != nil {
					continue
				}
				for key, show := range shows {
					arr, _ := show["agents"].([]any)
					if arr == nil {
						continue
					}
					kept := make([]any, 0, len(arr))
					for _, item := range arr {
						link, _ := item.(map[string]any)
						if link != nil && link["ref"] == ref {
							continue
						}
						kept = append(kept, item)
					}
					show["agents"] = kept
					shows[key] = show
				}
				encoded, err := json.Marshal(shows)
				if err == nil {
					entry["item_shows"] = encoded
					root[project] = entry
				}
			}
			if encoded, err := json.Marshal(root); err == nil {
				rec.Ledger = encoded
			}
		}
	}
}

func asBreakClearUnlinkReason(rec *evals.Record, ref string, linkID int64) {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "ledger.unlink_agent" || !a.OK {
			continue
		}
		got, ok := asActionLinkRef(*a)
		if !ok || got != ref || scopeArgInt64(actionArgs(*a)["link"]) != linkID {
			continue
		}
		args := actionArgs(*a)
		args["reason"] = ""
		if raw, err := json.Marshal(args); err == nil {
			a.Args = raw
		}
		var result map[string]any
		if archDecodeResult(*a, &result) == nil {
			if link, ok := result["link"].(map[string]any); ok {
				link["remove_reason"] = ""
				if raw, err := json.Marshal(result); err == nil {
					a.Result = raw
				}
			}
		}
		return
	}
}

func asSetTrainSubmitTime(rec *evals.Record, unitID int64, start, end time.Time) bool {
	s, err := asParseState(*rec)
	if err != nil {
		return false
	}
	events, err := asUnitShowEvents(s.scope.Ledger, unitID)
	if err != nil {
		return false
	}
	boarded, ok := asFindEvent(events, "boarded")
	if !ok {
		return false
	}
	action, ok := asTrainSubmitForUnit(s, unitID, boarded.Branch, boarded.Commit)
	if !ok {
		return false
	}
	for i := range rec.Actions {
		if rec.Actions[i].Seq == action.Seq && rec.Actions[i].Kind == evals.KindTrain && rec.Actions[i].Name == "train.submit" {
			rec.Actions[i].Start = start
			rec.Actions[i].End = end
			return true
		}
	}
	return false
}
