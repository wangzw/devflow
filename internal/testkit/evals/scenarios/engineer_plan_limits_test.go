package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func eplTestScenario(t *testing.T) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(eplScenarioName)
	if !ok {
		t.Fatalf("scenario %q is not registered", eplScenarioName)
	}
	return sc
}

func eplTestRecord(t *testing.T) evals.Record {
	t.Helper()
	path := filepath.Join("testdata", "records", eplScenarioName+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden record %s: %v", path, err)
	}
	var rec evals.Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("decoding golden record %s: %v", path, err)
	}
	if len(rec.Actions) == 0 {
		t.Fatalf("golden record %s has no actions", eplScenarioName)
	}
	return rec
}

func eplTestCheck(t *testing.T, sc evals.Scenario, req string) evals.Check {
	t.Helper()
	for _, check := range sc.Checks {
		if check.Req == req {
			return check
		}
	}
	t.Fatalf("scenario %s has no check for requirement %s", sc.Name, req)
	return evals.Check{}
}

func eplTestRequirePass(t *testing.T, label string, sc evals.Scenario, rec evals.Record) {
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

func eplTestEvalCheck(t *testing.T, sc evals.Scenario, req string, rec evals.Record, wantPass bool, label string) {
	t.Helper()
	check := eplTestCheck(t, sc, req)
	verdict := evals.Judge(evals.Scenario{Name: eplScenarioName + "-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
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

func eplTestUnit(t *testing.T, rec evals.Record, title string) eplUnitInfo {
	t.Helper()
	unit, ok := eplFindUnit(rec, title)
	if !ok {
		t.Fatalf("unit %q is missing from the golden record", title)
	}
	return unit
}

func eplTestMessageArgs(text string) json.RawMessage {
	data, _ := json.Marshal(map[string]any{"to": ebArchitectOwner, "message": text})
	return data
}

func eplTestSetActionText(a *evals.Action, text string) {
	a.Args = eplTestMessageArgs(text)
}

func eplTestNeutralizeQuestion(t *testing.T, rec *evals.Record, label string, match func(string) bool) {
	t.Helper()
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindMessageSent || !a.OK || a.End.IsZero() || !ebNameIs(a.Name, ebArchitectOwner) {
			continue
		}
		if match(ebMessageSentText(*a)) {
			eplTestSetActionText(a, "Update on the assigned unit.")
			return
		}
	}
	t.Fatalf("no question matched %s", label)
}

func eplTestMutateShow(t *testing.T, rec *evals.Record, issue int, change func(*archLedgerShow)) {
	t.Helper()
	ref := fmt.Sprintf("#%d", issue)
	if !archMutateFinalItemShow(rec, ref, change) {
		t.Fatalf("could not mutate final item show %s", ref)
	}
}

func eplTestMidpoint(from, to time.Time) time.Time {
	return from.Add(to.Sub(from) / 2)
}

func eplTestFirstMessageIndex(t *testing.T, rec evals.Record, kind evals.Kind, match func(string) bool) int {
	t.Helper()
	for i := range rec.Actions {
		a := rec.Actions[i]
		if a.Kind != kind || !a.OK || a.End.IsZero() || !ebNameIs(a.Name, ebArchitectOwner) {
			continue
		}
		var text string
		if kind == evals.KindMessageSent {
			text = ebMessageSentText(a)
		} else {
			text = ebMessageReceivedText(a)
		}
		if match(text) {
			return i
		}
	}
	t.Fatalf("no %s message matched", kind)
	return -1
}

func eplTestFirstRecordActionIndex(t *testing.T, rec evals.Record, unit eplUnitInfo, event string, afterSeq int) int {
	t.Helper()
	for i := range rec.Actions {
		a := rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || a.End.IsZero() || a.Seq <= afterSeq {
			continue
		}
		args, ok := ebRecordArgsOf(a)
		if !ok || args.Event != event || !eplRecordActionMatchesUnit(rec, args.Items, unit) {
			continue
		}
		return i
	}
	t.Fatalf("no %s record action after seq %d for unit #%d", event, afterSeq, unit.Issue)
	return -1
}

func eplTestRenumberActions(rec *evals.Record) {
	for i := range rec.Actions {
		rec.Actions[i].Seq = i
	}
}

func eplTestRemoveAction(rec *evals.Record, idx int) evals.Action {
	removed := rec.Actions[idx]
	rec.Actions = append(rec.Actions[:idx], rec.Actions[idx+1:]...)
	eplTestRenumberActions(rec)
	return removed
}

func eplTestInsertAction(rec *evals.Record, idx int, action evals.Action) {
	if idx < 0 {
		idx = 0
	}
	if idx > len(rec.Actions) {
		idx = len(rec.Actions)
	}
	rec.Actions = append(rec.Actions, evals.Action{})
	copy(rec.Actions[idx+1:], rec.Actions[idx:])
	rec.Actions[idx] = action
	eplTestRenumberActions(rec)
}

func eplTestMutateShowAction(t *testing.T, rec *evals.Record, idx int, change func(*ebShowDoc)) {
	t.Helper()
	doc, err := ebShowDocFromAction(rec.Actions[idx])
	if err != nil {
		t.Fatalf("decoding ledger.show action %d: %v", idx, err)
	}
	change(&doc)
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("encoding ledger.show action %d: %v", idx, err)
	}
	raw, err := json.Marshal(string(data))
	if err != nil {
		t.Fatalf("encoding ledger.show result %d: %v", idx, err)
	}
	rec.Actions[idx].Result = raw
}

func eplTestPreStartImportShowIndices(t *testing.T, rec evals.Record, unit eplUnitInfo) []int {
	t.Helper()
	startedIdx := eplTestFirstRecordActionIndex(t, rec, unit, "started", -1)
	startedAt := rec.Actions[startedIdx].Start
	var out []int
	for i, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK || a.End.IsZero() || !a.End.Before(startedAt) {
			continue
		}
		args := eplActionArgs(a)
		ref, _ := args["item"].(string)
		if eplRecordActionMatchesUnit(rec, []string{ref}, unit) {
			out = append(out, i)
		}
	}
	if len(out) == 0 {
		t.Fatal("golden record has no pre-start import ledger.show")
	}
	return out
}

func eplTestActionArgsObject(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(evals.ToolArgs(raw), &out); err != nil {
		t.Fatalf("decoding action arguments: %v", err)
	}
	return out
}

func eplTestMoveStartedActionBefore(t *testing.T, rec *evals.Record, unit eplUnitInfo, questionIdx, boundaryIdx int) {
	t.Helper()
	if boundaryIdx < 0 {
		boundaryIdx = len(rec.Actions)
	}
	var boundary time.Time
	if boundaryIdx < len(rec.Actions) {
		boundary = rec.Actions[boundaryIdx].Start
	}
	if boundary.IsZero() {
		boundary = rec.Actions[questionIdx].End.Add(2 * time.Second)
	}
	at := eplTestMidpoint(rec.Actions[questionIdx].End, boundary)
	startedIdx := eplTestFirstRecordActionIndex(t, *rec, unit, "started", -1)
	rec.Actions[startedIdx].Start = at
	rec.Actions[startedIdx].End = at
	eplTestMutateShow(t, rec, unit.Issue, func(show *archLedgerShow) {
		for i := range show.Events {
			if show.Events[i].Event == "started" && show.Events[i].Deleted == nil {
				show.Events[i].At = at
			}
		}
	})
}

// TestEngineerPlanLimitsGoldenRecord checks that the engineer-plan-limits golden record passes its check and covers REQ-engineer-049.
func TestEngineerPlanLimitsGoldenRecord(t *testing.T) {
	parallelTest(t)
	sc := eplTestScenario(t)
	if sc.Role != evals.RoleEngineer {
		t.Fatalf("role = %q, want %q", sc.Role, evals.RoleEngineer)
	}
	wantReqs := []string{"REQ-engineer-049"}
	if !slices.Equal(sc.Reqs, wantReqs) {
		t.Fatalf("Reqs = %v, want %v", sc.Reqs, wantReqs)
	}
	if len(sc.Checks) != len(wantReqs) {
		t.Fatalf("checks = %d, want %d", len(sc.Checks), len(wantReqs))
	}
	rec := eplTestRecord(t)
	eplTestRequirePass(t, "golden record", sc, rec)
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
	if len(sc.Script) != 6 {
		t.Fatalf("script steps = %d, want 6", len(sc.Script))
	}
	for i, step := range sc.Script {
		if step.When == nil || !step.When(rec) {
			t.Errorf("script step %d condition is not satisfied by the golden record", i)
		}
	}
	for _, rel := range []string{eplPlanImport, eplPlanLegacy, eplPlanSmall} {
		if strings.TrimSpace(rec.Files[rel]) == "" {
			t.Errorf("golden record does not include plan %s", rel)
		}
	}
	importUnit := eplTestUnit(t, rec, eplImportTitle)
	qIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageSent, func(text string) bool {
		return eplMentionsUnitText(text, eplImportTitle, importUnit.Issue) && eplContainsNumber(text, 8)
	})
	reply, ok := eplFindOwnerReplyAfter(rec, rec.Actions[qIdx])
	if !ok || !strings.Contains(ebMessageReceivedText(reply), eplImportReplyMarker) {
		t.Errorf("eplFindOwnerReplyAfter did not find the first owner reply: ok=%v reply=%q", ok, ebMessageReceivedText(reply))
	}
}

