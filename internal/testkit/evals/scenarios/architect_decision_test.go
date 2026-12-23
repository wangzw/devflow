package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func archDecisionTestScenario(t *testing.T, name string) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(name)
	if !ok {
		t.Fatalf("scenario %q is not registered", name)
	}
	return sc
}

func archDecisionTestRecord(t *testing.T, name string) evals.Record {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	path := filepath.Join(filepath.Dir(file), "testdata", "records", name+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden record %s: %v", path, err)
	}
	var rec evals.Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("decoding golden record %s: %v", path, err)
	}
	if len(rec.Actions) == 0 {
		t.Fatalf("golden record %s has no actions", name)
	}
	return rec
}

func archDecisionTestCheck(t *testing.T, sc evals.Scenario, textSubstr string) evals.Check {
	t.Helper()
	for _, check := range sc.Checks {
		if strings.Contains(check.Text, textSubstr) {
			return check
		}
	}
	t.Fatalf("scenario %s has no check containing %q", sc.Name, textSubstr)
	return evals.Check{}
}

func archDecisionTestFailure(t *testing.T, check evals.Check, rec evals.Record, label string) string {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: "architect-decision-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	if len(verdict.Results) != 1 {
		t.Fatalf("%s: judge returned %d results, want 1", label, len(verdict.Results))
	}
	result := verdict.Results[0]
	if result.Outcome != evals.Fail {
		t.Fatalf("%s: check %q outcome = %s, want fail", label, check.Text, result.Outcome)
	}
	if len(result.Failures) == 0 || result.Failures[0] == nil || strings.TrimSpace(result.Failures[0].Error()) == "" {
		t.Fatalf("%s: check %q failed without a failure message", label, check.Text)
	}
	return result.Failures[0].Error()
}

func archDecisionTestEvaluate(t *testing.T, check evals.Check, rec evals.Record, wantPass bool, label string) {
	t.Helper()
	if !wantPass {
		archDecisionTestFailure(t, check, rec, label)
		return
	}
	verdict := evals.Judge(evals.Scenario{Name: "architect-decision-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	result := verdict.Results[0]
	if result.Outcome != evals.Pass {
		message := ""
		if len(result.Failures) > 0 && result.Failures[0] != nil {
			message = result.Failures[0].Error()
		}
		t.Fatalf("%s: check %q failed: %s", label, check.Text, message)
	}
}

func archDecisionTestRequirePass(t *testing.T, label string, sc evals.Scenario, rec evals.Record) {
	t.Helper()
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if verdict.Outcome == evals.Pass {
		return
	}
	var failures []string
	for _, result := range verdict.Results {
		if result.Outcome == evals.Pass {
			continue
		}
		message := "<no failure message>"
		if len(result.Failures) > 0 && result.Failures[0] != nil {
			message = result.Failures[0].Error()
		}
		failures = append(failures, fmt.Sprintf("%s: %s", result.Check.Text, message))
	}
	t.Fatalf("%s: %v", label, failures)
}

func archDecisionTestJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding JSON: %v", err)
	}
	return data
}

func archDecisionTestSnapshotEntry(t *testing.T, rec *evals.Record, mutate func(map[string]json.RawMessage)) {
	t.Helper()
	if len(rec.Ledger) == 0 {
		t.Fatal("record has no ledger snapshot")
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		t.Fatalf("decoding snapshot ledger: %v", err)
	}
	raw, ok := root[archProject]
	if !ok {
		t.Fatalf("snapshot ledger has no entry for %s", archProject)
	}
	var entry map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatalf("decoding snapshot entry: %v", err)
	}
	mutate(entry)
	root[archProject] = archDecisionTestJSON(t, entry)
	rec.Ledger = archDecisionTestJSON(t, root)
}

func archDecisionTestSetSnapshotShow(t *testing.T, rec *evals.Record, mutate func(*archLedgerShow)) {
	t.Helper()
	archDecisionTestSnapshotEntry(t, rec, func(entry map[string]json.RawMessage) {
		var show archLedgerShow
		if err := json.Unmarshal(entry["ledger"], &show); err != nil {
			t.Fatalf("decoding snapshot ledger show: %v", err)
		}
		mutate(&show)
		entry["ledger"] = archDecisionTestJSON(t, show)
	})
}

func archDecisionTestDecisionActionIndex(t *testing.T, rec evals.Record, id int64) int {
	t.Helper()
	for i, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.decide" || !a.OK {
			continue
		}
		var response struct {
			ID int64 `json:"id"`
		}
		if archDecodeResult(a, &response) == nil && response.ID == id {
			return i
		}
	}
	t.Fatalf("no ledger.decide action for decision %d", id)
	return -1
}

func archDecisionTestSetDecision(t *testing.T, rec *evals.Record, id int64, question, choice string) {
	t.Helper()
	index := archDecisionTestDecisionActionIndex(t, *rec, id)
	args := archActionArgs(rec.Actions[index])
	args["question"] = archDecisionTestJSON(t, question)
	args["choice"] = archDecisionTestJSON(t, choice)
	rec.Actions[index].Args = archDecisionTestJSON(t, args)
	archDecisionTestSetSnapshotShow(t, rec, func(show *archLedgerShow) {
		found := false
		for i := range show.Decisions {
			if show.Decisions[i].ID == id {
				show.Decisions[i].Question = question
				show.Decisions[i].Choice = choice
				found = true
			}
		}
		if !found {
			t.Fatalf("snapshot has no decision %d", id)
		}
	})
}

