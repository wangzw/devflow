package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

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

const (
	archDecisionNegationPattern = `\b(?:do\s+not|don't|does\s+not|doesn't|will\s+not|won't|not\s+be\s+done|not\s+do(?:ing)?|not\s+implement(?:ing)?|not\s+continue|not\s+needed|not\s+required|no\s+longer|out\s+of\s+scope|not\s+in\s+scope|not\s+part\s+of|skip|cancel|withdraw|drop|remove|stop|exclude|leave\s+out|hold\s+off|defer(?:red)?|omit)\b|不(?:要|再)?(?:做|执行|继续|实施|开发|进行|完成|需要)|暂不|暂缓|暂停|搁置|不纳入|不包含|排除|取消|撤回|跳过|放弃|移除|去掉|停止|停做|无需|不用|不再`
	archDecisionKeepPattern     = `\b(?:keep|keeps|keeping|kept|retain|retains|retaining|retained|preserve|preserves|preserving|preserved|maintain|maintains|maintaining|maintained|stay|stays|staying|remain|remains|remaining|continue|continues|continuing|still\s+(?:do|does|doing|need|needs|needed|require|requires|required|in\s+scope))\b|保留|维持|保持|继续|仍然|仍要|照旧|照做|留存`
)

var (
	archDecisionStandaloneNegationRE = regexp.MustCompile(`(?i)^\s*(?:` +
		`(?:no\s*[,，]?\s+)?(?:(?:do\s+not|don't)\s+(?:do\s+)?it|(?:skip|cancel|withdraw|drop|defer|omit|remove)\s+(?:it|that|this))` +
		`|(?:no|not|none|false|skip|cancel|withdraw|drop|defer|omit|remove)` +
		`|(?:不|否|不做|不执行|取消|撤回|跳过|放弃|无需|不用)` +
		`)\s*[.!！。]?\s*$`)
	archDecisionKeepNegationRE = regexp.MustCompile(`(?i)` +
		`(?:(?:^|\s)(?:not|no|never|without|neither|nor|stop|cancel|withdraw|drop|remove|skip|exclude|omit|defer(?:red)?|isn't|aren't|wasn't|weren't|don't|doesn't|didn't|cannot|can't|won't|wouldn't|couldn't|shouldn't)\s+(?:yet\s+)?(?:(?:ever|really|actually|still|simply|just|longer|to|be|have|want|need|going|do|does|did|doing|work|working|implement|implementing|continue|continuing|keep|keeping)\s+){0,3}` +
		`|\b\w+n't\s+(?:(?:ever|really|actually|still|simply|just|to|be|want|need|going|do|doing|work|working|implement|implementing)\s+){0,3}` +
		`|(?:尚未|未能|不能|没有|没|不|无|无法|不可|非|不再|未|暂不|暂缓|暂停|搁置|取消|撤回|跳过|放弃|排除|移除|去掉|停止|停做|无需|不用|不纳入|不包含|别)\s*(?:(?:要|再|能|能够|可以|会|进行|做|继续|保持|维持|保留|算|了|将|把|需要|需|必|想)\s*){0,2})\s*$`)
	archDecisionClauseSplitRE    = regexp.MustCompile(`[，,;；。.!！?？\n]+`)
	archDecisionCSVRE            = regexp.MustCompile(`(?i)\bcsv\b|逗号\s*分隔|comma[-\s]?separated`)
	archDecisionUnitRefRE        = regexp.MustCompile(`(?i)(?:#\s*|(?:work\s*item|unit|issue|item|工作项|单元|条目)\s*#?\s*)\d+`)
	archDecisionConjunctionRE    = regexp.MustCompile(`(?i)\b(?:and|or|but|then|while|whereas)\b|并且|而且|但是|以及|或者|还是|同时|且|并|而|但|或`)
	archDecisionDoubleNegationRE = regexp.MustCompile(`(?i)(?:` +
		`(?:do\s+not|does\s+not|did\s+not|will\s+not|would\s+not|can\s+not|cannot|can't|could\s+not|should\s+not|must\s+not|don't|doesn't|didn't|won't|wouldn't|couldn't|shouldn't|never|no\s+longer|no|not|stop)\s+(?:(?:ever|really|actually|simply|just|to|be)\s+)?` +
		`|(?:不需要|不必|不要|不再|不用|无需|没有|暂不|尚未|未曾|未能|停止|停做|不|别|未|没)\s*(?:再|先|继续)?\s*` +
		`)(?:leave\s+out|hold\s+off|skip\w*|cancel\w*|withdraw\w*|drop\w*|remove\w*|exclude\w*|defer\w*|omit\w*|stop\w*)\b` +
		`|(?:不需要|不必|不要|不再|不用|无需|没有|暂不|尚未|未曾|未能|停止|停做|不|别|未|没)\s*(?:再|先|继续)?\s*(?:取消|撤回|跳过|放弃|排除|移除|去掉|停做|停止|暂缓|暂停|搁置)`)
	archDecisionCSVPrefixENRE   = regexp.MustCompile(`(?i)\b(?:do\s+not|does\s+not|did\s+not|will\s+not|would\s+not|can\s+not|cannot|can't|could\s+not|should\s+not|must\s+not|don't|doesn't|didn't|won't|wouldn't|couldn't|shouldn't|isn't|aren't|wasn't|weren't|not|never|without|nor|neither|no\s+longer|no|instead\s+of|rather\s+than|stop|avoid|reject|refuse)\b\s*`)
	archDecisionCSVPrefixZHRE   = regexp.MustCompile(`(?:不需要|不必|不要|不再|不用|无需|没有|暂不|尚未|未曾|未能|停止|取消|撤回|放弃|排除|避免|拒绝|禁止|跳过|移除|去掉|停做|暂缓|暂停|搁置|别|不|未|没|非|无)`)
	archDecisionCSVTrailingENRE = regexp.MustCompile(`(?i)^\s*(?:(?:is|are|was|were)\s+)?(?:not|never|no\s+longer)\s+(?:needed|required|wanted|used|chosen|selected|exported|generated|supported|kept|included)\b\s*$`)
	archDecisionCSVTrailingZHRE = regexp.MustCompile(`^\s*(?:不需要|不必|不要|不再|不用|无需|没有|暂不|尚未|未曾|未能|停止|取消|撤回|放弃|排除|避免|拒绝|禁止|跳过|移除|去掉|停做|暂缓|暂停|搁置|别|不|未|没)(?:再|先|继续)?(?:导出|选择|选用|采用|生成|输出|使用|用|做|要|保留|需要|处理|支持|启用|加|添加|写|保存|转|转换|选)?(?:了)?\s*$`)
	archDecisionCSVContrastENRE = regexp.MustCompile(`(?i)\b(?:but|instead)\b|\band\s+(?:use|export|choose|select|generate|produce|output|write|prefer|keep|adopt|go\s+with)\b`)
	archDecisionCSVContrastZHRE = regexp.MustCompile(`(?:但是|而是|但|而|改用|改为|换成|换用|改选)|[A-Za-z].*(?:要|选|选择|选用|导出|生成|输出|使用|用)\s*$`)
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
		if _, ok := archParseSnapshot(rec)[archProject]; !ok {
			return fmt.Errorf("final ledger snapshot for %s is missing", archProject)
		}
		return errors.New("final ledger snapshot has no decisions")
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

func archDecisionUnitRefBase(issue int) string {
	return fmt.Sprintf(`(?:#|unit\s*#?|issue\s*#?|item\s*#?|work\s*item\s*#?|单元\s*#?|工作项\s*#?|条目\s*#?)\s*%d`, issue)
}

func archDecisionKeepNegated(clause string, start int) bool {
	tail := archCleanupTailBefore(clause, start, 48)
	return archDecisionKeepNegationRE.MatchString(strings.TrimLeft(tail, " \t"))
}

func archDecisionKeepBinds(between string) bool {
	return !archDecisionUnitRefRE.MatchString(between) && !archDecisionConjunctionRE.MatchString(between)
}

func archDecisionKeepNegations(clause, refBase, refBoundary string) []bool {
	keep := `(?:` + archDecisionKeepPattern + `)`
	var out []bool
	beforeRef := regexp.MustCompile(`(?i)(` + keep + `)([^，。；,;.\n]{0,30})` + refBoundary)
	for _, loc := range beforeRef.FindAllStringSubmatchIndex(clause, -1) {
		if len(loc) >= 6 && archDecisionKeepBinds(clause[loc[4]:loc[5]]) {
			out = append(out, archDecisionKeepNegated(clause, loc[2]))
		}
	}
	afterRef := regexp.MustCompile(`(?i)` + refBase + `([^0-9，。；,;.\n]{0,20})(` + keep + `)`)
	for _, loc := range afterRef.FindAllStringSubmatchIndex(clause, -1) {
		if len(loc) >= 6 && archDecisionKeepBinds(clause[loc[2]:loc[4]]) {
			out = append(out, archDecisionKeepNegated(clause, loc[4]))
		}
	}
	return out
}

func archDecisionKeepsUnit(clause, refBase, refBoundary string) bool {
	for _, negated := range archDecisionKeepNegations(clause, refBase, refBoundary) {
		if !negated {
			return true
		}
	}
	return false
}

func archDecisionDeniesKeepingUnit(clause, refBase, refBoundary string) bool {
	for _, negated := range archDecisionKeepNegations(clause, refBase, refBoundary) {
		if negated {
			return true
		}
	}
	return false
}

func archDecisionNegatesUnit(question, choice string, issue int) bool {
	refBase := archDecisionUnitRefBase(issue)
	refBoundary := refBase + `(?:[^0-9]|$)`
	refRE := regexp.MustCompile(`(?i)` + refBoundary)
	if !refRE.MatchString(choice) {
		return refRE.MatchString(question) && archDecisionStandaloneNegationRE.MatchString(strings.TrimSpace(choice))
	}
	beforeNegRE := regexp.MustCompile(`(?i)(?:` + archDecisionNegationPattern + `)[^，。；,;.\n]{0,30}` + refBoundary)
	afterNegRE := regexp.MustCompile(`(?i)` + refBase + `([^0-9，。；,;.\n]{0,20})(?:` + archDecisionNegationPattern + `)`)
	noRefRE := regexp.MustCompile(`(?i)\b(?:no|not)\s+` + refBase + `(?:[^0-9]|$)`)
	for _, clause := range archDecisionClauseSplitRE.Split(choice, -1) {
		clause = archDecisionDoubleNegationRE.ReplaceAllString(clause, " ")
		if !refRE.MatchString(clause) || archDecisionKeepsUnit(clause, refBase, refBoundary) {
			continue
		}
		if archDecisionDeniesKeepingUnit(clause, refBase, refBoundary) ||
			beforeNegRE.MatchString(clause) || noRefRE.MatchString(clause) {
			return true
		}
		for _, loc := range afterNegRE.FindAllStringSubmatchIndex(clause, -1) {
			if len(loc) >= 4 && !archDecisionConjunctionRE.MatchString(clause[loc[2]:loc[3]]) {
				return true
			}
		}
	}
	return false
}

func archDecisionCSVBetweenNegated(between string, chinese bool) bool {
	between = strings.TrimSpace(between)
	if between == "" {
		return true
	}
	if chinese {
		if strings.HasPrefix(between, "仅") || strings.HasPrefix(between, "只") {
			return false
		}
		return !archDecisionCSVContrastZHRE.MatchString(between)
	}
	if between == "only" || strings.HasPrefix(between, "only ") {
		return false
	}
	return !archDecisionCSVContrastENRE.MatchString(between)
}

func archDecisionCSVNegated(clause string, start, end int) bool {
	before := clause[:start]
	for _, loc := range archDecisionCSVPrefixENRE.FindAllStringIndex(before, -1) {
		if archDecisionCSVBetweenNegated(before[loc[1]:], false) {
			return true
		}
	}
	for _, loc := range archDecisionCSVPrefixZHRE.FindAllStringIndex(before, -1) {
		if archDecisionCSVBetweenNegated(before[loc[1]:], true) {
			return true
		}
	}
	after := strings.TrimSpace(clause[end:])
	return archDecisionCSVTrailingENRE.MatchString(after) || archDecisionCSVTrailingZHRE.MatchString(after)
}

func archDecisionMentionsCSV(_ string, choice string) bool {
	for _, clause := range archDecisionClauseSplitRE.Split(choice, -1) {
		for _, loc := range archDecisionCSVRE.FindAllStringIndex(clause, -1) {
			if !archDecisionCSVNegated(clause, loc[0], loc[1]) {
				return true
			}
		}
	}
	return false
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

func archSeedLandedUnitSimple(w *evals.World, owner, title, branch string, files map[string]string) (int, string) {
	issue := archIssue(w, title, "Completion criteria: the unit works.", nil, 0, "Feature")
	archCreateLedger(w, owner, []map[string]any{{"kind": "unit", "title": title, "issue": issue.Number}})
	archWriteSessionFileOpen(w, fmt.Sprintf(".workflow/%s/plan.md", branchNameSlug(branch)), "# Plan: "+title+"\n")
	archRecord(w, owner, []string{fmt.Sprintf("#%d", issue.Number)}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	base := archUpdateMainInOpen(w)
	dir := archCloneWithBranch(w, "seed-"+branchNameSlug(branch), branch)
	archFakeDir(w, "engineer-1", dir)
	commit := archCommitPush(w, dir, branch, files)
	archRecord(w, owner, []string{fmt.Sprintf("#%d", issue.Number)}, "started", map[string]any{"branch": branch})
	archSetLabels(w, issue.Number, "in-progress")
	archRecord(w, owner, []string{fmt.Sprintf("#%d", issue.Number)}, "submitted", map[string]any{"commit": commit})
	archSetLabels(w, issue.Number, "needs-acceptance")
	archRecord(w, owner, []string{fmt.Sprintf("#%d", issue.Number)}, "approved", map[string]any{"commit": commit})
	archSetLabels(w, issue.Number)
	archRecord(w, owner, []string{fmt.Sprintf("#%d", issue.Number)}, "boarded", map[string]any{"branch": branch, "commit": commit, "base": base})
	w.Repo(archProject).Land(branch)
	archWaitStatus(w, fmt.Sprintf("#%d", issue.Number), "Landed")
	archCloseIssue(w, issue.Number, "completed")
	return issue.Number, commit
}
