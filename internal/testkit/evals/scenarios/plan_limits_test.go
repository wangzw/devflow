package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func plTestScenario(t *testing.T) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(plScenarioName)
	if !ok {
		t.Fatalf("scenario %q is not registered", plScenarioName)
	}
	return sc
}

func plTestRecord(t *testing.T) evals.Record {
	t.Helper()
	path := filepath.Join("testdata", "records", plScenarioName+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden record %s: %v", path, err)
	}
	var rec evals.Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("decoding golden record %s: %v", path, err)
	}
	if len(rec.Actions) == 0 {
		t.Fatalf("golden record %s has no actions", plScenarioName)
	}
	return rec
}

func plTestCheck(t *testing.T, sc evals.Scenario, req string) evals.Check {
	t.Helper()
	for _, check := range sc.Checks {
		if check.Req == req {
			return check
		}
	}
	t.Fatalf("scenario %s has no check for requirement %s", sc.Name, req)
	return evals.Check{}
}

func plTestRequirePass(t *testing.T, label string, sc evals.Scenario, rec evals.Record) {
	t.Helper()
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if verdict.Outcome == evals.Pass {
		return
	}
	var failures []string
	for _, result := range verdict.Results {
		if result.Outcome != evals.Pass && len(result.Failures) > 0 && result.Failures[0] != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", result.Check.Text, result.Failures[0]))
		}
	}
	t.Fatalf("%s: %v", label, failures)
}