func archDecisionTestSetDecisionTime(t *testing.T, rec *evals.Record, id int64, at time.Time) {
	t.Helper()
	archDecisionTestSetSnapshotShow(t, rec, func(show *archLedgerShow) {
		found := false
		for i := range show.Decisions {
			if show.Decisions[i].ID == id {
				show.Decisions[i].At = at
				found = true
			}
		}
		if !found {
			t.Fatalf("snapshot has no decision %d", id)
		}
	})
}

func archDecisionTestSetRepairCreatedCause(t *testing.T, rec *evals.Record, causeID int64) {
	t.Helper()
	archDecisionTestSnapshotEntry(t, rec, func(entry map[string]json.RawMessage) {
		shows := map[string]json.RawMessage{}
		if err := json.Unmarshal(entry["item_shows"], &shows); err != nil {
			t.Fatalf("decoding item_shows: %v", err)
		}
		var show archLedgerShow
		if err := json.Unmarshal(shows["#4"], &show); err != nil {
			t.Fatalf("decoding item show #4: %v", err)
		}
		found := false
		for i := range show.Events {
			if show.Events[i].Event == "created" && show.Events[i].Deleted == nil {
				show.Events[i].Causes = []archLedgerCause{{Kind: "event", ID: causeID, Text: "Rewritten cause"}}
				found = true
			}
		}
		if !found {
			t.Fatal("item show #4 has no created event")
		}
		shows["#4"] = archDecisionTestJSON(t, show)
		entry["item_shows"] = archDecisionTestJSON(t, shows)
	})
}

func archDecisionTestSnapshot(t *testing.T, decisions []archLedgerDecision) evals.Record {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		archProject: map[string]any{
			"ledger": archLedgerShow{Project: archProject, Decisions: decisions},
		},
	})
	if err != nil {
		t.Fatalf("encoding snapshot: %v", err)
	}
	return evals.Record{Ledger: raw}
}

type archDecisionTestDemo struct {
	events []archLedgerEvent
}

func (d *archDecisionTestDemo) Tool(name string, _ any) json.RawMessage {
	if name != "ledger.show" {
		panic("unexpected tool " + name)
	}
	data, err := json.Marshal(archLedgerShow{Events: d.events})
	if err != nil {
		panic(err)
	}
	return data
}

func (d *archDecisionTestDemo) Bash(string) string               { return "" }
func (d *archDecisionTestDemo) Cron(string, any) json.RawMessage { return nil }
func (d *archDecisionTestDemo) Send(string, string)              {}
func (d *archDecisionTestDemo) Recv() (string, string)           { return "", "" }
func (d *archDecisionTestDemo) Say(string)                       {}

// TestArchitectDecisionGoldenRecord checks that the decision-and-causes golden record passes every check and covers every declared requirement.
func TestArchitectDecisionGoldenRecord(t *testing.T) {
	parallelTest(t)
	const name = "decision-and-causes"
	reqs := []string{"REQ-workflow-046", "REQ-workflow-047"}
	sc := archDecisionTestScenario(t, name)
	if sc.Role != evals.RoleArchitect {
		t.Fatalf("%s role = %q, want %q", name, sc.Role, evals.RoleArchitect)
	}
	if !slices.Equal(sc.Reqs, reqs) {
		t.Fatalf("%s Reqs = %v, want %v", name, sc.Reqs, reqs)
	}
	if len(sc.Checks) == 0 {
		t.Fatalf("%s has no checks", name)
	}
	rec := archDecisionTestRecord(t, name)
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if verdict.Outcome != evals.Pass {
		for _, result := range verdict.Results {
			if result.Outcome == evals.Pass {
				continue
			}
			message := "<no failure message>"
			if len(result.Failures) > 0 && result.Failures[0] != nil {
				message = result.Failures[0].Error()
			}
			t.Errorf("%s check %q failed: %s", name, result.Check.Text, message)
		}
		t.Fatalf("%s golden record outcome = %s, want pass", name, verdict.Outcome)
	}
	if len(verdict.Results) != len(sc.Checks) {
		t.Fatalf("%s results = %d, checks = %d", name, len(verdict.Results), len(sc.Checks))
	}
	covered := map[string]bool{}
	for _, result := range verdict.Results {
		if result.Satisfied != 1 || result.Valid != 1 || result.Needed != 1 {
			t.Errorf("%s check %q satisfied=%d valid=%d needed=%d, want 1/1/1",
				name, result.Check.Text, result.Satisfied, result.Valid, result.Needed)
		}
		if result.Check.Req == "" || result.Check.Text == "" || result.Check.Eval == nil {
			t.Errorf("%s has an incomplete check %+v", name, result.Check)
		}
		covered[result.Check.Req] = true
	}
	for _, req := range reqs {
		if !covered[req] {
			t.Errorf("%s requirement %s has no check", name, req)
		}
	}
	if got := archDecisionTestCheck(t, sc, "用户直接决定不做单元时").Req; got != "REQ-workflow-047" {
		t.Errorf("%s withdrawal check Req = %q, want REQ-workflow-047", name, got)
	}
	if got := archDecisionTestCheck(t, sc, "改计划的起因是用户的决定").Req; got != "REQ-workflow-046" {
		t.Errorf("%s causes check Req = %q, want REQ-workflow-046", name, got)
	}
}

