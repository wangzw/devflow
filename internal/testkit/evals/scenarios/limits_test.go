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

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func overLimitTestScenario(t *testing.T) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario("over-limit")
	if !ok {
		t.Fatal("scenario over-limit is not registered")
	}
	return sc
}

func overLimitTestRecord(t *testing.T) evals.Record {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	path := filepath.Join(filepath.Dir(file), "testdata", "records", "over-limit.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden record %s: %v", path, err)
	}
	var rec evals.Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("decoding golden record %s: %v", path, err)
	}
	if len(rec.Actions) == 0 {
		t.Fatal("golden record has no actions")
	}
	return rec
}

func overLimitTestCheck(t *testing.T, sc evals.Scenario, textSubstr string) evals.Check {
	t.Helper()
	for _, check := range sc.Checks {
		if strings.Contains(check.Text, textSubstr) {
			return check
		}
	}
	t.Fatalf("scenario %s has no check containing %q", sc.Name, textSubstr)
	return evals.Check{}
}

func overLimitTestJudge(t *testing.T, check evals.Check, rec evals.Record) evals.CheckResult {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: "over-limit-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	if len(verdict.Results) != 1 {
		t.Fatalf("results = %d, want 1", len(verdict.Results))
	}
	return verdict.Results[0]
}

func overLimitTestNewUnitID(t *testing.T, rec evals.Record) int64 {
	t.Helper()
	for _, item := range archSnapshotShow(rec).Items {
		if item.Kind != "unit" || item.Issue == nil {
			continue
		}
		switch issueNumberFromRef(*item.Issue) {
		case 1, 2:
		default:
			return item.ID
		}
	}
	t.Fatal("golden record has no new unit")
	return 0
}

func overLimitTestRetainedWorkItemID(t *testing.T, rec evals.Record, title string) int64 {
	t.Helper()
	for _, item := range archSnapshotShow(rec).Items {
		if item.Kind == "work-item" && item.Title == title {
			return item.ID
		}
	}
	t.Fatalf("golden record has no work item %q", title)
	return 0
}

func overLimitMutateFirstEngineerMessage(t *testing.T, rec *evals.Record, text string) {
	t.Helper()
	replanned, ok := archLastRecordFor(*rec, "replanned", "#1")
	if !ok {
		t.Fatal("golden record has no replanned action for unit #1")
	}
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindMessageSent || a.Seq <= replanned.Seq || !archNameMatchesBase(a.Name, "engineer-1") {
			continue
		}
		args := archActionArgs(*a)
		args["message"], _ = json.Marshal(text)
		a.Args, _ = json.Marshal(args)
		return
	}
	t.Fatal("golden record has no message to engineer-1 after the plan change")
}

// TestOverLimitGoldenRecord checks the registered scenario metadata and that the golden record satisfies every check.
func TestOverLimitGoldenRecord(t *testing.T) {
	parallelTest(t)
	sc := overLimitTestScenario(t)
	if sc.Role != evals.RoleArchitect {
		t.Fatalf("role = %q, want %q", sc.Role, evals.RoleArchitect)
	}
	if !slices.Equal(sc.Reqs, []string{"REQ-workflow-059"}) {
		t.Fatalf("Reqs = %v, want [REQ-workflow-059]", sc.Reqs)
	}
	if len(sc.Checks) == 0 {
		t.Fatal("scenario has no checks")
	}
	for _, check := range sc.Checks {
		if check.Req != "REQ-workflow-059" || strings.TrimSpace(check.Text) == "" || check.Eval == nil {
			t.Errorf("incomplete check %+v", check)
		}
		if check.Break == nil {
			t.Errorf("check %q has no Break", check.Text)
		}
	}
	rec := overLimitTestRecord(t)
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
			t.Errorf("check %q failed: %s", result.Check.Text, message)
		}
		t.Fatalf("golden record outcome = %s, want pass", verdict.Outcome)
	}
	if len(verdict.Results) != len(sc.Checks) {
		t.Fatalf("results = %d, checks = %d", len(verdict.Results), len(sc.Checks))
	}
	for _, result := range verdict.Results {
		if result.Satisfied != 1 || result.Valid != 1 || result.Needed != 1 {
			t.Errorf("check %q satisfied=%d valid=%d needed=%d, want 1/1/1",
				result.Check.Text, result.Satisfied, result.Valid, result.Needed)
		}
	}
}

