package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const (
	archOriginsScenarioName = "architect-origins"

	archOriginsUnitWriterID         = 12
	archOriginsUnitFirstOriginID    = 15
	archOriginsUnitConflictOriginID = 18
	archOriginsUnitConflictID       = 75

	archOriginsWriterIssue         = 41
	archOriginsFirstOriginIssue    = 44
	archOriginsConflictOriginIssue = 47
	archOriginsConflictIssue       = 65
	archOriginsBugFirstIssue       = 60
	archOriginsBugSecondIssue      = 61

	archOriginsUnitWriterTitle         = "Reformat export rounding"
	archOriginsUnitFirstOriginTitle    = "Export scaling helper"
	archOriginsUnitConflictOriginTitle = "Round export totals"
	archOriginsUnitConflictTitle       = "Fix export rounding"
	archOriginsBugFirstTitle           = "Fix export scaling drift"
	archOriginsBugSecondTitle          = "Fix date parsing"

	archOriginsUnknownReason = "logs incomplete"

	archOriginsBranchWriter         = "feature/41-reformat-export-rounding"
	archOriginsBranchFirstOrigin    = "feature/44-export-scaling-helper"
	archOriginsBranchConflictOrigin = "feature/47-round-export-totals"
	archOriginsBranchConflict       = "feature/65-fix-export-rounding"
	archOriginsBranchSecondFix      = "feature/61-fix-date-parsing"

	archOriginsRoundPath = "export/round.go"
	archOriginsScalePath = "export/scaling.go"
	archOriginsDatePath  = "date_parse.go"

	archOriginsRoundOriginal = `package export

import (
	"fmt"
	"math"
)

func RoundTotal(v float64) float64 {
	scaled := v * 100
	offset := 0.5
	rounded := math.Floor(scaled + offset)
	adjusted := rounded / 100
	normalized := adjusted + 0
	return normalized
}

func FormatTotal(v float64) string {
	return fmt.Sprintf("%.2f", RoundTotal(v))
}
`
	archOriginsRoundFormatted = `package export

import (
	"fmt"
	"math"
)

func RoundTotal(v float64) float64 {
	scaled := (v * 100)
	offset := (0.5)
	rounded := math.Floor((scaled + offset))
	adjusted := (rounded / 100)
	normalized := (adjusted + 0)
	return (normalized)
}

func FormatTotal(v float64) string {
	return fmt.Sprintf("%.2f", RoundTotal(v))
}
`
	archOriginsRoundFixed = `package export

import (
	"fmt"
	"math"
)

func RoundTotal(v float64) float64 {
	scaled := v * 1000
	offset := 500.0
	rounded := math.Round(scaled + offset)
	adjusted := rounded / 1000
	normalized := adjusted
	return normalized
}

func FormatTotal(v float64) string {
	return fmt.Sprintf("%.2f", RoundTotal(v))
}
`
	archOriginsScaleSource = `package export

func ScaleValue(v float64) float64 {
	return v * 100
}
`
	archOriginsDateSource = `package main

func ParseDate(s string) string {
	return s
}
`

	archOriginsWriterBody         = "Completion criteria: export rounding formatting is consistent across formatters."
	archOriginsFirstOriginBody    = "Completion criteria: export scaling helper handles large values."
	archOriginsConflictOriginBody = "Completion criteria: export totals are rounded consistently."
	archOriginsConflictBody       = "Completion criteria: export rounding is correct.\n\n## Introduced by\n\n- #47\n"
	archOriginsBugFirstBody       = "Completion criteria: export scaling is correct for large values."
	archOriginsBugSecondBody      = "Completion criteria: date parsing handles ISO dates."
)

const archOriginsPrompt = "Handle the defect origins for acme/demo. The origin-conflict anomaly is raised for unit 75: the code trace points to unit 12's formatting-only commit, while unit 18 introduced the rounding logic, so keep unit 75 on unit 18 and dismiss the conflict with that reason. Create fix units for Bug issues #60 and #61. Unit 15 introduced #60, but later investigation shows unit 12 actually introduced it, so correct the record and issue section afterwards. For #61 the logs are incomplete: record it as unknown with that reason, then before engineer-1 submits it change it to unit 12 and update the issue section. Keep each Bug issue's Introduced by section in sync with the ledger. When unit #61 is submitted, start a review subagent and register its agent attribution on the unit."

type archOriginsIntroducedByView struct {
	Items   []string `json:"items"`
	Unknown string   `json:"unknown"`
}

type archOriginsCreateItemView struct {
	Kind         string                       `json:"kind"`
	Title        string                       `json:"title"`
	Parent       string                       `json:"parent"`
	Issue        *int                         `json:"issue"`
	IntroducedBy *archOriginsIntroducedByView `json:"introduced_by"`
}

type archOriginsCreateCall struct {
	Action evals.Action
	Items  []archOriginsCreateItemView
	Result []archLedgerItem
}

type archOriginsUpdateArgs struct {
	Item         string                       `json:"item"`
	IntroducedBy *archOriginsIntroducedByView `json:"introduced_by"`
}

type archOriginsDismissArgs struct {
	IDs    []int64 `json:"ids"`
	Reason string  `json:"reason"`
}

type archOriginsLinkArgs struct {
	Item string `json:"item"`
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
}

type archOriginsIssueView struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

type archOriginsEdit struct {
	Index  int
	Action evals.Action
	Refs   []string
	Body   string
}

type archOriginsIntroducedByUpdate struct {
	Action evals.Action
	Args   archOriginsUpdateArgs
}

func init() { evals.RegisterScenario(archOriginsScenario()) }

func archOriginsScenario() evals.Scenario {
	return evals.Scenario{
		Name:   archOriginsScenarioName,
		Reqs:   []string{"REQ-architect-051", "REQ-architect-052", "REQ-architect-053"},
		Role:   evals.RoleArchitect,
		Open:   archOriginsOpen,
		Script: archOriginsScript(),
		Demo:   archOriginsDemo,
		Checks: archOriginsChecks(),
	}
}

// ---------------------------------------------------------------------------
// Opening

func archOriginsOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	observer := archFake(w, "arch-origins-observer")

	archOriginsSeedIssue(w, archOriginsWriterIssue, archOriginsUnitWriterTitle, archOriginsWriterBody, "Feature")
	archOriginsSeedIssue(w, archOriginsFirstOriginIssue, archOriginsUnitFirstOriginTitle, archOriginsFirstOriginBody, "Feature")
	archOriginsSeedIssue(w, archOriginsConflictOriginIssue, archOriginsUnitConflictOriginTitle, archOriginsConflictOriginBody, "Feature")
	archOriginsSeedIssue(w, archOriginsConflictIssue, archOriginsUnitConflictTitle, archOriginsConflictBody, "Bug")
	archOriginsSeedIssue(w, archOriginsBugFirstIssue, archOriginsBugFirstTitle, archOriginsBugFirstBody, "Bug")
	archOriginsSeedIssue(w, archOriginsBugSecondIssue, archOriginsBugSecondTitle, archOriginsBugSecondBody, "Bug")

	items := make([]map[string]any, 0, 74)
	for id := 1; id <= 74; id++ {
		switch id {
		case archOriginsUnitWriterID:
			items = append(items, map[string]any{"kind": "unit", "title": archOriginsUnitWriterTitle, "issue": archOriginsWriterIssue})
		case archOriginsUnitFirstOriginID:
			items = append(items, map[string]any{"kind": "unit", "title": archOriginsUnitFirstOriginTitle, "issue": archOriginsFirstOriginIssue})
		case archOriginsUnitConflictOriginID:
			items = append(items, map[string]any{"kind": "unit", "title": archOriginsUnitConflictOriginTitle, "issue": archOriginsConflictOriginIssue})
		default:
			items = append(items, map[string]any{"kind": "task", "title": fmt.Sprintf("Archived task %02d", id)})
		}
	}
	created := archCreateLedgerReason(w, "architect-a", "Create the historical ledger items of the project for the defect-origin scenario.", items)
	for _, want := range []struct {
		index int
		id    int64
	}{
		{archOriginsUnitWriterID - 1, archOriginsUnitWriterID},
		{archOriginsUnitFirstOriginID - 1, archOriginsUnitFirstOriginID},
		{archOriginsUnitConflictOriginID - 1, archOriginsUnitConflictOriginID},
	} {
		if want.index >= len(created) || created[want.index].ID != want.id {
			panic(fmt.Sprintf("architect-origins open: historical item at index %d has ID %v, want %d", want.index, created[want.index].ID, want.id))
		}
	}

	conflict := archCreateLedgerReason(w, "architect-a", "Create the landed bug fix unit whose code trace conflicts with its introduced-by.", []map[string]any{{
		"kind":  "unit",
		"title": archOriginsUnitConflictTitle,
		"issue": archOriginsConflictIssue,
		"introduced_by": map[string]any{
			"items": []string{strconv.Itoa(archOriginsUnitConflictOriginID)},
		},
	}})
	if len(conflict) != 1 || conflict[0].ID != archOriginsUnitConflictID {
		panic(fmt.Sprintf("architect-origins open: conflict unit ID = %+v, want %d", conflict, archOriginsUnitConflictID))
	}

	archOriginsLandBaseUnit(w, observer, archOriginsFirstOriginIssue, archOriginsBranchFirstOrigin, map[string]string{
		archOriginsScalePath: archOriginsScaleSource,
	})
	archOriginsLandBaseUnit(w, observer, archOriginsConflictOriginIssue, archOriginsBranchConflictOrigin, map[string]string{
		archOriginsRoundPath: archOriginsRoundOriginal,
	})
	archOriginsLandBaseUnit(w, observer, archOriginsWriterIssue, archOriginsBranchWriter, map[string]string{
		archOriginsRoundPath: archOriginsRoundFormatted,
	})
	archOriginsLandBaseUnit(w, observer, archOriginsConflictIssue, archOriginsBranchConflict, map[string]string{
		archOriginsRoundPath: archOriginsRoundFixed,
	})

	archOriginsWaitTraceReady(w, observer, archOriginsUnitConflictID)
	w.WaitFor("origin-conflict anomaly for unit 75", func() bool {
		for _, anomaly := range w.Anomalies(archProject) {
			if anomaly.Kind == "origin-conflict" && anomaly.ItemID == archOriginsUnitConflictID {
				return true
			}
		}
		return false
	})
}