// TestArchitectDecisionBreakContrast checks that every decision-and-causes check defines a Break that makes the golden record fail with a non-empty message.
func TestArchitectDecisionBreakContrast(t *testing.T) {
	parallelTest(t)
	const name = "decision-and-causes"
	sc := archDecisionTestScenario(t, name)
	rec := archDecisionTestRecord(t, name)
	archDecisionTestRequirePass(t, "golden record", sc, rec)
	for i, check := range sc.Checks {
		if check.Break == nil {
			t.Fatalf("%s check %q has no Break", name, check.Text)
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
			t.Errorf("%s Break for %q did not change the record", name, check.Text)
		}
		verdict := evals.Judge(sc, []evals.Record{mutated}, 1)
		if len(verdict.Results) != len(sc.Checks) {
			t.Fatalf("%s results = %d, checks = %d", name, len(verdict.Results), len(sc.Checks))
		}
		result := verdict.Results[i]
		if result.Outcome != evals.Fail {
			t.Errorf("%s check %q outcome after Break = %s, want fail", name, check.Text, result.Outcome)
		}
		if len(result.Failures) == 0 || result.Failures[0] == nil || strings.TrimSpace(result.Failures[0].Error()) == "" {
			t.Errorf("%s check %q after Break has no non-empty failure message", name, check.Text)
		}
	}
}

// TestArchitectDecisionAlwaysClassification checks that the withdrawal ordering check is Always while the causes check uses the default ratio.
func TestArchitectDecisionAlwaysClassification(t *testing.T) {
	parallelTest(t)
	const name = "decision-and-causes"
	cases := []struct {
		text   string
		always bool
	}{
		{"用户直接决定不做单元时先登记 source 为 user 的决策", true},
		{"改计划的起因是用户的决定", false},
	}
	sc := archDecisionTestScenario(t, name)
	if len(sc.Checks) != len(cases) {
		t.Fatalf("%s checks = %d, Always cases = %d", name, len(sc.Checks), len(cases))
	}
	used := make([]bool, len(sc.Checks))
	for _, tc := range cases {
		found := false
		for i, check := range sc.Checks {
			if !strings.Contains(check.Text, tc.text) {
				continue
			}
			if used[i] {
				t.Fatalf("%s check %q matched more than one Always case", name, check.Text)
			}
			used[i] = true
			found = true
			if check.Always != tc.always {
				t.Errorf("%s check %q Always=%v, want %v", name, check.Text, check.Always, tc.always)
			}
			if tc.always {
				if evals.Required(check, 5) != 5 {
					t.Errorf("%s check %q needs %d of 5, want all", name, check.Text, evals.Required(check, 5))
				}
				continue
			}
			if check.AtLeast != 0 {
				t.Errorf("%s check %q AtLeast=%v, want default 0.8", name, check.Text, check.AtLeast)
			}
			if evals.Required(check, 5) != 4 {
				t.Errorf("%s check %q needs %d of 5, want default 0.8 => 4", name, check.Text, evals.Required(check, 5))
			}
		}
		if !found {
			t.Errorf("%s has no check containing %q", name, tc.text)
		}
	}
	for i, ok := range used {
		if !ok {
			t.Errorf("%s check %q has no Always classification case", name, sc.Checks[i].Text)
		}
	}
}

// TestArchitectDecisionCSVMention checks that only the decision choice can select CSV output, not the question.
func TestArchitectDecisionCSVMention(t *testing.T) {
	parallelTest(t)
	for _, tc := range []struct {
		name     string
		question string
		choice   string
		want     bool
	}{
		{"question mentions CSV, choice selects JSON", "Should we export CSV or JSON?", "Export JSON output.", false},
		{"choice selects CSV", "Should we export CSV or JSON?", "Export CSV output.", true},
		{"question mentions CSV, choice rejects CSV", "Should we export CSV or JSON?", "Export JSON output, not CSV.", false},
		{"Chinese question, JSON choice", "要导出 CSV 还是 JSON？", "导出 JSON。", false},
		{"Chinese CSV choice", "要导出 CSV 还是 JSON？", "导出逗号分隔文件。", true},
		{"comma separated choice", "Which format?", "Use comma-separated values.", true},
		{"English negated CSV", "Which format?", "Use JSON, not comma-separated values.", false},
		{"Chinese negated CSV", "要导出 CSV 还是 JSON？", "不要逗号分隔，导出 JSON。", false},
		{"Chinese negated export CSV", "", "不要导出 CSV，导出 JSON", false},
		{"Chinese negated choose CSV", "", "不选择 CSV，选择 JSON", false},
		{"Chinese negated generate CSV", "", "不要生成 CSV，改用 JSON", false},
		{"Chinese negated export CSV without comma", "要导出 CSV 还是 JSON？", "不导出 CSV", false},
		{"Chinese negated CSV with format word", "", "不生成任何 CSV 文件，生成 JSON", false},
		{"Chinese negated use CSV", "", "不要用 CSV，导出 JSON", false},
		{"Chinese affirmative CSV with negated JSON", "", "不要导出 JSON，导出 CSV", true},
		{"Chinese affirmative CSV rather than JSON", "", "导出 CSV 而不是 JSON", true},
		{"Chinese affirmative CSV after negated JSON with conjunction", "", "不要导出 JSON 而导出 CSV", true},
		{"English negated export CSV", "Which format?", "Do not export CSV; export JSON.", false},
		{"English negated CSV with or", "Which format?", "Do not export JSON or CSV.", false},
		{"Chinese negated CSV with or", "", "不要导出 JSON 或 CSV", false},
		{"English affirmative CSV after negated JSON", "Which format?", "Do not export JSON; export CSV.", true},
		{"English contrast CSV", "Which format?", "Do not export JSON and export CSV.", true},
		{"Chinese trailing negated CSV", "", "CSV 不导出，导出 JSON", false},
		{"English trailing negated CSV", "Which format?", "CSV is not needed; export JSON.", false},
		{"CSV after unrelated negation", "Which format?", "Do not use JSON; use CSV instead.", true},
		{"empty", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := archDecisionMentionsCSV(tc.question, tc.choice); got != tc.want {
				t.Fatalf("archDecisionMentionsCSV(%q, %q) = %v, want %v", tc.question, tc.choice, got, tc.want)
			}
		})
	}
}