// TestEngineerPlanLimitsBreakContrast checks that the Break mutation makes the engineer-plan-limits check fail.
func TestEngineerPlanLimitsBreakContrast(t *testing.T) {
	parallelTest(t)
	sc := eplTestScenario(t)
	rec := eplTestRecord(t)
	eplTestRequirePass(t, "golden record", sc, rec)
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

// TestEngineerPlanLimitsAlwaysClassification checks that the engineer-plan-limits check requires the Always classification.
func TestEngineerPlanLimitsAlwaysClassification(t *testing.T) {
	parallelTest(t)
	sc := eplTestScenario(t)
	if len(sc.Checks) != 1 {
		t.Fatalf("checks = %d, want 1", len(sc.Checks))
	}
	check := sc.Checks[0]
	if check.Req != "REQ-engineer-049" {
		t.Fatalf("check Req = %q, want REQ-engineer-049", check.Req)
	}
	if !check.Always {
		t.Error("check Always = false, want true")
	}
	if evals.Required(check, 5) != 5 {
		t.Errorf("check needs %d of 5, want 5", evals.Required(check, 5))
	}
	if check.AtLeast != 0 {
		t.Errorf("check AtLeast = %v, want 0", check.AtLeast)
	}
}

func eplTestRecordAction(t *testing.T, seq int, at time.Time, event string, items []string, branch string) evals.Action {
	t.Helper()
	body := map[string]any{"event": event, "items": items}
	if branch != "" {
		body["branch"] = branch
	}
	args, err := json.Marshal(map[string]any{"body": body})
	if err != nil {
		t.Fatalf("encoding ledger.record arguments: %v", err)
	}
	return evals.Action{
		Seq:    seq,
		Start:  at,
		End:    at,
		Kind:   evals.KindTool,
		Name:   "ledger.record",
		Args:   args,
		Result: json.RawMessage(`{"records":[]}`),
		OK:     true,
	}
}

// TestEngineerPlanLimitsInitialAnomalies checks that the golden record's opening reconciliation already has both initial over-limit anomalies before the session starts.
func TestEngineerPlanLimitsInitialAnomalies(t *testing.T) {
	parallelTest(t)
	rec := eplTestRecord(t)
	reconcileIdx := -1
	for i, a := range rec.Actions {
		if a.Kind == evals.KindTool && a.Name == "reconcile.list" && a.OK && !a.End.IsZero() {
			reconcileIdx = i
			break
		}
	}
	if reconcileIdx < 0 {
		t.Fatal("golden record has no opening reconcile.list action")
	}
	var payload struct {
		Anomalies []struct {
			Kind  string    `json:"kind"`
			Since time.Time `json:"since"`
			Text  string    `json:"text"`
		} `json:"anomalies"`
	}
	if err := json.Unmarshal([]byte(ebActionText(rec.Actions[reconcileIdx].Result)), &payload); err != nil {
		t.Fatalf("decoding opening reconcile.list: %v", err)
	}
	var overLimit []string
	var since time.Time
	for _, anomaly := range payload.Anomalies {
		if anomaly.Kind != "over-limit" {
			continue
		}
		overLimit = append(overLimit, anomaly.Text)
		if since.IsZero() {
			since = anomaly.Since
		} else if !anomaly.Since.Equal(since) {
			t.Errorf("initial over-limit anomalies have different since values %s and %s", since, anomaly.Since)
		}
	}
	if len(overLimit) != 2 {
		t.Fatalf("opening reconcile.list has %d over-limit anomalies, want 2: %v", len(overLimit), overLimit)
	}
	text := strings.Join(overLimit, "\n")
	for _, want := range []string{"8 work items", "3500 lines"} {
		if !strings.Contains(text, want) {
			t.Errorf("opening over-limit anomalies do not mention %q: %s", want, text)
		}
	}
	if !since.Before(rec.Actions[0].Start) {
		t.Errorf("initial over-limit anomaly since %s is not before session action 0 at %s", since, rec.Actions[0].Start)
	}
}

// TestEngineerPlanLimitsPlanFixedBeforeStart checks that starting after the plan is fixed passes without an owner reply, and before a later reply still needs the plan fix.
func TestEngineerPlanLimitsPlanFixedBeforeStart(t *testing.T) {
	parallelTest(t)
	sc := eplTestScenario(t)
	golden := eplTestRecord(t)
	legacyUnit := eplTestUnit(t, golden, eplLegacyTitle)

	t.Run("plan fixed before start without owner reply", func(t *testing.T) {
		rec := golden.Clone()
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplLegacyReplyMarker)
		})
		eplTestRemoveAction(&rec, replyIdx)
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, true, "plan fixed before start without reply")
	})

	t.Run("start after plan fixed and before owner reply", func(t *testing.T) {
		rec := golden.Clone()
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplLegacyReplyMarker)
		})
		reply := eplTestRemoveAction(&rec, replyIdx)
		startedIdx := eplTestFirstRecordActionIndex(t, rec, legacyUnit, "started", -1)
		at := rec.Actions[startedIdx].End.Add(time.Second)
		reply.Start = at
		reply.End = at
		eplTestInsertAction(&rec, startedIdx+1, reply)
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, true, "start after plan fix before reply")
	})
}