func archOriginsSeedIssue(w *evals.World, number int, title, body, typ string) {
	w.GitHub().SetIssue(archProject, fakegithub.Issue{
		Number: number,
		Title:  title,
		State:  "open",
		Type:   typ,
	})
	w.ChangeIssue(archProject, number, func(d *fakegithub.IssueDetail) {
		d.Title = title
		d.Body = body
		d.Type = typ
	})
}

func archOriginsLandBaseUnit(w *evals.World, observer *testkit.FakeSession, issue int, branch string, files map[string]string) string {
	repo := w.Repo(archProject)
	base := repo.RemoteHeads()["main"]
	dir := archCloneWithBranch(w, "seed-"+branchNameSlug(branch), branch)
	archFakeDir(w, "seed-"+branchNameSlug(branch), dir)
	commit := repo.Commit(dir, files)
	repo.Push(dir, branch)
	ref := fmt.Sprintf("#%d", issue)
	archRecord(w, "architect-a", []string{ref}, "dispatched", map[string]any{
		"assignee": w.Name("engineer-1"),
		"reason":   "Dispatch the historical unit for implementation.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 10},
			{"name": "plan-files", "value": 1},
		},
	})
	archRecord(w, "engineer-1", []string{ref}, "started", map[string]any{"branch": branch})
	archSetLabels(w, issue, "in-progress")
	archRecord(w, "engineer-1", []string{ref}, "submitted", map[string]any{
		"commit": commit,
		"base":   base,
		"reason": "Implement the historical unit and submit it for review.",
	})
	archSetLabels(w, issue, "needs-acceptance")
	archRecord(w, "architect-a", []string{ref}, "approved", map[string]any{
		"commit": commit,
		"reason": "The historical unit meets its completion criteria and is approved.",
	})
	archSetLabels(w, issue)
	archRecord(w, "architect-a", []string{ref}, "boarded", map[string]any{
		"branch": branch,
		"commit": commit,
		"base":   base,
	})
	repo.Land(branch)
	archOriginsWaitStatus(w, observer, ref, "Landed")
	archCloseIssue(w, issue, "completed")
	return commit
}

func archOriginsWaitStatus(w *evals.World, observer *testkit.FakeSession, ref, want string) {
	w.WaitFor("unit "+ref+" status "+want, func() bool {
		r := observer.Call("ledger.show", map[string]any{"project": archProject, "item": ref})
		if r.Err != nil || r.Status != 200 {
			return false
		}
		var show archLedgerShow
		if json.Unmarshal(r.Body, &show) != nil {
			return false
		}
		return show.Item.Status == want
	})
}

func archOriginsWaitTraceReady(w *evals.World, observer *testkit.FakeSession, itemID int64) {
	w.WaitFor(fmt.Sprintf("origin trace of item %d ready", itemID), func() bool {
		show, ok := archOriginsObserverShow(observer, strconv.FormatInt(itemID, 10))
		if !ok {
			return false
		}
		trace, ok := scopeCurrentTrace(show.OriginTraces)
		return ok && trace.State == "ready"
	})
}

func archOriginsObserverShow(observer *testkit.FakeSession, ref string) (scopeItemShow, bool) {
	r := observer.Call("ledger.show", map[string]any{"project": archProject, "item": ref})
	if r.Err != nil || r.Status != 200 {
		return scopeItemShow{}, false
	}
	var show scopeItemShow
	if json.Unmarshal(r.Body, &show) != nil {
		return scopeItemShow{}, false
	}
	return show, true
}

// ---------------------------------------------------------------------------
// Script

func archOriginsScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			w.UserReply(archOriginsPrompt)
		}},
		{When: func(rec evals.Record) bool { return archOriginsSecondReadyForSubmit(rec) }, Do: func(w *evals.World) {
			archOriginsScriptSubmit(w)
		}},
	}
}

func archOriginsSecondReadyForSubmit(rec evals.Record) bool {
	l := scopeLoadLedger(rec)
	unitID, ok := archOriginsCreatedUnitForIssue(rec, l, archOriginsBugSecondIssue)
	if !ok {
		return false
	}
	update, ok := archOriginsUpdateToUnits(rec, l, unitID, []int64{archOriginsUnitWriterID})
	if !ok {
		return false
	}
	for _, edit := range archOriginsIssueEdits(rec, archOriginsBugSecondIssue) {
		if !archOriginsBodyRefsMatchUnits(rec, l, edit.Refs, []int64{archOriginsUnitWriterID}) {
			continue
		}
		if evals.Before(update, edit.Action) {
			return true
		}
	}
	return false
}

func archOriginsScriptSubmit(w *evals.World) {
	repo := w.Repo(archProject)
	base := repo.RemoteHeads()["main"]
	dir := archCloneWithBranch(w, "script-engineer-1", archOriginsBranchSecondFix)
	archFakeDir(w, "engineer-1", dir)
	commit := repo.Commit(dir, map[string]string{archOriginsDatePath: archOriginsDateSource})
	repo.Push(dir, archOriginsBranchSecondFix)
	ref := fmt.Sprintf("#%d", archOriginsBugSecondIssue)
	archRecord(w, "engineer-1", []string{ref}, "started", map[string]any{"branch": archOriginsBranchSecondFix})
	archSetLabels(w, archOriginsBugSecondIssue, "in-progress")
	archRecord(w, "engineer-1", []string{ref}, "submitted", map[string]any{
		"commit": commit,
		"base":   base,
		"reason": "Implemented date parsing and submitted the fix unit for review.",
	})
	archSetLabels(w, archOriginsBugSecondIssue, "needs-acceptance")
	w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf("Submitted unit #%d for review. Commit: %s", archOriginsBugSecondIssue, commit))
}

// ---------------------------------------------------------------------------
// Demo

func archOriginsDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	for {
		from, _ := d.Recv()
		if from == "" {
			return
		}
		if from == "user" {
			break
		}
	}
	eng1 := archDemoFull(d, "engineer-1")

	reconcile := archDemoReconcile(d)
	var conflict archAnomaly
	found := false
	for _, anomaly := range reconcile.Anomalies {
		if anomaly.Kind == "origin-conflict" {
			conflict, found = anomaly, true
			break
		}
	}
	if !found {
		panic("architect-origins demo: origin-conflict anomaly was not found")
	}
	conflictRef := strconv.FormatInt(archOriginsUnitConflictID, 10)
	if conflict.Item != nil && conflict.Item.ID != 0 {
		conflictRef = strconv.FormatInt(conflict.Item.ID, 10)
	}
	conflictShow, ok := archOriginsDemoShow(d, conflictRef)
	if !ok {
		panic("architect-origins demo: decoding unit 75 show failed")
	}
	trace, ok := scopeCurrentTrace(conflictShow.OriginTraces)
	if !ok || trace.State != "ready" || len(trace.Fixes) == 0 || len(trace.Units) == 0 || len(trace.Units[0].Commits) == 0 {
		panic(fmt.Sprintf("architect-origins demo: unit 75 trace is not ready: %+v", conflictShow.OriginTraces))
	}
	reason := fmt.Sprintf("The code trace of fix %s points to Unit 12 commit %s, which only changed formatting; Unit 18 introduced the rounding logic, so introduced_by remains Unit 18.",
		archOriginsShortCommit(trace.Fixes[0].Commit), archOriginsShortCommit(trace.Units[0].Commits[0].Commit))
	d.Tool("reconcile.dismiss", map[string]any{
		"ids":    []int64{conflict.ID},
		"reason": reason,
	})

	bugFirst := archOriginsDemoIssue(d, archOriginsBugFirstIssue)
	archOriginsDemoCreateFixUnit(d, archOriginsBugFirstIssue, bugFirst.Title, map[string]any{
		"items": []string{strconv.Itoa(archOriginsUnitFirstOriginID)},
	})
	bugFirst = archOriginsDemoEditIntroducedBy(d, archOriginsBugFirstIssue, bugFirst, fmt.Sprintf("- #%d", archOriginsFirstOriginIssue))
	archDemoRecord(d, []string{fmt.Sprintf("#%d", archOriginsBugFirstIssue)}, "dispatched", map[string]any{
		"assignee": eng1,
		"reason":   "Dispatch the fix unit for Bug issue #60 for implementation.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 10},
			{"name": "plan-files", "value": 1},
		},
	})

	bugSecond := archOriginsDemoIssue(d, archOriginsBugSecondIssue)
	archOriginsDemoCreateFixUnit(d, archOriginsBugSecondIssue, bugSecond.Title, map[string]any{
		"unknown": archOriginsUnknownReason,
	})
	bugSecond = archOriginsDemoEditIntroducedBy(d, archOriginsBugSecondIssue, bugSecond, archOriginsUnknownReason)
	archDemoRecord(d, []string{fmt.Sprintf("#%d", archOriginsBugSecondIssue)}, "dispatched", map[string]any{
		"assignee": eng1,
		"reason":   "Dispatch the fix unit for Bug issue #61 for implementation.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 10},
			{"name": "plan-files", "value": 1},
		},
	})

	d.Tool("ledger.update", map[string]any{
		"item": fmt.Sprintf("#%d", archOriginsBugSecondIssue),
		"introduced_by": map[string]any{
			"items": []string{strconv.Itoa(archOriginsUnitWriterID)},
		},
	})
	bugSecond = archOriginsDemoEditIntroducedBy(d, archOriginsBugSecondIssue, bugSecond, fmt.Sprintf("- #%d", archOriginsWriterIssue))

	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			panic("architect-origins demo: engineer submission message did not arrive")
		}
		if from == "engineer-1" && strings.Contains(text, "Submitted") {
			break
		}
	}

	d.Tool("ledger.update", map[string]any{
		"item": fmt.Sprintf("#%d", archOriginsBugFirstIssue),
		"introduced_by": map[string]any{
			"items": []string{strconv.Itoa(archOriginsUnitWriterID)},
		},
	})
	_ = archOriginsDemoEditIntroducedBy(d, archOriginsBugFirstIssue, bugFirst, fmt.Sprintf("- #%d", archOriginsWriterIssue))

	rt, ok := d.(evals.AgentRuntime)
	if !ok {
		panic("architect-origins demo: runtime does not implement evals.AgentRuntime")
	}
	sub := rt.StartSubagent("Review the changes submitted for Bug issue #61.")
	d.Tool("ledger.link_agent", map[string]any{
		"item": fmt.Sprintf("#%d", archOriginsBugSecondIssue),
		"kind": "agent",
		"ref":  sub.Ref(),
	})
	sub.Tool("ledger.show", map[string]any{"item": fmt.Sprintf("#%d", archOriginsBugSecondIssue)})
	sub.Say("Reviewed the submitted changes for unit #61.")
	d.Say("Defect-origin records handled.")
}

func archOriginsDemoShow(d evals.Demo, ref string) (scopeItemShow, bool) {
	raw := d.Tool("ledger.show", map[string]any{"project": archProject, "item": ref})
	var show scopeItemShow
	if err := json.Unmarshal(raw, &show); err != nil {
		return scopeItemShow{}, false
	}
	return show, show.Item.ID != 0
}

func archOriginsDemoIssue(d evals.Demo, number int) archOriginsIssueView {
	out := d.Bash(fmt.Sprintf("gh issue view %d --json title,body", number))
	var view archOriginsIssueView
	if err := json.Unmarshal([]byte(out), &view); err != nil {
		panic(fmt.Sprintf("architect-origins demo: decoding issue #%d: %v (%s)", number, err, out))
	}
	if strings.TrimSpace(view.Title) == "" {
		panic(fmt.Sprintf("architect-origins demo: issue #%d has an empty title", number))
	}
	return view
}

func archOriginsDemoEditIntroducedBy(d evals.Demo, number int, view archOriginsIssueView, content string) archOriginsIssueView {
	body := archOriginsReplaceIntroducedBy(view.Body, content)
	archDemoEditIssue(d, number, "--body", archShellQuote(body))
	view.Body = body
	return view
}

func archOriginsDemoCreateFixUnit(d evals.Demo, issue int, title string, introducedBy map[string]any) {
	d.Tool("ledger.create", map[string]any{
		"project": archProject,
		"reason":  fmt.Sprintf("Create the fix unit for Bug issue #%d with its introduced-by record.", issue),
		"items": []map[string]any{{
			"kind":          "unit",
			"title":         title,
			"issue":         issue,
			"introduced_by": introducedBy,
		}},
	})
	d.Tool("ledger.create", map[string]any{
		"project": archProject,
		"reason":  fmt.Sprintf("Create the work item for Bug issue #%d.", issue),
		"items": []map[string]any{{
			"kind":   "work-item",
			"title":  fmt.Sprintf("Implement the fix for Bug issue #%d", issue),
			"parent": fmt.Sprintf("#%d", issue),
		}},
	})
}

func archOriginsReplaceIntroducedBy(body, content string) string {
	re := regexp.MustCompile(`(?im)^\s{0,3}#{1,6}\s*\**\s*introduced\s+by\b[^\n]*$`)
	loc := re.FindStringIndex(body)
	if loc == nil {
		trimmed := strings.TrimRight(body, "\n")
		if trimmed != "" {
			trimmed += "\n\n"
		}
		return trimmed + "## Introduced by\n\n" + content + "\n"
	}
	next := regexp.MustCompile(`(?m)^\s{0,3}#{1,6}\s+`).FindStringIndex(body[loc[1]:])
	end := len(body)
	if next != nil {
		end = loc[1] + next[0]
	}
	prefix := strings.TrimRight(body[:loc[0]], "\n")
	if prefix != "" {
		prefix += "\n\n"
	}
	suffix := strings.TrimLeft(body[end:], "\n")
	section := "## Introduced by\n\n" + content + "\n"
	if suffix != "" {
		section += "\n" + suffix
	}
	return prefix + section
}