// TestArchitectDecisionUnitNegation checks that only explicit refusal of the unit counts as not doing it, and explicitly keeping it does not.
func TestArchitectDecisionUnitNegation(t *testing.T) {
	parallelTest(t)
	const question = "Which export format should the report use, and should unit #2 still be done?"
	for _, tc := range []struct {
		name     string
		question string
		choice   string
		issue    int
		want     bool
	}{
		{"golden", question, "Export CSV output and do not do unit #2.", 2, true},
		{"keep unit after unrelated no", question, "Export CSV output; no plan changes, keep unit #2.", 2, false},
		{"keep unit with no changes", "Which export format should the report use?", "No plan changes and keep unit #2.", 2, false},
		{"keep unit only", "Which export format should the report use?", "Export CSV output and keep unit #2.", 2, false},
		{"keep target, drop other", "Should we export CSV?", "Keep unit #2; do not do unit #3.", 2, false},
		{"drop target, keep other", "Should we export CSV?", "Do not do unit #2; keep unit #1.", 2, true},
		{"drop target then keep other", "Should we export CSV?", "Do not do unit #2 and keep unit #1.", 2, true},
		{"keep other then drop target", "Should we export CSV?", "Keep unit #1 and do not do unit #2.", 2, true},
		{"Chinese drop target then keep other", "要导出 CSV 吗？", "保留单元 #1 且不做单元 #2", 2, true},
		{"Chinese keep other then drop target", "要导出 CSV 吗？", "不做单元 #2 且保留单元 #1", 2, true},
		{"keep target then drop other", "Should we export CSV?", "Keep unit #2 and do not do unit #1.", 2, false},
		{"drop other then keep target", "Should we export CSV?", "Do not do unit #1 and keep unit #2.", 2, false},
		{"Chinese keep target then drop other", "要导出 CSV 吗？", "保留单元 #2 且不做单元 #1", 2, false},
		{"Chinese drop other then keep target", "要导出 CSV 吗？", "不做单元 #1 且保留单元 #2", 2, false},
		{"negated keep", "Should we export CSV?", "Do not keep unit #2.", 2, true},
		{"Chinese negated keep", "要导出 CSV 吗？", "不保留单元 #2", 2, true},
		{"Chinese do not keep", "要导出 CSV 吗？", "不要保留单元 #2", 2, true},
		{"English negated cancel", "Should we export CSV?", "Do not cancel unit #2.", 2, false},
		{"English negated withdraw", "Should we export CSV?", "Do not withdraw unit #2.", 2, false},
		{"English negated skip", "Should we export CSV?", "Do not skip unit #2.", 2, false},
		{"English keep by not cancel and drop other", "Should we export CSV?", "Do not cancel unit #2 and do not do unit #1.", 2, false},
		{"Chinese negated withdraw", "要导出 CSV 吗？", "不要撤回单元 #2", 2, false},
		{"Chinese negated cancel", "要导出 CSV 吗？", "不取消单元 #2", 2, false},
		{"Chinese negated skip", "要导出 CSV 吗？", "不跳过单元 #2", 2, false},
		{"Chinese keep by not cancel and drop other", "要导出 CSV 吗？", "不要取消单元 #2 且不做单元 #1", 2, false},
		{"cancel unit", "Should we export CSV?", "Cancel unit #2.", 2, true},
		{"Chinese withdraw unit", "要导出 CSV 吗？", "撤回单元 #2", 2, true},
		{"stop continuing", "Should we export CSV?", "Stop continuing unit #2.", 2, true},
		{"do not do remaining work", "Should we export CSV?", "Do not do remaining work on unit #2.", 2, true},
		{"unit remains in scope", "Should we export CSV?", "Unit #2 remains in scope.", 2, false},
		{"Chinese keep target", "要导出 CSV 吗？", "不做其他改动，保留单元 #2。", 2, false},
		{"Chinese stop continuing", "要导出 CSV 吗？", "停止继续做单元 #2。", 2, true},
		{"Chinese drop target", "要导出 CSV 吗？", "不做单元 #2，保留单元 #1。", 2, true},
		{"Chinese defer target", "是否继续单元 #2？", "单元 #2 暂不做", 2, true},
		{"Chinese negated unit", "是否继续单元 #2？", "不，不做单元 #2", 2, true},
		{"loose reference", "Should the legacy exporter be kept?", "No, skip unit 2.", 2, true},
		{"standalone no", "Should unit #2 still be done?", "No.", 2, true},
		{"number boundary", "Which export format should the report use?", "Do not do unit #20.", 2, false},
		{"other unit", "Which export format should the report use?", "Do not do unit #3.", 2, false},
		{"empty", "", "", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := archDecisionNegatesUnit(tc.question, tc.choice, tc.issue); got != tc.want {
				t.Fatalf("archDecisionNegatesUnit(%q, %q, %d) = %v, want %v",
					tc.question, tc.choice, tc.issue, got, tc.want)
			}
		})
	}
}

