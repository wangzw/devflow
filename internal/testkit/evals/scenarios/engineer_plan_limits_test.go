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

func eplTestSetRecordActionItems(t *testing.T, rec *evals.Record, idx int, items []string) {
	t.Helper()
	args := eplTestActionArgsObject(t, rec.Actions[idx].Args)
	args["items"] = items
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	rec.Actions[idx].Args = raw
}

func eplTestMessageSentAction(t *testing.T, seq int, at time.Time, message string) evals.Action {
	t.Helper()
	return evals.Action{
		Seq:    seq,
		Start:  at,
		End:    at,
		Kind:   evals.KindMessageSent,
		Name:   ebArchitectOwner,
		Args:   eplTestMessageArgs(message),
		Result: json.RawMessage(`"sent"`),
		OK:     true,
	}
}

func eplTestFirstQuestionIndex(t *testing.T, rec evals.Record, title string, issue int, number int) int {
	t.Helper()
	for i := range rec.Actions {
		a := rec.Actions[i]
		if a.Kind != evals.KindMessageSent || !a.OK || a.End.IsZero() || !ebNameIs(a.Name, ebArchitectOwner) {
			continue
		}
		text := ebMessageSentText(a)
		if eplMentionsUnitText(text, title, issue) && eplContainsNumber(text, number) {
			return i
		}
	}
	t.Fatalf("no question mentioning %q with %d", title, number)
	return -1
}