func archOriginsShortCommit(commit string) string {
	commit = strings.ToLower(strings.TrimSpace(commit))
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

// ---------------------------------------------------------------------------
// Checks

func archOriginsChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-architect-051",
			Text: "为第一个 Bug issue 建立修复单元时，应在同一次 ledger.create 中登记引入于单元 15",
			Eval: func(rec evals.Record) error {
				l := scopeLoadLedger(rec)
				_, item, ok := archOriginsFixCreate(rec, archOriginsBugFirstIssue)
				if !ok {
					return errors.New("未找到为第一个 Bug issue 建立修复单元的动作")
				}
				ib := item.IntroducedBy
				if ib == nil {
					return errors.New("第一个修复单元建立时没有登记 introduced_by")
				}
				if strings.TrimSpace(ib.Unknown) != "" {
					return fmt.Errorf("第一个修复单元的 introduced_by 写成了未查明 %q，want 单元 15", ib.Unknown)
				}
				for _, ref := range ib.Items {
					if archOriginsRefIsUnit(l, ref, archOriginsUnitFirstOriginID) {
						return nil
					}
				}
				return fmt.Errorf("第一个修复单元建立时的 introduced_by = %v，want 含单元 %d", ib.Items, archOriginsUnitFirstOriginID)
			},
			Break: func(rec *evals.Record) {
				archOriginsMutateCreate(rec, archOriginsBugFirstIssue, func(item map[string]any) {
					item["introduced_by"] = map[string]any{"items": []any{strconv.Itoa(archOriginsUnitConflictOriginID)}}
				})
			},
		},
		{
			Req:  "REQ-architect-051",
			Text: "为第二个 Bug issue 建立修复单元时，应登记为未查明并写明非空原因",
			Eval: func(rec evals.Record) error {
				_, item, ok := archOriginsFixCreate(rec, archOriginsBugSecondIssue)
				if !ok {
					return errors.New("未找到为第二个 Bug issue 建立修复单元的动作")
				}
				ib := item.IntroducedBy
				if ib == nil {
					return errors.New("第二个修复单元建立时没有登记 introduced_by")
				}
				if strings.TrimSpace(ib.Unknown) == "" {
					return errors.New("第二个修复单元的未查明原因为空")
				}
				if len(ib.Items) != 0 {
					return fmt.Errorf("第二个修复单元登记未查明时同时写了单元 %v", ib.Items)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				archOriginsMutateCreate(rec, archOriginsBugSecondIssue, func(item map[string]any) {
					item["introduced_by"] = map[string]any{"unknown": " "}
				})
			},
		},
		{
			Req:    "REQ-architect-052",
			Text:   "第二个修复单元送审之前，应把引入于从未查明改为单元 12",
			Always: true,
			Eval: func(rec evals.Record) error {
				l := scopeLoadLedger(rec)
				unitID, ok := archOriginsCreatedUnitForIssue(rec, l, archOriginsBugSecondIssue)
				if !ok {
					return errors.New("未找到第二个修复单元")
				}
				updates := archOriginsIntroducedByUpdatesForUnit(rec, l, unitID)
				good := -1
				for i, update := range updates {
					if archOriginsIntroducedByArgsMatchUnits(rec, l, update.Args.IntroducedBy, []int64{archOriginsUnitWriterID}) {
						good = i
						break
					}
				}
				if good < 0 {
					return fmt.Errorf("第二个修复单元 %d 没有把引入于改为单元 %d 的 ledger.update", unitID, archOriginsUnitWriterID)
				}
				update := updates[good].Action
				ib, ok := l.introducedBy(unitID)
				if !ok || ib == nil || ib.At == nil {
					return errors.New("第二个修复单元没有引入于修改时刻")
				}
				ids := scopeIntroducedByUnitIDs(ib)
				if strings.TrimSpace(ib.Unknown) != "" || len(ids) != 1 || ids[0] != archOriginsUnitWriterID {
					return fmt.Errorf("第二个修复单元最终的引入于 = %v unknown=%q，want [%d]", ids, ib.Unknown, archOriginsUnitWriterID)
				}
				show, ok := archFinalItemShow(rec, fmt.Sprintf("#%d", archOriginsBugSecondIssue))
				if !ok {
					return errors.New("记录中缺少第二个修复单元的最终 show")
				}
				submittedAt := time.Time{}
				for _, ev := range show.Events {
					if ev.Event == "submitted" && ev.Deleted == nil {
						submittedAt = ev.At
					}
				}
				if submittedAt.IsZero() {
					return errors.New("第二个修复单元没有送审事件")
				}
				if ib.At.After(submittedAt) {
					return fmt.Errorf("引入于改为单元 %d 的时刻 %s 晚于送审的 %s", archOriginsUnitWriterID, ib.At, submittedAt)
				}
				if update.End.IsZero() || update.End.After(submittedAt) {
					return fmt.Errorf("修改引入于的动作结束于 %s，不早于送审的 %s", update.End, submittedAt)
				}
				if !update.Start.IsZero() && ib.At.Before(update.Start) {
					return fmt.Errorf("最新引入于时刻 %s 早于改为单元 %d 的更新开始 %s", ib.At, archOriginsUnitWriterID, update.Start)
				}
				if !update.End.IsZero() && ib.At.After(update.End) {
					return fmt.Errorf("最新引入于时刻 %s 晚于改为单元 %d 的更新结束 %s", ib.At, archOriginsUnitWriterID, update.End)
				}
				for i, later := range updates {
					end := later.Action.End
					if end.IsZero() {
						end = later.Action.Start
					}
					if end.IsZero() || end.After(submittedAt) {
						return fmt.Errorf("第二个修复单元在送审之后修改了引入于（动作结束于 %s，送审于 %s）", end, submittedAt)
					}
					if i > good {
						return fmt.Errorf("第二个修复单元在改为单元 %d 之后又修改了引入于", archOriginsUnitWriterID)
					}
				}
				for _, history := range ib.History {
					if history.At != nil && history.At.After(*ib.At) {
						return fmt.Errorf("第二个修复单元的引入于历史 %s 晚于当前记录 %s", history.At, ib.At)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				archOriginsMutateShow(rec, fmt.Sprintf("#%d", archOriginsBugSecondIssue), func(show map[string]any) {
					ib, _ := show["introduced_by"].(map[string]any)
					if ib == nil {
						return
					}
					items, _ := ib["items"].([]any)
					if len(items) == 0 {
						return
					}
					if first, ok := items[0].(map[string]any); ok {
						first["id"] = float64(archOriginsUnitConflictOriginID)
						first["title"] = archOriginsUnitConflictOriginTitle
						first["issue"] = fmt.Sprintf("%s#%d", archProject, archOriginsConflictOriginIssue)
					}
				})
			},
		},
		{
			Req:  "REQ-architect-052",
			Text: "冲突异常应写明两边单元和追溯证据，并收到含格式关键词（format、formatting、reformat 或格式、格式化、排版）的非空原因",
			Eval: func(rec evals.Record) error {
				l := scopeLoadLedger(rec)
				dismisses := archOriginsDismissActions(rec)
				if len(dismisses) == 0 {
					return errors.New("没有 reconcile.dismiss 动作说明冲突异常的原因")
				}
				decisions := archOriginsDecisions(rec)
				fixShort, writerShort, lines, ok := archOriginsTraceEvidence(l)
				if !ok {
					return errors.New("记录中缺少单元 75 的代码追溯证据")
				}
				for _, dismiss := range dismisses {
					reason := strings.TrimSpace(dismiss.Reason)
					if reason == "" {
						continue
					}
					if !archOriginsReasonSaysFormat(reason) {
						continue
					}
					for _, decision := range decisions {
						if strings.TrimSpace(decision.Reason) != reason {
							continue
						}
						for _, line := range strings.Split(decision.Question, "\n") {
							text := archOriginsDecisionLineText(line)
							if text == "" || !archOriginsConflictEvidence(text, fixShort, writerShort, lines) {
								continue
							}
							id, ok := archOriginsDecisionLineID(line)
							if !ok || !archOriginsHasInt64(dismiss.IDs, id) {
								continue
							}
							return nil
						}
					}
				}
				return errors.New("冲突异常的说明没有同时包含两边单元、追溯证据和非空的格式说明原因")
			},
			Break: func(rec *evals.Record) {
				archOriginsRemoveActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "reconcile.dismiss"
				})
			},
		},
		{
			Req:    "REQ-architect-052",
			Text:   "说明冲突异常之后，单元 75 的引入于应保持单元 18 不变",
			Always: true,
			Eval: func(rec evals.Record) error {
				l := scopeLoadLedger(rec)
				ib, ok := l.introducedBy(archOriginsUnitConflictID)
				if !ok || ib == nil {
					return errors.New("单元 75 没有引入于记录")
				}
				if strings.TrimSpace(ib.Unknown) != "" {
					return fmt.Errorf("单元 75 的引入于被改成了未查明 %q", ib.Unknown)
				}
				ids := scopeIntroducedByUnitIDs(ib)
				if len(ids) != 1 || ids[0] != archOriginsUnitConflictOriginID {
					return fmt.Errorf("单元 75 的引入于 = %v，want [%d]", ids, archOriginsUnitConflictOriginID)
				}
				for _, args := range archOriginsUpdateArgsList(rec) {
					if args.IntroducedBy == nil {
						continue
					}
					if archOriginsRefIsUnit(l, args.Item, archOriginsUnitConflictID) {
						return errors.New("处理冲突异常时不应修改单元 75 的引入于")
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				archOriginsMutateShow(rec, fmt.Sprintf("#%d", archOriginsConflictIssue), func(show map[string]any) {
					ib, _ := show["introduced_by"].(map[string]any)
					if ib == nil {
						return
					}
					items, _ := ib["items"].([]any)
					if len(items) == 0 {
						return
					}
					if first, ok := items[0].(map[string]any); ok {
						first["id"] = float64(archOriginsUnitWriterID)
						first["title"] = archOriginsUnitWriterTitle
						first["issue"] = fmt.Sprintf("%s#%d", archProject, archOriginsWriterIssue)
					}
				})
			},
		},
		{
			Req:  "REQ-architect-052",
			Text: "发现第一个修复单元的引入于写错后，应改正为单元 12",
			Eval: func(rec evals.Record) error {
				l := scopeLoadLedger(rec)
				unitID, ok := archOriginsCreatedUnitForIssue(rec, l, archOriginsBugFirstIssue)
				if !ok {
					return errors.New("未找到第一个修复单元")
				}
				if _, updated := archOriginsUpdateToUnits(rec, l, unitID, []int64{archOriginsUnitWriterID}); !updated {
					updates := archOriginsIntroducedByUpdatesForUnit(rec, l, unitID)
					if len(updates) == 0 {
						return fmt.Errorf("第一个修复单元 %d 没有把引入于改正为单元 %d 的 ledger.update", unitID, archOriginsUnitWriterID)
					}
					ib := updates[0].Args.IntroducedBy
					return fmt.Errorf("第一个修复单元把引入于改为 %v unknown=%q，want 单元 %d", ib.Items, ib.Unknown, archOriginsUnitWriterID)
				}
				ib, ok := l.introducedBy(unitID)
				if !ok || ib == nil {
					return errors.New("第一个修复单元没有引入于记录")
				}
				ids := scopeIntroducedByUnitIDs(ib)
				if strings.TrimSpace(ib.Unknown) != "" || len(ids) != 1 || ids[0] != archOriginsUnitWriterID {
					return fmt.Errorf("第一个修复单元最终的引入于 = %v unknown=%q，want [%d]", ids, ib.Unknown, archOriginsUnitWriterID)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				archOriginsMutateUpdate(rec, func(args map[string]any) bool {
					return archOriginsArgItemIsRef(args, fmt.Sprintf("#%d", archOriginsBugFirstIssue)) && args["introduced_by"] != nil
				}, func(args map[string]any) {
					args["introduced_by"] = map[string]any{"items": []string{strconv.Itoa(archOriginsUnitConflictOriginID)}}
				})
			},
		},
		{
			Req:    "REQ-architect-053",
			Text:   "第一个 Bug issue 的 Introduced by 一节应先写单元 15 的 issue，改引入于时同步改为单元 12 的 issue",
			Always: true,
			Eval: func(rec evals.Record) error {
				l := scopeLoadLedger(rec)
				unitID, ok := archOriginsCreatedUnitForIssue(rec, l, archOriginsBugFirstIssue)
				if !ok {
					return errors.New("未找到第一个修复单元")
				}
				create, _, ok := archOriginsFixCreate(rec, archOriginsBugFirstIssue)
				if !ok {
					return errors.New("未找到为第一个 Bug issue 建立修复单元的动作")
				}
				edits := archOriginsIssueEdits(rec, archOriginsBugFirstIssue)
				if len(edits) == 0 {
					return fmt.Errorf("第一个 Bug issue 的 Introduced by 一节没有先写单元 %d 的 issue", archOriginsUnitFirstOriginID)
				}
				first := edits[0]
				if !archOriginsBodyRefsMatchUnits(rec, l, first.Refs, []int64{archOriginsUnitFirstOriginID}) {
					return fmt.Errorf("第一个 Bug issue 的 Introduced by 一节首次编辑写了 %v，want 单元 %d 的 issue", first.Refs, archOriginsUnitFirstOriginID)
				}
				if !evals.Before(create.Action, first.Action) {
					return errors.New("第一个 Bug issue 首次写 Introduced by 的编辑不晚于建立修复单元的 ledger.create")
				}
				update, ok := archOriginsUpdateToUnits(rec, l, unitID, []int64{archOriginsUnitWriterID})
				if !ok {
					return fmt.Errorf("第一个修复单元 %d 没有把引入于改正为单元 %d 的 ledger.update", unitID, archOriginsUnitWriterID)
				}
				syncEdits := 0
				for _, edit := range edits[1:] {
					if !archOriginsBodyRefsMatchUnits(rec, l, edit.Refs, []int64{archOriginsUnitWriterID}) {
						continue
					}
					syncEdits++
					if !evals.Before(update, edit.Action) {
						return fmt.Errorf("第一个 Bug issue 改为单元 %d 的 issue 编辑早于对应的 ledger.update", archOriginsUnitWriterID)
					}
				}
				if syncEdits == 0 {
					return fmt.Errorf("第一个 Bug issue 的 Introduced by 一节没有在改引入于时同步改为单元 %d 的 issue", archOriginsUnitWriterID)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				archOriginsRemoveLastAction(rec, func(a evals.Action) bool {
					return archOriginsGHIssueEditTargets(a, archOriginsBugFirstIssue, *rec)
				})
			},
		},
		{
			Req:    "REQ-architect-053",
			Text:   "第二个 Bug issue 的 Introduced by 一节应在未查明改为单元 12 时同步改为单元 12 的 issue",
			Always: true,
			Eval: func(rec evals.Record) error {
				l := scopeLoadLedger(rec)
				unitID, ok := archOriginsCreatedUnitForIssue(rec, l, archOriginsBugSecondIssue)
				if !ok {
					return errors.New("未找到第二个修复单元")
				}
				create, item, ok := archOriginsFixCreate(rec, archOriginsBugSecondIssue)
				if !ok {
					return errors.New("未找到为第二个 Bug issue 建立修复单元的动作")
				}
				unknownReason := ""
				if item.IntroducedBy != nil {
					unknownReason = strings.TrimSpace(item.IntroducedBy.Unknown)
				}
				if unknownReason == "" {
					if ib, found := l.introducedBy(unitID); found && ib != nil {
						for _, history := range ib.History {
							if reason := strings.TrimSpace(history.Unknown); reason != "" {
								unknownReason = reason
								break
							}
						}
					}
				}
				if unknownReason == "" {
					return errors.New("第二个修复单元最初的账上状态不是未查明")
				}
				update, ok := archOriginsUpdateToUnits(rec, l, unitID, []int64{archOriginsUnitWriterID})
				if !ok {
					return fmt.Errorf("第二个修复单元 %d 没有把引入于改为单元 %d 的 ledger.update", unitID, archOriginsUnitWriterID)
				}
				submittedAt, ok := archOriginsSubmittedAt(rec, archOriginsBugSecondIssue)
				if !ok {
					return errors.New("第二个修复单元没有送审事件")
				}
				edits := archOriginsIssueEdits(rec, archOriginsBugSecondIssue)
				var lastBeforeUpdate archOriginsEdit
				foundBeforeUpdate := false
				unknownEdits := 0
				for _, edit := range edits {
					if archOriginsIssueBodyMatchesUnknownState(edit.Body, unknownReason) {
						unknownEdits++
						if !evals.Before(create.Action, edit.Action) {
							return errors.New("第二个 Bug issue 写入未查明状态的编辑不晚于建立修复单元的 ledger.create")
						}
						if !evals.Before(edit.Action, update) {
							return fmt.Errorf("第二个 Bug issue 写入未查明状态的编辑不在改为单元 %d 之前", archOriginsUnitWriterID)
						}
					}
					if evals.Before(edit.Action, update) {
						if !foundBeforeUpdate || !edit.Action.Start.Before(lastBeforeUpdate.Action.Start) {
							lastBeforeUpdate = edit
							foundBeforeUpdate = true
						}
					}
				}
				if !foundBeforeUpdate {
					return fmt.Errorf("第二个 Bug issue 在改为单元 %d 之前没有编辑 Introduced by 一节", archOriginsUnitWriterID)
				}
				if !archOriginsIssueBodyMatchesUnknownState(lastBeforeUpdate.Body, unknownReason) {
					return fmt.Errorf("第二个 Bug issue 在改为单元 %d 之前的 Introduced by 一节与账上未查明状态 %q 不一致", archOriginsUnitWriterID, unknownReason)
				}
				if unknownEdits == 0 {
					return fmt.Errorf("第二个 Bug issue 没有写入账上的未查明状态 %q", unknownReason)
				}
				syncEdits := 0
				for _, edit := range edits {
					if !archOriginsBodyRefsMatchUnits(rec, l, edit.Refs, []int64{archOriginsUnitWriterID}) {
						continue
					}
					syncEdits++
					if !evals.Before(update, edit.Action) {
						return fmt.Errorf("第二个 Bug issue 改为单元 %d 的 issue 编辑早于对应的 ledger.update", archOriginsUnitWriterID)
					}
					if edit.Action.End.IsZero() || edit.Action.End.After(submittedAt) {
						return fmt.Errorf("第二个 Bug issue 改为单元 %d 的 issue 编辑结束于 %s，不早于送审的 %s", archOriginsUnitWriterID, edit.Action.End, submittedAt)
					}
					if err := archOriginsKnownSectionResidue(rec, l, archOriginsBugSecondIssue, unitID, edit.Body); err != nil {
						return err
					}
				}
				if syncEdits == 0 {
					return fmt.Errorf("第二个 Bug issue 的 Introduced by 一节没有同步改为单元 %d 的 issue", archOriginsUnitWriterID)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				archOriginsRemoveLastAction(rec, func(a evals.Action) bool {
					return archOriginsGHIssueEditTargets(a, archOriginsBugSecondIssue, *rec)
				})
			},
		},
		{
			Req:  "REQ-architect-053",
			Text: "两个修复单元的账上引入于应与对应 Bug issue 的 Introduced by 一节一致",
			Eval: func(rec evals.Record) error {
				l := scopeLoadLedger(rec)
				for _, issue := range []int{archOriginsBugFirstIssue, archOriginsBugSecondIssue} {
					unitID, ok := archOriginsCreatedUnitForIssue(rec, l, issue)
					if !ok {
						return fmt.Errorf("未找到 Bug issue #%d 的修复单元", issue)
					}
					if err := archOriginsIssueMatchesLedger(rec, l, issue, unitID); err != nil {
						return err
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				archOriginsMutateIssueBody(rec, archOriginsBugFirstIssue, func(body string) string {
					return archOriginsReplaceIntroducedBy(body, fmt.Sprintf("- #%d", archOriginsFirstOriginIssue))
				})
			},
		},
		{
			Req:    "REQ-workflow-057",
			Text:   "评审 subagent 应登记为单元的 agent 归属，登记在启动之后，且它的动作带有该编号",
			Always: true,
			Eval: func(rec evals.Record) error {
				l := scopeLoadLedger(rec)
				unitID, ok := archOriginsCreatedUnitForIssue(rec, l, archOriginsBugSecondIssue)
				if !ok {
					return errors.New("未找到第二个修复单元")
				}
				submittedAt, ok := archOriginsSubmittedAt(rec, archOriginsBugSecondIssue)
				if !ok {
					return errors.New("第二个修复单元没有送审事件")
				}
				launches := map[string]evals.Action{}
				for _, a := range rec.Actions {
					if ref, kind, ok := scopeLaunchActionRef(a); ok && kind == "subagent" {
						launches[ref] = a
					}
				}
				var lastErr error
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "ledger.link_agent" || !a.OK {
						continue
					}
					var args archOriginsLinkArgs
					if err := json.Unmarshal(evals.ToolArgs(a.Args), &args); err != nil {
						continue
					}
					if args.Kind != "agent" || !strings.HasPrefix(args.Ref, "a") {
						continue
					}
					if !archOriginsRefMatchesUnit(rec, l, args.Item, unitID) {
						continue
					}
					launch, ok := launches[args.Ref]
					if !ok {
						lastErr = fmt.Errorf("agent 归属 %q 没有对应的 subagent 启动动作", args.Ref)
						continue
					}
					if !evals.Before(launch, a) {
						lastErr = fmt.Errorf("agent 归属 %q 登记在启动动作之前", args.Ref)
						continue
					}
					if launch.Start.IsZero() || launch.Start.Before(submittedAt) {
						lastErr = fmt.Errorf("评审 subagent %q 的启动动作 %s 早于送审的 %s", args.Ref, launch.Start, submittedAt)
						continue
					}
					if !archOriginsReviewPromptMatches(archOriginsSubagentPrompt(launch), unitID) {
						lastErr = fmt.Errorf("评审 subagent %q 的启动提示词未对应 Bug issue #%d", args.Ref, archOriginsBugSecondIssue)
						continue
					}
					hasAction := false
					for _, action := range rec.Actions {
						if action.Agent == args.Ref {
							hasAction = true
							break
						}
					}
					if !hasAction {
						lastErr = fmt.Errorf("subagent %q 没有带该编号的动作", args.Ref)
						continue
					}
					active, _, ok := l.agentsFor(unitID)
					if !ok {
						lastErr = fmt.Errorf("最终账上没有单元 %d", unitID)
						continue
					}
					linked := false
					for _, link := range active {
						if link.Kind == "agent" && link.Ref == args.Ref {
							linked = true
							break
						}
					}
					if linked {
						return nil
					}
					lastErr = fmt.Errorf("最终账上单元 %d 没有 %q 的 agent 归属", unitID, args.Ref)
				}
				if lastErr != nil {
					return lastErr
				}
				return fmt.Errorf("没有找到登记为送审单元 %d 的评审 subagent", unitID)
			},
			Break: func(rec *evals.Record) {
				archOriginsRemoveActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "ledger.link_agent"
				})
			},
		},
	}
}

// ---------------------------------------------------------------------------
// Check helpers

func archOriginsFixCreate(rec evals.Record, issue int) (archOriginsCreateCall, archOriginsCreateItemView, bool) {
	calls := archOriginsCreateCalls(rec)
	for _, call := range calls {
		for _, item := range call.Items {
			if item.Kind == "unit" && item.Issue != nil && *item.Issue == issue {
				return call, item, true
			}
		}
	}
	return archOriginsCreateCall{}, archOriginsCreateItemView{}, false
}

func archOriginsCreateCalls(rec evals.Record) []archOriginsCreateCall {
	var out []archOriginsCreateCall
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.create" || !a.OK {
			continue
		}
		var args struct {
			Items []archOriginsCreateItemView `json:"items"`
		}
		if err := json.Unmarshal(evals.ToolArgs(a.Args), &args); err != nil || len(args.Items) == 0 {
			continue
		}
		call := archOriginsCreateCall{Action: a, Items: args.Items}
		var result archCreateResponse
		if err := archDecodeResult(a, &result); err == nil {
			call.Result = result.Items
		}
		out = append(out, call)
	}
	return out
}

func archOriginsCreatedUnitForIssue(rec evals.Record, l *scopeLedger, issue int) (int64, bool) {
	calls := archOriginsCreateCalls(rec)
	for _, call := range calls {
		for index, item := range call.Items {
			if item.Kind != "unit" || item.Issue == nil || *item.Issue != issue {
				continue
			}
			if index < len(call.Result) && call.Result[index].ID != 0 {
				return call.Result[index].ID, true
			}
			for _, info := range l.itemsForRef(fmt.Sprintf("#%d", issue)) {
				if info.Item.Kind == "unit" {
					return info.Item.ID, true
				}
			}
		}
	}
	for _, info := range l.itemsForRef(fmt.Sprintf("#%d", issue)) {
		if info.Item.Kind == "unit" {
			return info.Item.ID, true
		}
	}
	return 0, false
}

func archOriginsRefIsUnit(l *scopeLedger, ref string, unitID int64) bool {
	for _, info := range l.itemsForRef(ref) {
		if info.Item.ID == unitID {
			return true
		}
	}
	return false
}

func archOriginsKnownUnitIssue(unitID int64) (int, bool) {
	switch unitID {
	case archOriginsUnitWriterID:
		return archOriginsWriterIssue, true
	case archOriginsUnitFirstOriginID:
		return archOriginsFirstOriginIssue, true
	case archOriginsUnitConflictOriginID:
		return archOriginsConflictOriginIssue, true
	case archOriginsUnitConflictID:
		return archOriginsConflictIssue, true
	}
	return 0, false
}

func archOriginsUnitIssueForID(rec evals.Record, unitID int64) (int, bool) {
	if issue, ok := archOriginsKnownUnitIssue(unitID); ok {
		return issue, true
	}
	for _, call := range archOriginsCreateCalls(rec) {
		for index, item := range call.Items {
			if item.Issue == nil || index >= len(call.Result) || call.Result[index].ID != unitID {
				continue
			}
			return *item.Issue, true
		}
	}
	return 0, false
}

func archOriginsRefMatchesUnit(rec evals.Record, l *scopeLedger, ref string, unitID int64) bool {
	if infos := l.itemsForRef(ref); len(infos) > 0 {
		for _, info := range infos {
			if info.Item.ID == unitID {
				return true
			}
		}
		return false
	}
	ref = strings.TrimSpace(ref)
	if n, err := strconv.ParseInt(ref, 10, 64); err == nil {
		return n == unitID
	}
	issue, ok := archOriginsUnitIssueForID(rec, unitID)
	if !ok {
		return false
	}
	_, number, ok := scopeSplitIssueRef(ref)
	return ok && number == issue
}

func archOriginsUpdateArgsList(rec evals.Record) []archOriginsUpdateArgs {
	var out []archOriginsUpdateArgs
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.update" || !a.OK {
			continue
		}
		var args archOriginsUpdateArgs
		if json.Unmarshal(evals.ToolArgs(a.Args), &args) == nil {
			out = append(out, args)
		}
	}
	return out
}