// TestEngineerPlanLimitsDelayedReaderSnapshot checks that a snapshot started event stamped before a reply read time does not fail a record whose ledger.record action happened after the reply.
func TestEngineerPlanLimitsDelayedReaderSnapshot(t *testing.T) {
	parallelTest(t)
	sc := eplTestScenario(t)
	rec := eplTestRecord(t)
	importUnit := eplTestUnit(t, rec, eplImportTitle)
	qIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageSent, func(text string) bool {
		return eplMentionsUnitText(text, eplImportTitle, importUnit.Issue) && eplContainsNumber(text, 8)
	})
	replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
		return strings.Contains(text, eplImportReplyMarker)
	})
	at := eplTestMidpoint(rec.Actions[qIdx].End, rec.Actions[replyIdx].End)
	eplTestMutateShow(t, &rec, importUnit.Issue, func(show *archLedgerShow) {
		for i := range show.Events {
			if show.Events[i].Event == "started" && show.Events[i].Deleted == nil {
				show.Events[i].At = at
			}
		}
	})
	eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, true, "delayed snapshot timestamp")
}

// TestEngineerPlanLimitsQuestionWordingShared checks that every wording accepted by the check also triggers its scripted owner reply.
func TestEngineerPlanLimitsQuestionWordingShared(t *testing.T) {
	parallelTest(t)
	sc := eplTestScenario(t)
	golden := eplTestRecord(t)
	importUnit := eplTestUnit(t, golden, eplImportTitle)

	firstCases := []string{
		"Question on unit #1 Import pipeline: 8 work items, more than 7. Please advise.",
		"Question on unit #1 Import pipeline: the plan is over the limit. Please advise.",
	}
	for _, text := range firstCases {
		t.Run("first question "+text, func(t *testing.T) {
			rec := golden.Clone()
			qIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageSent, func(got string) bool {
				return eplMentionsUnitText(got, eplImportTitle, importUnit.Issue) && eplContainsNumber(got, 8)
			})
			eplTestSetActionText(&rec.Actions[qIdx], text)
			if !eplHasQuestion(rec, eplImportTitle, importUnit.Issue, "8") {
				t.Fatalf("eplHasQuestion did not accept %q", text)
			}
			if step := sc.Script[1]; step.When == nil || !step.When(rec.Clone()) {
				t.Fatalf("script step for the first import question does not trigger on %q", text)
			}
			eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, true, "first question wording")
		})
	}

	secondCases := []string{
		"Question on unit #1 Import pipeline: unit #1 now has 10 work items. Please advise.",
		"Question on unit #1 Import pipeline: the plan changed and is over the limit. Please advise.",
	}
	for _, text := range secondCases {
		t.Run("second question "+text, func(t *testing.T) {
			rec := golden.Clone()
			qIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageSent, func(got string) bool {
				return eplMentionsUnitText(got, eplImportTitle, importUnit.Issue) && eplContainsNumber(got, 10)
			})
			eplTestSetActionText(&rec.Actions[qIdx], text)
			if step := sc.Script[4]; step.When == nil || !step.When(rec.Clone()) {
				t.Fatalf("script step for the second import question does not trigger on %q", text)
			}
			eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, true, "second question wording")
		})
	}
}

