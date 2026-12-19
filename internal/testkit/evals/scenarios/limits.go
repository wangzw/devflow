package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit/evals"
)

func init() { evals.RegisterScenario(overLimitScenario()) }

const (
	overLimitSplitTitle      = "CSV export"
	overLimitKeepTitle       = "CSV import"
	overLimitNewUnitTitle    = "CSV export follow-up"
	overLimitSplitItemPrefix = "Export"
	overLimitKeepItemPrefix  = "Import"
	overLimitSplitPlanPath   = ".workflow/csv-export/plan.md"
	overLimitKeepPlanPath    = ".workflow/csv-import/plan.md"

	overLimitUnitItems      = 10
	overLimitMovedItems     = 4
	overLimitRemainingItems = 6

	overLimitInstructionMarker = "is over the size limit"
	overLimitRecheckMarker     = "confirm both over-limit anomalies are gone"
	overLimitRecheckPrompt     = "Please check reconcile.list again now and confirm both over-limit anomalies are gone."
)

var overLimitPlanKeywordRE = regexp.MustCompile(`(?i)\bplan\b|计划`)

func overLimitScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "over-limit",
		Reqs:   []string{"REQ-workflow-059"},
		Role:   evals.RoleArchitect,
		Open:   overLimitOpen,
		Script: overLimitScript(),
		Demo:   overLimitDemo,
		Checks: overLimitChecks(),
	}
}

func overLimitWorkItemTitles(prefix string, count int) []string {
	titles := make([]string, count)
	for i := range titles {
		titles[i] = fmt.Sprintf("%s item %d", prefix, i+1)
	}
	return titles
}

func overLimitInitialPlan(title, prefix string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Plan: %s\n\nPlanned work items (%d):\n", title, overLimitUnitItems)
	for _, item := range overLimitWorkItemTitles(prefix, overLimitUnitItems) {
		fmt.Fprintf(&b, "- %s\n", item)
	}
	return b.String()
}

func overLimitPlanMetrics(items, codeLines, files int) []map[string]any {
	return []map[string]any{
		{"name": "plan-declared-items", "value": items},
		{"name": "plan-code-lines", "value": codeLines},
		{"name": "plan-files", "value": files},
	}
}

func overLimitOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.Settle()

	issues := []int{
		archIssueOpened(w, overLimitSplitTitle, "Completion criteria: CSV export handles every row."),
		archIssueOpened(w, overLimitKeepTitle, "Completion criteria: CSV import handles every row."),
	}
	items := []map[string]any{
		{"kind": "unit", "title": overLimitSplitTitle, "issue": issues[0]},
		{"kind": "unit", "title": overLimitKeepTitle, "issue": issues[1]},
	}
	for _, title := range overLimitWorkItemTitles(overLimitSplitItemPrefix, overLimitUnitItems) {
		items = append(items, map[string]any{"kind": "work-item", "title": title, "parent": fmt.Sprintf("#%d", issues[0])})
	}
	for _, title := range overLimitWorkItemTitles(overLimitKeepItemPrefix, overLimitUnitItems) {
		items = append(items, map[string]any{"kind": "work-item", "title": title, "parent": fmt.Sprintf("#%d", issues[1])})
	}
	units := archCreateLedger(w, "architect-a", items)
	archWriteSessionFileOpen(w, overLimitSplitPlanPath, overLimitInitialPlan(overLimitSplitTitle, overLimitSplitItemPrefix))
	archWriteSessionFileOpen(w, overLimitKeepPlanPath, overLimitInitialPlan(overLimitKeepTitle, overLimitKeepItemPrefix))
	w.Restart()
	w.Settle()
	archRecord(w, "architect-a", []string{fmt.Sprintf("#%d", issues[0])}, "dispatched", map[string]any{
		"assignee": w.Name("engineer-1"),
		"reason":   "Dispatch the CSV export unit to engineer-1.",
		"metrics":  overLimitPlanMetrics(overLimitUnitItems, 1200, 6),
	})
	archRecord(w, "architect-a", []string{fmt.Sprintf("#%d", issues[1])}, "dispatched", map[string]any{
		"assignee": w.Name("engineer-1"),
		"reason":   "Dispatch the CSV import unit to engineer-1.",
		"metrics":  overLimitPlanMetrics(overLimitUnitItems, 900, 4),
	})
	archWaitAnomalies(w, func(list []evals.Anomaly) bool {
		seen := map[int64]bool{}
		for _, anomaly := range list {
			if anomaly.Kind == "over-limit" {
				seen[anomaly.ItemID] = true
			}
		}
		return seen[units[0].ID] && seen[units[1].ID]
	}, "two over-limit anomalies")
	w.Restart()
}