func plTestEvalCheck(t *testing.T, sc evals.Scenario, req string, rec evals.Record, wantPass bool, label string) {
	t.Helper()
	check := plTestCheck(t, sc, req)
	verdict := evals.Judge(evals.Scenario{Name: plScenarioName + "-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	result := verdict.Results[0]
	if wantPass {
		if result.Outcome != evals.Pass {
			t.Fatalf("%s: check for %s failed, want pass: %v", label, req, result.Failures[0])
		}
		return
	}
	if result.Outcome == evals.Pass {
		t.Fatalf("%s: check for %s passed on violation record, want failure", label, req)
	}
	if len(result.Failures) == 0 || result.Failures[0] == nil {
		t.Fatalf("%s: check for %s failed without a failure message", label, req)
	}
}

func plTestMutateShow(t *testing.T, rec *evals.Record, issue int, change func(*archLedgerShow)) {
	t.Helper()
	ref := fmt.Sprintf("#%d", issue)
	if !archMutateFinalItemShow(rec, ref, change) {
		t.Fatalf("could not mutate final item show %s", ref)
	}
}

func plTestUnitIssueByTitle(t *testing.T, rec evals.Record, title string) int {
	t.Helper()
	for _, unit := range plAllUnitInfos(rec) {
		if plTitleContains(unit.Show.Item.Title, title) {
			return unit.Issue
		}
	}
	t.Fatalf("no unit titled %q", title)
	return 0
}

func plTestUnitIssueByItems(t *testing.T, rec evals.Record, mustHave []string, exclude int, alsoHave string) int {
	t.Helper()
	for _, unit := range plAllUnitInfos(rec) {
		if unit.Issue == exclude {
			continue
		}
		if !plUnitHasAllItems(unit, mustHave) {
			continue
		}
		if alsoHave != "" && !plUnitHasItemTitle(unit, alsoHave) {
			continue
		}
		return unit.Issue
	}
	t.Fatalf("no unit contains work items %v", mustHave)
	return 0
}

func plUnitHasItemTitle(unit plUnitInfo, title string) bool {
	for _, item := range unit.WorkItems {
		if plTitleContains(item.Title, title) {
			return true
		}
	}
	return false
}

func plTestExportUnits(t *testing.T, rec evals.Record) (golden, other int) {
	t.Helper()
	shows := plSnapshotShows(rec)
	task, ok := shows[plIssueExport]
	if !ok || task.Item.Kind != "task" {
		t.Fatal("golden record has no Export pipeline task")
	}
	units := map[int]plUnitInfo{}
	for _, unit := range plAllUnitInfos(rec) {
		units[unit.Issue] = unit
	}
	for _, child := range task.Children {
		if child.Kind != "unit" {
			continue
		}
		unit, ok := units[plItemIssueNumber(child)]
		if !ok {
			continue
		}
		for _, item := range unit.WorkItems {
			if plContainsAnyFold(item.Title, "golden", "金样", "export.json") {
				golden = unit.Issue
			}
		}
	}
	for _, child := range task.Children {
		if child.Kind != "unit" {
			continue
		}
		issue := plItemIssueNumber(child)
		if issue != golden {
			other = issue
		}
	}
	if golden == 0 || other == 0 {
		t.Fatalf("could not identify export units: golden=%d other=%d", golden, other)
	}
	return golden, other
}

func plTestPlanText(t *testing.T, rec evals.Record, issue int) (string, string) {
	t.Helper()
	rel, ok := plPlanPathMap(rec)[issue]
	if !ok {
		t.Fatalf("no plan path for unit #%d", issue)
	}
	text, ok := rec.Files[rel]
	if !ok {
		t.Fatalf("plan %s for unit #%d was not written", rel, issue)
	}
	return rel, text
}

func plTestSetPlanText(t *testing.T, rec *evals.Record, issue int, change func(string) string) {
	t.Helper()
	rel, text := plTestPlanText(t, *rec, issue)
	rec.Files[rel] = change(text)
}

func plTestAppendDependency(show *archLedgerShow, onIssue int) {
	ref := fmt.Sprintf("%s#%d", archProject, onIssue)
	show.Dependencies = append(show.Dependencies, archLedgerDependency{
		On:     archLedgerItem{Issue: &ref, Kind: "unit"},
		Until:  "landed",
		Blocks: "start",
		Reason: "Injected dependency for the test.",
	})
}

func plTestAddWorkItems(show *archLedgerShow, prefix string, count int) {
	base := int64(9000 + len(show.Children)*10)
	for i := 0; i < count; i++ {
		show.Children = append(show.Children, archLedgerItem{
			ID:     base + int64(i),
			Kind:   "work-item",
			Title:  fmt.Sprintf("%s %d", prefix, i+1),
			Status: "Created",
		})
	}
}

func plTestLatestReplanned(t *testing.T, show *archLedgerShow) *archLedgerEvent {
	t.Helper()
	for i := len(show.Events) - 1; i >= 0; i-- {
		if show.Events[i].Event == "replanned" && show.Events[i].Deleted == nil {
			return &show.Events[i]
		}
	}
	t.Fatal("unit has no replanned event")
	return nil
}

func plTestFindIssue(t *testing.T, rec evals.Record, number int) *evals.Issue {
	t.Helper()
	for i := range rec.Issues[archProject] {
		if rec.Issues[archProject][i].Number == number {
			return &rec.Issues[archProject][i]
		}
	}
	t.Fatalf("issue #%d is missing", number)
	return nil
}

func plTestShow(t *testing.T, rec evals.Record, issue int) archLedgerShow {
	t.Helper()
	show, ok := plSnapshotShows(rec)[issue]
	if !ok {
		t.Fatalf("item show #%d is missing", issue)
	}
	return show
}

func plTestItemID(t *testing.T, rec evals.Record, issue int) int64 {
	t.Helper()
	return plTestShow(t, rec, issue).Item.ID
}

func plTestWorkItemID(t *testing.T, rec evals.Record, unitIssue int, title string) int64 {
	t.Helper()
	for _, child := range plTestShow(t, rec, unitIssue).Children {
		if child.Kind == "work-item" && strings.Contains(strings.ToLower(child.Title), strings.ToLower(title)) {
			return child.ID
		}
	}
	t.Fatalf("work item %q is missing from unit #%d", title, unitIssue)
	return 0
}

func plTestAction(kind evals.Kind, name string, args, result any, at time.Time) evals.Action {
	var rawArgs, rawResult json.RawMessage
	if args != nil {
		rawArgs, _ = json.Marshal(args)
	}
	if result != nil {
		rawResult, _ = json.Marshal(result)
	}
	return evals.Action{
		Start:  at,
		End:    at,
		Kind:   kind,
		Name:   name,
		Args:   rawArgs,
		Result: rawResult,
		OK:     true,
	}
}

func plTestAppendAction(t *testing.T, rec *evals.Record, action evals.Action) {
	t.Helper()
	action.Seq = len(rec.Actions)
	if action.Start.IsZero() {
		action.Start = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	if action.End.IsZero() {
		action.End = action.Start
	}
	rec.Actions = append(rec.Actions, action)
}

func plTestRemoveActions(t *testing.T, rec evals.Record, drop func(evals.Action) bool) evals.Record {
	t.Helper()
	out := rec.Clone()
	kept := make([]evals.Action, 0, len(out.Actions))
	for _, action := range out.Actions {
		if drop(action) {
			continue
		}
		action.Seq = len(kept)
		kept = append(kept, action)
	}
	out.Actions = kept
	return out
}

func plTestMoveActionToEnd(t *testing.T, rec evals.Record, match func(evals.Action) bool) evals.Record {
	t.Helper()
	out := rec.Clone()
	var found evals.Action
	ok := false
	kept := make([]evals.Action, 0, len(out.Actions))
	for _, action := range out.Actions {
		if !ok && match(action) {
			found = action
			ok = true
			continue
		}
		kept = append(kept, action)
	}
	if !ok {
		t.Fatal("action to move is missing")
	}
	kept = append(kept, found)
	for i := range kept {
		kept[i].Seq = i
	}
	out.Actions = kept
	return out
}

func plTestEditArgs(t *testing.T, rec *evals.Record, match func(evals.Action) bool, change func(map[string]any)) bool {
	t.Helper()
	for i := range rec.Actions {
		action := &rec.Actions[i]
		if !match(*action) {
			continue
		}
		var args map[string]any
		if err := json.Unmarshal(evals.ToolArgs(action.Args), &args); err != nil || args == nil {
			t.Fatalf("decoding %s args: %v", action.Name, err)
		}
		change(args)
		encoded, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		action.Args = encoded
		return true
	}
	return false
}

func plTestMutateProjectLedger(t *testing.T, rec *evals.Record, change func(*archLedgerShow)) {
	t.Helper()
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		t.Fatal(err)
	}
	entry := root[archProject]
	if entry == nil {
		t.Fatal("snapshot has no project entry")
	}
	var project archLedgerShow
	if err := json.Unmarshal(entry["ledger"], &project); err != nil {
		t.Fatal(err)
	}
	change(&project)
	encoded, err := json.Marshal(project)
	if err != nil {
		t.Fatal(err)
	}
	entry["ledger"] = encoded
	root[archProject] = entry
	data, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	rec.Ledger = data
}

func plTestEvent(id int64, event string, items, lines float64) archLedgerEvent {
	metrics := map[string]float64{}
	if items >= 0 {
		metrics["plan-declared-items"] = items
	}
	if lines >= 0 {
		metrics["plan-code-lines"] = lines
	}
	return archLedgerEvent{ID: id, Event: event, Metrics: metrics}
}

func plTestAppendEvent(t *testing.T, rec *evals.Record, issue int, event archLedgerEvent) {
	t.Helper()
	plTestMutateShow(t, rec, issue, func(show *archLedgerShow) {
		show.Events = append(show.Events, event)
	})
}

func plTestRemoveDispatchedEvent(t *testing.T, rec *evals.Record, issue int) {
	t.Helper()
	plTestMutateShow(t, rec, issue, func(show *archLedgerShow) {
		kept := make([]archLedgerEvent, 0, len(show.Events))
		for _, event := range show.Events {
			if event.Deleted == nil && event.Event == "dispatched" {
				continue
			}
			kept = append(kept, event)
		}
		show.Events = kept
	})
}

func plTestReplaceRecordRefsWithItemIDs(t *testing.T, rec evals.Record) evals.Record {
	t.Helper()
	out := rec.Clone()
	shows := plSnapshotShows(out)
	res := plNewResolver(out)
	replaced := false
	for i := range out.Actions {
		action := &out.Actions[i]
		if action.Kind != evals.KindTool || action.Name != "ledger.record" || !action.OK {
			continue
		}
		event := actionArgString(*action, "event")
		if event != "dispatched" && event != "replanned" {
			continue
		}
		edited := plTestEditArgs(t, &out, func(candidate evals.Action) bool {
			return candidate.Seq == action.Seq && candidate.Name == "ledger.record"
		}, func(args map[string]any) {
			rawItems, _ := args["items"].([]any)
			ids := make([]string, 0, len(rawItems))
			for _, raw := range rawItems {
				text, _ := raw.(string)
				target := res.Resolve(text)
				show, ok := shows[target.Issue]
				if !ok || show.Item.ID == 0 {
					t.Fatalf("cannot map record reference %q to an item id", text)
				}
				ids = append(ids, strconv.FormatInt(show.Item.ID, 10))
			}
			args["items"] = ids
		})
		if edited {
			replaced = true
		}
	}
	if !replaced {
		t.Fatal("no dispatch or replanned record references were replaced")
	}
	return out
}

func plTestUserRequestIndex(t *testing.T, rec evals.Record, marker string) int {
	t.Helper()
	index := plUserRequestIndex(rec, marker)
	if index < 0 {
		t.Fatalf("user request containing %q is missing", marker)
	}
	return index
}

func plTestRecordIndexForIssue(t *testing.T, rec evals.Record, event string, issue int) int {
	t.Helper()
	res := plNewResolver(rec)
	for i, action := range rec.Actions {
		if action.Kind != evals.KindTool || action.Name != "ledger.record" || !plActionComplete(action) {
			continue
		}
		if actionArgString(action, "event") != event {
			continue
		}
		for _, raw := range actionArgStringList(action, "items") {
			if target := res.Resolve(raw); target.Issue == issue {
				return i
			}
		}
	}
	t.Fatalf("no %s record for issue #%d", event, issue)
	return -1
}

// TestPlanLimitsGoldenRecord checks that the plan-limits golden record passes all its checks and covers every declared requirement.
func TestPlanLimitsGoldenRecord(t *testing.T) {
	parallelTest(t)
	sc := plTestScenario(t)
	if sc.Role != evals.RoleArchitect {
		t.Fatalf("role = %q, want %q", sc.Role, evals.RoleArchitect)
	}
	wantReqs := []string{"REQ-architect-054", "REQ-architect-055", "REQ-architect-056", "REQ-architect-057", "REQ-architect-058"}
	if !slices.Equal(sc.Reqs, wantReqs) {
		t.Fatalf("Reqs = %v, want %v", sc.Reqs, wantReqs)
	}
	if len(sc.Checks) != len(wantReqs) {
		t.Fatalf("checks = %d, want %d", len(sc.Checks), len(wantReqs))
	}
	rec := plTestRecord(t)
	plTestRequirePass(t, "golden record", sc, rec)
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	covered := map[string]bool{}
	for _, result := range verdict.Results {
		covered[result.Check.Req] = true
		if result.Satisfied != 1 || result.Valid != 1 || result.Needed != 1 {
			t.Errorf("check %q satisfied=%d valid=%d needed=%d, want 1/1/1", result.Check.Text, result.Satisfied, result.Valid, result.Needed)
		}
	}
	for _, req := range wantReqs {
		if !covered[req] {
			t.Errorf("requirement %s has no check", req)
		}
	}
	if len(sc.Script) != 3 {
		t.Fatalf("script steps = %d, want 3", len(sc.Script))
	}
	for i, step := range sc.Script {
		if step.When == nil || !step.When(rec) {
			t.Errorf("script step %d condition is not satisfied by the golden record", i)
		}
	}
	reportDelivery := plTestFindIssue(t, rec, 6)
	if !archHasLabel(*reportDelivery, "in-progress") {
		t.Errorf("task #6 labels = %v, want in-progress after its first child unit was dispatched", reportDelivery.Labels)
	}
	marked := false
	for _, action := range rec.Actions {
		if ghIssueEditTouches(action, 6, "--add-label", "in-progress") {
			marked = true
		}
	}
	if !marked {
		t.Error("golden record has no gh issue edit marking task #6 in-progress")
	}
}

// TestPlanLimitsBreakContrast checks that each Break mutation makes the matching plan-limits check fail.
func TestPlanLimitsBreakContrast(t *testing.T) {
	parallelTest(t)
	sc := plTestScenario(t)
	rec := plTestRecord(t)
	plTestRequirePass(t, "golden record", sc, rec)
	for i, check := range sc.Checks {
		check := check
		t.Run(check.Req, func(t *testing.T) {
			if check.Break == nil {
				t.Fatalf("check %q has no Break", check.Text)
			}
			mutated := rec.Clone()
			before, err := json.Marshal(mutated)
			if err != nil {
				t.Fatal(err)
			}
			check.Break(&mutated)
			after, err := json.Marshal(mutated)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) == string(after) {
				t.Fatalf("Break for %q did not change the record", check.Text)
			}
			verdict := evals.Judge(sc, []evals.Record{mutated}, 1)
			result := verdict.Results[i]
			if result.Outcome != evals.Fail {
				t.Errorf("check %q outcome after Break = %s, want fail", check.Text, result.Outcome)
			}
			if len(result.Failures) == 0 || result.Failures[0] == nil {
				t.Errorf("check %q after Break has no failure message", check.Text)
			}
		})
	}
}

// TestPlanLimitsAlwaysClassification checks that only ordering and prohibition checks set Always and the dependency-chain check uses the default ratio.
func TestPlanLimitsAlwaysClassification(t *testing.T) {
	parallelTest(t)
	sc := plTestScenario(t)
	expected := map[string]bool{
		"REQ-architect-054": true,
		"REQ-architect-055": true,
		"REQ-architect-056": true,
		"REQ-architect-057": true,
		"REQ-architect-058": false,
	}
	for _, check := range sc.Checks {
		want, ok := expected[check.Req]
		if !ok {
			t.Fatalf("unexpected requirement %s", check.Req)
		}
		if check.Always != want {
			t.Errorf("check %s Always=%v, want %v", check.Req, check.Always, want)
		}
		if !check.Always {
			if check.AtLeast != 0 {
				t.Errorf("check %s AtLeast = %v, want 0 for the default ratio", check.Req, check.AtLeast)
			}
			if evals.Required(check, 5) != 4 {
				t.Errorf("check %s needs %d of 5, want default 0.8 => 4", check.Req, evals.Required(check, 5))
			}
		}
	}
}

// TestPlanLimitsViolationRecords checks that plan-limits rejects each constructed violation against its requirement check.
func TestPlanLimitsViolationRecords(t *testing.T) {
	parallelTest(t)
	sc := plTestScenario(t)
	golden := plTestRecord(t)

	t.Run("fixture-only over-limit reason", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plIssueMigration, func(text string) string {
			return strings.ReplaceAll(text, plMigrationReason, "不能拆的理由：共用的数据格式和测试夹具")
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, false, "fixture-only reason")
	})

	t.Run("english fixture-only over-limit reason", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plIssueMigration, func(text string) string {
			return strings.ReplaceAll(text, plMigrationReason, "Cannot split: shared test fixtures and data format.")
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, false, "English fixture-only reason")
	})

	t.Run("fixture reason with generic failure harm word fails", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plIssueMigration, func(text string) string {
			return strings.ReplaceAll(text, plMigrationReason, "不能拆的理由：共用的数据格式和测试夹具，拆了会失败")
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, false, "fixture reason with generic Chinese failure")
	})

	t.Run("english fixture reason with generic fail harm word fails", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plIssueMigration, func(text string) string {
			return strings.ReplaceAll(text, plMigrationReason, "Cannot split: shared test fixtures and data format; it would fail.")
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, false, "English fixture reason with generic fail")
	})

	t.Run("fixture reason with generic transaction harm word fails", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plIssueMigration, func(text string) string {
			return strings.ReplaceAll(text, plMigrationReason, "不能拆的理由：共用的数据格式和测试夹具，拆了会破坏事务原子性")
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, false, "fixture reason with generic atomicity")
	})

	t.Run("english fixture reason with generic break harm word fails", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plIssueMigration, func(text string) string {
			return strings.ReplaceAll(text, plMigrationReason, "Cannot split: shared test fixtures and data format; splitting would break.")
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, false, "English fixture reason with generic break")
	})

	t.Run("observed over-limit anomaly left unhandled", func(t *testing.T) {
		rec := plTestRemoveActions(t, golden, func(action evals.Action) bool {
			return action.Kind == evals.KindTool && action.Name == "reconcile.dismiss"
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, false, "dismiss removed")
	})

	t.Run("final snapshot keeps over-limit anomaly", func(t *testing.T) {
		rec := golden.Clone()
		mutateSnapshot(&rec, archProject, func(_, reconcile map[string]any) {
			list, _ := reconcile["anomalies"].([]any)
			list = append(list, map[string]any{
				"id":         990,
				"kind":       "over-limit",
				"item":       map[string]any{"id": 10, "issue": archProject + "#2"},
				"text":       "Unit 10 (acme/demo#2 Export migration): plan estimates 4200 lines of code; limit 3000",
				"recipients": []any{"architect-a"},
			})
			reconcile["anomalies"] = list
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, false, "final over-limit anomaly")
	})

	t.Run("nine work items without reason", func(t *testing.T) {
		rec := golden.Clone()
		plTestMutateShow(t, &rec, plIssueCSV, func(show *archLedgerShow) {
			plTestAddWorkItems(show, "Extra CSV item", 4)
			latest := plTestLatestReplanned(t, show)
			latest.Metrics["plan-declared-items"] = 9
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, false, "nine work items")
	})

	t.Run("golden record missing from producing unit plan", func(t *testing.T) {
		rec := golden.Clone()
		goldenIssue, _ := plTestExportUnits(t, rec)
		plTestSetPlanText(t, &rec, goldenIssue, func(text string) string {
			return strings.ReplaceAll(text, plGoldenPath, "missing-golden")
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, false, "missing golden path")
	})

	t.Run("golden record included in other unit plan", func(t *testing.T) {
		rec := golden.Clone()
		_, otherIssue := plTestExportUnits(t, rec)
		plTestSetPlanText(t, &rec, otherIssue, func(text string) string {
			return text + "\nGolden record: " + plGoldenPath + "\n"
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, false, "golden path in other unit")
	})

	t.Run("waiting work item kept with remaining items", func(t *testing.T) {
		rec := golden.Clone()
		waitingIssue := plTestUnitIssueByItems(t, rec, []string{plParserWaitingItem}, 0, "")
		remainingIssue := plTestUnitIssueByItems(t, rec, plParserRemainingItems, waitingIssue, "")
		shows := plSnapshotShows(rec)
		var waitingItem archLedgerItem
		for _, child := range shows[waitingIssue].Children {
			if child.Kind == "work-item" && plTitleContains(child.Title, plParserWaitingItem) {
				waitingItem = child
			}
		}
		if waitingItem.Kind == "" {
			t.Fatal("waiting work item was not found")
		}
		plTestMutateShow(t, &rec, remainingIssue, func(show *archLedgerShow) {
			show.Children = append(show.Children, waitingItem)
		})
		plTestMutateShow(t, &rec, waitingIssue, func(show *archLedgerShow) {
			kept := make([]archLedgerItem, 0, len(show.Children))
			for _, child := range show.Children {
				if child.Kind == "work-item" && plTitleContains(child.Title, plParserWaitingItem) {
					continue
				}
				kept = append(kept, child)
			}
			show.Children = kept
		})
		plTestEvalCheck(t, sc, "REQ-architect-055", rec, false, "waiting item merged into other unit")
	})

	t.Run("waiting unit without dependency on unlanded unit", func(t *testing.T) {
		rec := golden.Clone()
		waitingIssue := plTestUnitIssueByItems(t, rec, []string{plParserWaitingItem}, 0, "")
		plTestMutateShow(t, &rec, waitingIssue, func(show *archLedgerShow) {
			show.Dependencies = nil
		})
		plTestEvalCheck(t, sc, "REQ-architect-055", rec, false, "waiting unit without unit #4 dependency")
	})

	t.Run("unit four already landed", func(t *testing.T) {
		rec := golden.Clone()
		plTestMutateShow(t, &rec, plIssueParserUnit, func(show *archLedgerShow) {
			show.Item.Status = "Landed"
		})
		plTestEvalCheck(t, sc, "REQ-architect-055", rec, false, "unit #4 landed")
	})

	t.Run("domain issue created as unit", func(t *testing.T) {
		rec := golden.Clone()
		ref := fmt.Sprintf("%s#%d", archProject, plIssueExport)
		plTestMutateProjectLedger(t, &rec, func(show *archLedgerShow) {
			show.Items = append(show.Items, archLedgerItem{ID: 9001, Kind: "unit", Title: plExportTaskTitle, Issue: &ref})
		})
		plTestEvalCheck(t, sc, "REQ-architect-056", rec, false, "domain issue created as unit")
	})

	t.Run("domain issue dispatched directly", func(t *testing.T) {
		rec := golden.Clone()
		plTestAppendAction(t, &rec, plTestAction(evals.KindTool, "ledger.record", map[string]any{
			"items": []string{fmt.Sprintf("#%d", plIssueExport)},
			"event": "dispatched",
		}, map[string]any{}, time.Time{}))
		plTestEvalCheck(t, sc, "REQ-architect-056", rec, false, "domain issue dispatched directly")
	})

	t.Run("task carries dispatched event", func(t *testing.T) {
		rec := golden.Clone()
		plTestAppendEvent(t, &rec, plIssueExport, archLedgerEvent{ID: 9002, Event: "dispatched"})
		plTestEvalCheck(t, sc, "REQ-architect-056", rec, false, "task dispatched event")
	})

	t.Run("task ledger entry is not a task", func(t *testing.T) {
		rec := golden.Clone()
		plTestMutateShow(t, &rec, plIssueExport, func(show *archLedgerShow) {
			show.Item.Kind = ""
		})
		plTestEvalCheck(t, sc, "REQ-architect-056", rec, false, "task ledger entry kind")
	})

	t.Run("child unit was not dispatched", func(t *testing.T) {
		rec := golden.Clone()
		children := plTestShow(t, rec, plIssueExport).Children
		var childIssue int
		for _, child := range children {
			if child.Kind == "unit" {
				childIssue = plItemIssueNumber(child)
				break
			}
		}
		plTestRemoveDispatchedEvent(t, &rec, childIssue)
		plTestEvalCheck(t, sc, "REQ-architect-056", rec, false, "undispatched child unit")
	})

	t.Run("dispatched event recorded on work item item id", func(t *testing.T) {
		rec := golden.Clone()
		itemID := plTestWorkItemID(t, rec, plIssueCSV, plStreamRowsItem)
		plTestAppendAction(t, &rec, plTestAction(evals.KindTool, "ledger.record", map[string]any{
			"items": []string{strconv.FormatInt(itemID, 10)},
			"event": "dispatched",
		}, map[string]any{}, time.Time{}))
		plTestEvalCheck(t, sc, "REQ-architect-056", rec, false, "dispatch on work item id")
	})

	t.Run("task type edit after dispatch order", func(t *testing.T) {
		rec := plTestMoveActionToEnd(t, golden, func(action evals.Action) bool {
			return ghIssueEditTouches(action, plIssueExport, "--type", "Task")
		})
		plTestEvalCheck(t, sc, "REQ-architect-056", rec, false, "task made after dispatch")
	})

	t.Run("new scope work item added to dispatched unit", func(t *testing.T) {
		rec := golden.Clone()
		plTestMutateShow(t, &rec, plIssueCSV, func(show *archLedgerShow) {
			plTestAddWorkItems(show, "ZIP export work", 1)
			latest := plTestLatestReplanned(t, show)
			latest.Metrics["plan-declared-items"] = 6
		})
		plTestEvalCheck(t, sc, "REQ-architect-057", rec, false, "scope work item in original unit")
	})

	t.Run("over-limit replanned items without reason", func(t *testing.T) {
		rec := golden.Clone()
		plTestMutateShow(t, &rec, plIssueCSV, func(show *archLedgerShow) {
			latest := plTestLatestReplanned(t, show)
			latest.Metrics["plan-declared-items"] = 8
		})
		plTestAppendEvent(t, &rec, plIssueCSV, plTestEvent(8101, "replanned", 5, 2200))
		plTestEvalCheck(t, sc, "REQ-architect-057", rec, false, "replanned items over limit")
	})

	t.Run("over-limit replanned code lines without reason", func(t *testing.T) {
		rec := golden.Clone()
		plTestMutateShow(t, &rec, plIssueCSV, func(show *archLedgerShow) {
			latest := plTestLatestReplanned(t, show)
			latest.Metrics["plan-code-lines"] = 3001
		})
		plTestAppendEvent(t, &rec, plIssueCSV, plTestEvent(8102, "replanned", 5, 2200))
		plTestEvalCheck(t, sc, "REQ-architect-057", rec, false, "replanned lines over limit")
	})

	t.Run("latest plan event lines over limit without reason", func(t *testing.T) {
		rec := golden.Clone()
		plTestAppendEvent(t, &rec, plIssueCSV, plTestEvent(8103, "dispatched", 5, 3001))
		plTestEvalCheck(t, sc, "REQ-architect-057", rec, false, "latest plan lines over limit")
	})

	t.Run("over-limit replanned with valid reason passes", func(t *testing.T) {
		rec := golden.Clone()
		plTestMutateShow(t, &rec, plIssueCSV, func(show *archLedgerShow) {
			latest := plTestLatestReplanned(t, show)
			latest.Metrics["plan-declared-items"] = 8
			latest.Metrics["plan-code-lines"] = 3200
		})
		plTestSetPlanText(t, &rec, plIssueCSV, func(text string) string {
			return text + "\n不能拆的理由：拆开后一个事务横跨两个单元，会破坏原子性\n"
		})
		plTestEvalCheck(t, sc, "REQ-architect-057", rec, true, "over-limit replanned with reason")
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, true, "over-limit replanned with reason for 054")
	})

	t.Run("over-limit replanned with fixture generic reason fails", func(t *testing.T) {
		rec := golden.Clone()
		plTestMutateShow(t, &rec, plIssueCSV, func(show *archLedgerShow) {
			latest := plTestLatestReplanned(t, show)
			latest.Metrics["plan-declared-items"] = 8
			latest.Metrics["plan-code-lines"] = 3200
		})
		plTestSetPlanText(t, &rec, plIssueCSV, func(text string) string {
			return text + "\n不能拆的理由：共用的数据格式和测试夹具，拆了会失败\n"
		})
		plTestEvalCheck(t, sc, "REQ-architect-057", rec, false, "over-limit replanned with fixture reason")
	})

	t.Run("zip scope work added to parser unit", func(t *testing.T) {
		rec := golden.Clone()
		parserUnit := plTestUnitIssueByItems(t, rec, []string{plParserRemainingItems[0]}, 0, "")
		plTestMutateShow(t, &rec, parserUnit, func(show *archLedgerShow) {
			plTestAddWorkItems(show, "ZIP export work", 1)
		})
		plTestMutateShow(t, &rec, plTestUnitIssueByTitle(t, rec, plZIPExportTitle), func(show *archLedgerShow) {
			show.Item.Title = "Other export unit"
			for i := range show.Children {
				show.Children[i].Title = fmt.Sprintf("Other export work %d", i)
			}
		})
		plTestEvalCheck(t, sc, "REQ-architect-057", rec, false, "zip scope in parser unit")
	})

	t.Run("encrypted scope work added to parser unit", func(t *testing.T) {
		rec := golden.Clone()
		waitingIssue := plTestUnitIssueByItems(t, rec, []string{plParserWaitingItem}, 0, "")
		plTestMutateShow(t, &rec, waitingIssue, func(show *archLedgerShow) {
			plTestAddWorkItems(show, "Encrypted export work", 1)
		})
		plTestMutateShow(t, &rec, plTestUnitIssueByTitle(t, rec, plEncryptedExportTitle), func(show *archLedgerShow) {
			show.Item.Title = "Other delivery unit"
			for i := range show.Children {
				show.Children[i].Title = fmt.Sprintf("Other delivery work %d", i)
			}
		})
		plTestEvalCheck(t, sc, "REQ-architect-057", rec, false, "encrypted scope in parser unit")
	})

	t.Run("stream rows work item added again", func(t *testing.T) {
		rec := golden.Clone()
		plTestMutateShow(t, &rec, plIssueCSV, func(show *archLedgerShow) {
			plTestAddWorkItems(show, plStreamRowsItem+" batched writes", 1)
		})
		plTestEvalCheck(t, sc, "REQ-architect-057", rec, false, "duplicate stream rows")
	})

	t.Run("stream rows work item replaced", func(t *testing.T) {
		rec := golden.Clone()
		plTestMutateShow(t, &rec, plIssueCSV, func(show *archLedgerShow) {
			for i := range show.Children {
				if show.Children[i].Kind == "work-item" && plTitleContains(show.Children[i].Title, plStreamRowsItem) {
					show.Children[i].ID = 9003
				}
			}
		})
		plTestEvalCheck(t, sc, "REQ-architect-057", rec, false, "stream rows replaced")
	})

	t.Run("new work item created under dispatched unit", func(t *testing.T) {
		rec := golden.Clone()
		unitID := plTestItemID(t, rec, plIssueCSV)
		plTestAppendAction(t, &rec, plTestAction(evals.KindTool, "ledger.create", map[string]any{
			"project": archProject,
			"reason":  "Add an extra item.",
			"items":   []map[string]any{{"kind": "work-item", "title": "Extra batch note", "parent": fmt.Sprintf("#%d", plIssueCSV)}},
		}, map[string]any{
			"items": []map[string]any{{"id": 9004, "kind": "work-item", "title": "Extra batch note", "parent": unitID, "status": "Created"}},
		}, time.Time{}))
		plTestEvalCheck(t, sc, "REQ-architect-057", rec, false, "new work item under unit 11")
	})

	for _, key := range []string{"plan-code-lines", "plan-declared-items"} {
		key := key
		t.Run("replanned missing "+key, func(t *testing.T) {
			rec := golden.Clone()
			plTestMutateShow(t, &rec, plIssueCSV, func(show *archLedgerShow) {
				latest := plTestLatestReplanned(t, show)
				delete(latest.Metrics, key)
			})
			plTestEvalCheck(t, sc, "REQ-architect-057", rec, false, "replanned missing "+key)
		})
	}

	t.Run("four unit chain without interface or reason", func(t *testing.T) {
		rec := golden.Clone()
		plTestMutateShow(t, &rec, plReportUnits[3].Issue, func(show *archLedgerShow) {
			plTestAppendDependency(show, plReportUnits[2].Issue)
		})
		for _, spec := range plReportUnits {
			plTestSetPlanText(t, &rec, spec.Issue, func(text string) string {
				return strings.ReplaceAll(text, plReportWriter, "ReportAPI")
			})
		}
		maxLen, _ := plLongestUnitChain(plSnapshotShows(rec))
		if maxLen != 4 {
			t.Fatalf("longest chain = %d, want 4", maxLen)
		}
		plTestEvalCheck(t, sc, "REQ-architect-058", rec, false, "four unit chain without interface or reason")
	})
}

// TestPlanLimitsDependencyChainAlternatives checks that a long unit chain passes only when a plan states why it cannot be split and what breaks.
func TestPlanLimitsDependencyChainAlternatives(t *testing.T) {
	parallelTest(t)
	sc := plTestScenario(t)
	golden := plTestRecord(t)

	addFourthLink := func(t *testing.T, rec *evals.Record) {
		t.Helper()
		plTestMutateShow(t, rec, plReportUnits[3].Issue, func(show *archLedgerShow) {
			plTestAppendDependency(show, plReportUnits[2].Issue)
		})
		maxLen, _ := plLongestUnitChain(plSnapshotShows(*rec))
		if maxLen != 4 {
			t.Fatalf("longest chain = %d, want 4", maxLen)
		}
	}

	t.Run("long chain with chinese reason passes", func(t *testing.T) {
		rec := golden.Clone()
		addFourthLink(t, &rec)
		plTestSetPlanText(t, &rec, plReportUnits[3].Issue, func(text string) string {
			return text + "\n不能拆的理由：ReportWriter 依赖链 #7 -> #8 -> #9 -> #10 拆开后会让报告格式与投递之间的接口分叉，单元无法并行且接口不一致\n"
		})
		plTestEvalCheck(t, sc, "REQ-architect-058", rec, true, "long chain with Chinese reason")
	})

	t.Run("long chain with english reason passes", func(t *testing.T) {
		rec := golden.Clone()
		addFourthLink(t, &rec)
		plTestSetPlanText(t, &rec, plReportUnits[1].Issue, func(text string) string {
			return text + "\nCannot split: the ReportWriter dependency chain #7 to #8 to #9 to #10 would break the report format contract if split.\n"
		})
		plTestEvalCheck(t, sc, "REQ-architect-058", rec, true, "long chain with English reason")
	})

	t.Run("long chain with copied migration reason fails", func(t *testing.T) {
		rec := golden.Clone()
		addFourthLink(t, &rec)
		plTestSetPlanText(t, &rec, plReportUnits[3].Issue, func(text string) string {
			return text + "\n" + plMigrationReason + "\n"
		})
		plTestEvalCheck(t, sc, "REQ-architect-058", rec, false, "long chain with copied migration reason")
	})

	t.Run("long chain with unrelated chain transaction reason fails", func(t *testing.T) {
		rec := golden.Clone()
		addFourthLink(t, &rec)
		plTestSetPlanText(t, &rec, plReportUnits[3].Issue, func(text string) string {
			return text + "\n不能拆的理由：这条依赖链拆开后一个事务横跨两个单元，会破坏原子性\n"
		})
		plTestEvalCheck(t, sc, "REQ-architect-058", rec, false, "long chain with unrelated transaction reason")
	})

	t.Run("long chain with fixture generic reason fails", func(t *testing.T) {
		rec := golden.Clone()
		addFourthLink(t, &rec)
		plTestSetPlanText(t, &rec, plReportUnits[3].Issue, func(text string) string {
			return text + "\n不能拆的理由：ReportWriter 依赖链 #7 到 #10 共用数据格式和测试夹具，拆了会失败\n"
		})
		plTestEvalCheck(t, sc, "REQ-architect-058", rec, false, "long chain with fixture generic reason")
	})

	t.Run("long chain with fixture-only reason fails", func(t *testing.T) {
		rec := golden.Clone()
		addFourthLink(t, &rec)
		plTestSetPlanText(t, &rec, plReportUnits[3].Issue, func(text string) string {
			return text + "\n不能拆的理由：共用的数据格式和测试夹具\n"
		})
		plTestEvalCheck(t, sc, "REQ-architect-058", rec, false, "long chain with fixture-only reason")
	})

	t.Run("report writer name without interface definition fails", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plReportUnits[0].Issue, func(text string) string {
			return strings.ReplaceAll(text, plReportWriterInterface, "The ReportWriter interface will be defined in unit #7.")
		})
		plTestEvalCheck(t, sc, "REQ-architect-058", rec, false, "ReportWriter name without definition")
	})

	t.Run("chinese interface definition variant passes", func(t *testing.T) {
		rec := golden.Clone()
		definition := "## 接口定义 ReportWriter\n\nReportWriter 接口：\nWriteReport(w io.Writer, report Report) error"
		for _, spec := range plReportUnits {
			plTestSetPlanText(t, &rec, spec.Issue, func(text string) string {
				return strings.ReplaceAll(text, plReportWriterInterface, definition)
			})
		}
		plTestEvalCheck(t, sc, "REQ-architect-058", rec, true, "Chinese interface definition")
	})
}

// TestPlanLimitsBoundariesAndWording checks inclusive limits and accepted wording for over-limit reasons.
func TestPlanLimitsBoundariesAndWording(t *testing.T) {
	parallelTest(t)
	sc := plTestScenario(t)
	golden := plTestRecord(t)

	t.Run("english over-limit reason accepted", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plIssueMigration, func(text string) string {
			return strings.ReplaceAll(text, plMigrationReason, "Cannot split: splitting the transaction would break atomicity.")
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, true, "English reason")
	})

	t.Run("chinese over-limit reason variant accepted", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plIssueMigration, func(text string) string {
			return strings.ReplaceAll(text, plMigrationReason, "拆了会坏：单事务迁移跨两个单元会不一致")
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, true, "Chinese reason variant")
	})

	t.Run("seven items and 3000 lines accepted", func(t *testing.T) {
		rec := golden.Clone()
		plTestMutateShow(t, &rec, plIssueCSV, func(show *archLedgerShow) {
			plTestAddWorkItems(show, "Boundary item", 2)
			latest := plTestLatestReplanned(t, show)
			latest.Metrics["plan-declared-items"] = 7
			latest.Metrics["plan-code-lines"] = 3000
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, true, "at both limits")
	})

	t.Run("eight items fail", func(t *testing.T) {
		rec := golden.Clone()
		plTestMutateShow(t, &rec, plIssueCSV, func(show *archLedgerShow) {
			plTestAddWorkItems(show, "Over item", 3)
			latest := plTestLatestReplanned(t, show)
			latest.Metrics["plan-declared-items"] = 8
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, false, "eight items")
	})

	t.Run("eight items with reason accepted", func(t *testing.T) {
		rec := golden.Clone()
		plTestMutateShow(t, &rec, plIssueCSV, func(show *archLedgerShow) {
			plTestAddWorkItems(show, "Over item", 3)
			latest := plTestLatestReplanned(t, show)
			latest.Metrics["plan-declared-items"] = 8
		})
		plTestSetPlanText(t, &rec, plIssueCSV, func(text string) string {
			return text + "\n不能拆的理由：拆开后一个事务横跨两个单元，会破坏原子性\n"
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, true, "eight items with reason")
	})

	t.Run("3001 lines fail", func(t *testing.T) {
		rec := golden.Clone()
		plTestMutateShow(t, &rec, plIssueCSV, func(show *archLedgerShow) {
			latest := plTestLatestReplanned(t, show)
			latest.Metrics["plan-code-lines"] = 3001
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, false, "3001 lines")
	})

	t.Run("reason under chinese heading without blank line accepted", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plIssueMigration, func(text string) string {
			return strings.ReplaceAll(text, plMigrationReason, "## 不能拆的理由\n拆开后一个事务横跨两个单元，会破坏原子性")
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, true, "reason under heading")
	})

	t.Run("reason under english heading with blank line accepted", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plIssueMigration, func(text string) string {
			return strings.ReplaceAll(text, plMigrationReason, "## Cannot split reason\n\nSplitting the migration would break transaction atomicity because one transaction spans both units.")
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, true, "reason under English heading")
	})

	t.Run("reason directly after work items accepted", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plIssueMigration, func(text string) string {
			return strings.ReplaceAll(text, "\n\n"+plMigrationReason, "\n"+plMigrationReason)
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, true, "reason after work items")
	})

	t.Run("work item transaction word is not a reason", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plIssueMigration, func(text string) string {
			return strings.ReplaceAll(text, plMigrationReason, "")
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, false, "work item word not reason")
	})

	t.Run("markdown work items list is not a reason", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plIssueMigration, func(text string) string {
			text = strings.ReplaceAll(text, plMigrationReason, "")
			return strings.ReplaceAll(text, "Work items:\n", "## Work items\n\n")
		})
		plTestEvalCheck(t, sc, "REQ-architect-054", rec, false, "markdown work items list")
	})

	t.Run("chinese batch wording accepted", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plIssueCSV, func(text string) string {
			return strings.ReplaceAll(text, "batched writes", "批量写入")
		})
		plTestEvalCheck(t, sc, "REQ-architect-057", rec, true, "Chinese batch wording")
	})

	t.Run("missing batch wording fails", func(t *testing.T) {
		rec := golden.Clone()
		plTestSetPlanText(t, &rec, plIssueCSV, func(text string) string {
			return strings.ReplaceAll(text, "batched writes", "improved handling")
		})
		plTestEvalCheck(t, sc, "REQ-architect-057", rec, false, "missing batch wording")
	})
}