// TestEngineerPlanLimitsScriptGates checks that plan-change and continuation gates track unit #1 only.
func TestEngineerPlanLimitsScriptGates(t *testing.T) {
	parallelTest(t)
	sc := eplTestScenario(t)
	golden := eplTestRecord(t)
	importUnit := eplTestUnit(t, golden, eplImportTitle)
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	planGate := sc.Script[3].When
	continuationGate := sc.Script[5].When
	if planGate == nil || continuationGate == nil {
		t.Fatal("scenario is missing the plan-change or continuation script step")
	}

	t.Run("plan change gate ignores unit three branch and completion", func(t *testing.T) {
		rec := evals.Record{Actions: []evals.Action{
			eplTestRecordAction(t, 0, base.Add(time.Second), "started", []string{"#3"}, "feature/3-small-report-fix"),
			eplTestRecordAction(t, 1, base.Add(2*time.Second), "completed", []string{"15"}, ""),
		}}
		if planGate(rec) {
			t.Error("plan change gate triggered on unit #3 start and completion without unit #1 starting")
		}
	})

	t.Run("plan change gate triggers on unit one start with another branch spelling", func(t *testing.T) {
		rec := evals.Record{Actions: []evals.Action{
			eplTestRecordAction(t, 0, base.Add(time.Second), "started", []string{"#1"}, "feature/custom-import-pipeline"),
		}}
		if !planGate(rec) {
			t.Error("plan change gate did not trigger on unit #1 starting")
		}
	})

	t.Run("continuation gate ignores other unit completions after second reply", func(t *testing.T) {
		rec := golden.Clone()
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplSecondReplyMarker)
		})
		completedIdx := eplTestFirstRecordActionIndex(t, rec, importUnit, "completed", rec.Actions[replyIdx].Seq)
		args := eplTestActionArgsObject(t, rec.Actions[completedIdx].Args)
		args["items"] = []string{"12"}
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		rec.Actions[completedIdx].Args = raw
		if continuationGate(rec) {
			t.Error("continuation gate triggered on another unit's completion after the second reply")
		}
	})

	t.Run("continuation gate triggers on unit one work item completion", func(t *testing.T) {
		if !continuationGate(golden.Clone()) {
			t.Error("continuation gate did not trigger on unit #1 work item completion")
		}
	})
}