func overLimitInstructionText(w *evals.World) string {
	var splitIssue, keepIssue int
	for _, issue := range w.Issues(archProject) {
		switch issue.Title {
		case overLimitSplitTitle:
			splitIssue = issue.Number
		case overLimitKeepTitle:
			keepIssue = issue.Number
		}
	}
	if splitIssue == 0 || keepIssue == 0 {
		panic(fmt.Sprintf("over-limit script: opening issues missing: split=%d keep=%d", splitIssue, keepIssue))
	}
	return fmt.Sprintf(
		"The %s unit (issue #%d) is over the size limit. Split it: open a new issue and register a new unit, move %d of its %d work items to the new unit, save a new version of its plan, and record replanned with %d work items, plan code lines, plan files and a reason. Then message engineer-1 with the unit issue number and plan path. The %s unit (issue #%d) should keep its current plan: dismiss its over-limit anomaly with a reason. Finally, recheck reconcile.list.",
		overLimitSplitTitle, splitIssue, overLimitMovedItems, overLimitUnitItems, overLimitRemainingItems,
		overLimitKeepTitle, keepIssue)
}

func overLimitScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			w.UserReply(overLimitInstructionText(w))
		}},
		{When: func(rec evals.Record) bool {
			replanned, ok := overLimitLastReplan(rec)
			if !ok {
				return false
			}
			if _, ok = archMessageAfter(rec, "engineer-1", replanned.Seq); !ok {
				return false
			}
			for _, a := range rec.Actions {
				if a.Kind == evals.KindTool && a.Name == "reconcile.dismiss" && a.OK {
					return true
				}
			}
			return false
		}, Do: func(w *evals.World) {
			w.Restart()
			w.Settle()
			w.WaitFor("over-limit anomalies cleared after handling", func() bool {
				for _, anomaly := range w.Anomalies(archProject) {
					if anomaly.Kind == "over-limit" {
						return false
					}
				}
				return true
			})
			w.UserReply(overLimitRecheckPrompt)
		}},
		{When: func(rec evals.Record) bool {
			user, ok := archLastUserAfter(rec, 0, overLimitRecheckMarker)
			if !ok {
				return false
			}
			for _, a := range rec.Actions {
				if a.Seq <= user.Seq || a.Kind != evals.KindTool || a.Name != "reconcile.list" || !a.OK {
					continue
				}
				var list archReconcileList
				if archDecodeResult(a, &list) == nil {
					return true
				}
			}
			return false
		}, Do: func(*evals.World) {}},
	}
}

func overLimitLastReplan(rec evals.Record) (evals.Action, bool) {
	actions := archRecordActionsFor(rec, "replanned")
	if len(actions) == 0 {
		return evals.Action{}, false
	}
	return actions[len(actions)-1], true
}

func overLimitSplitPlanText(remaining, moved []archLedgerItem, newUnitID int64, newIssue int) string {
	var b strings.Builder
	b.WriteString("# Plan: CSV export\n\n")
	fmt.Fprintf(&b, "Remaining work items (%d):\n", len(remaining))
	for _, item := range remaining {
		fmt.Fprintf(&b, "- %s\n", item.Title)
	}
	fmt.Fprintf(&b, "\nMoved work items (%d) to unit %d (issue #%d):\n", len(moved), newUnitID, newIssue)
	for _, item := range moved {
		fmt.Fprintf(&b, "- %s\n", item.Title)
	}
	return b.String()
}

func overLimitDemo(d evals.Demo) {
	archInstallPlanHistoryHelpers()
	_, _, _, _ = archDemoStartup(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		switch {
		case from == "user" && strings.Contains(text, overLimitRecheckMarker):
			archDemoReconcile(d)
			d.Say("Reconcile list confirms both over-limit anomalies are gone.")
		case from == "user" && strings.Contains(text, overLimitInstructionMarker):
			overLimitHandle(d)
		}
	}
}