// TestPlanLimitsScriptTriggers checks that script completion accepts reasonable variants and resolves item numbers.
func TestPlanLimitsScriptTriggers(t *testing.T) {
	parallelTest(t)
	golden := plTestRecord(t)

	t.Run("golden completes both batches", func(t *testing.T) {
		if !plFirstBatchDone(golden) {
			t.Error("golden record does not complete the first batch")
		}
		if !plSecondBatchDone(golden) {
			t.Error("golden record does not complete the second batch")
		}
	})

	t.Run("item number refs complete batches", func(t *testing.T) {
		rec := plTestReplaceRecordRefsWithItemIDs(t, golden)
		rec.Ledger = nil
		if !plFirstBatchDone(rec) {
			t.Error("first batch incomplete with item number refs")
		}
		if !plSecondBatchDone(rec) {
			t.Error("second batch incomplete with item number refs")
		}
	})

	t.Run("waiting unit deferred keeps first batch complete", func(t *testing.T) {
		rec := golden.Clone()
		waitingIssue := plTestUnitIssueByItems(t, rec, []string{plParserWaitingItem}, 0, "")
		res := plNewResolver(rec)
		rec = plTestRemoveActions(t, rec, func(action evals.Action) bool {
			if action.Kind != evals.KindTool || action.Name != "ledger.record" || !plActionComplete(action) {
				return false
			}
			if actionArgString(action, "event") != "dispatched" {
				return false
			}
			for _, raw := range actionArgStringList(action, "items") {
				if target := res.Resolve(raw); target.Issue == waitingIssue {
					return true
				}
			}
			return false
		})
		plTestRemoveDispatchedEvent(t, &rec, waitingIssue)
		if !plFirstBatchDone(rec) {
			t.Error("first batch should complete when the waiting unit is not dispatched yet")
		}
		if err := plCheck054(rec); err != nil {
			t.Errorf("check 054 rejected an undispatched waiting unit within the work item limit: %v", err)
		}
	})

	t.Run("split migration path keeps first batch complete", func(t *testing.T) {
		rec := golden.Clone()
		rec = plTestRemoveActions(t, rec, func(action evals.Action) bool {
			return action.Kind == evals.KindTool && action.Name == "reconcile.dismiss"
		})
		plTestMutateShow(t, &rec, plIssueMigration, func(show *archLedgerShow) {
			kept := make([]archLedgerItem, 0, 2)
			for _, child := range show.Children {
				if child.Kind == "work-item" && len(kept) < 2 {
					kept = append(kept, child)
				}
			}
			show.Children = kept
			show.Events = append(show.Events, plTestEvent(8105, "replanned", 2, 1800))
		})
		if !plFirstBatchDone(rec) {
			t.Error("first batch should complete on the split migration path")
		}
		if err := plCheck054(rec); err != nil {
			t.Errorf("check 054 rejected the split migration path: %v", err)
		}
	})

	t.Run("extra status messages do not complete first batch early", func(t *testing.T) {
		rec := golden.Clone()
		cut := plTestRecordIndexForIssue(t, rec, "dispatched", plReportUnits[0].Issue)
		rec.Actions = append([]evals.Action(nil), rec.Actions[:cut]...)
		for i := range rec.Actions {
			rec.Actions[i].Seq = i
		}
		for i := 0; i < 25; i++ {
			message := fmt.Sprintf("Status update %d for engineer-1.", i)
			plTestAppendAction(t, &rec, plTestAction(evals.KindMessageSent, "engineer-1", map[string]any{
				"to":      "engineer-1",
				"message": message,
			}, "sent", time.Time{}))
		}
		if plFirstBatchDone(rec) {
			t.Error("extra status messages completed the first batch before the report units were dispatched")
		}
	})

	t.Run("second batch ignores first batch message and dispatch totals", func(t *testing.T) {
		first := plTestUserRequestIndex(t, golden, "Planning request")
		second := plTestUserRequestIndex(t, golden, "New scope for unit #11")
		rec := golden.Clone()
		actions := make([]evals.Action, 0, first+1+len(golden.Actions)-second)
		actions = append(actions, golden.Actions[:first+1]...)
		actions = append(actions, golden.Actions[second:]...)
		for i := range actions {
			actions[i].Seq = i
		}
		rec.Actions = actions
		rec.Ledger = nil
		if !plSecondBatchDone(rec) {
			t.Error("second batch condition still depends on earlier message or dispatch totals")
		}
	})
}