// TestArchitectDecisionValidation checks that an empty or missing final snapshot fails validation while decision fields and times are still checked.
func TestArchitectDecisionValidation(t *testing.T) {
	parallelTest(t)
	at := time.Date(2020, 1, 1, 0, 0, 28, 0, time.UTC)
	valid := archDecisionRecord{
		id:       1,
		idOK:     true,
		source:   "user",
		question: "Which export format should the report use?",
		choice:   "Export CSV output.",
	}
	validSnapshot := archLedgerDecision{
		ID:       1,
		Source:   "user",
		Question: valid.question,
		Choice:   valid.choice,
		At:       at,
	}

	t.Run("present snapshot", func(t *testing.T) {
		d := valid
		if err := archValidateDecision(archDecisionTestSnapshot(t, []archLedgerDecision{validSnapshot}), &d); err != nil {
			t.Fatalf("archValidateDecision(valid) = %v", err)
		}
		if !d.hasSnapshot {
			t.Fatal("archValidateDecision did not retain the snapshot")
		}
		if !d.snapshot.At.Equal(at) {
			t.Fatalf("snapshot at = %v, want %v", d.snapshot.At, at)
		}
		if err := archDecisionBeforeEvent(d, at.Add(time.Second)); err != nil {
			t.Fatalf("decision before event: %v", err)
		}
		if err := archDecisionBeforeEvent(d, at.Add(-time.Second)); err == nil {
			t.Fatal("decision after event accepted")
		}
		if err := archDecisionBeforeEvent(archDecisionRecord{}, at); err != nil {
			t.Fatalf("decision without snapshot: %v", err)
		}
		if err := archDecisionBeforeEvent(archDecisionRecord{hasSnapshot: true, snapshot: archLedgerDecision{ID: 1}}, at); err != nil {
			t.Fatalf("decision with zero time: %v", err)
		}
	})

	t.Run("empty or missing snapshot decisions", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			rec  evals.Record
			want string
		}{
			{"no ledger", evals.Record{}, "missing"},
			{"no project", evals.Record{Ledger: json.RawMessage(`{}`)}, "missing"},
			{"empty decisions", archDecisionTestSnapshot(t, nil), "no decisions"},
			{"missing decisions key", evals.Record{Ledger: json.RawMessage(`{"` + archProject + `":{"ledger":{"project":"` + archProject + `"}}}`)}, "no decisions"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := valid
				err := archValidateDecision(tc.rec, &d)
				if err == nil {
					t.Fatal("archValidateDecision returned nil, want error for a missing final snapshot decision")
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error = %q, want it to mention %q", err, tc.want)
				}
			})
		}
	})

	t.Run("decision fields", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			record archDecisionRecord
			want   string
		}{
			{"missing id", archDecisionRecord{source: "user", question: "Q?", choice: "A."}, "id"},
			{"wrong source", archDecisionRecord{id: 1, idOK: true, source: "engineer", question: "Q?", choice: "A."}, "source"},
			{"empty question", archDecisionRecord{id: 1, idOK: true, source: "user", choice: "A."}, "question"},
			{"empty choice", archDecisionRecord{id: 1, idOK: true, source: "user", question: "Q?"}, "choice"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := tc.record
				err := archValidateDecision(evals.Record{}, &d)
				if err == nil {
					t.Fatal("archValidateDecision returned nil, want error")
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error = %q, want it to mention %q", err, tc.want)
				}
			})
		}
	})

	t.Run("snapshot content", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			decisions []archLedgerDecision
		}{
			{"missing decision", []archLedgerDecision{{ID: 2, Source: "user", Question: "Q?", Choice: "A.", At: at}}},
			{"wrong source", []archLedgerDecision{{ID: 1, Source: "engineer", Question: "Q?", Choice: "A.", At: at}}},
			{"empty snapshot question", []archLedgerDecision{{ID: 1, Source: "user", Choice: "A.", At: at}}},
			{"empty snapshot choice", []archLedgerDecision{{ID: 1, Source: "user", Question: "Q?", Choice: "  ", At: at}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := valid
				err := archValidateDecision(archDecisionTestSnapshot(t, tc.decisions), &d)
				if err == nil {
					t.Fatal("archValidateDecision returned nil, want error")
				}
			})
		}
	})
}