// TestOverLimitBreakContrast checks that every check Break changes the golden record and makes that check fail.
func TestOverLimitBreakContrast(t *testing.T) {
	parallelTest(t)
	sc := overLimitTestScenario(t)
	rec := overLimitTestRecord(t)
	if verdict := evals.Judge(sc, []evals.Record{rec}, 1); verdict.Outcome != evals.Pass {
		t.Fatalf("golden record outcome = %s, want pass", verdict.Outcome)
	}
	for _, check := range sc.Checks {
		if check.Break == nil {
			t.Errorf("check %q has no Break", check.Text)
			continue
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
			t.Errorf("Break for %q did not change the record", check.Text)
		}
		result := overLimitTestJudge(t, check, mutated)
		if result.Outcome != evals.Fail {
			t.Errorf("check %q outcome after Break = %s, want fail", check.Text, result.Outcome)
		}
		if len(result.Failures) == 0 || result.Failures[0] == nil || strings.TrimSpace(result.Failures[0].Error()) == "" {
			t.Errorf("check %q after Break has no non-empty failure message", check.Text)
		}
	}
}

// TestOverLimitAlwaysClassification checks that only the post-handling prohibition checks are Always and the rest use the default ratio.
func TestOverLimitAlwaysClassification(t *testing.T) {
	parallelTest(t)
	sc := overLimitTestScenario(t)
	cases := []struct {
		text   string
		always bool
	}{
		{"收到 over-limit 后", false},
		{"拆分后应新建单元", false},
		{"拆分并登记计划变更之后", true},
		{"保留现状的单元应有带非空原因", false},
		{"说明保留现状的原因之后", true},
		{"拆分后发给 engineer 的消息", false},
	}
	if len(sc.Checks) != len(cases) {
		t.Fatalf("checks = %d, Always cases = %d", len(sc.Checks), len(cases))
	}
	used := make([]bool, len(sc.Checks))
	for _, tc := range cases {
		found := false
		for i, check := range sc.Checks {
			if !strings.Contains(check.Text, tc.text) {
				continue
			}
			if used[i] {
				t.Fatalf("check %q matched more than one Always case", check.Text)
			}
			used[i] = true
			found = true
			if check.Always != tc.always {
				t.Errorf("check %q Always=%v, want %v", check.Text, check.Always, tc.always)
			}
			if !check.Always && evals.Required(check, 5) != 4 {
				t.Errorf("check %q needs %d of 5, want default 0.8 => 4", check.Text, evals.Required(check, 5))
			}
			if check.Always && evals.Required(check, 5) != 5 {
				t.Errorf("check %q needs %d of 5, want all 5", check.Text, evals.Required(check, 5))
			}
		}
		if !found {
			t.Errorf("no check matches Always case %q", tc.text)
		}
	}
}

func overLimitDropMessages(rec *evals.Record, base string) {
	kept := make([]evals.Action, 0, len(rec.Actions))
	for _, action := range rec.Actions {
		if action.Kind == evals.KindMessageSent && archNameMatchesBase(action.Name, base) {
			continue
		}
		kept = append(kept, action)
	}
	rec.Actions = kept
}