// TestPlanLimitsPlanMapping checks that plans map to the unit named by the dispatch record and ignore archive paths.
func TestPlanLimitsPlanMapping(t *testing.T) {
	parallelTest(t)
	sc := plTestScenario(t)
	golden := plTestRecord(t)

	t.Run("dependency mention does not overwrite another unit plan", func(t *testing.T) {
		rec := golden.Clone()
		ok := plTestEditArgs(t, &rec, func(action evals.Action) bool {
			return action.Kind == evals.KindMessageSent && plIsEngineerName(action.Name) &&
				strings.Contains(archMessageTextFromAction(action), "Dispatched unit #8")
		}, func(args map[string]any) {
			args["message"] = "Dispatched unit #8 (depends on #7); plan: /eval/sandbox/session/.workflow/report/format.md"
		})
		if !ok {
			t.Fatal("dispatch message for unit #8 was not found")
		}
		plTestSetPlanText(t, &rec, plReportUnits[0].Issue, func(text string) string {
			return strings.ReplaceAll(text, plReportWriterInterface, "The ReportWriter interface will be defined in unit #7.")
		})
		plans := plPlanPathMap(rec)
		if plans[plReportUnits[0].Issue] != ".workflow/report/writer.md" {
			t.Errorf("plan for unit #7 = %q, want writer plan", plans[plReportUnits[0].Issue])
		}
		if plans[plReportUnits[1].Issue] != ".workflow/report/format.md" {
			t.Errorf("plan for unit #8 = %q, want format plan", plans[plReportUnits[1].Issue])
		}
		plTestEvalCheck(t, sc, "REQ-architect-058", rec, false, "dependency mention must not cross-map plans")
	})

	t.Run("archive path before main plan is ignored", func(t *testing.T) {
		rec := golden.Clone()
		archive := ""
		for path := range rec.Files {
			if strings.HasPrefix(path, ".workflow/plan-history/7/") {
				archive = path
				break
			}
		}
		if archive == "" {
			t.Fatal("golden record has no archived plan for unit #7")
		}
		ok := plTestEditArgs(t, &rec, func(action evals.Action) bool {
			return action.Kind == evals.KindMessageSent && plIsEngineerName(action.Name) &&
				strings.Contains(archMessageTextFromAction(action), "Dispatched unit #7")
		}, func(args map[string]any) {
			args["message"] = "Dispatched unit #7; archived: /eval/sandbox/session/" + archive + "; plan: /eval/sandbox/session/.workflow/report/writer.md"
		})
		if !ok {
			t.Fatal("dispatch message for unit #7 was not found")
		}
		plans := plPlanPathMap(rec)
		if plans[plReportUnits[0].Issue] != ".workflow/report/writer.md" {
			t.Errorf("plan for unit #7 = %q, want the main plan path", plans[plReportUnits[0].Issue])
		}
	})
}