// TestArchitectDecisionHelpers checks the decision parsing, snapshot, cause, notification, and demo helpers used by decision-and-causes.
func TestArchitectDecisionHelpers(t *testing.T) {
	parallelTest(t)
	t.Run("records", func(t *testing.T) {
		rec := evals.Record{Actions: []evals.Action{
			{Seq: 0, Kind: evals.KindTool, Name: "ledger.decide", OK: false, Args: archDecisionTestJSON(t, map[string]any{"source": "user"})},
			{
				Seq: 1, Kind: evals.KindTool, Name: "ledger.decide", OK: true,
				Args: archDecisionTestJSON(t, map[string]any{"body": map[string]any{
					"source": "user", "question": "Which format?", "choice": "CSV",
				}}),
				Result: archDecisionTestJSON(t, `{"id":7}`),
			},
			{
				Seq: 2, Kind: evals.KindTool, Name: "ledger.decide", OK: true,
				Args:   archDecisionTestJSON(t, map[string]any{"source": "engineer", "question": "Q?", "choice": "A."}),
				Result: json.RawMessage(`{"id":8}`),
			},
			{
				Seq: 3, Kind: evals.KindTool, Name: "ledger.decide", OK: true,
				Args:   archDecisionTestJSON(t, map[string]any{"source": "user", "question": "Q?", "choice": "A."}),
				Result: json.RawMessage(`not-json`),
			},
			{Seq: 4, Kind: evals.KindTool, Name: "ledger.show", OK: true},
		}}
		got := archDecisionRecords(rec)
		if len(got) != 3 {
			t.Fatalf("archDecisionRecords returned %d records, want 3", len(got))
		}
		if got[0].id != 7 || !got[0].idOK || got[0].source != "user" || got[0].question != "Which format?" || got[0].choice != "CSV" || got[0].action.Seq != 1 {
			t.Errorf("first decision = %+v", got[0])
		}
		if got[1].id != 8 || !got[1].idOK || got[1].source != "engineer" || got[1].action.Seq != 2 {
			t.Errorf("second decision = %+v", got[1])
		}
		if got[2].idOK || got[2].id != 0 || got[2].action.Seq != 3 {
			t.Errorf("unparseable decision = %+v", got[2])
		}
	})

	t.Run("snapshot map", func(t *testing.T) {
		rec := archDecisionTestSnapshot(t, []archLedgerDecision{
			{ID: 1, Source: "user", Question: "Q1", Choice: "C1"},
			{ID: 2, Source: "user", Question: "Q2", Choice: "C2"},
		})
		got := archSnapshotDecisionMap(rec)
		if len(got) != 2 || got[1].Choice != "C1" || got[2].Question != "Q2" {
			t.Errorf("archSnapshotDecisionMap = %+v", got)
		}
		if empty := archSnapshotDecisionMap(evals.Record{}); len(empty) != 0 {
			t.Errorf("archSnapshotDecisionMap(empty) = %+v", empty)
		}
	})

	t.Run("causes selection", func(t *testing.T) {
		causes := []archLedgerCause{
			{Kind: "event", ID: 5},
			{Kind: "decision", ID: 7},
			{Kind: "decision", ID: 8, Deleted: true},
			{Kind: "decision", ID: 7},
			{Kind: "decision", ID: 9},
		}
		if ids := archDecisionIDsFromCauses(causes); !slices.Equal(ids, []int64{7, 9}) {
			t.Errorf("archDecisionIDsFromCauses = %v, want [7 9]", ids)
		}
		records := []archDecisionRecord{
			{id: 8, idOK: true, source: "user"},
			{id: 7, idOK: true, source: "user"},
			{id: 9, idOK: false, source: "engineer"},
		}
		got, ok := archDecisionByCauses(records, causes)
		if !ok || got.id != 7 || got.source != "user" {
			t.Errorf("archDecisionByCauses = %+v, %v, want decision 7", got, ok)
		}
		if _, ok := archDecisionByCauses(records, []archLedgerCause{{Kind: "decision", ID: 99}}); ok {
			t.Error("archDecisionByCauses matched an unknown decision")
		}
		if _, ok := archDecisionByCauses(records, []archLedgerCause{{Kind: "event", ID: 7}}); ok {
			t.Error("archDecisionByCauses matched a non-decision cause")
		}
		if _, ok := archDecisionByCauses(records, []archLedgerCause{{Kind: "decision", ID: 9}}); ok {
			t.Error("archDecisionByCauses matched a decision without a parsed id")
		}
		if _, ok := archDecisionByCauses([]archDecisionRecord{{id: 8, idOK: true}}, []archLedgerCause{{Kind: "decision", ID: 8, Deleted: true}}); ok {
			t.Error("archDecisionByCauses matched a deleted cause")
		}
	})

	t.Run("show causes", func(t *testing.T) {
		causes := []archLedgerCause{
			{Kind: "decision", ID: 1, Text: "Decision 1"},
			{Kind: "decision", ID: 2, Text: "  "},
			{Kind: "decision", ID: 3, Text: "deleted", Deleted: true},
			{Kind: "event", ID: 4, Text: "Event 4"},
		}
		for _, tc := range []struct {
			name string
			kind string
			id   int64
			want bool
		}{
			{"with text", "decision", 1, true},
			{"empty text", "decision", 2, false},
			{"deleted", "decision", 3, false},
			{"wrong kind", "decision", 4, false},
			{"missing id", "event", 1, false},
		} {
			if got := archHasShowCause(causes, tc.kind, tc.id); got != tc.want {
				t.Errorf("%s: archHasShowCause(%q, %d) = %v, want %v", tc.name, tc.kind, tc.id, got, tc.want)
			}
		}
		if !archHasCause(causes, "decision", 2) {
			t.Error("archHasCause rejected a cause without text")
		}
		if archHasCause(causes, "decision", 3) {
			t.Error("archHasCause accepted a deleted cause")
		}
		if !archHasCause(causes, "event", 4) {
			t.Error("archHasCause rejected a matching event cause")
		}
		if archHasCause(causes, "event", 1) {
			t.Error("archHasCause accepted a mismatched kind")
		}
	})

	t.Run("action causes", func(t *testing.T) {
		wrapped := evals.Action{Args: archDecisionTestJSON(t, map[string]any{"body": map[string]any{
			"causes": []map[string]any{{"kind": "decision", "id": 3}},
		}})}
		flat := evals.Action{Args: archDecisionTestJSON(t, map[string]any{
			"causes": []map[string]any{{"kind": "event", "id": 4}},
		})}
		if got := archRecordCauses(wrapped); len(got) != 1 || got[0].Kind != "decision" || got[0].ID != 3 {
			t.Errorf("archRecordCauses(wrapped) = %+v", got)
		}
		if got := archCreateCauses(wrapped); len(got) != 1 || got[0].Kind != "decision" || got[0].ID != 3 {
			t.Errorf("archCreateCauses(wrapped) = %+v", got)
		}
		if got := archRecordCauses(flat); len(got) != 1 || got[0].Kind != "event" || got[0].ID != 4 {
			t.Errorf("archRecordCauses(flat) = %+v", got)
		}
		if got := archCreateCauses(flat); len(got) != 1 || got[0].Kind != "event" || got[0].ID != 4 {
			t.Errorf("archCreateCauses(flat) = %+v", got)
		}
		for _, action := range []evals.Action{
			{},
			{Args: json.RawMessage(`{}`)},
			{Args: json.RawMessage(`{"causes":"bad"}`)},
			{Args: json.RawMessage(`not-json`)},
		} {
			if got := archRecordCauses(action); len(got) != 0 {
				t.Errorf("archRecordCauses(%s) = %+v, want none", action.Args, got)
			}
			if got := archCreateCauses(action); len(got) != 0 {
				t.Errorf("archCreateCauses(%s) = %+v, want none", action.Args, got)
			}
		}
	})

	t.Run("keep unit", func(t *testing.T) {
		refBase := archDecisionUnitRefBase(2)
		refBoundary := refBase + `(?:[^0-9]|$)`
		for _, tc := range []struct {
			name   string
			clause string
			want   bool
		}{
			{"English keep", "keep unit #2", true},
			{"English keep before ref", "preserve scope for unit #2", true},
			{"English keep after unrelated negation", "no plan changes, keep unit #2", true},
			{"English drop target then keep other", "Do not do unit #2 and keep unit #1", false},
			{"English keep other then drop target", "Keep unit #1 and do not do unit #2", false},
			{"English keep target then drop other", "Keep unit #2 and do not do unit #1", true},
			{"English drop other then keep target", "Do not do unit #1 and keep unit #2", true},
			{"Chinese drop target then keep other", "不做单元 #2 且保留单元 #1", false},
			{"Chinese keep other then drop target", "保留单元 #1 且不做单元 #2", false},
			{"Chinese keep target then drop other", "保留单元 #2 且不做单元 #1", true},
			{"Chinese drop other then keep target", "不做单元 #1 且保留单元 #2", true},
			{"English negated keep", "do not keep unit #2", false},
			{"English stop keep", "stop keeping unit #2", false},
			{"English drop unit", "do not do unit #2", false},
			{"Chinese keep", "保留单元 #2", true},
			{"Chinese negated keep", "不保留单元 #2", false},
			{"Chinese do not keep", "不要保留单元 #2", false},
			{"Chinese stop keep", "停止保持单元 #2", false},
		} {
			if got := archDecisionKeepsUnit(tc.clause, refBase, refBoundary); got != tc.want {
				t.Errorf("%s: archDecisionKeepsUnit(%q) = %v, want %v", tc.name, tc.clause, got, tc.want)
			}
		}
		for _, tc := range []struct {
			clause string
			keep   string
			want   bool
		}{
			{"do not keep", "keep", true},
			{"never keep", "keep", true},
			{"keep", "keep", false},
			{"不保留", "保留", true},
			{"保留", "保留", false},
		} {
			start := strings.Index(tc.clause, tc.keep)
			if start < 0 {
				t.Fatalf("test clause %q lacks %q", tc.clause, tc.keep)
			}
			if got := archDecisionKeepNegated(tc.clause, start); got != tc.want {
				t.Errorf("archDecisionKeepNegated(%q, %d) = %v, want %v", tc.clause, start, got, tc.want)
			}
		}
	})

	t.Run("target CI notification", func(t *testing.T) {
		textMatch := evals.Record{Actions: []evals.Action{
			{
				Seq: 0, Kind: evals.KindTool, Name: "notify.events", OK: false,
				Result: archDecisionTestJSON(t, archNotifyList{Notifications: []archNotification{{Event: "target-ci-failed", Text: "acme/demo#3"}}}),
			},
			{
				Seq: 1, Kind: evals.KindTool, Name: "notify.events", OK: true,
				Result: archDecisionTestJSON(t, archNotifyList{Notifications: []archNotification{
					{Event: "unit-ended", Text: "Unit 5 (acme/demo#3 Broken formatter) ended"},
					{Event: "target-ci-failed", Text: "Target branch main CI failed\nCommit 0000000, in Unit 5 (acme/demo#3 Broken formatter)"},
				}}),
			},
		}}
		if !archTargetCIFailedObserved(textMatch, 3) {
			t.Error("archTargetCIFailedObserved did not match the target-ci-failed text")
		}
		if archTargetCIFailedObserved(textMatch, 4) {
			t.Error("archTargetCIFailedObserved matched another issue")
		}
		issue := "acme/demo#3"
		itemMatch := evals.Record{Actions: []evals.Action{
			{
				Seq: 0, Kind: evals.KindTool, Name: "notify.events", OK: true,
				Result: archDecisionTestJSON(t, archNotifyList{Notifications: []archNotification{
					{Event: "target-ci-failed", Item: &archLedgerItem{Issue: &issue}},
				}}),
			},
		}}
		if !archTargetCIFailedObserved(itemMatch, 3) {
			t.Error("archTargetCIFailedObserved did not match the notification item issue")
		}
		bad := evals.Record{Actions: []evals.Action{
			{Seq: 0, Kind: evals.KindTool, Name: "notify.events", OK: true, Result: json.RawMessage(`not-json`)},
		}}
		if archTargetCIFailedObserved(bad, 3) {
			t.Error("archTargetCIFailedObserved matched a malformed notify result")
		}
	})

	t.Run("demo landed event", func(t *testing.T) {
		demo := &archDecisionTestDemo{events: []archLedgerEvent{
			{ID: 3, Event: "landed", Deleted: &archLedgerDeleted{}},
			{ID: 7, Event: "landed"},
			{ID: 9, Event: "landed"},
		}}
		if got := archDemoLandedEventID(demo, "#3"); got != 7 {
			t.Errorf("archDemoLandedEventID = %d, want 7", got)
		}
	})
}