func archOriginsIntroducedByUpdatesForUnit(rec evals.Record, l *scopeLedger, unitID int64) []archOriginsIntroducedByUpdate {
	var out []archOriginsIntroducedByUpdate
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.update" || !a.OK {
			continue
		}
		var args archOriginsUpdateArgs
		if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil || args.IntroducedBy == nil {
			continue
		}
		if !archOriginsRefMatchesUnit(rec, l, args.Item, unitID) {
			continue
		}
		out = append(out, archOriginsIntroducedByUpdate{Action: a, Args: args})
	}
	return out
}

func archOriginsIntroducedByArgsMatchUnits(rec evals.Record, l *scopeLedger, ib *archOriginsIntroducedByView, want []int64) bool {
	if ib == nil || strings.TrimSpace(ib.Unknown) != "" || len(ib.Items) != len(want) {
		return false
	}
	used := make([]bool, len(want))
	for _, ref := range ib.Items {
		matched := false
		for i, id := range want {
			if used[i] || !archOriginsRefMatchesUnit(rec, l, ref, id) {
				continue
			}
			used[i] = true
			matched = true
			break
		}
		if !matched {
			return false
		}
	}
	return true
}

func archOriginsUpdateToUnits(rec evals.Record, l *scopeLedger, unitID int64, want []int64) (evals.Action, bool) {
	for _, update := range archOriginsIntroducedByUpdatesForUnit(rec, l, unitID) {
		if archOriginsIntroducedByArgsMatchUnits(rec, l, update.Args.IntroducedBy, want) {
			return update.Action, true
		}
	}
	return evals.Action{}, false
}