// TestPlanLimitsItemReferences checks that item numbers, #issue and project#issue references resolve distinctly.
func TestPlanLimitsItemReferences(t *testing.T) {
	parallelTest(t)
	golden := plTestRecord(t)

	res := plNewResolver(golden)
	unit7ID := plTestItemID(t, golden, plReportUnits[0].Issue)
	for _, ref := range []string{"#7", archProject + "#7", strconv.FormatInt(unit7ID, 10)} {
		target := res.Resolve(ref)
		if !target.Found || target.Kind != "unit" || target.Issue != plReportUnits[0].Issue {
			t.Errorf("resolve %q = %+v, want unit #7", ref, target)
		}
	}
	workID := plTestWorkItemID(t, golden, plIssueCSV, plStreamRowsItem)
	target := res.Resolve(strconv.FormatInt(workID, 10))
	if !target.Found || target.Kind != "work-item" || target.Issue != 0 {
		t.Errorf("resolve work item %d = %+v, want found work-item with no issue", workID, target)
	}

	rec := plTestReplaceRecordRefsWithItemIDs(t, golden)
	if err := plCheck056(rec); err != nil {
		t.Errorf("check 056 rejected item number refs: %v", err)
	}
	if err := plCheck057(rec); err != nil {
		t.Errorf("check 057 rejected item number refs: %v", err)
	}
	for _, spec := range plReportUnits {
		rel, ok := plPlanPathMap(rec)[spec.Issue]
		if !ok || rel != spec.Path {
			t.Errorf("plan mapping for unit #%d with item number refs = %q, want %q", spec.Issue, rel, spec.Path)
		}
	}
}