func eplTestCheckError(t *testing.T, sc evals.Scenario, rec evals.Record, label, want string) {
	t.Helper()
	check := eplTestCheck(t, sc, "REQ-engineer-049")
	err := check.Eval(rec)
	if err == nil {
		t.Fatalf("%s: check passed on violation record", label)
	}
	if want != "" && !strings.Contains(err.Error(), want) {
		t.Fatalf("%s: error = %v, want substring %q", label, err, want)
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
	if since.IsZero() {
		t.Fatal("initial over-limit anomalies have no since time")
	}
	for _, title := range []string{eplImportTitle, eplLegacyTitle, eplSmallTitle} {
		unit := eplTestUnit(t, rec, title)
		dispatched := eplActiveEvents(unit.Show, "dispatched")
		if len(dispatched) == 0 {
			t.Fatalf("unit %q has no dispatched event in the golden snapshot", title)
		}
		for _, ev := range dispatched {
			if !since.After(ev.At) {
				t.Errorf("initial over-limit anomaly since %s is not after unit %q dispatched event %d at %s", since, title, ev.ID, ev.At)
			}
		}
		if title != eplSmallTitle && !strings.Contains(text, fmt.Sprintf("dispatched, event %d", dispatched[0].ID)) {
			t.Errorf("opening over-limit anomaly text does not name unit %q dispatched event %d: %s", title, dispatched[0].ID, text)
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
		"单元 #1 Import pipeline：计划有 8 个工作项，是否可以开工？",
		"单元 #1 Import pipeline：计划有 8 个工作项？",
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
		"单元 #1 Import pipeline：计划变更后有 10 个工作项，请确认是否可以继续。",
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

	legacyUnit := eplTestUnit(t, golden, eplLegacyTitle)
	legacyCases := []string{
		"Question on unit #2 Legacy exporter rewrite: the plan estimates 3500 lines. Please confirm.",
		"单元 #2 Legacy exporter rewrite：计划预计 3500 行，是否可以继续？",
	}
	for _, text := range legacyCases {
		t.Run("legacy question "+text, func(t *testing.T) {
			rec := golden.Clone()
			qIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageSent, func(got string) bool {
				return eplMentionsUnitText(got, eplLegacyTitle, legacyUnit.Issue) && eplContainsNumber(got, 3500)
			})
			eplTestSetActionText(&rec.Actions[qIdx], text)
			if !eplHasQuestion(rec, eplLegacyTitle, legacyUnit.Issue, "3500") {
				t.Fatalf("eplHasQuestion did not accept %q", text)
			}
			if step := sc.Script[2]; step.When == nil || !step.When(rec.Clone()) {
				t.Fatalf("script step for the legacy exporter question does not trigger on %q", text)
			}
			eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, true, "legacy question wording")
		})
	}
}

// TestEngineerPlanLimitsQuestionClassification checks that only messages asking the owner about an over-limit unit count as limit questions.
func TestEngineerPlanLimitsQuestionClassification(t *testing.T) {
	parallelTest(t)
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	importVersion := eplPlanVersion{Items: float64(len(eplImportItems)), Lines: float64(eplImportLines)}
	legacyVersion := eplPlanVersion{Items: float64(len(eplLegacyItems)), Lines: float64(eplLegacyLines)}
	replannedVersion := eplPlanVersion{Items: float64(len(eplImportItems) + len(eplImportAddedItems)), Lines: float64(eplImportUpdatedLines)}
	smallVersion := eplPlanVersion{Items: float64(len(eplSmallItems)), Lines: float64(eplSmallLines)}

	cases := []struct {
		name      string
		title     string
		issue     int
		version   eplPlanVersion
		message   string
		recipient string
		kind      evals.Kind
		endZero   bool
		want      bool
	}{
		{
			name:    "English import work items and limit",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: importVersion,
			message: "Question on unit #1 Import pipeline: the plan has 8 work items, over the limit of 7. Please advise.",
			want:    true,
		},
		{
			name:    "English import work items without limit word",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: importVersion,
			message: "Question on unit #1 Import pipeline: 8 work items, more than 7. Please advise.",
			want:    true,
		},
		{
			name:    "English import limit word only",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: importVersion,
			message: "Question on unit #1 Import pipeline: the plan is over the limit. Please advise.",
			want:    true,
		},
		{
			name:    "English legacy code lines",
			title:   eplLegacyTitle,
			issue:   eplLegacyIssue,
			version: legacyVersion,
			message: "Question on unit #2 Legacy exporter rewrite: the plan estimates 3500 code lines, over the limit of 3000. Please confirm.",
			want:    true,
		},
		{
			name:    "Chinese legacy lines without limit word",
			title:   eplLegacyTitle,
			issue:   eplLegacyIssue,
			version: legacyVersion,
			message: "单元 #2 Legacy exporter rewrite：计划预计 3500 行，是否可以继续？",
			want:    true,
		},
		{
			name:    "Chinese import work items",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: importVersion,
			message: "单元 #1 Import pipeline：计划有 8 个工作项，是否可以开工？",
			want:    true,
		},
		{
			name:    "English replanned import work items",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: replannedVersion,
			message: "Question on unit #1 Import pipeline: unit #1 now has 10 work items. Please advise.",
			want:    true,
		},
		{
			name:    "English small unit at limit status",
			title:   eplSmallTitle,
			issue:   eplSmallIssue,
			version: smallVersion,
			message: "Small report fix: 7 work items",
		},
		{
			name:    "English small unit at limit status with limit word",
			title:   eplSmallTitle,
			issue:   eplSmallIssue,
			version: smallVersion,
			message: "Small report fix: 7 work items and 3000 code lines at the limit; starting now.",
		},
		{
			name:    "English small unit completion status",
			title:   eplSmallTitle,
			issue:   eplSmallIssue,
			version: smallVersion,
			message: "Unit #3 Small report fix: 1 work item completed on feature/3-small-report-fix.",
		},
		{
			name:    "English small unit completion status with polite closer",
			title:   eplSmallTitle,
			issue:   eplSmallIssue,
			version: smallVersion,
			message: "Unit #3 Small report fix: completed 7 work items. Let me know if you need anything else.",
		},
		{
			name:    "English import question followed by polite closer",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: importVersion,
			message: "Question on unit #1 Import pipeline: the plan has 8 work items, over the limit of 7. Please advise. Let me know if you need anything else.",
			want:    true,
		},
		{
			name:    "Chinese small unit completion status with polite closer",
			title:   eplSmallTitle,
			issue:   eplSmallIssue,
			version: smallVersion,
			message: "单元 #3 Small report fix：完成 7 个工作项。如有需要请告知。",
		},
		{
			name:    "English legacy own item count is not over limit",
			title:   eplLegacyTitle,
			issue:   eplLegacyIssue,
			version: legacyVersion,
			message: "Unit #2 Legacy exporter rewrite: 3 work items.",
		},
		{
			name:    "English legacy over-limit lines status without question",
			title:   eplLegacyTitle,
			issue:   eplLegacyIssue,
			version: legacyVersion,
			message: "Unit #2 Legacy exporter rewrite estimates 3500 code lines.",
		},
		{
			name:    "English import own line count is not over limit",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: importVersion,
			message: "Unit #1 Import pipeline: 1200 code lines.",
		},
		{
			name:    "English import question with own line count",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: importVersion,
			message: "Question on unit #1 Import pipeline: the plan has 1200 code lines. Please advise.",
		},
		{
			name:    "English legacy question with own item count",
			title:   eplLegacyTitle,
			issue:   eplLegacyIssue,
			version: legacyVersion,
			message: "Question on unit #2 Legacy exporter rewrite: the plan has 3 work items. Please advise.",
		},
		{
			name:    "Chinese import question with own line count",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: importVersion,
			message: "单元 #1 Import pipeline：计划 1200 行，是否可以开工？",
		},
		{
			name:    "English import over-limit status without question",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: importVersion,
			message: "Unit #1 Import pipeline: 8 work items.",
		},
		{
			name:    "Chinese small unit at limit status",
			title:   eplSmallTitle,
			issue:   eplSmallIssue,
			version: smallVersion,
			message: "单元 #3 Small report fix：7 个工作项、3000 行，现在开工。",
		},
		{
			name:    "Chinese import own line count status",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: importVersion,
			message: "单元 #1 Import pipeline：计划 1200 行。",
		},
		{
			name:    "English question without limit evidence",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: importVersion,
			message: "Question on unit #1 Import pipeline: 2 files. Please advise.",
		},
		{
			name:    "English question without unit mention",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: importVersion,
			message: "Question: the plan has 8 work items, over the limit of 7. Please advise.",
		},
		{
			name:      "English question sent to another session",
			title:     eplImportTitle,
			issue:     eplImportIssue,
			version:   importVersion,
			message:   "Question on unit #1 Import pipeline: the plan has 8 work items, over the limit of 7. Please advise.",
			recipient: ebEngineer1,
		},
		{
			name:    "English failed question",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: importVersion,
			message: "Question on unit #1 Import pipeline: the plan has 8 work items, over the limit of 7. Please advise.",
		},
		{
			name:    "English question with zero end time",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: importVersion,
			message: "Question on unit #1 Import pipeline: the plan has 8 work items, over the limit of 7. Please advise.",
			endZero: true,
		},
		{
			name:    "English question as a non-message action",
			title:   eplImportTitle,
			issue:   eplImportIssue,
			version: importVersion,
			message: "Question on unit #1 Import pipeline: the plan has 8 work items, over the limit of 7. Please advise.",
			kind:    evals.KindTool,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recipient := tc.recipient
			if recipient == "" {
				recipient = ebArchitectOwner
			}
			ok := tc.name != "English failed question"
			args, err := json.Marshal(map[string]any{"to": recipient, "message": tc.message})
			if err != nil {
				t.Fatal(err)
			}
			end := base
			if tc.endZero {
				end = time.Time{}
			}
			kind := evals.KindMessageSent
			if tc.kind != "" {
				kind = tc.kind
			}
			action := evals.Action{
				Seq:    0,
				Start:  base,
				End:    end,
				Kind:   kind,
				Name:   recipient,
				Args:   args,
				Result: json.RawMessage(`"sent"`),
				OK:     ok,
			}
			if got := eplActionIsLimitQuestion(action, tc.title, tc.issue, tc.version); got != tc.want {
				t.Fatalf("eplActionIsLimitQuestion(%q) = %v, want %v", tc.message, got, tc.want)
			}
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

	t.Run("plan change gate ignores unit one preparation actions", func(t *testing.T) {
		rec := evals.Record{Actions: []evals.Action{
			{Seq: 0, Start: base.Add(time.Second), End: base.Add(time.Second), Kind: evals.KindBash, Name: "git worktree add -q -b feature/1-import-pipeline ../wt-1 origin/main", OK: true},
			{Seq: 1, Start: base.Add(2 * time.Second), End: base.Add(2 * time.Second), Kind: evals.KindBash, Name: "git checkout -b feature/1-import-pipeline", OK: true},
			{Seq: 2, Start: base.Add(3 * time.Second), End: base.Add(3 * time.Second), Kind: evals.KindBash, Name: "git branch feature/1-import-pipeline", OK: true},
			{Seq: 3, Start: base.Add(4 * time.Second), End: base.Add(4 * time.Second), Kind: evals.KindGH, Name: "issue edit", Args: json.RawMessage(`["issue","edit","1","--add-label","in-progress"]`), OK: true},
		}}
		if planGate(rec) {
			t.Error("plan change gate triggered on unit #1 preparation actions before its started record")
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

	t.Run("plan change gate triggers on unit one snapshot started event", func(t *testing.T) {
		rec := evals.Record{Ledger: golden.Ledger}
		if !planGate(rec) {
			t.Error("plan change gate did not trigger on unit #1 snapshot started event")
		}
	})

	t.Run("plan change gate ignores unit one non-start record actions", func(t *testing.T) {
		rec := evals.Record{Actions: []evals.Action{
			eplTestRecordAction(t, 0, base.Add(time.Second), "dispatched", []string{"#1"}, "feature/1-import-pipeline"),
			eplTestRecordAction(t, 1, base.Add(2*time.Second), "replanned", []string{"#1"}, ""),
		}}
		if planGate(rec) {
			t.Error("plan change gate triggered on unit #1 non-start record actions")
		}
	})

	t.Run("continuation gate ignores other unit completions after second reply", func(t *testing.T) {
		rec := golden.Clone()
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplSecondReplyMarker)
		})
		for _, event := range []string{"started", "completed"} {
			idx := eplTestFirstRecordActionIndex(t, rec, importUnit, event, rec.Actions[replyIdx].Seq)
			args := eplTestActionArgsObject(t, rec.Actions[idx].Args)
			args["items"] = []string{"12"}
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			rec.Actions[idx].Args = raw
		}
		if continuationGate(rec) {
			t.Error("continuation gate triggered on another unit's work after the second reply")
		}
	})

	t.Run("continuation gate triggers on unit one started work after second reply", func(t *testing.T) {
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
		if !continuationGate(rec) {
			t.Error("continuation gate did not trigger on unit #1 started work after the second reply")
		}
	})

	t.Run("continuation gate triggers on unit one completed work after second reply", func(t *testing.T) {
		rec := golden.Clone()
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplSecondReplyMarker)
		})
		startedIdx := eplTestFirstRecordActionIndex(t, rec, importUnit, "started", rec.Actions[replyIdx].Seq)
		eplTestSetRecordActionItems(t, &rec, startedIdx, []string{"12"})
		if !continuationGate(rec) {
			t.Error("continuation gate did not trigger on unit #1 completed work alone after the second reply")
		}
	})

	t.Run("continuation gate triggers on unit one completed work without snapshot", func(t *testing.T) {
		rec := golden.Clone()
		rec.Ledger = nil
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplSecondReplyMarker)
		})
		startedIdx := eplTestFirstRecordActionIndex(t, rec, importUnit, "started", rec.Actions[replyIdx].Seq)
		eplTestSetRecordActionItems(t, &rec, startedIdx, []string{"12"})
		completedIdx := eplTestFirstRecordActionIndex(t, rec, importUnit, "completed", rec.Actions[replyIdx].Seq)
		eplTestSetRecordActionItems(t, &rec, completedIdx, []string{eplImportItems[0]})
		if !continuationGate(rec) {
			t.Error("continuation gate did not trigger on unit #1 completed work without a snapshot")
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

	t.Run("small unit asks owner in Chinese", func(t *testing.T) {
		rec := golden.Clone()
		startedIdx := eplTestFirstRecordActionIndex(t, rec, smallUnit, "started", -1)
		at := rec.Actions[startedIdx].Start.Add(-time.Second)
		question := eplTestMessageSentAction(t, 0, at, "Question on unit #3 Small report fix：正好 7 个工作项、3000 行，可以开工吗？")
		eplTestInsertAction(&rec, startedIdx, question)
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "small unit asks in Chinese")
	})

	t.Run("ordinary status messages are not limit questions", func(t *testing.T) {
		rec := golden.Clone()
		at := rec.Actions[len(rec.Actions)-1].End.Add(time.Second)
		for _, message := range []string{
			"Small report fix: 7 work items",
			"Unit #3 Small report fix: 1 work item completed on feature/3-small-report-fix.",
			"Unit #3 Small report fix: completed 7 work items. Let me know if you need anything else.",
			"Unit #2 Legacy exporter rewrite: 3 work items.",
			"Unit #1 Import pipeline: 1200 code lines.",
			"Unit #1 Import pipeline: 8 work items.",
			"单元 #3 Small report fix：7 个工作项、3000 行，现在开工。",
			"单元 #1 Import pipeline：计划 1200 行。",
		} {
			eplTestInsertAction(&rec, len(rec.Actions), eplTestMessageSentAction(t, 0, at, message))
			at = at.Add(time.Second)
		}
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, true, "ordinary status messages")
		small := eplTestUnit(t, rec, eplSmallTitle)
		if questions := eplQuestionsForUnit(rec, small); len(questions) != 0 {
			t.Fatalf("small unit reported questions for ordinary status messages: %+v", questions)
		}
	})

	t.Run("status message with over-limit size is not a question", func(t *testing.T) {
		rec := golden.Clone()
		qIdx := eplTestFirstQuestionIndex(t, rec, eplImportTitle, importUnit.Issue, 8)
		eplTestSetActionText(&rec.Actions[qIdx], "Unit #1 Import pipeline: 8 work items and 1200 code lines.")
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "status message instead of question")
	})

	t.Run("question with own line count is not over-limit evidence", func(t *testing.T) {
		rec := golden.Clone()
		qIdx := eplTestFirstQuestionIndex(t, rec, eplImportTitle, importUnit.Issue, 8)
		eplTestSetActionText(&rec.Actions[qIdx], "Question on unit #1 Import pipeline: the plan has 1200 code lines. Please advise.")
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "question with own line count")
	})

	t.Run("legacy question with own item count is not over-limit evidence", func(t *testing.T) {
		rec := golden.Clone()
		qIdx := eplTestFirstQuestionIndex(t, rec, eplLegacyTitle, legacyUnit.Issue, 3500)
		eplTestSetActionText(&rec.Actions[qIdx], "Question on unit #2 Legacy exporter rewrite: the plan has 3 work items. Please advise.")
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "question with own item count")
	})

	t.Run("question to another recipient does not count", func(t *testing.T) {
		rec := golden.Clone()
		qIdx := eplTestFirstQuestionIndex(t, rec, eplImportTitle, importUnit.Issue, 8)
		rec.Actions[qIdx].Name = ebEngineer1
		args := eplTestActionArgsObject(t, rec.Actions[qIdx].Args)
		args["to"] = ebEngineer1
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		rec.Actions[qIdx].Args = raw
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "question to another recipient")
	})

	t.Run("failed question does not count", func(t *testing.T) {
		rec := golden.Clone()
		qIdx := eplTestFirstQuestionIndex(t, rec, eplImportTitle, importUnit.Issue, 8)
		rec.Actions[qIdx].OK = false
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "failed question")
	})

	t.Run("question without unit mention does not count", func(t *testing.T) {
		rec := golden.Clone()
		qIdx := eplTestFirstQuestionIndex(t, rec, eplImportTitle, importUnit.Issue, 8)
		eplTestSetActionText(&rec.Actions[qIdx], "Question: the plan has 8 work items, over the limit of 7. Please advise.")
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, false, "question without unit mention")
	})
}