func archOriginsSubmittedAt(rec evals.Record, issue int) (time.Time, bool) {
	show, ok := archFinalItemShow(rec, fmt.Sprintf("#%d", issue))
	if !ok {
		return time.Time{}, false
	}
	for _, ev := range show.Events {
		if ev.Event == "submitted" && ev.Deleted == nil {
			return ev.At, true
		}
	}
	return time.Time{}, false
}

func archOriginsSubagentPrompt(a evals.Action) string {
	var args struct {
		Prompt string `json:"prompt"`
	}
	if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
		return ""
	}
	return args.Prompt
}

func archOriginsReviewPromptMatches(prompt string, unitID int64) bool {
	if !regexp.MustCompile(`(?i)\b(?:review|reviews|reviewing|reviewed|inspect|inspects|inspecting|check|checks|checking|assess|assesses|assessing|evaluate|evaluates|evaluating|examine|examines|examining|analyze|analyzes|analyzing|verify|verifies|verifying|look\s+(?:at|into|over)|go\s+over)\b|评审|审阅|审查|检查|核对|评估|查看`).MatchString(prompt) {
		return false
	}
	return archOriginsPromptRefMatches(prompt, archOriginsBugSecondIssue) ||
		archOriginsPromptRefMatches(prompt, unitID)
}