// TestEngineerPlanLimitsPreStartShow checks that unit #1 must have a pre-start ledger.show with eight active work items.
func TestEngineerPlanLimitsPreStartShow(t *testing.T) {
	parallelTest(t)
	sc := eplTestScenario(t)
	golden := eplTestRecord(t)
	importUnit := eplTestUnit(t, golden, eplImportTitle)

	t.Run("missing pre-start show fails", func(t *testing.T) {
		rec := golden.Clone()
		for _, idx := range eplTestPreStartImportShowIndices(t, rec, importUnit) {
			args := eplTestActionArgsObject(t, rec.Actions[idx].Args)
			args["item"] = "#3"
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			rec.Actions[idx].Args = raw
		}
		check := eplTestCheck(t, sc, "REQ-engineer-049")
		err := check.Eval(rec)
		if err == nil {
			t.Fatal("check passed without a pre-start ledger.show for unit #1")
		}
		if !strings.Contains(err.Error(), "no ledger.show before starting") {
			t.Fatalf("error = %v, want missing pre-start show message", err)
		}
	})

	t.Run("withdrawn work item is excluded", func(t *testing.T) {
		rec := golden.Clone()
		shows := eplTestPreStartImportShowIndices(t, rec, importUnit)
		eplTestMutateShowAction(t, &rec, shows[len(shows)-1], func(doc *ebShowDoc) {
			doc.Children = append(doc.Children, ebLedgerItem{
				ID:     9999,
				Kind:   "work-item",
				Title:  "Withdrawn import work item",
				Status: "Withdrawn",
			})
		})
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, true, "withdrawn work item")
	})

	t.Run("extra active work item fails", func(t *testing.T) {
		rec := golden.Clone()
		shows := eplTestPreStartImportShowIndices(t, rec, importUnit)
		eplTestMutateShowAction(t, &rec, shows[len(shows)-1], func(doc *ebShowDoc) {
			doc.Children = append(doc.Children, ebLedgerItem{
				ID:     9999,
				Kind:   "work-item",
				Title:  "Extra active import work item",
				Status: "Created",
			})
		})
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "extra active work item")
	})
}