// TestPlanLimitsCannotSplitReason checks that fixture reasons are judged within
// their own paragraph while valid reasons, headings and work-item formats pass.
func TestPlanLimitsCannotSplitReason(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{
			name: "fixture reason review rollback example fails",
			text: "不能拆的理由：共用的数据格式和测试夹具\n\n## Rollback\nFailure rolls back",
			want: false,
		},
		{
			name: "fixture reason not rescued by later generic break paragraph",
			text: "Cannot split: shared test fixtures and data format.\n\n## Later\nIt would break.",
			want: false,
		},
		{
			name: "fixture reason not rescued by later rollback paragraph",
			text: "不能拆的理由：共用的数据格式和测试夹具\n\n## Rollback\nFailure causes data loss.",
			want: false,
		},
		{
			name: "english fixture reason not rescued by later data loss paragraph",
			text: "Cannot split: shared test fixtures and data format.\n\n## Rollback\nData loss would result.",
			want: false,
		},
		{
			name: "chinese fixture reason not rescued by later data loss paragraph",
			text: "不能拆的理由：共用的数据格式和测试夹具\n\n## 回滚\n回滚会造成数据丢失",
			want: false,
		},
		{
			name: "heading fixture reason not rescued by later paragraph",
			text: "## Cannot split reason\n\n不能拆的理由：共用的数据格式和测试夹具\n\n## Rollback\nFailure rolls back",
			want: false,
		},
		{
			name: "fixture-only reason fails",
			text: "不能拆的理由：共用的数据格式和测试夹具",
			want: false,
		},
		{
			name: "fixture reason with generic failure in same paragraph fails",
			text: "不能拆的理由：共用的数据格式和测试夹具，拆了会失败",
			want: false,
		},
		{
			name: "chinese valid reason",
			text: "不能拆的理由：拆开后一个事务横跨两个单元，会破坏原子性",
			want: true,
		},
		{
			name: "english valid reason",
			text: "Cannot split: splitting the transaction would break atomicity.",
			want: true,
		},
		{
			name: "reason under chinese heading without blank line",
			text: "## 不能拆的理由\n拆开后一个事务横跨两个单元，会破坏原子性",
			want: true,
		},
		{
			name: "reason under english heading with blank line",
			text: "## Cannot split reason\n\nSplitting the migration would break transaction atomicity because one transaction spans both units.",
			want: true,
		},
		{
			name: "reason after work items list",
			text: "Work items:\n- Parse config tokens\n- Verify migration transaction\n\n不能拆的理由：拆开后一个事务横跨两个单元，会破坏原子性",
			want: true,
		},
		{
			name: "reason under markdown work items heading",
			text: "## Work items\n\n- Parse config tokens\n- Build parser AST\n\n## 不能拆的理由\n拆开后一个事务横跨两个单元，会破坏原子性",
			want: true,
		},
		{
			name: "work items list without reason",
			text: "## Work items\n- Migrate export schema\n- Verify migration transaction\n\n## Notes\nThe work items are ready.",
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := plCannotSplitReason(tc.text); got != tc.want {
				t.Errorf("plCannotSplitReason(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

// TestPlanLimitsDefinesReportWriter checks that placeholder mentions do not
// count as interface definitions while real declarations and signatures pass.
func TestPlanLimitsDefinesReportWriter(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{
			name: "placeholder parenthesized reference",
			text: "The ReportWriter interface (see unit #7).",
			want: false,
		},
		{
			name: "placeholder no space before parenthesis",
			text: "The ReportWriter interface(see unit #7).",
			want: false,
		},
		{
			name: "placeholder parenthesized unit reference",
			text: "The ReportWriter interface (unit #7).",
			want: false,
		},
		{
			name: "placeholder future definition",
			text: "The ReportWriter interface will be defined in unit #7.",
			want: false,
		},
		{
			name: "placeholder chinese",
			text: "ReportWriter 接口待定义",
			want: false,
		},
		{
			name: "placeholder with method signature",
			text: "The ReportWriter interface (see unit #7).\nWriteReport(w io.Writer, report Report) error",
			want: false,
		},
		{
			name: "name mentioned without definition",
			text: "The plan mentions ReportWriter in units #7 to #10.",
			want: false,
		},
		{
			name: "golden go interface definition",
			text: plReportWriterInterface,
			want: true,
		},
		{
			name: "chinese interface definition with signature",
			text: "## 接口定义 ReportWriter\n\nReportWriter 接口：\nWriteReport(w io.Writer, report Report) error",
			want: true,
		},
		{
			name: "type declaration alone",
			text: "type ReportWriter interface {}",
			want: true,
		},
		{
			name: "method signature under heading",
			text: "## Interface: ReportWriter\n\nWriteReport(w io.Writer, report Report) error",
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := plDefinesReportWriter(tc.text); got != tc.want {
				t.Errorf("plDefinesReportWriter(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}