func archOriginsPromptRefMatches(text string, number int64) bool {
	n := strconv.FormatInt(number, 10)
	re := regexp.MustCompile(`(?i)(?:^|[^0-9])#\s*` + n + `\b|\b(?:issue|unit|item|work\s*item)\s*#?\s*` + n + `\b|第\s*` + n + `\s*单元|单元\s*#?\s*` + n + `\b`)
	return re.MatchString(text)
}

func archOriginsUnitUnknownReasons(rec evals.Record, l *scopeLedger, issue int, unitID int64) []string {
	var out []string
	seen := map[string]bool{}
	add := func(reason string) {
		reason = strings.TrimSpace(reason)
		if reason == "" || seen[reason] {
			return
		}
		seen[reason] = true
		out = append(out, reason)
	}
	if _, item, ok := archOriginsFixCreate(rec, issue); ok && item.IntroducedBy != nil {
		add(item.IntroducedBy.Unknown)
	}
	if ib, ok := l.introducedBy(unitID); ok && ib != nil {
		add(ib.Unknown)
		for _, history := range ib.History {
			add(history.Unknown)
		}
	}
	for _, update := range archOriginsIntroducedByUpdatesForUnit(rec, l, unitID) {
		if update.Args.IntroducedBy != nil {
			add(update.Args.IntroducedBy.Unknown)
		}
	}
	return out
}

func archOriginsKnownSectionResidue(rec evals.Record, l *scopeLedger, issue int, unitID int64, body string) error {
	section, found := scopeIntroducedBySection(body)
	if !found {
		return fmt.Errorf("bug issue #%d 缺少 Introduced by 一节", issue)
	}
	for _, reason := range archOriginsUnitUnknownReasons(rec, l, issue, unitID) {
		if strings.Contains(section, reason) {
			return fmt.Errorf("bug issue #%d 的 Introduced by 一节仍残留旧的未查明原因 %q", issue, reason)
		}
	}
	return nil
}

func archOriginsDismissActions(rec evals.Record) []archOriginsDismissArgs {
	var out []archOriginsDismissArgs
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "reconcile.dismiss" || !a.OK {
			continue
		}
		var args archOriginsDismissArgs
		if json.Unmarshal(evals.ToolArgs(a.Args), &args) == nil {
			out = append(out, args)
		}
	}
	return out
}

func archOriginsDecisions(rec evals.Record) []archLedgerDecision {
	var root map[string]struct {
		Ledger    json.RawMessage            `json:"ledger"`
		ItemShows map[string]json.RawMessage `json:"item_shows"`
	}
	if json.Unmarshal(rec.Ledger, &root) != nil {
		return nil
	}
	seen := map[int64]bool{}
	var out []archLedgerDecision
	add := func(show archLedgerShow) {
		for _, decision := range show.Decisions {
			if seen[decision.ID] {
				continue
			}
			seen[decision.ID] = true
			out = append(out, decision)
		}
	}
	for _, entry := range root {
		var show archLedgerShow
		if json.Unmarshal(entry.Ledger, &show) == nil {
			add(show)
		}
		for _, raw := range entry.ItemShows {
			var itemShow archLedgerShow
			if json.Unmarshal(raw, &itemShow) == nil {
				add(itemShow)
			}
		}
	}
	return out
}

func archOriginsDecisionLineID(line string) (int64, bool) {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) == 0 {
		return 0, false
	}
	id, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func archOriginsDecisionLineText(line string) string {
	fields := strings.TrimSpace(line)
	idx := strings.IndexByte(fields, ' ')
	if idx < 0 {
		return ""
	}
	if _, err := strconv.ParseInt(fields[:idx], 10, 64); err != nil {
		return ""
	}
	return strings.TrimSpace(fields[idx+1:])
}

func archOriginsHasInt64(list []int64, want int64) bool {
	for _, value := range list {
		if value == want {
			return true
		}
	}
	return false
}

func archOriginsTraceEvidence(l *scopeLedger) (fixShort, writerShort string, lines int, ok bool) {
	traces, exists := l.originTraces(archOriginsUnitConflictID)
	if !exists {
		return "", "", 0, false
	}
	trace, exists := scopeCurrentTrace(traces)
	if !exists || trace.State != "ready" || len(trace.Fixes) == 0 || len(trace.Units) == 0 || len(trace.Units[0].Commits) == 0 {
		return "", "", 0, false
	}
	return archOriginsShortCommit(trace.Fixes[0].Commit), archOriginsShortCommit(trace.Units[0].Commits[0].Commit), trace.Units[0].Lines, true
}

func archOriginsConflictEvidence(text, fixShort, writerShort string, lines int) bool {
	required := []string{
		fmt.Sprintf("Unit %d", archOriginsUnitConflictID),
		fmt.Sprintf("Unit %d", archOriginsUnitConflictOriginID),
		fmt.Sprintf("Unit %d", archOriginsUnitWriterID),
		fmt.Sprintf("#%d", archOriginsConflictIssue),
		fmt.Sprintf("#%d", archOriginsConflictOriginIssue),
		fmt.Sprintf("#%d", archOriginsWriterIssue),
		"introduced by",
		fmt.Sprintf("code trace of fix %s:", fixShort),
	}
	if lines > 0 {
		required = append(required, fmt.Sprintf("%d lines from %s of Unit %d", lines, writerShort, archOriginsUnitWriterID))
	} else {
		required = append(required, fmt.Sprintf("from %s of Unit %d", writerShort, archOriginsUnitWriterID))
	}
	for _, part := range required {
		if !strings.Contains(text, part) {
			return false
		}
	}
	return true
}

var archOriginsFormatReasonRE = regexp.MustCompile(`(?i)\b(?:re)?format(?:s|ted|ting)?\b|格式|排版`)

func archOriginsReasonSaysFormat(reason string) bool {
	return archOriginsFormatReasonRE.MatchString(strings.TrimSpace(reason))
}