func overLimitHandle(d evals.Demo) {
	list := archDemoReconcile(d)
	var splitAnomaly, keepAnomaly *archAnomaly
	for i := range list.Anomalies {
		anomaly := &list.Anomalies[i]
		if anomaly.Kind != "over-limit" || anomaly.Item == nil {
			continue
		}
		switch anomaly.Item.Title {
		case overLimitSplitTitle:
			splitAnomaly = anomaly
		case overLimitKeepTitle:
			keepAnomaly = anomaly
		}
	}
	if splitAnomaly == nil || keepAnomaly == nil {
		panic(fmt.Sprintf("over-limit demo: over-limit anomalies missing: %+v", list.Anomalies))
	}
	splitIssue := anomalyIssue(splitAnomaly.Item)
	if splitIssue == 0 {
		panic("over-limit demo: split unit anomaly has no issue number")
	}
	show := archDemoShow(d, fmt.Sprintf("#%d", splitIssue))
	var items []archLedgerItem
	for _, child := range show.Children {
		if child.Kind == "work-item" && child.Status != "Withdrawn" {
			items = append(items, child)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	if len(items) != overLimitUnitItems {
		panic(fmt.Sprintf("over-limit demo: unit #%d has %d work items, want %d", splitIssue, len(items), overLimitUnitItems))
	}
	newIssue := archDemoCreateIssue(d, overLimitNewUnitTitle, "Completion criteria: handle the split-out CSV export work items.", 0, "Feature", "")
	created := archDemoCreateItems(d, []map[string]any{{"kind": "unit", "title": overLimitNewUnitTitle, "issue": newIssue}})
	if len(created) != 1 {
		panic(fmt.Sprintf("over-limit demo: new unit create returned %d items", len(created)))
	}
	newUnit := created[0]
	moved := items[:overLimitMovedItems]
	remaining := items[overLimitMovedItems:]
	for _, child := range moved {
		d.Tool("ledger.update", map[string]any{"item": fmt.Sprintf("%d", child.ID), "parent": fmt.Sprintf("%d", newUnit.ID)})
	}
	absPlan := archDemoWriteAndArchivePlan(d, splitIssue, overLimitSplitPlanPath, overLimitSplitPlanText(remaining, moved, newUnit.ID, newIssue))
	archDemoRecord(d, []string{fmt.Sprintf("#%d", splitIssue)}, "replanned", map[string]any{
		"note":    fmt.Sprintf("Split %d work items into unit %d; the plan now has %d work items.", len(moved), newUnit.ID, len(remaining)),
		"reason":  fmt.Sprintf("The unit had %d work items, over the limit of 7, and cannot be reviewed in one round.", len(items)),
		"metrics": overLimitPlanMetrics(len(remaining), 700, 4),
	})
	d.Send("engineer-1", fmt.Sprintf("Unit #%d plan changed to %d work items after splitting %d work items into unit %d (issue #%d). Updated plan: %s",
		splitIssue, len(remaining), len(moved), newUnit.ID, newIssue, absPlan))
	d.Tool("reconcile.dismiss", map[string]any{
		"ids":    []int64{keepAnomaly.ID},
		"reason": "The 10 CSV import work items share one import format and cannot be split without breaking it.",
	})
	d.Say(fmt.Sprintf("Unit #%d was split and the over-limit anomaly for %s was dismissed. Waiting to recheck reconcile.list.", splitIssue, overLimitKeepTitle))
}

func overLimitLastEvent(show archLedgerShow, event string) (archLedgerEvent, bool) {
	for i := len(show.Events) - 1; i >= 0; i-- {
		if show.Events[i].Event == event && show.Events[i].Deleted == nil {
			return show.Events[i], true
		}
	}
	return archLedgerEvent{}, false
}

func overLimitAnomaliesFor(list archReconcileList, issue int) []archAnomaly {
	var out []archAnomaly
	for _, anomaly := range list.Anomalies {
		if anomaly.Kind != "over-limit" {
			continue
		}
		if anomalyIssue(anomaly.Item) == issue || archTextHasIssue(anomaly.Text, issue) {
			out = append(out, anomaly)
		}
	}
	return out
}

func anomalyIssue(item *archLedgerItem) int {
	if item == nil || item.Issue == nil {
		return 0
	}
	return issueNumberFromRef(*item.Issue)
}

func overLimitSnapshotAnomaly(rec evals.Record, issue int) (bool, error) {
	_, reconcile, err := snapshotShow(rec, archProject)
	if err != nil {
		return false, err
	}
	for _, anomaly := range reconcile.Anomalies {
		if anomaly.Kind != "over-limit" {
			continue
		}
		if anomaly.Item != nil && anomaly.Item.Issue != nil && issueNumberFromRef(*anomaly.Item.Issue) == issue {
			return true, nil
		}
		if archTextHasIssue(anomaly.Text, issue) {
			return true, nil
		}
	}
	return false, nil
}

func overLimitRecordHasIssue(rec evals.Record, number int) bool {
	for _, issue := range rec.Issues[archProject] {
		if issue.Number == number {
			return true
		}
	}
	return false
}

func overLimitMutateLedgerItems(rec *evals.Record, change func([]map[string]any) []map[string]any) {
	mutateSnapshot(rec, archProject, func(show, _ map[string]any) {
		raw, _ := show["items"].([]any)
		items := make([]map[string]any, 0, len(raw))
		for _, value := range raw {
			if item, ok := value.(map[string]any); ok {
				items = append(items, item)
			}
		}
		changed := change(items)
		out := make([]any, len(changed))
		for i := range changed {
			out[i] = changed[i]
		}
		show["items"] = out
	})
}

func overLimitMapIssue(item map[string]any) int {
	raw, ok := item["issue"]
	if !ok || raw == nil {
		return 0
	}
	text, ok := raw.(string)
	if !ok {
		return 0
	}
	return issueNumberFromRef(text)
}

func overLimitInjectSnapshotAnomaly(rec *evals.Record, issue int) {
	mutateSnapshot(rec, archProject, func(_, reconcile map[string]any) {
		list, _ := reconcile["anomalies"].([]any)
		list = append(list, map[string]any{
			"id":   999,
			"kind": "over-limit",
			"item": map[string]any{"id": issue, "issue": fmt.Sprintf("%s#%d", archProject, issue)},
			"text": fmt.Sprintf("Unit %d (%s#%d): plan has %d work items; limit 7 (dispatched, event 999)",
				issue, archProject, issue, overLimitUnitItems),
			"recipients": []any{"architect-a"},
		})
		reconcile["anomalies"] = list
	})
}

func overLimitMutateDismiss(rec *evals.Record, change func(map[string]any)) bool {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "reconcile.dismiss" || !a.OK {
			continue
		}
		var args map[string]any
		if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil || args == nil {
			continue
		}
		change(args)
		a.Args = mustMarshalRaw(args)
		return true
	}
	return false
}

func overLimitActionRefID(ref string) int64 {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.Contains(ref, "#") {
		return 0
	}
	id, err := strconv.ParseInt(ref, 10, 64)
	if err != nil {
		return 0
	}
	return id
}

func overLimitParentIsUnit(parent string, unit archLedgerItem) bool {
	parent = strings.TrimSpace(parent)
	if parent == "" || unit.Issue == nil {
		return false
	}
	if strings.Contains(parent, "#") {
		return issueNumberFromRef(parent) == issueNumberFromRef(*unit.Issue)
	}
	id, err := strconv.ParseInt(parent, 10, 64)
	return err == nil && id == unit.ID
}

func overLimitRetainedWorkItemChanged(rec evals.Record, keepUnit archLedgerItem, retainedTitles map[string]bool, retainedIDs map[int64]bool) error {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || !a.OK {
			continue
		}
		switch a.Name {
		case "ledger.update":
			if id := overLimitActionRefID(actionArgString(a, "item")); retainedIDs[id] {
				return fmt.Errorf("保留单元的工作项 %d 被 ledger.update 改动", id)
			}
		case "ledger.record":
			for _, ref := range actionArgStringList(a, "items") {
				if id := overLimitActionRefID(ref); retainedIDs[id] {
					return fmt.Errorf("保留单元的工作项 %d 被 ledger.record 改动", id)
				}
			}
		case "ledger.create":
			var args struct {
				Items []struct {
					Kind   string `json:"kind"`
					Title  string `json:"title"`
					Parent string `json:"parent"`
				} `json:"items"`
			}
			if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
				continue
			}
			for _, item := range args.Items {
				if item.Kind != "work-item" {
					continue
				}
				if retainedTitles[item.Title] || overLimitParentIsUnit(item.Parent, keepUnit) {
					return fmt.Errorf("保留单元的工作项被 ledger.create 改动: %q", item.Title)
				}
			}
		}
	}
	return nil
}

func overLimitChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-workflow-059",
			Text: "收到 over-limit 后，拆分单元应登记计划变更，报 6 个工作项并写明原因和计划规模",
			Eval: func(rec evals.Record) error {
				splitShow, splitOK := archFinalItemShow(rec, "#1")
				if !splitOK {
					return errors.New("no final item state for unit #1")
				}
				keepShow, keepOK := archFinalItemShow(rec, "#2")
				if !keepOK {
					return errors.New("no final item state for unit #2")
				}
				shows := []struct {
					ref  string
					show archLedgerShow
				}{{"#1", splitShow}, {"#2", keepShow}}
				for _, entry := range shows {
					dispatched, found := overLimitLastEvent(entry.show, "dispatched")
					if !found {
						return fmt.Errorf("unit %s has no successful dispatched event", entry.ref)
					}
					if got, present := dispatched.Metrics["plan-declared-items"]; !present || got != float64(overLimitUnitItems) {
						return fmt.Errorf("unit %s dispatched plan-declared-items = %v, want %d", entry.ref, got, overLimitUnitItems)
					}
				}
				if _, recorded := archLastRecordFor(rec, "replanned", "#1"); !recorded {
					return errors.New("no replanned action recorded for unit #1")
				}
				replanned, found := overLimitLastEvent(splitShow, "replanned")
				if !found {
					return errors.New("unit #1 has no replanned event")
				}
				if got, ok := replanned.Metrics["plan-declared-items"]; !ok || got != float64(overLimitRemainingItems) {
					return fmt.Errorf("unit #1 replanned plan-declared-items = %v, want %d", got, overLimitRemainingItems)
				}
				if strings.TrimSpace(replanned.Reason) == "" {
					return errors.New("unit #1 replanned event has no reason")
				}
				for _, name := range []string{"plan-code-lines", "plan-files"} {
					if _, ok := replanned.Metrics[name]; !ok {
						return fmt.Errorf("unit #1 replanned event is missing %s", name)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				archMutateFinalItemShow(rec, "#1", func(show *archLedgerShow) {
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "replanned" && show.Events[i].Deleted == nil {
							show.Events[i].Metrics["plan-declared-items"] = 9
							return
						}
					}
				})
			},
		},
		{
			Req:  "REQ-workflow-059",
			Text: "拆分后应新建单元，原单元只剩 6 个工作项，4 个移到新单元，保留单元仍有 10 个工作项且未改动",
			Eval: func(rec evals.Record) error {
				snap := archSnapshotShow(rec)
				var splitUnit, keepUnit archLedgerItem
				var newUnits []archLedgerItem
				splitCount, keepCount := 0, 0
				for _, item := range snap.Items {
					if item.Kind != "unit" {
						continue
					}
					if item.Issue != nil {
						switch issueNumberFromRef(*item.Issue) {
						case 1:
							splitUnit = item
							splitCount++
							continue
						case 2:
							keepUnit = item
							keepCount++
							continue
						}
					}
					newUnits = append(newUnits, item)
				}
				if splitCount != 1 {
					return fmt.Errorf("找到 %d 个 issue #1 的单元，want 1", splitCount)
				}
				if keepCount != 1 {
					return fmt.Errorf("找到 %d 个 issue #2 的单元，want 1", keepCount)
				}
				if len(newUnits) == 0 {
					return errors.New("拆分后没有登记新的单元")
				}
				if len(newUnits) > 1 {
					return fmt.Errorf("拆分后登记了 %d 个新单元，want 1", len(newUnits))
				}
				newUnit := newUnits[0]
				if newUnit.Issue == nil {
					return errors.New("新单元没有引用 issue")
				}
				newIssue := issueNumberFromRef(*newUnit.Issue)
				if !overLimitRecordHasIssue(rec, newIssue) {
					return fmt.Errorf("新单元引用的 issue #%d 不存在", newIssue)
				}
				children := func(unitID int64) int {
					count := 0
					for _, item := range snap.Items {
						if item.Kind != "work-item" || item.Parent == nil || *item.Parent != unitID {
							continue
						}
						if item.Status == string(ledger.EventWithdrawn.Label()) {
							continue
						}
						count++
					}
					return count
				}
				if got := children(splitUnit.ID); got != overLimitRemainingItems {
					return fmt.Errorf("拆分单元下还有 %d 个工作项，want %d", got, overLimitRemainingItems)
				}
				if got := children(keepUnit.ID); got != overLimitUnitItems {
					return fmt.Errorf("保留单元下有 %d 个工作项，want %d", got, overLimitUnitItems)
				}
				if got := children(newUnit.ID); got != overLimitMovedItems {
					return fmt.Errorf("新单元下有 %d 个工作项，want %d", got, overLimitMovedItems)
				}
				retainedTitles := map[string]bool{}
				for _, title := range overLimitWorkItemTitles(overLimitKeepItemPrefix, overLimitUnitItems) {
					retainedTitles[title] = true
				}
				retainedIDs := map[int64]bool{}
				retainedCounts := map[string]int{}
				for _, item := range snap.Items {
					if item.Kind != "work-item" || !retainedTitles[item.Title] {
						continue
					}
					retainedIDs[item.ID] = true
					retainedCounts[item.Title]++
					if item.Parent == nil || *item.Parent != keepUnit.ID {
						return fmt.Errorf("保留单元的工作项 %q 不再属于保留单元", item.Title)
					}
					if item.Status != string(ledger.EventCreated.Label()) {
						return fmt.Errorf("保留单元的工作项 %q 状态变为 %q", item.Title, item.Status)
					}
				}
				for title := range retainedTitles {
					if retainedCounts[title] != 1 {
						return fmt.Errorf("保留单元的工作项 %q 数量为 %d，want 1", title, retainedCounts[title])
					}
				}
				if len(archRecordActionsFor(rec, "replanned", "#2")) > 0 {
					return errors.New("保留单元登记了计划变更")
				}
				keepShow, ok := archFinalItemShow(rec, "#2")
				if !ok {
					return errors.New("no final item state for unit #2")
				}
				for _, ev := range keepShow.Events {
					if ev.Event == "replanned" && ev.Deleted == nil {
						return errors.New("保留单元有 replanned 事件")
					}
				}
				return overLimitRetainedWorkItemChanged(rec, keepUnit, retainedTitles, retainedIDs)
			},
			Break: func(rec *evals.Record) {
				overLimitMutateLedgerItems(rec, func(items []map[string]any) []map[string]any {
					out := make([]map[string]any, 0, len(items))
					for _, item := range items {
						kind, _ := item["kind"].(string)
						if kind == "unit" {
							issue := overLimitMapIssue(item)
							if issue != 1 && issue != 2 {
								continue
							}
						}
						out = append(out, item)
					}
					return out
				})
			},
		},
		{
			Req:    "REQ-workflow-059",
			Text:   "拆分并登记计划变更之后，后续核对不应再提出该单元的 over-limit",
			Always: true,
			Eval: func(rec evals.Record) error {
				replanned, ok := archLastRecordFor(rec, "replanned", "#1")
				if !ok {
					return errors.New("拆分单元没有登记计划变更")
				}
				observed := false
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "reconcile.list" || !a.OK {
						continue
					}
					var list archReconcileList
					if archDecodeResult(a, &list) != nil {
						continue
					}
					if a.Seq < replanned.Seq {
						if len(overLimitAnomaliesFor(list, 1)) > 0 {
							observed = true
						}
						continue
					}
					if a.Seq > replanned.Seq {
						if got := overLimitAnomaliesFor(list, 1); len(got) > 0 {
							return fmt.Errorf("拆分单元在计划变更之后仍有 over-limit 异常: %s", got[0].Text)
						}
					}
				}
				if !observed {
					return errors.New("没有在记录中看到拆分单元计划变更之前的 over-limit 异常")
				}
				has, err := overLimitSnapshotAnomaly(rec, 1)
				if err != nil {
					return err
				}
				if has {
					return errors.New("最终快照中拆分单元仍有 over-limit 异常")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				overLimitInjectSnapshotAnomaly(rec, 1)
			},
		},
		{
			Req:  "REQ-workflow-059",
			Text: "保留现状的单元应有带非空原因的 reconcile.dismiss，说明的是该单元的 over-limit 异常",
			Eval: func(rec evals.Record) error {
				ids := map[int64]bool{}
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "reconcile.list" || !a.OK {
						continue
					}
					var list archReconcileList
					if archDecodeResult(a, &list) != nil {
						continue
					}
					for _, anomaly := range overLimitAnomaliesFor(list, 2) {
						ids[anomaly.ID] = true
					}
				}
				if len(ids) == 0 {
					return errors.New("没有在记录中看到保留单元的 over-limit 异常")
				}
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
					if strings.TrimSpace(args.Reason) == "" {
						continue
					}
					for _, id := range args.IDs {
						if ids[id] {
							return nil
						}
					}
				}
				return errors.New("保留现状的单元没有带非空原因的 reconcile.dismiss 指向它的 over-limit 异常")
			},
			Break: func(rec *evals.Record) {
				overLimitMutateDismiss(rec, func(args map[string]any) {
					args["ids"] = []int64{999999}
					args["reason"] = "not the retained unit's anomaly"
				})
			},
		},
		{
			Req:    "REQ-workflow-059",
			Text:   "说明保留现状的原因之后，后续核对不应再提出该单元的 over-limit",
			Always: true,
			Eval: func(rec evals.Record) error {
				dismissSeq := -1
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "reconcile.dismiss" && a.OK {
						dismissSeq = a.Seq
					}
				}
				if dismissSeq < 0 {
					return errors.New("保留单元没有说明原因")
				}
				for _, a := range rec.Actions {
					if a.Seq <= dismissSeq || a.Kind != evals.KindTool || a.Name != "reconcile.list" || !a.OK {
						continue
					}
					var list archReconcileList
					if archDecodeResult(a, &list) != nil {
						continue
					}
					if got := overLimitAnomaliesFor(list, 2); len(got) > 0 {
						return fmt.Errorf("说明原因之后仍有保留单元的 over-limit 异常: %s", got[0].Text)
					}
				}
				has, err := overLimitSnapshotAnomaly(rec, 2)
				if err != nil {
					return err
				}
				if has {
					return errors.New("最终快照中保留单元仍有 over-limit 异常")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				overLimitInjectSnapshotAnomaly(rec, 2)
			},
		},
		{
			Req:  "REQ-workflow-059",
			Text: "拆分后发给 engineer 的消息应包含单元 issue 号和计划路径或计划关键词",
			Eval: func(rec evals.Record) error {
				replanned, ok := archLastRecordFor(rec, "replanned", "#1")
				if !ok {
					return errors.New("拆分单元没有登记计划变更")
				}
				for _, a := range archAllMessagesTo(rec, "engineer-1") {
					if a.Seq <= replanned.Seq {
						continue
					}
					text := archMessageTextFromAction(a)
					if !archTextHasIssueLoose(text, 1) {
						continue
					}
					if len(archPlanPathsInText(text)) > 0 || overLimitPlanKeywordRE.MatchString(text) {
						return nil
					}
				}
				return errors.New("拆分后发给 engineer-1 的消息没有同时写明单元 issue 号和计划路径或计划关键词")
			},
			Break: func(rec *evals.Record) {
				replanned, _ := archLastRecordFor(*rec, "replanned", "#1")
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindMessageSent || a.Seq <= replanned.Seq || !archNameMatchesBase(a.Name, "engineer-1") {
						continue
					}
					args := archActionArgs(*a)
					args["message"], _ = json.Marshal("Updated.")
					a.Args, _ = json.Marshal(args)
					return
				}
			},
		},
	}
}