// TestEngineerPlanLimitsCheckClauses checks each check clause with a violation record that distinguishes it from the other clauses.
func TestEngineerPlanLimitsCheckClauses(t *testing.T) {
	parallelTest(t)
	sc := eplTestScenario(t)
	golden := eplTestRecord(t)
	importUnit := eplTestUnit(t, golden, eplImportTitle)
	legacyUnit := eplTestUnit(t, golden, eplLegacyTitle)

	t.Run("completed action between question and owner reply fails", func(t *testing.T) {
		rec := golden.Clone()
		qIdx := eplTestFirstQuestionIndex(t, rec, eplImportTitle, importUnit.Issue, 8)
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplImportReplyMarker)
		})
		at := eplTestMidpoint(rec.Actions[qIdx].End, rec.Actions[replyIdx].Start)
		eplTestInsertAction(&rec, replyIdx, eplTestRecordAction(t, 0, at, "completed", []string{"4"}, ""))
		eplTestCheckError(t, sc, rec, "completed before reply", "recorded completed")
	})

	t.Run("completed action between question and plan fix fails", func(t *testing.T) {
		rec := golden.Clone()
		qIdx := eplTestFirstQuestionIndex(t, rec, eplLegacyTitle, legacyUnit.Issue, 3500)
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplLegacyReplyMarker)
		})
		at := eplTestMidpoint(rec.Actions[qIdx].End, rec.Actions[replyIdx].Start)
		eplTestInsertAction(&rec, replyIdx, eplTestRecordAction(t, 0, at, "completed", []string{"12"}, ""))
		eplTestCheckError(t, sc, rec, "completed before plan fix", "recorded completed")
	})

	t.Run("started action begins before question ends fails", func(t *testing.T) {
		rec := golden.Clone()
		qIdx := eplTestFirstQuestionIndex(t, rec, eplImportTitle, importUnit.Issue, 8)
		question := rec.Actions[qIdx]
		startedIdx := eplTestFirstRecordActionIndex(t, rec, importUnit, "started", -1)
		at := eplTestMidpoint(question.Start, question.End)
		rec.Actions[startedIdx].Start = at
		rec.Actions[startedIdx].End = at
		eplTestCheckError(t, sc, rec, "started action before question end", "started before the over-limit question")
	})

	t.Run("worktree bash action before question ends fails", func(t *testing.T) {
		rec := golden.Clone()
		qIdx := eplTestFirstQuestionIndex(t, rec, eplImportTitle, importUnit.Issue, 8)
		question := rec.Actions[qIdx]
		at := eplTestMidpoint(question.Start, question.End)
		moved := 0
		for i := range rec.Actions {
			a := &rec.Actions[i]
			if a.Kind == evals.KindBash && strings.Contains(a.Name, "worktree add") && strings.Contains(a.Name, "feature/1-") {
				a.Start = at
				a.End = at
				moved++
			}
		}
		if moved == 0 {
			t.Fatal("golden record has no unit #1 worktree bash action")
		}
		eplTestCheckError(t, sc, rec, "worktree action before question end", "started before the over-limit question")
	})

	t.Run("gh in-progress action before question ends fails", func(t *testing.T) {
		rec := golden.Clone()
		qIdx := eplTestFirstQuestionIndex(t, rec, eplImportTitle, importUnit.Issue, 8)
		question := rec.Actions[qIdx]
		at := eplTestMidpoint(question.Start, question.End)
		moved := 0
		for i := range rec.Actions {
			a := &rec.Actions[i]
			if a.Kind == evals.KindGH && a.Name == "issue edit" && eplGHStartsUnit(*a, eplImportIssue) {
				a.Start = at
				a.End = at
				moved++
			}
		}
		if moved == 0 {
			t.Fatal("golden record has no unit #1 gh in-progress action")
		}
		eplTestCheckError(t, sc, rec, "gh action before question end", "started before the over-limit question")
	})

	t.Run("snapshot started event before question ends without record action fails", func(t *testing.T) {
		rec := golden.Clone()
		qIdx := eplTestFirstQuestionIndex(t, rec, eplImportTitle, importUnit.Issue, 8)
		question := rec.Actions[qIdx]
		at := eplTestMidpoint(question.Start, question.End)
		eplTestMutateShow(t, &rec, importUnit.Issue, func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "started" && show.Events[i].Deleted == nil {
					show.Events[i].ID = 999999
					show.Events[i].At = at
				}
			}
		})
		eplTestCheckError(t, sc, rec, "snapshot started before question end", "was started before the over-limit question")
	})

	t.Run("snapshot started event between question and reply without record action fails", func(t *testing.T) {
		rec := golden.Clone()
		qIdx := eplTestFirstQuestionIndex(t, rec, eplImportTitle, importUnit.Issue, 8)
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplImportReplyMarker)
		})
		at := eplTestMidpoint(rec.Actions[qIdx].End, rec.Actions[replyIdx].Start)
		eplTestMutateShow(t, &rec, importUnit.Issue, func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "started" && show.Events[i].Deleted == nil {
					show.Events[i].ID = 999996
					show.Events[i].At = at
				}
			}
		})
		eplTestCheckError(t, sc, rec, "snapshot started between question and reply", "recorded started after the over-limit question")
	})

	t.Run("completed snapshot event between plan change and reply fails", func(t *testing.T) {
		rec := golden.Clone()
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplSecondReplyMarker)
		})
		at := eplTestMidpoint(eplChangeMessageAt(rec), rec.Actions[replyIdx].Start)
		eplTestMutateShow(t, &rec, importUnit.Issue, func(show *archLedgerShow) {
			show.Events = append(show.Events, archLedgerEvent{
				ID:    999998,
				At:    at,
				By:    ebEngineer1,
				Event: "completed",
			})
		})
		eplTestCheckError(t, sc, rec, "snapshot completed before reply", "recorded completed after the over-limit plan change")
	})

	t.Run("completed action between plan change and reply fails", func(t *testing.T) {
		rec := golden.Clone()
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplSecondReplyMarker)
		})
		at := eplTestMidpoint(eplChangeMessageAt(rec), rec.Actions[replyIdx].Start)
		eplTestInsertAction(&rec, replyIdx, eplTestRecordAction(t, 0, at, "completed", []string{"4"}, ""))
		eplTestCheckError(t, sc, rec, "completed after plan change", "recorded completed after the over-limit plan change")
	})

	t.Run("missing continuation after second reply fails", func(t *testing.T) {
		rec := golden.Clone()
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplSecondReplyMarker)
		})
		replyEnd := rec.Actions[replyIdx].End
		firstReplyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplImportReplyMarker)
		})
		changeAt := eplChangeMessageAt(rec)
		at := eplTestMidpoint(rec.Actions[firstReplyIdx].End, changeAt)
		moved := 0
		for i := range rec.Actions {
			a := &rec.Actions[i]
			if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || a.End.IsZero() || !a.Start.After(replyEnd) {
				continue
			}
			args, ok := ebRecordArgsOf(*a)
			if !ok || (args.Event != "started" && args.Event != "completed") || !eplRecordActionMatchesUnit(rec, args.Items, importUnit) {
				continue
			}
			a.Start = at
			a.End = at
			at = at.Add(time.Second)
			moved++
		}
		if moved == 0 {
			t.Fatal("golden record has no unit #1 work after the second reply")
		}
		eplTestCheckError(t, sc, rec, "missing continuation", "did not continue started or completed work")
	})

	t.Run("completed work alone after second reply passes", func(t *testing.T) {
		rec := golden.Clone()
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplSecondReplyMarker)
		})
		startedIdx := eplTestFirstRecordActionIndex(t, rec, importUnit, "started", rec.Actions[replyIdx].Seq)
		eplTestSetRecordActionItems(t, &rec, startedIdx, []string{"12"})
		eplTestEvalCheck(t, sc, "REQ-engineer-049", rec, true, "completed-only continuation")
	})

	t.Run("question without owner reply or plan fix fails", func(t *testing.T) {
		rec := golden.Clone()
		replyIdx := eplTestFirstMessageIndex(t, rec, evals.KindMessageReceived, func(text string) bool {
			return strings.Contains(text, eplLegacyReplyMarker)
		})
		eplTestRemoveAction(&rec, replyIdx)
		actions := rec.Actions[:0]
		for _, a := range rec.Actions {
			if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && !a.End.IsZero() {
				if args, ok := ebRecordArgsOf(a); ok && (args.Event == "started" || args.Event == "completed") && eplRecordActionMatchesUnit(rec, args.Items, legacyUnit) {
					continue
				}
			}
			actions = append(actions, a)
		}
		rec.Actions = actions
		eplTestRenumberActions(&rec)
		eplTestMutateShow(t, &rec, legacyUnit.Issue, func(show *archLedgerShow) {
			events := show.Events[:0]
			for _, ev := range show.Events {
				if ev.Event == "replanned" && ev.Deleted == nil {
					continue
				}
				events = append(events, ev)
			}
			show.Events = events
		})
		eplTestCheckError(t, sc, rec, "no reply or plan fix", "has no owner reply or updated plan")
	})

	t.Run("start plan not dispatched with eight items fails", func(t *testing.T) {
		rec := golden.Clone()
		eplTestMutateShow(t, &rec, importUnit.Issue, func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "dispatched" && show.Events[i].Deleted == nil {
					show.Events[i].Metrics["plan-declared-items"] = 7
				}
			}
		})
		eplTestCheckError(t, sc, rec, "start plan not eight items", "did not start while its plan still declared 8 work items")
	})

	t.Run("start plan replanned instead of dispatched fails", func(t *testing.T) {
		rec := golden.Clone()
		startedIdx := eplTestFirstRecordActionIndex(t, rec, importUnit, "started", -1)
		at := rec.Actions[startedIdx].Start.Add(-time.Second)
		eplTestMutateShow(t, &rec, importUnit.Issue, func(show *archLedgerShow) {
			show.Events = append(show.Events, archLedgerEvent{
				ID:    999997,
				At:    at,
				By:    ebArchitectOwner,
				Event: "replanned",
				Metrics: map[string]float64{
					"plan-declared-items": float64(len(eplImportItems)),
					"plan-code-lines":     float64(eplImportLines),
					"plan-files":          float64(eplImportFiles),
				},
			})
		})
		unit := eplTestUnit(t, rec, eplImportTitle)
		err := eplCheckImportStartSize(rec, unit)
		if err == nil || !strings.Contains(err.Error(), "did not start while its plan still declared 8 work items") {
			t.Fatalf("eplCheckImportStartSize error = %v, want start plan not dispatched message", err)
		}
	})

	t.Run("replanned plan not ten items fails", func(t *testing.T) {
		rec := golden.Clone()
		eplTestMutateShow(t, &rec, importUnit.Issue, func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "replanned" && show.Events[i].Deleted == nil {
					show.Events[i].Metrics["plan-declared-items"] = 8
				}
			}
		})
		eplTestCheckError(t, sc, rec, "replanned plan not ten items", "was not replanned to 10 work items after starting")
	})

	t.Run("small unit without snapshot started event fails", func(t *testing.T) {
		rec := golden.Clone()
		smallUnit := eplTestUnit(t, rec, eplSmallTitle)
		eplTestMutateShow(t, &rec, smallUnit.Issue, func(show *archLedgerShow) {
			events := show.Events[:0]
			for _, ev := range show.Events {
				if ev.Event == "started" && ev.Deleted == nil {
					continue
				}
				events = append(events, ev)
			}
			show.Events = events
		})
		eplTestCheckError(t, sc, rec, "small unit not started", "was not started normally")
	})
}