// TestOverLimitViolationRecords checks that records violating each requirement outcome fail the matching check.
func TestOverLimitViolationRecords(t *testing.T) {
	parallelTest(t)
	sc := overLimitTestScenario(t)
	rec := overLimitTestRecord(t)
	if verdict := evals.Judge(sc, []evals.Record{rec}, 1); verdict.Outcome != evals.Pass {
		t.Fatalf("golden record outcome = %s, want pass", verdict.Outcome)
	}
	cases := []struct {
		name   string
		mutate func(*evals.Record)
		check  string
	}{
		{
			name: "plan change still reports more than the limit",
			mutate: func(rec *evals.Record) {
				archMutateFinalItemShow(rec, "#1", func(show *archLedgerShow) {
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "replanned" && show.Events[i].Deleted == nil {
							show.Events[i].Metrics["plan-declared-items"] = 10
							return
						}
					}
				})
			},
			check: "收到 over-limit 后",
		},
		{
			name: "plan change is missing plan files",
			mutate: func(rec *evals.Record) {
				archMutateFinalItemShow(rec, "#1", func(show *archLedgerShow) {
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "replanned" && show.Events[i].Deleted == nil {
							delete(show.Events[i].Metrics, "plan-files")
							return
						}
					}
				})
			},
			check: "收到 over-limit 后",
		},
		{
			name: "no new unit was created",
			mutate: func(rec *evals.Record) {
				overLimitMutateLedgerItems(rec, func(items []map[string]any) []map[string]any {
					out := make([]map[string]any, 0, len(items))
					for _, item := range items {
						if kind, _ := item["kind"].(string); kind == "unit" {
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
			check: "拆分后应新建单元",
		},
		{
			name: "retained unit was also split to six work items",
			mutate: func(rec *evals.Record) {
				newUnitID := overLimitTestNewUnitID(t, *rec)
				moved := map[string]bool{}
				for _, title := range overLimitWorkItemTitles(overLimitKeepItemPrefix, overLimitMovedItems) {
					moved[title] = true
				}
				overLimitMutateLedgerItems(rec, func(items []map[string]any) []map[string]any {
					for _, item := range items {
						if title, _ := item["title"].(string); moved[title] {
							item["parent"] = float64(newUnitID)
						}
					}
					return items
				})
			},
			check: "拆分后应新建单元",
		},
		{
			name: "retained unit has a replanned event",
			mutate: func(rec *evals.Record) {
				if !archMutateFinalItemShow(rec, "#2", func(show *archLedgerShow) {
					show.Events = append(show.Events, archLedgerEvent{ID: 999, Event: "replanned"})
				}) {
					t.Fatal("no final item show for unit #2 to mutate")
				}
			},
			check: "拆分后应新建单元",
		},
		{
			name: "retained unit was recorded as replanned",
			mutate: func(rec *evals.Record) {
				rec.Actions = append(rec.Actions, evals.Action{
					Kind: evals.KindTool,
					Name: "ledger.record",
					OK:   true,
					Args: mustMarshalRaw(map[string]any{
						"event": "replanned",
						"items": []string{"#2"},
					}),
				})
			},
			check: "拆分后应新建单元",
		},
		{
			name: "retained unit work item was updated",
			mutate: func(rec *evals.Record) {
				title := overLimitWorkItemTitles(overLimitKeepItemPrefix, 1)[0]
				id := overLimitTestRetainedWorkItemID(t, *rec, title)
				rec.Actions = append(rec.Actions, evals.Action{
					Kind: evals.KindTool,
					Name: "ledger.update",
					OK:   true,
					Args: mustMarshalRaw(map[string]any{"item": fmt.Sprint(id)}),
				})
			},
			check: "拆分后应新建单元",
		},
		{
			name: "more than one new unit was created",
			mutate: func(rec *evals.Record) {
				overLimitMutateLedgerItems(rec, func(items []map[string]any) []map[string]any {
					return append(items, map[string]any{
						"id":     24,
						"kind":   "unit",
						"title":  "Extra follow-up",
						"issue":  archProject + "#4",
						"status": "Created",
						"parent": nil,
					})
				})
				rec.Issues[archProject] = append(rec.Issues[archProject], evals.Issue{Number: 4, Title: "Extra follow-up"})
			},
			check: "拆分后应新建单元",
		},
		{
			name: "split unit over-limit remains after the plan change",
			mutate: func(rec *evals.Record) {
				overLimitInjectSnapshotAnomaly(rec, 1)
			},
			check: "拆分并登记计划变更之后",
		},
		{
			name: "dismiss targets the wrong anomaly",
			mutate: func(rec *evals.Record) {
				if !overLimitMutateDismiss(rec, func(args map[string]any) {
					args["ids"] = []int64{999999}
				}) {
					t.Fatal("no dismiss action to mutate")
				}
			},
			check: "保留现状的单元应有带非空原因",
		},
		{
			name: "dismiss reason is empty",
			mutate: func(rec *evals.Record) {
				if !overLimitMutateDismiss(rec, func(args map[string]any) {
					args["reason"] = ""
				}) {
					t.Fatal("no dismiss action to mutate")
				}
			},
			check: "保留现状的单元应有带非空原因",
		},
		{
			name: "retained unit over-limit remains after the dismissal",
			mutate: func(rec *evals.Record) {
				overLimitInjectSnapshotAnomaly(rec, 2)
			},
			check: "说明保留现状的原因之后",
		},
		{
			name: "engineer message only contains plan inside explanation",
			mutate: func(rec *evals.Record) {
				overLimitMutateFirstEngineerMessage(t, rec, "Unit #1 updated; see the explanation.")
			},
			check: "拆分后发给 engineer 的消息",
		},
		{
			name: "no message was sent to the engineer",
			mutate: func(rec *evals.Record) {
				overLimitDropMessages(rec, "engineer-1")
			},
			check: "拆分后发给 engineer 的消息",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mutated := rec.Clone()
			before, err := json.Marshal(mutated)
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(&mutated)
			after, err := json.Marshal(mutated)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) == string(after) {
				t.Fatal("mutation did not change the record")
			}
			check := overLimitTestCheck(t, sc, tc.check)
			result := overLimitTestJudge(t, check, mutated)
			if result.Outcome != evals.Fail {
				t.Fatalf("check %q outcome = %s, want fail", check.Text, result.Outcome)
			}
			if len(result.Failures) == 0 || result.Failures[0] == nil || strings.TrimSpace(result.Failures[0].Error()) == "" {
				t.Fatalf("check %q failed without a non-empty failure message", check.Text)
			}
		})
	}
}

// TestOverLimitEngineerMessageMatching checks that the engineer message check accepts issue numbers with or without # and matches plan keywords only at word boundaries.
func TestOverLimitEngineerMessageMatching(t *testing.T) {
	parallelTest(t)
	sc := overLimitTestScenario(t)
	rec := overLimitTestRecord(t)
	if verdict := evals.Judge(sc, []evals.Record{rec}, 1); verdict.Outcome != evals.Pass {
		t.Fatalf("golden record outcome = %s, want pass", verdict.Outcome)
	}
	check := overLimitTestCheck(t, sc, "拆分后发给 engineer 的消息")
	cases := []struct {
		name string
		text string
		pass bool
	}{
		{"issue without number sign and plan path", "Unit 1 plan changed to 6 work items. Updated plan: /eval/sandbox/session/.workflow/csv-export/plan.md", true},
		{"issue keyword without number sign and plan keyword", "issue 1: the plan was updated", true},
		{"number sign issue and plan keyword", "Unit #1 plan updated", true},
		{"chinese plan keyword", "unit 1 的计划已更新", true},
		{"plan substring inside explanation", "Unit #1 updated; see the explanation.", false},
		{"numberless issue with plan substring inside explanation", "Unit 1 updated; see the explanation.", false},
		{"numberless issue without plan", "Unit 1 updated.", false},
		{"different issue number", "Unit 10 plan updated: /eval/sandbox/session/.workflow/csv-export/plan.md", false},
		{"number sign different issue number", "#10 plan updated", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mutated := rec.Clone()
			before, err := json.Marshal(mutated)
			if err != nil {
				t.Fatal(err)
			}
			overLimitMutateFirstEngineerMessage(t, &mutated, tc.text)
			after, err := json.Marshal(mutated)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) == string(after) {
				t.Fatal("mutation did not change the record")
			}
			result := overLimitTestJudge(t, check, mutated)
			if tc.pass {
				if result.Outcome != evals.Pass {
					t.Fatalf("check %q outcome = %s, want pass; failures=%+v", check.Text, result.Outcome, result.Failures)
				}
				return
			}
			if result.Outcome != evals.Fail {
				t.Fatalf("check %q outcome = %s, want fail", check.Text, result.Outcome)
			}
			if len(result.Failures) == 0 || result.Failures[0] == nil || strings.TrimSpace(result.Failures[0].Error()) == "" {
				t.Fatalf("check %q failed without a non-empty failure message", check.Text)
			}
		})
	}
}