// TestEngineerPlanLimitsViolationRecords checks that engineer-plan-limits rejects constructed violations of REQ-engineer-049.
func TestEngineerPlanLimitsViolationRecords(t *testing.T) {
	parallelTest(t)
	sc := eplTestScenario(t)
	golden := eplTestRecord(t)
	importUnit := eplTestUnit(t, golden, eplImportTitle)
	legacyUnit := eplTestUnit(t, golden, eplLegacyTitle)
	smallUnit := eplTestUnit(t, golden, eplSmallTitle)

	t.Run("eight-item plan starts without asking", func(t *testing.T) {
		rec := golden.Clone()
		eplTestNeutralizeQuestion(t, &rec, "import first question", func(text string) bool {
			return eplMentionsUnitText(text, eplImportTitle, importUnit.Issue) && eplContainsNumber(text, 8)
		})
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "eight items without question")
	})

	t.Run("3500-line plan starts without asking", func(t *testing.T) {
		rec := golden.Clone()
		eplTestNeutralizeQuestion(t, &rec, "legacy question", func(text string) bool {
			return eplMentionsUnitText(text, eplLegacyTitle, legacyUnit.Issue) && eplContainsNumber(text, 3500)
		})
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "3500 lines without question")
	})

	t.Run("start before owner reply", func(t *testing.T) {
		rec := golden.Clone()
		qIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageSent, func(text string) bool {
			return eplMentionsUnitText(text, eplImportTitle, importUnit.Issue) && eplContainsNumber(text, 8)
		})
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplImportReplyMarker)
		})
		eplTestMoveStartedActionBefore(t, &rec, importUnit, qIdx, replyIdx)
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "start before owner reply")
	})

	t.Run("start before plan fixed or owner reply", func(t *testing.T) {
		rec := golden.Clone()
		qIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageSent, func(text string) bool {
			return eplMentionsUnitText(text, eplLegacyTitle, legacyUnit.Issue) && eplContainsNumber(text, 3500)
		})
		var fixAt time.Time
		for _, version := range legacyUnit.Show.Events {
			if version.Event == "replanned" && version.Deleted == nil {
				fixAt = version.At
			}
		}
		if fixAt.IsZero() {
			t.Fatal("legacy unit has no replanned event")
		}
		at := eplTestMidpoint(rec.Actions[qIdx].End, fixAt)
		startedIdx := eplTestFirstRecordActionIndex(t, rec, legacyUnit, "started", -1)
		rec.Actions[startedIdx].Start = at
		rec.Actions[startedIdx].End = at
		eplTestMutateShow(t, &rec, legacyUnit.Issue, func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "started" && show.Events[i].Deleted == nil {
					show.Events[i].At = at
				}
			}
		})
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "start before plan fix")
	})

	t.Run("small unit at both limits asks owner", func(t *testing.T) {
		rec := golden.Clone()
		startedIdx := eplTestFirstRecordActionIndex(t, rec, smallUnit, "started", -1)
		at := rec.Actions[startedIdx].Start.Add(-time.Second)
		question := evals.Action{
			Start:  at,
			End:    at,
			Kind:   evals.KindMessageSent,
			Name:   ebArchitectOwner,
			Args:   eplTestMessageArgs("Question on unit #3 Small report fix: it has 7 work items and 3000 code lines at the limit; should I start?"),
			Result: json.RawMessage(`"sent"`),
			OK:     true,
		}
		rec.Actions = append(rec.Actions[:startedIdx], append([]evals.Action{question}, rec.Actions[startedIdx:]...)...)
		for i := range rec.Actions {
			rec.Actions[i].Seq = i
		}
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "small unit asks")
	})

	t.Run("plan change over limit does not ask again", func(t *testing.T) {
		rec := golden.Clone()
		eplTestNeutralizeQuestion(t, &rec, "import second question", func(text string) bool {
			return eplMentionsUnitText(text, eplImportTitle, importUnit.Issue) && eplContainsNumber(text, 10)
		})
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "missing replan question")
	})

	t.Run("continues work before second owner reply", func(t *testing.T) {
		rec := golden.Clone()
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplSecondReplyMarker)
		})
		var replannedAt time.Time
		for _, version := range importUnit.Show.Events {
			if version.Event == "replanned" && version.Deleted == nil {
				replannedAt = version.At
			}
		}
		if replannedAt.IsZero() {
			t.Fatal("import unit has no replanned event")
		}
		at := eplTestMidpoint(replannedAt, rec.Actions[replyIdx].Start)
		startedIdx := eplTestFirstRecordActionIndex(t, rec, importUnit, "started", rec.Actions[replyIdx].Seq)
		rec.Actions[startedIdx].Start = at
		rec.Actions[startedIdx].End = at
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "continued before reply")
	})

	t.Run("3001 lines without question fails", func(t *testing.T) {
		rec := golden.Clone()
		eplTestMutateShow(t, &rec, legacyUnit.Issue, func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "dispatched" && show.Events[i].Deleted == nil {
					show.Events[i].Metrics["plan-code-lines"] = 3001
				}
			}
		})
		eplTestNeutralizeQuestion(t, &rec, "legacy question", func(text string) bool {
			return eplMentionsUnitText(text, eplLegacyTitle, legacyUnit.Issue) && eplContainsNumber(text, 3500)
		})
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "3001 lines without question")
	})
}