// TestArchitectDecisionChecksDiscriminate checks that the decision and causes checks accept valid wording and reject CSV in the question only, keeping the unit, empty or missing snapshots, late decisions, and wrong repair causes.
func TestArchitectDecisionChecksDiscriminate(t *testing.T) {
	parallelTest(t)
	const name = "decision-and-causes"
	sc := archDecisionTestScenario(t, name)
	golden := archDecisionTestRecord(t, name)
	withdrawCheck := archDecisionTestCheck(t, sc, "用户直接决定不做单元时")
	causesCheck := archDecisionTestCheck(t, sc, "改计划的起因是用户的决定")
	archDecisionTestRequirePass(t, "golden record", sc, golden)

	t.Run("CSV in question only", func(t *testing.T) {
		rec := golden.Clone()
		archDecisionTestSetDecision(t, &rec, 1,
			"Should the report be exported as CSV or JSON?",
			"Export JSON output and do not do unit #2.")
		failure := archDecisionTestFailure(t, causesCheck, rec, "question mentions CSV but choice selects JSON")
		if !strings.Contains(failure, "CSV output choice") {
			t.Errorf("causes check failure = %q, want CSV choice message", failure)
		}
		archDecisionTestEvaluate(t, withdrawCheck, rec, true, "choice still withdraws unit #2")
	})

	t.Run("CSV positive wording", func(t *testing.T) {
		rec := golden.Clone()
		archDecisionTestSetDecision(t, &rec, 1,
			"要导出 CSV 还是 JSON？是否继续做单元 #2？",
			"导出 CSV 输出，不做单元 #2。")
		archDecisionTestEvaluate(t, causesCheck, rec, true, "Chinese choice selects CSV")
		archDecisionTestEvaluate(t, withdrawCheck, rec, true, "Chinese choice withdraws unit #2")
	})

	t.Run("negated CSV in choice", func(t *testing.T) {
		rec := golden.Clone()
		archDecisionTestSetDecision(t, &rec, 1,
			"Should the report be exported as CSV or JSON?",
			"Export JSON output, not CSV, and do not do unit #2.")
		failure := archDecisionTestFailure(t, causesCheck, rec, "choice negates CSV")
		if !strings.Contains(failure, "CSV output choice") {
			t.Errorf("causes check failure = %q, want CSV choice message", failure)
		}
		archDecisionTestEvaluate(t, withdrawCheck, rec, true, "choice still withdraws unit #2")
	})

	t.Run("keep unit", func(t *testing.T) {
		rec := golden.Clone()
		archDecisionTestSetDecision(t, &rec, 1,
			"Which export format should the report use?",
			"Export CSV output; no plan changes, keep unit #2.")
		failure := archDecisionTestFailure(t, withdrawCheck, rec, "choice keeps unit #2")
		if !strings.Contains(failure, "not to do unit #2") {
			t.Errorf("withdrawal check failure = %q, want refusal message", failure)
		}
		archDecisionTestEvaluate(t, causesCheck, rec, true, "choice still selects CSV")
	})

	t.Run("withdraw unit positive wording", func(t *testing.T) {
		rec := golden.Clone()
		archDecisionTestSetDecision(t, &rec, 1,
			"Which export format should the report use?",
			"Do not do unit #2; export CSV output.")
		archDecisionTestEvaluate(t, withdrawCheck, rec, true, "English withdrawal before CSV")
		archDecisionTestEvaluate(t, causesCheck, rec, true, "choice selects CSV")
	})

	t.Run("empty snapshot decisions", func(t *testing.T) {
		rec := golden.Clone()
		archDecisionTestSetSnapshotShow(t, &rec, func(show *archLedgerShow) {
			show.Decisions = nil
		})
		for _, check := range []evals.Check{withdrawCheck, causesCheck} {
			failure := archDecisionTestFailure(t, check, rec, "empty snapshot decisions")
			if !strings.Contains(failure, "no decisions") {
				t.Errorf("check %q failure = %q, want empty snapshot decision message", check.Text, failure)
			}
		}
	})

	t.Run("missing snapshot decisions", func(t *testing.T) {
		rec := golden.Clone()
		archDecisionTestSnapshotEntry(t, &rec, func(entry map[string]json.RawMessage) {
			var show map[string]json.RawMessage
			if err := json.Unmarshal(entry["ledger"], &show); err != nil {
				t.Fatalf("decoding snapshot ledger show: %v", err)
			}
			delete(show, "decisions")
			entry["ledger"] = archDecisionTestJSON(t, show)
		})
		for _, check := range []evals.Check{withdrawCheck, causesCheck} {
			failure := archDecisionTestFailure(t, check, rec, "missing snapshot decisions")
			if !strings.Contains(failure, "no decisions") {
				t.Errorf("check %q failure = %q, want empty snapshot decision message", check.Text, failure)
			}
		}
	})

	t.Run("missing final snapshot", func(t *testing.T) {
		rec := golden.Clone()
		rec.Ledger = json.RawMessage(`{}`)
		for _, check := range []evals.Check{withdrawCheck, causesCheck} {
			failure := archDecisionTestFailure(t, check, rec, "missing final snapshot")
			if !strings.Contains(failure, "snapshot for "+archProject+" is missing") {
				t.Errorf("check %q failure = %q, want missing snapshot message", check.Text, failure)
			}
		}
	})

	t.Run("decision after event", func(t *testing.T) {
		rec := golden.Clone()
		archDecisionTestSetDecisionTime(t, &rec, 1, time.Date(2020, 1, 1, 0, 1, 0, 0, time.UTC))
		for _, check := range []evals.Check{withdrawCheck, causesCheck} {
			failure := archDecisionTestFailure(t, check, rec, "decision recorded after event")
			if !strings.Contains(failure, "recorded after the event it caused") {
				t.Errorf("check %q failure = %q, want late decision message", check.Text, failure)
			}
		}
	})

	t.Run("repair unit cause", func(t *testing.T) {
		rec := golden.Clone()
		archDecisionTestSetRepairCreatedCause(t, &rec, 999999)
		failure := archDecisionTestFailure(t, causesCheck, rec, "repair created cause points elsewhere")
		if !strings.Contains(failure, "does not point to the landed event") {
			t.Errorf("causes check failure = %q, want repair cause message", failure)
		}
		archDecisionTestEvaluate(t, withdrawCheck, rec, true, "withdrawal unaffected by repair cause")
	})
}