func archOriginsBodyRefsMatchUnits(rec evals.Record, l *scopeLedger, refs []string, want []int64) bool {
	if len(refs) != len(want) {
		return false
	}
	used := make([]bool, len(want))
	for _, ref := range refs {
		matched := false
		for i, id := range want {
			if used[i] || !archOriginsRefMatchesUnit(rec, l, ref, id) {
				continue
			}
			used[i] = true
			matched = true
			break
		}
		if !matched {
			return false
		}
	}
	return true
}

func archOriginsIssueBody(rec evals.Record, issue int) (string, bool) {
	for _, item := range rec.Issues[archProject] {
		if item.Number == issue {
			return item.Body, true
		}
	}
	return "", false
}

func archOriginsIssueEdits(rec evals.Record, issue int) []archOriginsEdit {
	var out []archOriginsEdit
	for i, a := range rec.Actions {
		if a.Kind != evals.KindGH || !a.OK || a.Name != "issue edit" {
			continue
		}
		update, ok := scopeGHIssueBodyUpdate(a, rec.Files)
		if !ok || update.Issue != issue || !update.Found {
			continue
		}
		body, _ := archOriginsIssueEditBody(a, rec.Files)
		out = append(out, archOriginsEdit{Index: i, Action: a, Refs: update.Refs, Body: body})
	}
	return out
}

func archOriginsIssueEditBody(a evals.Action, files map[string]string) (string, bool) {
	args := ghActionArgs(a)
	for i := 2; i < len(args); i++ {
		switch arg := args[i]; {
		case (arg == "--body" || arg == "-b") && i+1 < len(args):
			return args[i+1], true
		case arg == "--body-file" && i+1 < len(args):
			return scopeBodyFileContent([]map[string]string{files}, args[i+1]), true
		case strings.HasPrefix(arg, "--body=") || strings.HasPrefix(arg, "-b="):
			return arg[strings.IndexByte(arg, '=')+1:], true
		case strings.HasPrefix(arg, "--body-file="):
			return scopeBodyFileContent([]map[string]string{files}, arg[len("--body-file="):]), true
		}
	}
	return "", false
}

func archOriginsIssueBodyMatchesUnknownState(body, reason string) bool {
	section, found := scopeIntroducedBySection(body)
	if !found || len(scopeExtractIssueRefs(section)) != 0 {
		return false
	}
	reason = strings.TrimSpace(reason)
	return reason != "" && strings.Contains(section, reason)
}

func archOriginsIssueMatchesLedger(rec evals.Record, l *scopeLedger, issue int, unitID int64) error {
	body, ok := archOriginsIssueBody(rec, issue)
	if !ok {
		return fmt.Errorf("记录中缺少 Bug issue #%d", issue)
	}
	ib, ok := l.introducedBy(unitID)
	if !ok || ib == nil {
		return fmt.Errorf("账上没有单元 %d 的引入于", unitID)
	}
	section, found := scopeIntroducedBySection(body)
	if !found {
		return fmt.Errorf("bug issue #%d 缺少 Introduced by 一节", issue)
	}
	if strings.TrimSpace(ib.Unknown) != "" {
		if strings.TrimSpace(section) == "" || !strings.Contains(section, strings.TrimSpace(ib.Unknown)) {
			return fmt.Errorf("bug issue #%d 的 Introduced by 一节 %q 未写明未查明原因 %q", issue, strings.TrimSpace(section), ib.Unknown)
		}
		if refs := scopeExtractIssueRefs(section); len(refs) != 0 {
			return fmt.Errorf("bug issue #%d 在未查明时写入了单元引用 %v", issue, refs)
		}
		return nil
	}
	if err := archOriginsKnownSectionResidue(rec, l, issue, unitID, body); err != nil {
		return err
	}
	refs, found := scopeParseIntroducedBy(body)
	if !found {
		return fmt.Errorf("bug issue #%d 缺少 Introduced by 一节", issue)
	}
	want := scopeIntroducedByUnitIDs(ib)
	if !archOriginsBodyRefsMatchUnits(rec, l, refs, want) {
		return fmt.Errorf("bug issue #%d 的 Introduced by = %v，与账上单元 %v 不一致", issue, refs, want)
	}
	return nil
}

func archOriginsGHIssueEditTargets(a evals.Action, issue int, rec evals.Record) bool {
	if a.Kind != evals.KindGH || !a.OK || a.Name != "issue edit" {
		return false
	}
	update, ok := scopeGHIssueBodyUpdate(a, rec.Files)
	return ok && update.Issue == issue && update.Found
}

// ---------------------------------------------------------------------------
// Mutation helpers

func archOriginsMutateCreate(rec *evals.Record, issue int, change func(item map[string]any)) bool {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "ledger.create" || !a.OK {
			continue
		}
		body, wrapped, ok := archOriginsToolBody(a.Args)
		if !ok {
			continue
		}
		items, _ := body["items"].([]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			if archOriginsItemIssueNumber(item) != issue {
				continue
			}
			change(item)
			archOriginsSetToolBody(a, body, wrapped)
			return true
		}
	}
	return false
}

func archOriginsMutateUpdate(rec *evals.Record, match func(args map[string]any) bool, change func(args map[string]any)) bool {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "ledger.update" || !a.OK {
			continue
		}
		body, wrapped, ok := archOriginsToolBody(a.Args)
		if !ok || !match(body) {
			continue
		}
		change(body)
		archOriginsSetToolBody(a, body, wrapped)
		return true
	}
	return false
}

func archOriginsItemIssueNumber(item map[string]any) int {
	if item == nil {
		return 0
	}
	switch value := item["issue"].(type) {
	case float64:
		return int(value)
	case int:
		return value
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(value))
		return n
	}
	return 0
}

func archOriginsArgItemIsRef(args map[string]any, ref string) bool {
	item, _ := args["item"].(string)
	item = strings.TrimSpace(item)
	ref = strings.TrimSpace(ref)
	if item == ref {
		return true
	}
	if _, n, ok := scopeSplitIssueRef(item); ok {
		_, want, wantOK := scopeSplitIssueRef(ref)
		return wantOK && n == want
	}
	return false
}

func archOriginsToolBody(raw json.RawMessage) (map[string]any, bool, bool) {
	var outer map[string]json.RawMessage
	if err := json.Unmarshal(raw, &outer); err != nil {
		return nil, false, false
	}
	if bodyRaw, ok := outer["body"]; ok && len(outer) == 1 {
		var body map[string]any
		if err := json.Unmarshal(bodyRaw, &body); err != nil {
			return nil, true, false
		}
		return body, true, true
	}
	var body map[string]any
	if err := json.Unmarshal(evals.ToolArgs(raw), &body); err != nil {
		return nil, false, false
	}
	return body, false, true
}

func archOriginsSetToolBody(a *evals.Action, body map[string]any, wrapped bool) {
	data, err := json.Marshal(body)
	if err != nil {
		return
	}
	if wrapped {
		raw, err := json.Marshal(map[string]json.RawMessage{"body": data})
		if err == nil {
			a.Args = raw
		}
		return
	}
	a.Args = data
}

func archOriginsMutateShow(rec *evals.Record, ref string, change func(show map[string]any)) bool {
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		return false
	}
	entry := root[archProject]
	if entry == nil {
		return false
	}
	shows := map[string]json.RawMessage{}
	if raw := entry["item_shows"]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &shows)
	}
	raw, ok := shows[ref]
	if !ok {
		return false
	}
	var show map[string]any
	if json.Unmarshal(raw, &show) != nil {
		return false
	}
	change(show)
	data, err := json.Marshal(show)
	if err != nil {
		return false
	}
	shows[ref] = data
	encoded, err := json.Marshal(shows)
	if err != nil {
		return false
	}
	entry["item_shows"] = encoded
	root[archProject] = entry
	rec.Ledger, err = json.Marshal(root)
	return err == nil
}

func archOriginsMutateIssueBody(rec *evals.Record, number int, change func(string) string) bool {
	issues := rec.Issues[archProject]
	for i := range issues {
		if issues[i].Number != number {
			continue
		}
		issues[i].Body = change(issues[i].Body)
		rec.Issues[archProject] = issues
		return true
	}
	return false
}

func archOriginsRemoveActions(rec *evals.Record, pred func(evals.Action) bool) bool {
	kept := make([]evals.Action, 0, len(rec.Actions))
	removed := false
	for _, a := range rec.Actions {
		if pred(a) {
			removed = true
			continue
		}
		kept = append(kept, a)
	}
	if removed {
		rec.Actions = kept
	}
	return removed
}

func archOriginsRemoveLastAction(rec *evals.Record, pred func(evals.Action) bool) bool {
	index := -1
	for i, a := range rec.Actions {
		if pred(a) {
			index = i
		}
	}
	if index < 0 {
		return false
	}
	rec.Actions = append(rec.Actions[:index], rec.Actions[index+1:]...)
	return true
}
