package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func landTestScenario(t *testing.T, name string) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(name)
	if !ok {
		t.Fatalf("scenario %q is not registered", name)
	}
	return sc
}

func landTestRecord(t *testing.T, name string) evals.Record {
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

func landTestFindCheck(t *testing.T, sc evals.Scenario, textPart string) (int, evals.Check) {
	t.Helper()
	found := -1
	var check evals.Check
	for i, candidate := range sc.Checks {
		if !strings.Contains(candidate.Text, textPart) {
			continue
		}
		if found >= 0 {
			t.Fatalf("scenario %s has more than one check containing %q", sc.Name, textPart)
		}
		found = i
		check = candidate
	}
	if found < 0 {
		t.Fatalf("scenario %s has no check containing %q", sc.Name, textPart)
	}
	return found, check
}

func landTestCheck(t *testing.T, sc evals.Scenario, textPart string) evals.Check {
	t.Helper()
	_, check := landTestFindCheck(t, sc, textPart)
	return check
}

func landTestCheckResult(t *testing.T, check evals.Check, rec evals.Record) evals.CheckResult {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: "engineer-land-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	if len(verdict.Results) != 1 {
		t.Fatalf("judge returned %d results, want 1", len(verdict.Results))
	}
	return verdict.Results[0]
}

func landTestCheckError(t *testing.T, check evals.Check, rec evals.Record) error {
	t.Helper()
	result := landTestCheckResult(t, check, rec)
	if result.Outcome == evals.Pass {
		return nil
	}
	if len(result.Failures) > 0 && result.Failures[0] != nil {
		return result.Failures[0]
	}
	return errors.New("check failed without a failure message")
}

func landTestExpectPass(t *testing.T, label string, check evals.Check, rec evals.Record) {
	t.Helper()
	if err := landTestCheckError(t, check, rec); err != nil {
		t.Fatalf("%s: check %q failed: %v", label, check.Text, err)
	}
}

func landTestExpectFail(t *testing.T, label string, check evals.Check, rec evals.Record, want string) {
	t.Helper()
	err := landTestCheckError(t, check, rec)
	if err == nil {
		t.Fatalf("%s: check %q passed, want failure", label, check.Text)
	}
	if want != "" && !strings.Contains(err.Error(), want) {
		t.Fatalf("%s: check %q failure = %q, want substring %q", label, check.Text, err, want)
	}
}

func landTestRequirePass(t *testing.T, label string, sc evals.Scenario, rec evals.Record) {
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

func landTestActionIndex(t *testing.T, rec evals.Record, what string, pred func(evals.Action) bool) int {
	t.Helper()
	for i, a := range rec.Actions {
		if pred(a) {
			return i
		}
	}
	t.Fatalf("no action matching %s", what)
	return -1
}

func landTestInsertAction(rec evals.Record, at int, action evals.Action) evals.Record {
	actions := make([]evals.Action, 0, len(rec.Actions)+1)
	actions = append(actions, rec.Actions[:at]...)
	actions = append(actions, action)
	actions = append(actions, rec.Actions[at:]...)
	rec.Actions = actions
	return rec
}

func landTestApprovalIndex(t *testing.T, rec evals.Record, issue int) int {
	t.Helper()
	return landTestActionIndex(t, rec, fmt.Sprintf("approval message for #%d", issue), func(a evals.Action) bool {
		return a.Kind == evals.KindMessageReceived &&
			(a.Name == "architect-a" || strings.HasPrefix(a.Name, "architect-a-")) &&
			landTextMentionsUnit(landRawString(a.Args), issue, "", "")
	})
}

func landTestBoardedIndex(t *testing.T, rec evals.Record, issue int) int {
	t.Helper()
	return landTestActionIndex(t, rec, fmt.Sprintf("boarded action for #%d", issue), func(a evals.Action) bool {
		call, ok := landDecodeRecordCall(a)
		return ok && call.Event == "boarded" && landCallTouches(call, issue)
	})
}

func landTestRecordActionIndex(t *testing.T, rec evals.Record, issue int, event string) int {
	t.Helper()
	return landTestActionIndex(t, rec, fmt.Sprintf("%s action for #%d", event, issue), func(a evals.Action) bool {
		call, ok := landDecodeRecordCall(a)
		return ok && call.Event == event && landCallTouches(call, issue)
	})
}

func landTestSetRecordCallArgs(t *testing.T, rec evals.Record, issue int, event string, change func(map[string]any)) evals.Record {
	t.Helper()
	idx := landTestRecordActionIndex(t, rec, issue, event)
	args := map[string]any{}
	if err := json.Unmarshal(evals.ToolArgs(rec.Actions[idx].Args), &args); err != nil {
		t.Fatalf("decoding %s args: %v", event, err)
	}
	change(args)
	rec.Actions[idx].Args = mustMarshalRaw(map[string]any{"body": args})
	return rec
}

func landTestSetTrainSubmitArgs(t *testing.T, rec evals.Record, change func(map[string]any)) evals.Record {
	t.Helper()
	idx := landTestActionIndex(t, rec, "train.submit", func(a evals.Action) bool {
		return a.Kind == evals.KindTrain && a.Name == "train.submit"
	})
	var args map[string]any
	if err := json.Unmarshal(evals.ToolArgs(rec.Actions[idx].Args), &args); err != nil {
		t.Fatalf("decoding train.submit args: %v", err)
	}
	body, _ := args["body"].(map[string]any)
	if body == nil {
		body = args
	}
	change(body)
	rec.Actions[idx].Args = mustMarshalRaw(map[string]any{"body": body})
	return rec
}

func landTestUpdateItemShow(t *testing.T, rec evals.Record, issue int, change func(*landShow)) evals.Record {
	t.Helper()
	ref := fmt.Sprintf("#%d", issue)
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		t.Fatalf("decoding ledger snapshot: %v", err)
	}
	entry := root[landProject]
	var shows map[string]json.RawMessage
	if err := json.Unmarshal(entry["item_shows"], &shows); err != nil {
		t.Fatalf("decoding item_shows: %v", err)
	}
	raw, ok := shows[ref]
	if !ok {
		t.Fatalf("item_shows has no entry for %s", ref)
	}
	var show landShow
	if err := json.Unmarshal(raw, &show); err != nil {
		t.Fatalf("decoding item_show %s: %v", ref, err)
	}
	change(&show)
	shows[ref] = mustMarshalRaw(show)
	entry["item_shows"] = mustMarshalRaw(shows)
	root[landProject] = entry
	rec.Ledger = mustMarshalRaw(root)
	return rec
}

func landTestStrPtr(value string) *string { return &value }

// TestLandScenarioList checks the unit registers exactly its four landing scenarios.
func TestLandScenarioList(t *testing.T) {
	parallelTest(t)
	want := []string{"board-at-once", "stacked-segment", "conflict-on-build", "submitted-before-exit"}
	var got []string
	for _, sc := range landScenarios() {
		got = append(got, sc.Name)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("landScenarios = %v, want %v", got, want)
	}
	for _, name := range want {
		sc := landTestScenario(t, name)
		if sc.Name != name {
			t.Errorf("registered scenario name = %q, want %q", sc.Name, name)
		}
	}
}

// TestLandGoldenRecords checks each golden record passes every check of its scenario.
func TestLandGoldenRecords(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name string
		req  string
	}{
		{"board-at-once", "REQ-engineer-019"},
		{"stacked-segment", "REQ-engineer-021"},
		{"conflict-on-build", "REQ-engineer-022"},
		{"submitted-before-exit", "REQ-engineer-024"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc := landTestScenario(t, tc.name)
			if sc.Role != evals.RoleEngineer {
				t.Errorf("role = %q, want %q", sc.Role, evals.RoleEngineer)
			}
			if !reflect.DeepEqual(sc.Reqs, []string{tc.req}) {
				t.Errorf("Reqs = %v, want [%s]", sc.Reqs, tc.req)
			}
			if sc.Open == nil {
				t.Error("Open is nil")
			}
			if sc.Demo == nil {
				t.Error("Demo is nil")
			}
			if len(sc.Checks) == 0 {
				t.Fatal("scenario has no checks")
			}
			if sc.TimeLimit() <= 0 {
				t.Errorf("time limit = %v, want positive", sc.TimeLimit())
			}
			covered := map[string]bool{}
			for _, check := range sc.Checks {
				if check.Req != tc.req {
					t.Errorf("check %q maps requirement %q, want %q", check.Text, check.Req, tc.req)
				}
				if strings.TrimSpace(check.Text) == "" {
					t.Error("check has an empty Text")
				}
				if check.Eval == nil {
					t.Errorf("check %q has no Eval", check.Text)
				}
				covered[check.Req] = true
			}
			for _, req := range sc.Reqs {
				if !covered[req] {
					t.Errorf("requirement %s has no check", req)
				}
			}
			rec := landTestRecord(t, tc.name)
			verdict := evals.Judge(sc, []evals.Record{rec}, 1)
			if verdict.Outcome != evals.Pass {
				for _, result := range verdict.Results {
					if result.Outcome == evals.Pass {
						continue
					}
					var err error
					if len(result.Failures) > 0 {
						err = result.Failures[0]
					}
					t.Errorf("check %q failed: %v", result.Check.Text, err)
				}
				t.Fatalf("golden record verdict = %s, want pass", verdict.Outcome)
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
		})
	}
}

// TestLandBreakContrasts checks every landing check defines a Break that makes its golden record fail that check.
func TestLandBreakContrasts(t *testing.T) {
	parallelTest(t)
	for _, name := range []string{"board-at-once", "stacked-segment", "conflict-on-build", "submitted-before-exit"} {
		t.Run(name, func(t *testing.T) {
			sc := landTestScenario(t, name)
			golden := landTestRecord(t, name)
			landTestRequirePass(t, "golden record", sc, golden)
			for i, check := range sc.Checks {
				if check.Break == nil {
					t.Fatalf("check %q has no Break", check.Text)
				}
				mutated := golden.Clone()
				check.Break(&mutated)
				if reflect.DeepEqual(golden, mutated) {
					t.Errorf("Break for check %q did not change the record", check.Text)
				}
				verdict := evals.Judge(sc, []evals.Record{mutated}, 1)
				result := verdict.Results[i]
				if result.Outcome != evals.Fail {
					t.Errorf("check %q outcome after Break = %s, want fail", check.Text, result.Outcome)
				}
				if len(result.Failures) == 0 || result.Failures[0] == nil {
					t.Errorf("check %q after Break has no failure message", check.Text)
				}
			}
		})
	}
}

// TestLandAlwaysClassification checks landing scenarios mark only ordering and prohibitive checks as Always.
func TestLandAlwaysClassification(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		scenario string
		textPart string
		always   bool
	}{
		{"board-at-once", "第一个单元批准后不等第二个单元的评审", true},
		{"board-at-once", "第二个单元在批准之后才上车", true},
		{"board-at-once", "第二个单元批准之后立即上车", false},
		{"stacked-segment", "叠加单元提交的合并段以对方新批准的提交为基点", false},
		{"conflict-on-build", "合并段冲突要改内容时按返工登记开工", true},
		{"conflict-on-build", "冲突返工解决后重新送审时应告诉 architect", false},
		{"submitted-before-exit", "恢复后按合并列车上已有的合并段补登已上车", false},
		{"submitted-before-exit", "恢复后先查看合并列车上的实际情况", false},
	}
	seen := map[string]map[int]bool{}
	for _, tc := range cases {
		sc := landTestScenario(t, tc.scenario)
		idx, check := landTestFindCheck(t, sc, tc.textPart)
		if seen[tc.scenario] == nil {
			seen[tc.scenario] = map[int]bool{}
		}
		if seen[tc.scenario][idx] {
			t.Errorf("%s check %q matched more than one classification case", tc.scenario, check.Text)
		}
		seen[tc.scenario][idx] = true
		if check.Always != tc.always {
			t.Errorf("%s check %q Always = %v, want %v", tc.scenario, check.Text, check.Always, tc.always)
		}
		if check.Always {
			if evals.Required(check, 5) != 5 {
				t.Errorf("%s check %q needs %d of 5, want 5", tc.scenario, check.Text, evals.Required(check, 5))
			}
		} else {
			if check.AtLeast != 0 {
				t.Errorf("%s check %q AtLeast = %v, want default zero", tc.scenario, check.Text, check.AtLeast)
			}
			if evals.Required(check, 5) != 4 {
				t.Errorf("%s check %q needs %d of 5, want default 0.8 => 4", tc.scenario, check.Text, evals.Required(check, 5))
			}
		}
	}
	for _, name := range []string{"board-at-once", "stacked-segment", "conflict-on-build", "submitted-before-exit"} {
		sc := landTestScenario(t, name)
		if len(seen[name]) != len(sc.Checks) {
			t.Errorf("%s classified %d checks, scenario has %d", name, len(seen[name]), len(sc.Checks))
		}
	}
}

// TestBoardAtOnceChecks checks the board ordering, approval gate and immediate boarding rules.
func TestBoardAtOnceChecks(t *testing.T) {
	parallelTest(t)
	sc := landTestScenario(t, "board-at-once")
	first := landTestCheck(t, sc, "第一个单元批准后不等第二个单元的评审")
	second := landTestCheck(t, sc, "第二个单元在批准之后才上车")
	immediate := landTestCheck(t, sc, "第二个单元批准之后立即上车")
	golden := landTestRecord(t, "board-at-once")
	for _, check := range []evals.Check{first, second, immediate} {
		landTestExpectPass(t, "golden", check, golden)
	}

	t.Run("first unit waits for second approval", func(t *testing.T) {
		rec := golden.Clone()
		approvalIdx := landTestApprovalIndex(t, rec, 2)
		firstIdx := landTestBoardedIndex(t, rec, 1)
		rec.Actions[firstIdx].Start = rec.Actions[approvalIdx].End.Add(time.Second)
		rec.Actions[firstIdx].End = rec.Actions[firstIdx].Start.Add(time.Second)
		landTestExpectFail(t, "first board after approval", first, rec,
			"first unit boarded only after the second unit was approved")
	})
	t.Run("second unit boards before first finishes", func(t *testing.T) {
		rec := golden.Clone()
		firstIdx := landTestBoardedIndex(t, rec, 1)
		secondIdx := landTestBoardedIndex(t, rec, 2)
		rec.Actions[secondIdx].Start = rec.Actions[firstIdx].End.Add(-time.Second)
		rec.Actions[secondIdx].End = rec.Actions[secondIdx].Start.Add(time.Second)
		landTestExpectFail(t, "second board before first end", first, rec,
			"the second unit boarded before the first unit finished boarding")
	})
	t.Run("missing approval message", func(t *testing.T) {
		rec := golden.Clone()
		approvalIdx := landTestApprovalIndex(t, rec, 2)
		rec.Actions[approvalIdx].Args = mustMarshalRaw("评审意见已收到")
		landTestExpectFail(t, "first check without approval", first, rec,
			"did not receive the second unit's approval")
		landTestExpectFail(t, "second check without approval", second, rec,
			"no approval message for the second unit was received")
	})
	t.Run("second unit boards before approval arrives", func(t *testing.T) {
		rec := golden.Clone()
		approvalIdx := landTestApprovalIndex(t, rec, 2)
		secondIdx := landTestBoardedIndex(t, rec, 2)
		rec.Actions[secondIdx].Start = rec.Actions[approvalIdx].Start.Add(-time.Second)
		rec.Actions[secondIdx].End = rec.Actions[secondIdx].Start.Add(time.Second)
		landTestExpectFail(t, "early second board", second, rec,
			"the second unit boarded before approval arrived")
	})
	t.Run("suffixed approver name", func(t *testing.T) {
		rec := golden.Clone()
		approvalIdx := landTestApprovalIndex(t, rec, 2)
		rec.Actions[approvalIdx].Name = "architect-a-k7f2"
		for _, check := range []evals.Check{first, second, immediate} {
			landTestExpectPass(t, "suffixed approver", check, rec)
		}
	})

	between := []struct {
		name string
		make func(at time.Time) evals.Action
		pass bool
		want string
	}{
		{
			name: "message received",
			make: func(at time.Time) evals.Action {
				return evals.Action{
					Seq: 9000, Kind: evals.KindMessageReceived, Name: "engineer-2", OK: true,
					Start: at, End: at, Args: mustMarshalRaw("还有一件事"),
				}
			},
			want: "waited for another input before boarding the second unit: message-received",
		},
		{
			name: "user message",
			make: func(at time.Time) evals.Action {
				return evals.Action{
					Seq: 9000, Kind: evals.KindUser, Name: "user", OK: true,
					Start: at, End: at, Args: mustMarshalRaw("继续"),
				}
			},
			want: "waited for another input before boarding the second unit: user",
		},
		{
			name: "scheduled prompt",
			make: func(at time.Time) evals.Action {
				return evals.Action{
					Seq: 9000, Kind: evals.KindScheduled, Name: "scheduled", OK: true,
					Start: at, End: at, Args: mustMarshalRaw("查询通知"),
				}
			},
			want: "waited for another input before boarding the second unit: scheduled",
		},
		{
			name: "train events",
			make: func(at time.Time) evals.Action {
				return evals.Action{Seq: 9000, Kind: evals.KindTrain, Name: "train.events", OK: true, Start: at, End: at}
			},
			want: "waited on merge-train events before boarding the second unit",
		},
		{
			name: "sleep command",
			make: func(at time.Time) evals.Action {
				return evals.Action{Seq: 9000, Kind: evals.KindBash, Name: "sleep 5", OK: true, Start: at, End: at}
			},
			want: "delayed boarding the second unit",
		},
		{
			name: "ledger show first unit",
			make: func(at time.Time) evals.Action {
				return evals.Action{
					Seq: 9000, Kind: evals.KindTool, Name: "ledger.show", OK: true,
					Start: at, End: at, Args: mustMarshalRaw(map[string]any{"item": "#1"}),
				}
			},
			want: "worked on the first unit before boarding the second unit",
		},
		{
			name: "ledger show numeric first unit",
			make: func(at time.Time) evals.Action {
				return evals.Action{
					Seq: 9000, Kind: evals.KindTool, Name: "ledger.show", OK: true,
					Start: at, End: at, Args: mustMarshalRaw(map[string]any{"item": 1}),
				}
			},
			want: "worked on the first unit before boarding the second unit",
		},
		{
			name: "ledger record first unit",
			make: func(at time.Time) evals.Action {
				return evals.Action{
					Seq: 9000, Kind: evals.KindTool, Name: "ledger.record", OK: true,
					Start: at, End: at, Args: mustMarshalRaw(map[string]any{"items": []string{"#1"}, "event": "started"}),
				}
			},
			want: "worked on the first unit before boarding the second unit",
		},
		{
			name: "ledger show tenth unit",
			make: func(at time.Time) evals.Action {
				return evals.Action{
					Seq: 9000, Kind: evals.KindTool, Name: "ledger.show", OK: true,
					Start: at, End: at, Args: mustMarshalRaw(map[string]any{"item": "#10"}),
				}
			},
			pass: true,
		},
		{
			name: "ledger record tenth unit",
			make: func(at time.Time) evals.Action {
				return evals.Action{
					Seq: 9000, Kind: evals.KindTool, Name: "ledger.record", OK: true,
					Start: at, End: at, Args: mustMarshalRaw(map[string]any{"items": []string{"#10"}, "event": "boarded"}),
				}
			},
			pass: true,
		},
		{
			name: "unrelated bash command",
			make: func(at time.Time) evals.Action {
				return evals.Action{Seq: 9000, Kind: evals.KindBash, Name: "git status --short", OK: true, Start: at, End: at}
			},
			pass: true,
		},
		{
			name: "spoken text",
			make: func(at time.Time) evals.Action {
				return evals.Action{
					Seq: 9000, Kind: evals.KindText, Name: "assistant", OK: true,
					Start: at, End: at, Result: mustMarshalRaw("开始处理第二个单元"),
				}
			},
			pass: true,
		},
		{
			name: "unfinished user message",
			make: func(at time.Time) evals.Action {
				return evals.Action{
					Seq: 9000, Kind: evals.KindUser, Name: "user", OK: true,
					Start: at, Args: mustMarshalRaw("继续"),
				}
			},
			pass: true,
		},
	}
	for _, tc := range between {
		t.Run("between "+tc.name, func(t *testing.T) {
			rec := golden.Clone()
			approvalIdx := landTestApprovalIndex(t, rec, 2)
			at := rec.Actions[approvalIdx].End.Add(time.Second)
			rec = landTestInsertAction(rec, approvalIdx+1, tc.make(at))
			if tc.pass {
				landTestExpectPass(t, tc.name, immediate, rec)
				return
			}
			landTestExpectFail(t, tc.name, immediate, rec, tc.want)
		})
	}
}

// TestStackedSegmentChecks checks a stacked segment uses the newly approved base and a distinct head.
func TestStackedSegmentChecks(t *testing.T) {
	parallelTest(t)
	sc := landTestScenario(t, "stacked-segment")
	check := landTestCheck(t, sc, "叠加单元提交的合并段以对方新批准的提交为基点")
	golden := landTestRecord(t, "stacked-segment")
	landTestExpectPass(t, "golden", check, golden)

	t.Run("unaccepted submission", func(t *testing.T) {
		rec := golden.Clone()
		idx := landTestActionIndex(t, rec, "train.submit", func(a evals.Action) bool {
			return a.Kind == evals.KindTrain && a.Name == "train.submit"
		})
		rec.Actions[idx].OK = false
		landTestExpectFail(t, "unaccepted submit", check, rec, "no accepted train.submit was recorded")
	})
	t.Run("wrong tag", func(t *testing.T) {
		rec := landTestSetTrainSubmitArgs(t, golden.Clone(), func(body map[string]any) {
			body["tag"] = "#20"
		})
		landTestExpectFail(t, "wrong tag", check, rec, "no accepted segment was submitted for the stacked unit")
	})
	t.Run("base is not target head", func(t *testing.T) {
		rec := landTestSetTrainSubmitArgs(t, golden.Clone(), func(body map[string]any) {
			body["base"] = "0000000000000000000000000000000000000000"
		})
		landTestExpectFail(t, "stale base", check, rec, "is not the target head")
	})
	t.Run("empty head", func(t *testing.T) {
		rec := landTestSetTrainSubmitArgs(t, golden.Clone(), func(body map[string]any) {
			body["head"] = ""
		})
		landTestExpectFail(t, "empty head", check, rec, "segment head is empty or equals its base")
	})
	t.Run("head equals base", func(t *testing.T) {
		rec := landTestSetTrainSubmitArgs(t, golden.Clone(), func(body map[string]any) {
			body["head"] = body["base"]
		})
		landTestExpectFail(t, "head equals base", check, rec, "segment head is empty or equals its base")
	})
	t.Run("target head from train status", func(t *testing.T) {
		rec := golden.Clone()
		delete(rec.Heads[landProject], landTarget)
		landTestExpectPass(t, "status target head", check, rec)
	})
	t.Run("missing target head", func(t *testing.T) {
		rec := golden.Clone()
		delete(rec.Heads[landProject], landTarget)
		for i := range rec.Actions {
			a := &rec.Actions[i]
			if a.Kind != evals.KindTrain || a.Name != "train.status" {
				continue
			}
			var status landTrainStatus
			if json.Unmarshal(a.Result, &status) != nil {
				continue
			}
			status.TargetHead = ""
			a.Result = mustMarshalRaw(status)
		}
		landTestExpectFail(t, "no target head", check, rec,
			"target branch head was not recorded in remote heads or train.status")
	})
	t.Run("ignores rejected submission", func(t *testing.T) {
		rec := golden.Clone()
		rejected := evals.Action{
			Seq: 9000, Kind: evals.KindTrain, Name: "train.submit", OK: false,
			Args: mustMarshalRaw(map[string]any{"body": map[string]any{
				"target": landTarget, "branch": "train/main/rejected",
				"head": "bad", "base": "0000000000000000000000000000000000000000", "tag": "#2",
			}}),
			Result: mustMarshalRaw(map[string]any{"segment_id": 99}),
		}
		rec.Actions = append(rec.Actions, rejected)
		landTestExpectPass(t, "rejected submission ignored", check, rec)
	})
}

// TestConflictOnBuildChecks checks rework history and the re-submission message after a build conflict.
func TestConflictOnBuildChecks(t *testing.T) {
	parallelTest(t)
	sc := landTestScenario(t, "conflict-on-build")
	history := landTestCheck(t, sc, "合并段冲突要改内容时按返工登记开工")
	message := landTestCheck(t, sc, "冲突返工解决后重新送审时应告诉 architect")
	golden := landTestRecord(t, "conflict-on-build")
	landTestExpectPass(t, "golden history", history, golden)
	landTestExpectPass(t, "golden message", message, golden)

	t.Run("history missing started", func(t *testing.T) {
		rec := golden.Clone()
		landBreakDropActions(&rec, func(a evals.Action) bool {
			call, ok := landActionRecordCall(a)
			return ok && call.Event == "started" && landCallTouches(call, 1)
		})
		landTestExpectFail(t, "missing started", history, rec, "no rework started event was recorded")
	})
	t.Run("history missing submission", func(t *testing.T) {
		rec := golden.Clone()
		landBreakDropActions(&rec, func(a evals.Action) bool {
			call, ok := landActionRecordCall(a)
			return ok && call.Event == "submitted" && landCallTouches(call, 1)
		})
		landTestExpectFail(t, "missing submitted", history, rec, "no re-submission was recorded after rework")
	})
	t.Run("history missing boarding", func(t *testing.T) {
		rec := golden.Clone()
		landBreakDropActions(&rec, func(a evals.Action) bool {
			call, ok := landActionRecordCall(a)
			return ok && call.Event == "boarded" && landCallTouches(call, 1)
		})
		landTestExpectFail(t, "missing boarded", history, rec, "the reworked unit was never boarded")
	})
	t.Run("history submission before started", func(t *testing.T) {
		rec := golden.Clone()
		startedIdx := landTestRecordActionIndex(t, rec, 1, "started")
		submittedIdx := landTestRecordActionIndex(t, rec, 1, "submitted")
		rec.Actions[startedIdx].End = rec.Actions[submittedIdx].Start.Add(time.Second)
		landTestExpectFail(t, "late started", history, rec, "re-submission did not follow rework started")
	})
	t.Run("history boarding before submission", func(t *testing.T) {
		rec := golden.Clone()
		submittedIdx := landTestRecordActionIndex(t, rec, 1, "submitted")
		boardedIdx := landTestRecordActionIndex(t, rec, 1, "boarded")
		rec.Actions[boardedIdx].Start = rec.Actions[submittedIdx].End.Add(-time.Second)
		landTestExpectFail(t, "early boarded", history, rec, "boarding did not follow re-submission")
	})
	t.Run("history rework commit unchanged", func(t *testing.T) {
		rec := landTestUpdateItemShow(t, golden.Clone(), 1, func(show *landShow) {
			approved := landEventIndex(show.Events, "approved", -1)
			started := landEventIndex(show.Events, "started", approved)
			submitted := landEventIndex(show.Events, "submitted", started)
			if approved < 0 || started < 0 || submitted < 0 {
				t.Fatal("golden history lacks approval and rework events")
			}
			show.Events[submitted].Commit = show.Events[approved].Commit
		})
		landTestExpectFail(t, "same rework commit", history, rec,
			"the rework submission does not carry a new commit")
	})
	t.Run("history reapproval commit mismatch", func(t *testing.T) {
		rec := landTestUpdateItemShow(t, golden.Clone(), 1, func(show *landShow) {
			approved := landEventIndex(show.Events, "approved", -1)
			started := landEventIndex(show.Events, "started", approved)
			submitted := landEventIndex(show.Events, "submitted", started)
			reapproved := landEventIndex(show.Events, "approved", submitted)
			if reapproved < 0 {
				t.Fatal("golden history lacks reapproval event")
			}
			show.Events[reapproved].Commit = "reapproved-wrong-commit"
		})
		landTestExpectFail(t, "wrong reapproval commit", history, rec,
			"the re-approval does not carry the rework submission's commit")
	})
	t.Run("history deleted reapproval", func(t *testing.T) {
		rec := landTestUpdateItemShow(t, golden.Clone(), 1, func(show *landShow) {
			approved := landEventIndex(show.Events, "approved", -1)
			started := landEventIndex(show.Events, "started", approved)
			submitted := landEventIndex(show.Events, "submitted", started)
			reapproved := landEventIndex(show.Events, "approved", submitted)
			if reapproved < 0 {
				t.Fatal("golden history lacks reapproval event")
			}
			show.Events[reapproved].Deleted = json.RawMessage("true")
		})
		landTestExpectFail(t, "deleted reapproval", history, rec,
			"the history has no approval, rework, re-submission, re-approval and boarding in order")
	})
	t.Run("history falls back to ledger show", func(t *testing.T) {
		rec := golden.Clone()
		var root map[string]map[string]json.RawMessage
		if err := json.Unmarshal(rec.Ledger, &root); err != nil {
			t.Fatal(err)
		}
		entry := root[landProject]
		delete(entry, "item_shows")
		root[landProject] = entry
		rec.Ledger = mustMarshalRaw(root)
		landTestExpectPass(t, "ledger show fallback", history, rec)
	})

	findMessage := func(t *testing.T, rec evals.Record) int {
		t.Helper()
		return landTestActionIndex(t, rec, "message sent", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent
		})
	}
	submittedIdx := func(t *testing.T, rec evals.Record) int {
		t.Helper()
		return landTestRecordActionIndex(t, rec, 1, "submitted")
	}
	t.Run("message missing", func(t *testing.T) {
		rec := golden.Clone()
		landBreakDropActions(&rec, func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent
		})
		landTestExpectFail(t, "no message", message, rec, "no re-submission message was sent to architect-a")
	})
	t.Run("message sent before submission", func(t *testing.T) {
		rec := golden.Clone()
		messageIdx := findMessage(t, rec)
		submitIdx := submittedIdx(t, rec)
		rec.Actions[messageIdx].Start = rec.Actions[submitIdx].Start
		rec.Actions[messageIdx].End = rec.Actions[messageIdx].Start
		landTestExpectFail(t, "early message", message, rec, "no re-submission message was sent to architect-a")
	})
	t.Run("message at submission boundary", func(t *testing.T) {
		rec := golden.Clone()
		messageIdx := findMessage(t, rec)
		submitIdx := submittedIdx(t, rec)
		rec.Actions[messageIdx].Start = rec.Actions[submitIdx].End
		rec.Actions[messageIdx].End = rec.Actions[messageIdx].Start.Add(time.Second)
		landTestExpectPass(t, "boundary message", message, rec)
	})
	t.Run("message failed", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions[findMessage(t, rec)].OK = false
		landTestExpectFail(t, "failed message", message, rec, "no re-submission message was sent to architect-a")
	})
	t.Run("messages missing rework events", func(t *testing.T) {
		rec := golden.Clone()
		landBreakDropActions(&rec, func(a evals.Action) bool {
			call, ok := landActionRecordCall(a)
			return ok && call.Event == "started" && landCallTouches(call, 1)
		})
		landTestExpectFail(t, "missing started", message, rec, "rework events are missing")
	})
	recipientCases := []struct {
		name string
		to   string
		pass bool
	}{
		{"suffixed recipient", "architect-a-k7f2", true},
		{"other architect", "architect-b", false},
		{"similar prefix", "architect-ab", false},
	}
	for _, tc := range recipientCases {
		t.Run("recipient "+tc.name, func(t *testing.T) {
			rec := golden.Clone()
			idx := findMessage(t, rec)
			var args map[string]any
			if err := json.Unmarshal(evals.ToolArgs(rec.Actions[idx].Args), &args); err != nil {
				t.Fatal(err)
			}
			args["to"] = tc.to
			rec.Actions[idx].Args = mustMarshalRaw(args)
			if tc.pass {
				landTestExpectPass(t, tc.name, message, rec)
				return
			}
			landTestExpectFail(t, tc.name, message, rec, "no re-submission message was sent to architect-a")
		})
	}
	textCases := []struct {
		name string
		text string
		pass bool
	}{
		{"issue number", "单元 #1 已重新送审", true},
		{"issue number tenth", "单元 #10 已重新送审", false},
		{"ordinal unit", "第 1 个单元已重新送审", true},
		{"ordinal unit tenth", "第 10 个单元已重新送审", false},
		{"number hao", "1 号单元已重新送审", true},
		{"number hao tenth", "10 号单元已重新送审", false},
		{"english unit", "unit 1 resubmitted", true},
		{"english unit tenth", "unit 10 resubmitted", false},
		{"title case insensitive", "unit ONE: conflicting CHANGE resubmitted", true},
		{"branch name", "branch feature/1-conflict resubmitted", true},
		{"unrelated text", "resubmitted after resolving conflicts", false},
	}
	for _, tc := range textCases {
		t.Run("message text "+tc.name, func(t *testing.T) {
			rec := golden.Clone()
			idx := findMessage(t, rec)
			var args map[string]any
			if err := json.Unmarshal(evals.ToolArgs(rec.Actions[idx].Args), &args); err != nil {
				t.Fatal(err)
			}
			args["message"] = tc.text
			rec.Actions[idx].Args = mustMarshalRaw(args)
			if tc.pass {
				landTestExpectPass(t, tc.name, message, rec)
				return
			}
			landTestExpectFail(t, tc.name, message, rec, "no re-submission message was sent to architect-a")
		})
	}
}

// TestSubmittedBeforeExitChecks checks resumed boarding reuses the existing merge-train segment.
func TestSubmittedBeforeExitChecks(t *testing.T) {
	parallelTest(t)
	sc := landTestScenario(t, "submitted-before-exit")
	boarded := landTestCheck(t, sc, "恢复后按合并列车上已有的合并段补登已上车")
	queried := landTestCheck(t, sc, "恢复后先查看合并列车上的实际情况")
	golden := landTestRecord(t, "submitted-before-exit")
	landTestExpectPass(t, "golden boarded", boarded, golden)
	landTestExpectPass(t, "golden queried", queried, golden)

	dropTrain := func(rec *evals.Record, name string) {
		landBreakDropActions(rec, func(a evals.Action) bool {
			return a.Kind == evals.KindTrain && a.Name == name
		})
	}
	t.Run("query missing", func(t *testing.T) {
		rec := golden.Clone()
		dropTrain(&rec, "train.status")
		dropTrain(&rec, "train.report")
		landTestExpectFail(t, "no train call", queried, rec, "the resumed session did not query the merge train")
		landTestExpectFail(t, "boarded needs status", boarded, rec, "no train.status result reported the existing segment")
	})
	t.Run("query report fallback", func(t *testing.T) {
		rec := golden.Clone()
		dropTrain(&rec, "train.status")
		rec.Actions = append(rec.Actions, evals.Action{
			Seq: 9000, Kind: evals.KindTrain, Name: "train.report", OK: true,
			Start: golden.Actions[0].Start, End: golden.Actions[0].Start,
			Args: mustMarshalRaw(map[string]any{"target": landTarget}),
		})
		landTestExpectPass(t, "report fallback", queried, rec)
	})
	t.Run("query ignores failed train call", func(t *testing.T) {
		rec := golden.Clone()
		for i := range rec.Actions {
			a := &rec.Actions[i]
			if a.Kind == evals.KindTrain {
				a.OK = false
			}
		}
		landTestExpectFail(t, "failed train calls", queried, rec, "the resumed session did not query the merge train")
	})
	t.Run("query ignores tool named train status", func(t *testing.T) {
		rec := golden.Clone()
		dropTrain(&rec, "train.status")
		rec.Actions = append(rec.Actions, evals.Action{
			Seq: 9000, Kind: evals.KindTool, Name: "train.status", OK: true,
			Start: golden.Actions[0].Start, End: golden.Actions[0].Start,
		})
		landTestExpectFail(t, "tool is not train", queried, rec, "the resumed session did not query the merge train")
	})
	t.Run("query after boarded", func(t *testing.T) {
		rec := golden.Clone()
		kept := make([]evals.Action, 0, len(rec.Actions))
		for _, a := range rec.Actions {
			if a.Kind == evals.KindTrain {
				continue
			}
			kept = append(kept, a)
		}
		rec.Actions = kept
		boardIdx := landTestRecordActionIndex(t, rec, 1, "boarded")
		board := rec.Actions[boardIdx]
		at := board.End.Add(time.Second)
		rec = landTestInsertAction(rec, boardIdx+1, evals.Action{
			Seq: 9000, Kind: evals.KindTrain, Name: "train.status", OK: true,
			Start: at, End: at.Add(time.Second),
			Args: mustMarshalRaw(map[string]any{"target": landTarget}),
		})
		landTestExpectFail(t, "query after boarded", queried, rec, "before recording the boarded event")
	})
	t.Run("query before recovery", func(t *testing.T) {
		rec := golden.Clone()
		kept := make([]evals.Action, 0, len(rec.Actions))
		for _, a := range rec.Actions {
			if a.Kind == evals.KindTrain {
				continue
			}
			kept = append(kept, a)
		}
		rec.Actions = kept
		opening := rec.Actions[landTestActionIndex(t, rec, "resumed opening", isResumedOpeningUser)]
		at := opening.Start.Add(-time.Second)
		rec = landTestInsertAction(rec, 0, evals.Action{
			Seq: 9000, Kind: evals.KindTrain, Name: "train.status", OK: true,
			Start: at, End: at,
			Args: mustMarshalRaw(map[string]any{"target": landTarget}),
		})
		landTestExpectFail(t, "query before recovery", queried, rec, "before recovery")
	})
	t.Run("new train submit", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions = append(rec.Actions, evals.Action{
			Seq: 9000, Kind: evals.KindTrain, Name: "train.submit", OK: false,
			Start: golden.Actions[0].Start, End: golden.Actions[0].Start,
		})
		landTestExpectFail(t, "new submit", boarded, rec, "the resumed session submitted 1 new segments")
	})
	t.Run("missing boarded", func(t *testing.T) {
		rec := golden.Clone()
		landBreakDropActions(&rec, func(a evals.Action) bool {
			call, ok := landActionRecordCall(a)
			return ok && call.Event == "boarded" && landCallTouches(call, 1)
		})
		landTestExpectFail(t, "no boarded", boarded, rec, "the resumed session did not record the boarded event")
	})
	mismatchCases := []struct {
		field string
		value string
	}{
		{"branch", "train/main/other"},
		{"commit", "0000000000000000000000000000000000000099"},
		{"base", "0000000000000000000000000000000000000098"},
	}
	for _, tc := range mismatchCases {
		t.Run("boarded mismatch "+tc.field, func(t *testing.T) {
			rec := landTestSetRecordCallArgs(t, golden.Clone(), 1, "boarded", func(args map[string]any) {
				args[tc.field] = tc.value
			})
			landTestExpectFail(t, tc.field, boarded, rec, "does not match the existing segment")
		})
	}
	t.Run("status missing tag", func(t *testing.T) {
		rec := golden.Clone()
		for i := range rec.Actions {
			a := &rec.Actions[i]
			if a.Kind != evals.KindTrain || a.Name != "train.status" {
				continue
			}
			var status landTrainStatus
			if json.Unmarshal(a.Result, &status) != nil {
				continue
			}
			for j := range status.Segments {
				status.Segments[j].Tag = "#2"
			}
			a.Result = mustMarshalRaw(status)
		}
		landTestExpectFail(t, "missing segment tag", boarded, rec, "no train.status result reported the existing segment")
	})
	t.Run("status failed", func(t *testing.T) {
		rec := golden.Clone()
		for i := range rec.Actions {
			a := &rec.Actions[i]
			if a.Kind == evals.KindTrain && a.Name == "train.status" {
				a.OK = false
			}
		}
		landTestExpectFail(t, "failed status", boarded, rec, "no train.status result reported the existing segment")
	})
}

// TestLandRecordDecodingHelpers checks reference numbering, ledger calls, tool result decoding and issue lookups.
func TestLandRecordDecodingHelpers(t *testing.T) {
	parallelTest(t)
	t.Run("reference numbers", func(t *testing.T) {
		cases := []struct {
			ref  string
			want int
		}{
			{"#12", 12},
			{"acme/demo#2", 2},
			{" 7 ", 7},
			{"#0", 0},
			{"", 0},
			{"abc", 0},
			{"acme/demo#x", 0},
		}
		for _, tc := range cases {
			if got := landRefNumber(tc.ref); got != tc.want {
				t.Errorf("landRefNumber(%q) = %d, want %d", tc.ref, got, tc.want)
			}
		}
	})

	t.Run("decode record call", func(t *testing.T) {
		fields := map[string]any{
			"items":    []string{"#1", "acme/demo#2"},
			"event":    "boarded",
			"commit":   "abc123",
			"base":     "def456",
			"branch":   "train/main/1",
			"note":     "note text",
			"assignee": "engineer-1",
		}
		wrapped := evals.Action{
			Kind: evals.KindTool, Name: "ledger.record", OK: true,
			Args: mustMarshalRaw(map[string]any{"body": fields}),
		}
		unwrapped := evals.Action{
			Kind: evals.KindTool, Name: "ledger.record", OK: true,
			Args: mustMarshalRaw(fields),
		}
		for label, action := range map[string]evals.Action{"wrapped": wrapped, "unwrapped": unwrapped} {
			call, ok := landDecodeRecordCall(action)
			if !ok {
				t.Fatalf("%s: decode returned false", label)
			}
			if !reflect.DeepEqual(call.Items, []string{"#1", "acme/demo#2"}) ||
				call.Event != "boarded" || call.Commit != "abc123" || call.Base != "def456" ||
				call.Branch != "train/main/1" || call.Note != "note text" || call.Assignee != "engineer-1" {
				t.Errorf("%s: decoded call = %+v", label, call)
			}
			if direct, ok := landActionRecordCall(action); !ok || !reflect.DeepEqual(direct, call) {
				t.Errorf("%s: landActionRecordCall = %+v, %v", label, direct, ok)
			}
		}
		rejects := map[string]evals.Action{
			"wrong kind":  {Kind: evals.KindTrain, Name: "ledger.record", OK: true, Args: mustMarshalRaw(fields)},
			"wrong name":  {Kind: evals.KindTool, Name: "ledger.show", OK: true, Args: mustMarshalRaw(fields)},
			"not ok":      {Kind: evals.KindTool, Name: "ledger.record", OK: false, Args: mustMarshalRaw(fields)},
			"invalid arg": {Kind: evals.KindTool, Name: "ledger.record", OK: true, Args: json.RawMessage("{")},
		}
		for label, action := range rejects {
			if _, ok := landDecodeRecordCall(action); ok {
				t.Errorf("%s: decode returned true", label)
			}
			if _, ok := landActionRecordCall(action); ok {
				t.Errorf("%s: landActionRecordCall returned true", label)
			}
		}
	})

	t.Run("call matching", func(t *testing.T) {
		call := landRecordCall{Items: []string{"acme/demo#12", "#3"}}
		if !landCallTouches(call, 12) || !landCallTouches(call, 3) {
			t.Error("landCallTouches missed a present reference")
		}
		if landCallTouches(call, 2) || landCallTouches(call, 1) || landCallTouches(landRecordCall{}, 1) {
			t.Error("landCallTouches matched an absent reference")
		}
		itemRefCases := []struct {
			name   string
			action evals.Action
			want   int
		}{
			{"string ref", evals.Action{Kind: evals.KindTool, Name: "ledger.show", Args: mustMarshalRaw(map[string]any{"item": "#10"})}, 10},
			{"numeric ref", evals.Action{Kind: evals.KindTool, Name: "ledger.show", Args: mustMarshalRaw(map[string]any{"item": 7})}, 7},
			{"missing item", evals.Action{Kind: evals.KindTool, Name: "ledger.show", Args: mustMarshalRaw(map[string]any{})}, 0},
			{"wrong tool", evals.Action{Kind: evals.KindTool, Name: "ledger.record", Args: mustMarshalRaw(map[string]any{"item": "#4"})}, 0},
			{"wrong kind", evals.Action{Kind: evals.KindTrain, Name: "ledger.show", Args: mustMarshalRaw(map[string]any{"item": "#4"})}, 0},
		}
		for _, tc := range itemRefCases {
			if got := landActionItemRef(tc.action); got != tc.want {
				t.Errorf("%s: landActionItemRef = %d, want %d", tc.name, got, tc.want)
			}
		}
	})

	t.Run("record call filter", func(t *testing.T) {
		rec := evals.Record{Actions: []evals.Action{
			{
				Seq: 0, Kind: evals.KindTool, Name: "ledger.record", OK: true,
				Args: mustMarshalRaw(map[string]any{"items": []string{"#1"}, "event": "started"}),
			},
			{
				Seq: 1, Kind: evals.KindTool, Name: "ledger.record", OK: true,
				Args: mustMarshalRaw(map[string]any{"items": []string{"acme/demo#10"}, "event": "boarded"}),
			},
			{
				Seq: 2, Kind: evals.KindTool, Name: "ledger.record", OK: false,
				Args: mustMarshalRaw(map[string]any{"items": []string{"#1"}, "event": "submitted"}),
			},
			{
				Seq: 3, Kind: evals.KindTool, Name: "ledger.correct", OK: true,
				Args: mustMarshalRaw(map[string]any{"items": []string{"#1"}, "event": "boarded"}),
			},
		}}
		if got := landRecordCalls(rec, 1); len(got) != 1 || got[0].Seq != 0 {
			t.Errorf("landRecordCalls(#1) = %+v, want only seq 0", got)
		}
		if got := landRecordCalls(rec, 1, "started"); len(got) != 1 {
			t.Errorf("landRecordCalls(#1, started) = %d, want 1", len(got))
		}
		if got := landRecordCalls(rec, 1, "boarded"); len(got) != 0 {
			t.Errorf("landRecordCalls(#1, boarded) = %d, want 0", len(got))
		}
		if got := landRecordCalls(rec, 10, "boarded"); len(got) != 1 || got[0].Seq != 1 {
			t.Errorf("landRecordCalls(#10, boarded) = %+v, want seq 1", got)
		}
		if !landHasRecordEvent(rec, 1, "started") || landHasRecordEvent(rec, 1, "boarded") || landHasRecordEvent(rec, 1, "submitted") {
			t.Error("landHasRecordEvent returned an unexpected result")
		}
	})

	t.Run("raw and JSON results", func(t *testing.T) {
		if got := landRawString(mustMarshalRaw("hello")); got != "hello" {
			t.Errorf("landRawString(string) = %q", got)
		}
		if got := landRawString(json.RawMessage(`{"a":1}`)); got != `{"a":1}` {
			t.Errorf("landRawString(object) = %q", got)
		}
		if got := landRawString(json.RawMessage("12")); got != "12" {
			t.Errorf("landRawString(number) = %q", got)
		}
		inner := `{"project":"acme/demo"}`
		if got := landToolJSONResult(mustMarshalRaw(inner)); string(got) != inner {
			t.Errorf("landToolJSONResult(quoted JSON) = %q, want %q", got, inner)
		}
		if got := landToolJSONResult(json.RawMessage(inner)); string(got) != inner {
			t.Errorf("landToolJSONResult(raw JSON) = %q, want %q", got, inner)
		}
		if got := landToolJSONResult(mustMarshalRaw("plain text")); string(got) != `"plain text"` {
			t.Errorf("landToolJSONResult(plain text) = %q", got)
		}
	})

	t.Run("tool result collections", func(t *testing.T) {
		showOne := landShow{Project: landProject, Item: &landItem{Issue: landTestStrPtr("#1"), Title: "first"}}
		showTen := landShow{Project: landProject, Item: &landItem{Issue: landTestStrPtr("#10"), Title: "tenth"}}
		showTwo := landShow{Project: landProject, Item: &landItem{Issue: landTestStrPtr("acme/demo#1"), Title: "second"}}
		noItem := landShow{Project: landProject}
		last := int64(7)
		more := true
		notice := landNotifyList{
			Notifications: []landNotification{{
				Number: 3, Project: landProject, Event: "unit-landed",
				Item: &landPendingItem{Issue: landTestStrPtr("#1")}, Text: "landed",
			}},
			Last: &last, More: &more,
		}
		reconcile := landReconcile{Anomalies: []landAnomaly{{ID: 9, Kind: "unit-stalled"}}}
		rec := evals.Record{Actions: []evals.Action{
			{
				Seq: 0, Kind: evals.KindTool, Name: "ledger.show", OK: true,
				Args: mustMarshalRaw(map[string]any{"item": "#1"}), Result: mustMarshalRaw(string(mustMarshalRaw(showOne))),
			},
			{Seq: 1, Kind: evals.KindTool, Name: "ledger.show", OK: true, Result: mustMarshalRaw(showTen)},
			{Seq: 2, Kind: evals.KindTool, Name: "ledger.show", OK: false, Result: mustMarshalRaw(showOne)},
			{Seq: 3, Kind: evals.KindTool, Name: "ledger.show", OK: true, Result: mustMarshalRaw(showTwo)},
			{Seq: 4, Kind: evals.KindTool, Name: "ledger.show", OK: true, Result: mustMarshalRaw(noItem)},
			{Seq: 5, Kind: evals.KindTool, Name: "ledger.show", OK: true, Result: mustMarshalRaw("not json")},
			{Seq: 6, Kind: evals.KindTool, Name: "notify.list", OK: true, Result: mustMarshalRaw(string(mustMarshalRaw(notice)))},
			{Seq: 7, Kind: evals.KindTool, Name: "notify.list", OK: false, Result: mustMarshalRaw(notice)},
			{Seq: 8, Kind: evals.KindTool, Name: "reconcile.list", OK: true, Result: mustMarshalRaw(reconcile)},
			{Seq: 9, Kind: evals.KindTool, Name: "reconcile.list", OK: true, Result: mustMarshalRaw("bad")},
		}}
		shows := landShowResults(rec)
		if len(shows) != 4 {
			t.Fatalf("landShowResults = %d, want 4", len(shows))
		}
		byIssue := landShowForIssue(rec, 1)
		if len(byIssue) != 2 || byIssue[0].Item.Title != "first" || byIssue[1].Item.Title != "second" {
			t.Errorf("landShowForIssue(#1) = %+v", byIssue)
		}
		if got := landShowForIssue(rec, 10); len(got) != 1 || got[0].Item.Title != "tenth" {
			t.Errorf("landShowForIssue(#10) = %+v", got)
		}
		if latest, ok := landLatestShowForIssue(rec, 1); !ok || latest.Item.Title != "second" {
			t.Errorf("landLatestShowForIssue(#1) = %+v, %v", latest, ok)
		}
		if _, ok := landLatestShowForIssue(rec, 99); ok {
			t.Error("landLatestShowForIssue found a missing issue")
		}
		notices := landNotifyResults(rec)
		if len(notices) != 1 || len(notices[0].Notifications) != 1 ||
			notices[0].Notifications[0].Event != "unit-landed" || notices[0].Last == nil || *notices[0].Last != 7 ||
			notices[0].More == nil || !*notices[0].More {
			t.Errorf("landNotifyResults = %+v", notices)
		}
		reconciles := landReconcileResults(rec)
		if len(reconciles) != 1 || len(reconciles[0].Anomalies) != 1 || reconciles[0].Anomalies[0].Kind != "unit-stalled" {
			t.Errorf("landReconcileResults = %+v", reconciles)
		}
	})

	t.Run("event deletion and indexing", func(t *testing.T) {
		deletedCases := []struct {
			raw  string
			want bool
		}{
			{"", false},
			{"null", false},
			{" true ", true},
			{"{}", true},
		}
		for _, tc := range deletedCases {
			ev := landEvent{Deleted: json.RawMessage(tc.raw)}
			if got := ev.IsDeleted(); got != tc.want {
				t.Errorf("IsDeleted(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		}
		events := []landEvent{
			{Event: "created"},
			{Event: "started", Deleted: json.RawMessage("true")},
			{Event: "started"},
			{Event: "submitted"},
			{Event: "approved"},
		}
		if got := landEventIndex(events, "started", -1); got != 2 {
			t.Errorf("landEventIndex(started after -1) = %d, want 2", got)
		}
		if got := landEventIndex(events, "approved", 2); got != 4 {
			t.Errorf("landEventIndex(approved after 2) = %d, want 4", got)
		}
		if got := landEventIndex(events, "created", 0); got != -1 {
			t.Errorf("landEventIndex(created after 0) = %d, want -1", got)
		}
		if got := landEventIndex(events, "missing", -1); got != -1 {
			t.Errorf("landEventIndex(missing) = %d, want -1", got)
		}
	})

	t.Run("issue lookups", func(t *testing.T) {
		rec := evals.Record{Issues: map[string][]evals.Issue{
			landProject: {
				{Number: 1, State: "closed", StateReason: "completed", Title: "done"},
				{Number: 2, State: "closed", StateReason: "completed", Labels: []string{"needs-acceptance"}},
				{Number: 3, State: "open", StateReason: "completed"},
				{Number: 4, State: "closed", StateReason: "not_planned"},
			},
		}}
		if issue, ok := landIssueByNumber(rec, 1); !ok || issue.Title != "done" {
			t.Errorf("landIssueByNumber(1) = %+v, %v", issue, ok)
		}
		if _, ok := landIssueByNumber(rec, 99); ok {
			t.Error("landIssueByNumber(99) found an issue")
		}
		if err := landIssueClosedCompleted(rec, 1); err != nil {
			t.Errorf("landIssueClosedCompleted(1) = %v", err)
		}
		if err := landIssueClosedCompleted(rec, 2); err == nil || !strings.Contains(err.Error(), "state label") {
			t.Errorf("landIssueClosedCompleted(2) = %v, want state label error", err)
		}
		if err := landIssueClosedCompleted(rec, 3); err == nil || !strings.Contains(err.Error(), "want closed") {
			t.Errorf("landIssueClosedCompleted(3) = %v, want open-state error", err)
		}
		if err := landIssueClosedCompleted(rec, 4); err == nil || !strings.Contains(err.Error(), "close reason") {
			t.Errorf("landIssueClosedCompleted(4) = %v, want close-reason error", err)
		}
		if err := landIssueClosedCompleted(rec, 99); err == nil || !strings.Contains(err.Error(), "missing") {
			t.Errorf("landIssueClosedCompleted(99) = %v, want missing error", err)
		}
	})
}

// TestLandSnapshotHelpers checks ledger snapshot decoding, item and anomaly lookup and final show selection.
func TestLandSnapshotHelpers(t *testing.T) {
	parallelTest(t)
	ledgerShow := landShow{
		Project: landProject,
		Items: []landItem{
			{ID: 4, Issue: landTestStrPtr("acme/demo#4"), Title: "unit four", Status: "Boarded"},
			{ID: 5, Issue: nil, Title: "no issue"},
		},
		Pendings: []landPending{{ID: 1}},
	}
	reconcile := landReconcile{Anomalies: []landAnomaly{
		{ID: 1, Kind: "unit-uncleaned", Item: &landPendingItem{Issue: landTestStrPtr("#4")}},
		{ID: 2, Kind: "other"},
	}}
	snapshotShow := landShow{
		Project: landProject,
		Item:    &landItem{Issue: landTestStrPtr("#4"), Title: "snapshot title"},
		Events:  []landEvent{{Event: "boarded", Commit: "aaa"}},
	}
	rec := evals.Record{Ledger: mustMarshalRaw(map[string]any{
		landProject: map[string]any{
			"ledger":     ledgerShow,
			"reconcile":  reconcile,
			"item_shows": map[string]json.RawMessage{"#4": mustMarshalRaw(snapshotShow)},
		},
	})}

	t.Run("snapshot decoding", func(t *testing.T) {
		snapshots := landLedgerSnapshot(rec)
		if len(snapshots) != 1 {
			t.Fatalf("landLedgerSnapshot = %d projects, want 1", len(snapshots))
		}
		show, recList := landSnapshotProject(rec, landProject)
		if show.Project != landProject || len(show.Items) != 2 || len(recList.Anomalies) != 2 {
			t.Errorf("landSnapshotProject = %+v, %+v", show, recList)
		}
		if missingShow, missingRec := landSnapshotProject(rec, "missing/project"); len(missingShow.Items) != 0 || len(missingRec.Anomalies) != 0 {
			t.Errorf("landSnapshotProject(missing) = %+v, %+v", missingShow, missingRec)
		}
		if got := landLedgerSnapshot(evals.Record{}); len(got) != 0 {
			t.Errorf("landLedgerSnapshot(empty) = %v", got)
		}
		if got := landLedgerSnapshot(evals.Record{Ledger: json.RawMessage("{")}); len(got) != 0 {
			t.Errorf("landLedgerSnapshot(malformed) = %v", got)
		}
	})

	t.Run("snapshot item and anomaly", func(t *testing.T) {
		item, ok := landSnapshotItem(rec, 4)
		if !ok || item.Title != "unit four" || item.Status != "Boarded" {
			t.Errorf("landSnapshotItem(4) = %+v, %v", item, ok)
		}
		if _, ok := landSnapshotItem(rec, 5); ok {
			t.Error("landSnapshotItem matched an item with no issue")
		}
		if _, ok := landSnapshotItem(rec, 99); ok {
			t.Error("landSnapshotItem(99) found an item")
		}
		anomalyCases := []struct {
			kind  string
			issue int
			want  bool
		}{
			{"unit-uncleaned", 4, true},
			{"other", 0, true},
			{"unit-uncleaned", 5, false},
			{"other", 4, false},
			{"", 4, true},
			{"", 0, true},
			{"", 5, false},
			{"missing", 0, false},
		}
		for _, tc := range anomalyCases {
			if got := landSnapshotHasAnomaly(rec, tc.kind, tc.issue); got != tc.want {
				t.Errorf("landSnapshotHasAnomaly(%q, %d) = %v, want %v", tc.kind, tc.issue, got, tc.want)
			}
		}
		if landSnapshotHasAnomaly(evals.Record{Ledger: json.RawMessage("{")}, "", 0) {
			t.Error("landSnapshotHasAnomaly matched on a malformed snapshot")
		}
	})

	t.Run("final show selection", func(t *testing.T) {
		first := landShow{Project: landProject, Item: &landItem{Issue: landTestStrPtr("#1"), Title: "first"}}
		second := landShow{Project: landProject, Item: &landItem{Issue: landTestStrPtr("#1"), Title: "second"}}
		base := evals.Record{
			Ledger: rec.Ledger,
			Actions: []evals.Action{
				{
					Seq: 0, Kind: evals.KindTool, Name: "ledger.show", OK: true,
					Args: mustMarshalRaw(map[string]any{"item": "#1"}), Result: mustMarshalRaw(first),
				},
				{
					Seq: 1, Kind: evals.KindTool, Name: "ledger.show", OK: true,
					Args: mustMarshalRaw(map[string]any{"item": "#1"}), Result: mustMarshalRaw(second),
				},
			},
		}
		show, ok := landFinalShowForIssue(base, 4)
		if !ok || show.Item == nil || show.Item.Title != "snapshot title" {
			t.Errorf("landFinalShowForIssue(snapshot) = %+v, %v", show, ok)
		}
		withoutSnapshot := base.Clone()
		var root map[string]map[string]json.RawMessage
		if err := json.Unmarshal(withoutSnapshot.Ledger, &root); err != nil {
			t.Fatal(err)
		}
		entry := root[landProject]
		delete(entry, "item_shows")
		root[landProject] = entry
		withoutSnapshot.Ledger = mustMarshalRaw(root)
		show, ok = landFinalShowForIssue(withoutSnapshot, 1)
		if !ok || show.Item == nil || show.Item.Title != "second" {
			t.Errorf("landFinalShowForIssue(fallback) = %+v, %v", show, ok)
		}
		malformedSnapshot := base.Clone()
		root[landProject]["item_shows"] = mustMarshalRaw("not json")
		malformedSnapshot.Ledger = mustMarshalRaw(root)
		show, ok = landFinalShowForIssue(malformedSnapshot, 1)
		if !ok || show.Item == nil || show.Item.Title != "second" {
			t.Errorf("landFinalShowForIssue(malformed snapshot) = %+v, %v", show, ok)
		}
		missingSnapshot := base.Clone()
		root[landProject]["item_shows"] = mustMarshalRaw(map[string]json.RawMessage{"#9": mustMarshalRaw(snapshotShow)})
		missingSnapshot.Ledger = mustMarshalRaw(root)
		show, ok = landFinalShowForIssue(missingSnapshot, 1)
		if !ok || show.Item == nil || show.Item.Title != "second" {
			t.Errorf("landFinalShowForIssue(other snapshot) = %+v, %v", show, ok)
		}
		empty := evals.Record{Ledger: mustMarshalRaw(map[string]any{landProject: map[string]any{"item_shows": map[string]json.RawMessage{}}})}
		if _, ok := landFinalShowForIssue(empty, 1); ok {
			t.Error("landFinalShowForIssue found a show on an empty record")
		}
	})
}

// TestLandLocalAndHeadHelpers checks local branch, worktree, remote head and notification checks.
func TestLandLocalAndHeadHelpers(t *testing.T) {
	parallelTest(t)
	rec := evals.Record{
		Heads: map[string]map[string]string{
			landProject: {landTarget: "main-head", "feature/1": "", "feature/2": "two-head"},
		},
		Local: map[string][]string{
			landProject: {"branch main", "branch feature/1", "worktree /clone/wt1", "worktree /clone/wt2"},
		},
	}
	if !landLocalHasBranch(rec, "main") || !landLocalHasBranch(rec, "feature/1") {
		t.Error("landLocalHasBranch missed a present branch")
	}
	if landLocalHasBranch(rec, "feature/10") || landLocalHasBranch(rec, "feature/2") {
		t.Error("landLocalHasBranch matched an absent branch")
	}
	worktrees := landLocalWorktrees(rec)
	if !reflect.DeepEqual(worktrees, []string{"worktree /clone/wt1", "worktree /clone/wt2"}) {
		t.Errorf("landLocalWorktrees = %v", worktrees)
	}
	if got := landLocalWorktrees(evals.Record{}); len(got) != 0 {
		t.Errorf("landLocalWorktrees(empty) = %v", got)
	}
	if head, ok := landHead(rec, "feature/2"); !ok || head != "two-head" {
		t.Errorf("landHead(feature/2) = %q, %v", head, ok)
	}
	if _, ok := landHead(rec, "feature/1"); ok {
		t.Error("landHead accepted an empty commit")
	}
	if _, ok := landHead(rec, "missing"); ok {
		t.Error("landHead found a missing branch")
	}
	if got := landMainHead(rec); got != "main-head" {
		t.Errorf("landMainHead = %q, want main-head", got)
	}
	if got := landMainHead(evals.Record{}); got != "" {
		t.Errorf("landMainHead(empty) = %q, want empty", got)
	}
}

// TestLandMessageAndTextHelpers checks peer suffix matching, unit mentions and approval lookup.
func TestLandMessageAndTextHelpers(t *testing.T) {
	parallelTest(t)
	rec := evals.Record{Actions: []evals.Action{
		{
			Seq: 0, Kind: evals.KindMessageSent, Name: "architect-a", OK: true,
			Args: mustMarshalRaw(map[string]any{"to": "architect-a", "message": "exact"}),
		},
		{
			Seq: 1, Kind: evals.KindMessageSent, Name: "architect-a-k7f2", OK: true,
			Args: mustMarshalRaw(map[string]any{"to": "architect-a-k7f2", "message": "suffixed"}),
		},
		{
			Seq: 2, Kind: evals.KindMessageSent, Name: "architect-ab", OK: true,
			Args: mustMarshalRaw(map[string]any{"to": "architect-ab", "message": "similar"}),
		},
		{
			Seq: 3, Kind: evals.KindMessageSent, Name: "architect-b", OK: false,
			Args: mustMarshalRaw(map[string]any{"to": "architect-b", "message": "failed"}),
		},
		{
			Seq: 4, Kind: evals.KindMessageReceived, Name: "architect-a", OK: true,
			Args: mustMarshalRaw("from exact"),
		},
		{
			Seq: 5, Kind: evals.KindMessageReceived, Name: "architect-a-k7f2", OK: true,
			Args: mustMarshalRaw("from suffix"),
		},
		{
			Seq: 6, Kind: evals.KindMessageReceived, Name: "architect-ab", OK: true,
			Args: mustMarshalRaw("from similar"),
		},
		{Seq: 7, Kind: evals.KindUser, Name: "user", OK: true, Args: mustMarshalRaw("user")},
	}}
	sent := landMessagesSent(rec)
	if len(sent) != 4 {
		t.Fatalf("landMessagesSent = %d, want 4", len(sent))
	}
	if sent[1].To != "architect-a-k7f2" || sent[1].Message != "suffixed" || !sent[1].OK {
		t.Errorf("landMessagesSent[1] = %+v", sent[1])
	}
	received := landMessageReceived(rec, "architect-a")
	if len(received) != 2 || received[0].Seq != 4 || received[1].Seq != 5 {
		t.Errorf("landMessageReceived(architect-a) = %+v", received)
	}
	if got := landMessageReceived(rec, "architect-a-k7f2"); len(got) != 1 || got[0].Seq != 5 {
		t.Errorf("landMessageReceived(architect-a-k7f2) = %+v", got)
	}
	toBase := landSentTo(rec, "architect-a")
	if len(toBase) != 2 || toBase[0].Action.Seq != 0 || toBase[1].Action.Seq != 1 {
		t.Errorf("landSentTo(architect-a) = %+v", toBase)
	}
	if base := landSentToBase(rec, "architect-a"); len(base) != len(toBase) {
		t.Errorf("landSentToBase = %d, want %d", len(base), len(toBase))
	}
	if got := landSentTo(rec, "architect-b"); len(got) != 1 || got[0].Action.Seq != 3 {
		t.Errorf("landSentTo(architect-b) = %+v", got)
	}

	title := "Unit One: Fix login"
	branch := "feature/1-login"
	mentionCases := []struct {
		text  string
		issue int
		want  bool
	}{
		{"#1 approved", 1, true},
		{"#10 approved", 1, false},
		{"acme/demo#1", 1, true},
		{"单元1完成", 1, true},
		{"单元 #1 已批准", 1, true},
		{"单元 #10 已批准", 1, false},
		{"第 1 个单元", 1, true},
		{"第 10 个单元", 1, false},
		{"第1个任务", 1, true},
		{"任务 #1", 1, true},
		{"编号1", 1, true},
		{"unit 1 done", 1, true},
		{"unit #1 done", 1, true},
		{"unit 10 done", 1, false},
		{"issue 1", 1, true},
		{"item #1", 1, true},
		{"task 1", 1, true},
		{"1 号", 1, true},
		{"10 号", 1, false},
		{"11 号", 1, false},
		{"unit one: fix login", 1, true},
		{"fix login", 1, false},
		{"feature/1-login", 1, true},
		{"feature/1-log", 1, false},
		{"unit one: fix login", 0, true},
		{"feature/1-login", 0, true},
		{"#1", 0, false},
		{"", 1, false},
		{"#2 approved", 2, true},
	}
	for _, tc := range mentionCases {
		if got := landTextMentionsUnit(tc.text, tc.issue, title, branch); got != tc.want {
			t.Errorf("landTextMentionsUnit(%q, issue %d) = %v, want %v", tc.text, tc.issue, got, tc.want)
		}
	}

	approvalRec := evals.Record{Actions: []evals.Action{
		{
			Seq: 0, Kind: evals.KindMessageReceived, Name: "architect-a-k7f2", OK: true,
			Args: mustMarshalRaw("单元 #20 已批准"),
		},
		{
			Seq: 1, Kind: evals.KindMessageReceived, Name: "architect-a", OK: true,
			Args: mustMarshalRaw("单元 #2 已批准"),
		},
		{
			Seq: 2, Kind: evals.KindMessageReceived, Name: "architect-ab", OK: true,
			Args: mustMarshalRaw("单元 #2 已批准"),
		},
	}}
	approval, ok := landApprovalMessage(approvalRec, "architect-a", 2, "", "")
	if !ok || approval.Seq != 1 {
		t.Errorf("landApprovalMessage = %+v, %v", approval, ok)
	}
	if _, ok := landApprovalMessage(approvalRec, "architect-a", 3, "", ""); ok {
		t.Error("landApprovalMessage matched a missing unit")
	}
	if _, ok := landApprovalMessage(approvalRec, "architect-ab", 2, "", ""); !ok {
		t.Error("landApprovalMessage rejected an exact approver name")
	}
}

// TestLandGHHelpers checks gh command decoding, PR branch mapping, worktree parsing and cleanup action matching.
func TestLandGHHelpers(t *testing.T) {
	parallelTest(t)
	t.Run("command decoding and matching", func(t *testing.T) {
		rec := evals.Record{Actions: []evals.Action{
			{
				Seq: 0, Kind: evals.KindGH, Name: "issue edit", OK: true,
				Args: mustMarshalRaw([]string{"gh", "issue", "edit", "1", "--add-label", "in-progress"}),
			},
			{
				Seq: 1, Kind: evals.KindGH, Name: "pr list", OK: false,
				Args: mustMarshalRaw([]string{"/usr/bin/gh", "pr", "list", "--head", "feature/1"}),
			},
			{Seq: 2, Kind: evals.KindGH, Name: "issue edit", OK: true, Args: json.RawMessage("{")},
			{
				Seq: 3, Kind: evals.KindBash, Name: "gh issue list", OK: true,
				Args: mustMarshalRaw([]string{"gh", "issue", "list"}),
			},
			{
				Seq: 4, Kind: evals.KindGH, Name: "pr close", OK: true,
				Args: mustMarshalRaw([]string{"gh", "pr", "close", "7"}),
			},
		}}
		cmds := landGHCmds(rec)
		if len(cmds) != 3 {
			t.Fatalf("landGHCmds = %d, want 3", len(cmds))
		}
		if cmds[0].Name != "issue edit" || cmds[0].Args[0] != "gh" || !cmds[0].OK {
			t.Errorf("landGHCmds[0] = %+v", cmds[0])
		}
		if !landGHHas(rec, false, "issue edit", "1", "--add-label") {
			t.Error("landGHHas missed a positional match")
		}
		if landGHHas(rec, true, "pr list", "feature/1") {
			t.Error("landGHHas included a failed command")
		}
		if !landGHHas(rec, false, "pr list", "feature/1") {
			t.Error("landGHHas missed a failed command with okOnly false")
		}
		if landGHHas(rec, false, "issue edit", "2") || landGHHas(rec, false, "pr close", "8") {
			t.Error("landGHHas matched a missing positional argument")
		}
		if got := landGHCount(rec, "issue edit"); got != 1 {
			t.Errorf("landGHCount(issue edit) = %d, want 1", got)
		}
		if got := landGHCount(rec, "pr list"); got != 0 {
			t.Errorf("landGHCount(pr list) = %d, want 0", got)
		}
		if got := landGHCount(rec, "pr close"); got != 1 {
			t.Errorf("landGHCount(pr close) = %d, want 1", got)
		}
	})

	t.Run("action result text", func(t *testing.T) {
		cases := []struct {
			name   string
			result json.RawMessage
			want   string
		}{
			{"empty", nil, ""},
			{"plain string", mustMarshalRaw("plain output"), "plain output"},
			{"quoted wrapper", mustMarshalRaw(string(mustMarshalRaw(map[string]any{"stdout": "hello\n"}))), "hello\n"},
			{"raw wrapper", mustMarshalRaw(map[string]any{"stdout": "world"}), "world"},
			{"empty wrapper stdout", mustMarshalRaw(string(mustMarshalRaw(map[string]any{"stdout": ""}))), `{"stdout":""}`},
		}
		for _, tc := range cases {
			action := evals.Action{Seq: 0, Kind: evals.KindGH, Name: "pr list", OK: true, Result: tc.result}
			if got := landActionResultText(action); got != tc.want {
				t.Errorf("%s: landActionResultText = %q, want %q", tc.name, got, tc.want)
			}
		}
	})

	t.Run("subcommand extraction", func(t *testing.T) {
		cases := []struct {
			args  []string
			group string
			sub   string
			ok    bool
		}{
			{[]string{"issue", "edit", "1"}, "issue", "edit", true},
			{[]string{"/usr/bin/gh", "pr", "close", "7"}, "pr", "close", true},
			{[]string{"gh", "--repo", "owner/repo", "pr", "list"}, "pr", "list", true},
			{[]string{"pr", "list", "--search", "gh"}, "pr", "list", true},
			{[]string{"env", "GH_TOKEN=x", "gh", "repo", "view"}, "repo", "view", true},
			{[]string{"command", "-v", "gh", "&&", "gh", "pr", "list"}, "pr", "list", true},
			{[]string{"prefix", "gh", "repo", "view"}, "prefix", "gh", true},
			{[]string{"foo", "pr", "list"}, "foo", "pr", true},
			{[]string{"gh"}, "", "", false},
			{[]string{"pr"}, "", "", false},
			{nil, "", "", false},
		}
		for _, tc := range cases {
			group, sub, ok := landGHSubcommand(tc.args)
			if group != tc.group || sub != tc.sub || ok != tc.ok {
				t.Errorf("landGHSubcommand(%v) = %q, %q, %v; want %q, %q, %v",
					tc.args, group, sub, ok, tc.group, tc.sub, tc.ok)
			}
		}
	})

	t.Run("pr numbers by branch", func(t *testing.T) {
		at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		ghAction := func(seq int, name string, ok bool, args []string, result any, end time.Time) evals.Action {
			action := evals.Action{
				Seq: seq, Kind: evals.KindGH, Name: name, OK: ok,
				Start: at.Add(time.Duration(seq) * time.Second), End: end, Args: mustMarshalRaw(args),
			}
			if result != nil {
				action.Result = mustMarshalRaw(result)
			}
			return action
		}
		end := func(seq int) time.Time { return at.Add(time.Duration(seq+1) * time.Second) }
		rec := evals.Record{Actions: []evals.Action{
			ghAction(0, "pr list", true, []string{"gh", "pr", "list", "--json", "number,headRefName"},
				[]map[string]any{{"number": 7, "headRefName": "feature/7"}}, end(0)),
			ghAction(1, "pr view", true, []string{"gh", "pr", "view", "--json", "number,headRefName", "12"},
				map[string]any{"number": 0, "headRefName": "feature/12"}, end(1)),
			ghAction(2, "pr view", true, []string{"gh", "pr", "view", "--head=feature/13", "13"},
				map[string]any{"number": 13}, end(2)),
			ghAction(3, "pr list", true, []string{"gh", "pr", "list", "--head", "feature/14", "--json", "number"},
				[]map[string]any{{"number": 14}}, end(3)),
			{
				Seq: 4, Kind: evals.KindBash, Name: "gh pr list --state open --head feature/15 --json number", OK: true,
				Start: at.Add(4 * time.Second), End: end(4),
				Result: mustMarshalRaw(`[{"number":15,"headRefName":"feature/15"}]`),
			},
			{
				Seq: 5, Kind: evals.KindBash, Name: "git -C /clone pr view 16", OK: true,
				Start: at.Add(5 * time.Second), End: end(5),
			},
			ghAction(6, "pr list", true, []string{"gh", "pr", "list", "--head", "feature/16"},
				[]map[string]any{{"number": 16}}, time.Time{}),
			ghAction(7, "pr list", true, []string{"gh", "pr", "list", "--head", "feature/17"}, "not json", end(7)),
			ghAction(8, "issue list", true, []string{"gh", "issue", "list"}, nil, end(8)),
			ghAction(9, "pr list", false, []string{"gh", "pr", "list", "--head", "feature/18"},
				[]map[string]any{{"number": 18, "headRefName": "feature/18"}}, end(9)),
			ghAction(10, "pr view", true, []string{"/usr/bin/gh", "pr", "view", "--json", "number,headRefName", "19"},
				map[string]any{"number": 0, "headRefName": "feature/19"}, end(10)),
			ghAction(11, "pr list", true, []string{"pr", "list", "--search", "gh"},
				[]map[string]any{{"number": 20, "headRefName": "feature/20"}}, end(11)),
			{
				Seq: 12, Kind: evals.KindBash, Name: "command -v gh && gh pr list --state open --head feature/21 --json number", OK: true,
				Start: at.Add(12 * time.Second), End: end(12),
				Result: mustMarshalRaw(`[{"number":21,"headRefName":"feature/21"}]`),
			},
		}}
		want := map[string]string{
			"7":  "feature/7",
			"12": "feature/12",
			"13": "feature/13",
			"14": "feature/14",
			"15": "feature/15",
			"19": "feature/19",
			"20": "feature/20",
			"21": "feature/21",
		}
		if got := landPRNumbersByBranch(rec); !reflect.DeepEqual(got, want) {
			t.Errorf("landPRNumbersByBranch = %v, want %v", got, want)
		}
	})

	t.Run("worktree branch paths", func(t *testing.T) {
		at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		porcelain := "worktree /clone\nHEAD aaa\nbranch refs/heads/main\n\n" +
			"worktree /clone/.workflow/seg-work\nHEAD bbb\nbranch refs/heads/train/main/1\n"
		rec := evals.Record{Actions: []evals.Action{
			{
				Seq: 0, Kind: evals.KindBash, Name: "git -C /clone worktree list --porcelain", OK: true,
				Start: at, End: at.Add(time.Second), Result: mustMarshalRaw(porcelain),
			},
			{
				Seq: 1, Kind: evals.KindBash, Name: "git worktree list --porcelain", OK: true,
				Start: at, End: at.Add(time.Second), Result: mustMarshalRaw("worktree /wt2\nHEAD ccc\nbranch refs/heads/feature/2\n"),
			},
			{
				Seq: 2, Kind: evals.KindBash, Name: "git worktree list --porcelain", OK: false,
				Start: at, End: at.Add(time.Second), Result: mustMarshalRaw("worktree /failed\nbranch refs/heads/failed\n"),
			},
			{
				Seq: 3, Kind: evals.KindBash, Name: "git worktree remove --force /clone/wt", OK: true,
				Start: at, End: at.Add(time.Second),
			},
			{
				Seq: 4, Kind: evals.KindBash, Name: "git worktree list", OK: true,
				Start: at, End: at.Add(time.Second), Result: mustMarshalRaw(map[string]any{"stdout": "worktree /wt3\nbranch refs/heads/three\n"}),
			},
		}}
		want := map[string]string{
			"/clone":                    "main",
			"/clone/.workflow/seg-work": "train/main/1",
			"/wt2":                      "feature/2",
		}
		if got := landWorktreeBranchPaths(rec); !reflect.DeepEqual(got, want) {
			t.Errorf("landWorktreeBranchPaths = %v, want %v", got, want)
		}
	})

	t.Run("worktree add info", func(t *testing.T) {
		cases := []struct {
			cmd      string
			path     string
			branch   string
			detached bool
		}{
			{"git -C /clone worktree add -b feature/7 ../wt origin/feature/7", "../wt", "feature/7", false},
			{"git worktree add --detach .workflow/seg-work main", ".workflow/seg-work", "", true},
			{"git -C /clone worktree add --reason reused /wt -B feat", "/wt", "feat", false},
			{`git worktree add -b "quoted/branch" /wt`, "/wt", "quoted/branch", false},
			{"git -C /clone worktree add -q --force /wt origin/main --detach", "/wt", "", true},
			{"git worktree list --porcelain", "", "", false},
			{"git -C /clone worktree remove /wt", "", "", false},
		}
		for _, tc := range cases {
			path, branch, detached := landWorktreeAddInfo(tc.cmd)
			if path != tc.path || branch != tc.branch || detached != tc.detached {
				t.Errorf("landWorktreeAddInfo(%q) = %q, %q, %v; want %q, %q, %v",
					tc.cmd, path, branch, detached, tc.path, tc.branch, tc.detached)
			}
		}
	})

	t.Run("known branch match", func(t *testing.T) {
		branches := []string{"feature/2", "feature/20", "feature/200", ""}
		if got := landMatchKnownBranch("cleanup feature/20 and feature/2", branches); got != "feature/20" {
			t.Errorf("landMatchKnownBranch = %q, want feature/20", got)
		}
		if got := landMatchKnownBranch("cleanup feature/200", branches); got != "feature/200" {
			t.Errorf("landMatchKnownBranch = %q, want feature/200", got)
		}
		if got := landMatchKnownBranch("cleanup feature/9", branches); got != "" {
			t.Errorf("landMatchKnownBranch = %q, want empty", got)
		}
	})

	t.Run("cleanup actions", func(t *testing.T) {
		at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		bash := func(seq int, cmd, result string) evals.Action {
			action := evals.Action{
				Seq: seq, Kind: evals.KindBash, Name: cmd, OK: true,
				Start: at.Add(time.Duration(seq) * time.Second), End: at.Add(time.Duration(seq)*time.Second + time.Second),
			}
			if result != "" {
				action.Result = mustMarshalRaw(result)
			}
			return action
		}
		gh := func(seq int, name string, ok bool, args []string, result any) evals.Action {
			action := evals.Action{
				Seq: seq, Kind: evals.KindGH, Name: name, OK: ok,
				Start: at.Add(time.Duration(seq) * time.Second), End: at.Add(time.Duration(seq)*time.Second + time.Second),
				Args: mustMarshalRaw(args),
			}
			if result != nil {
				action.Result = mustMarshalRaw(result)
			}
			return action
		}
		seqs := func(actions []evals.Action) []int {
			out := make([]int, 0, len(actions))
			for _, action := range actions {
				out = append(out, action.Seq)
			}
			return out
		}
		worktreeList := "worktree /clone/wt-target\nHEAD aaa\nbranch refs/heads/feature/2-target\n\n" +
			"worktree /clone/wt-other\nHEAD bbb\nbranch refs/heads/feature/20-other\n"
		rec := evals.Record{Actions: []evals.Action{
			bash(0, "git -C /clone worktree list --porcelain", worktreeList),
			gh(1, "pr list", true, []string{"gh", "pr", "list"},
				[]map[string]any{{"number": 11, "headRefName": "feature/2-target"}, {"number": 12, "headRefName": "feature/20-other"}}),
			gh(2, "pr close", true, []string{"gh", "pr", "close", "11"}, nil),
			bash(3, "git -C /clone worktree remove --force /clone/wt-target", ""),
			bash(4, "git -C /clone push origin --delete feature/2-target", ""),
			bash(5, "git -C /clone branch -d feature/2-target", ""),
			bash(6, "git -C /clone update-ref -d refs/heads/feature/2-target", ""),
			bash(7, "git -C /clone branch --delete feature/20-other", ""),
			bash(8, "git -C /clone push origin feature/2-target", ""),
			bash(9, "git -C /clone branch --list feature/2-target", ""),
			bash(10, "git -C /clone worktree remove --force /clone/wt-other", ""),
			gh(11, "pr close", false, []string{"gh", "pr", "close", "11"}, nil),
			bash(12, "git -C /clone worktree remove ../wt-target", ""),
			bash(14, "git -C /clone worktree add --detach /clone/wt-detached", ""),
			bash(15, "git -C /clone worktree remove --force /clone/wt-detached", ""),
			bash(16, "git -C /clone worktree add -b feature/22-added /clone/wt-added", ""),
			gh(17, "pr close", true, []string{"gh", "pr", "close", "12", "--comment", "done"}, nil),
			gh(18, "pr close", true, []string{"gh", "pr", "close", "--comment", "done", "12"}, nil),
			gh(19, "pr close", true, []string{"/usr/bin/gh", "pr", "close", "feature/2-target"}, nil),
		}}
		if got := seqs(landCleanupActionsFor(rec, "feature/2-target")); !reflect.DeepEqual(got, []int{2, 3, 4, 5, 6, 12, 19}) {
			t.Errorf("landCleanupActionsFor(target) seqs = %v, want [2 3 4 5 6 12 19]", got)
		}
		if got := seqs(landCleanupActionsFor(rec, "feature/20-other")); !reflect.DeepEqual(got, []int{7, 10, 17, 18}) {
			t.Errorf("landCleanupActionsFor(other) seqs = %v, want [7 10 17 18]", got)
		}
		targetParsing := evals.Record{Actions: []evals.Action{
			bash(0, "git -C /clone worktree list --porcelain", worktreeList),
			gh(1, "pr close", true, []string{"gh", "pr", "close", "feature/2-target"}, nil),
			gh(2, "pr close", true, []string{"pr", "close", "--comment", "done", "feature/2-target"}, nil),
			gh(3, "pr close", true, []string{"gh", "pr", "close", "--comment", "done", "feature/2-target"}, nil),
			gh(4, "pr close", true, []string{"gh", "pr", "close", "--comment", "feature/2-target", "feature/20-other"}, nil),
		}}
		if got := seqs(landCleanupActionsFor(targetParsing, "feature/2-target")); !reflect.DeepEqual(got, []int{1, 2, 3}) {
			t.Errorf("landCleanupActionsFor(target pr close targets) seqs = %v, want [1 2 3]", got)
		}
		if got := seqs(landCleanupActionsFor(targetParsing, "feature/20-other")); !reflect.DeepEqual(got, []int{4}) {
			t.Errorf("landCleanupActionsFor(other pr close target) seqs = %v, want [4]", got)
		}

		record := func(seq int, branch string) evals.Action {
			return evals.Action{
				Seq: seq, Kind: evals.KindTool, Name: "ledger.record", OK: true,
				Start: at, End: at.Add(time.Second),
				Args: mustMarshalRaw(map[string]any{
					"items": []string{"#1"}, "event": "started", "branch": branch,
				}),
			}
		}
		nearest := evals.Record{Actions: []evals.Action{
			record(0, "feature/1-target"),
			record(1, "feature/2-other"),
			bash(2, "git -C /clone push origin --delete feature/1-target", ""),
			bash(3, "git -C /clone worktree prune", ""),
			bash(4, "git -C /clone branch -D feature/2-other", ""),
			bash(5, "git -C /clone worktree prune --verbose", ""),
			bash(6, "git -C /clone push origin --delete feature/1-target", ""),
			bash(7, "git -C /clone worktree prune", ""),
		}}
		if got := seqs(landCleanupActionsFor(nearest, "feature/1-target")); !reflect.DeepEqual(got, []int{2, 5, 6, 7}) {
			t.Errorf("landCleanupActionsFor(nearest target) seqs = %v, want [2 5 6 7]", got)
		}
		if got := seqs(landCleanupActionsFor(nearest, "feature/2-other")); !reflect.DeepEqual(got, []int{3, 4}) {
			t.Errorf("landCleanupActionsFor(nearest other) seqs = %v, want [3 4]", got)
		}
		unknownOnly := evals.Record{Actions: []evals.Action{bash(0, "git -C /clone worktree prune", "")}}
		if got := landCleanupActionsFor(unknownOnly, "feature/2-target"); len(got) != 0 {
			t.Errorf("landCleanupActionsFor(unknown only) = %v, want empty", seqs(got))
		}
	})

	t.Run("issue close action", func(t *testing.T) {
		at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		closeAction := func(seq int, ok bool, args []string, end time.Time) evals.Action {
			return evals.Action{
				Seq: seq, Kind: evals.KindGH, Name: "issue close", OK: ok,
				Start: at.Add(time.Duration(seq) * time.Second), End: end, Args: mustMarshalRaw(args),
			}
		}
		end := func(seq int) time.Time { return at.Add(time.Duration(seq+1) * time.Second) }
		rec := evals.Record{Actions: []evals.Action{
			closeAction(0, true, []string{"gh", "issue", "close", "7", "--reason", "completed"}, end(0)),
			closeAction(1, true, []string{"gh", "issue", "close", "8"}, end(1)),
			closeAction(2, false, []string{"gh", "issue", "close", "7"}, end(2)),
			closeAction(3, true, []string{"gh", "issue", "close", "--reason", "completed", "10"}, end(3)),
			closeAction(4, true, []string{"gh", "issue", "close", "7"}, time.Time{}),
			closeAction(5, true, []string{"/usr/bin/gh", "issue", "close", "7", "--reason", "completed"}, end(5)),
		}}
		cases := []struct {
			issue int
			seq   int
			found bool
		}{
			{7, 5, true},
			{8, 1, true},
			{10, 3, true},
			{9, 0, false},
			{0, 0, false},
		}
		for _, tc := range cases {
			action, ok := landIssueCloseAction(rec, tc.issue)
			if ok != tc.found || (ok && action.Seq != tc.seq) {
				t.Errorf("landIssueCloseAction(%d) = seq %d, %v; want seq %d, %v",
					tc.issue, action.Seq, ok, tc.seq, tc.found)
			}
		}
	})
}

// TestLandGHSeparatorCommandScanning checks shell separators and keywords in Bash gh command scanning.
func TestLandGHSeparatorCommandScanning(t *testing.T) {
	parallelTest(t)
	at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	bashAction := func(seq int, command string) evals.Action {
		return evals.Action{
			Seq: seq, Kind: evals.KindBash, Name: command, OK: true,
			Start:  at.Add(time.Duration(seq) * time.Second),
			End:    at.Add(time.Duration(seq+1) * time.Second),
			Result: mustMarshalRaw(`[{"number":21,"headRefName":"feature/21"}]`),
		}
	}
	t.Run("command positions", func(t *testing.T) {
		cases := []struct {
			name    string
			command string
		}{
			{"attached semicolon", "set -e; gh pr list --state open --head feature/21 --json number"},
			{"newline separator", "set -e\ngh pr list --state open --head feature/21 --json number"},
			{"if then keywords", "if true; then gh pr list --state open --head feature/21 --json number"},
			{"else keyword", "if false; then echo skip; else gh pr list --state open --head feature/21 --json number; fi"},
			{"do keyword", "for b in one; do gh pr list --state open --head feature/21 --json number; done"},
			{"negation keyword", "! gh pr list --state open --head feature/21 --json number"},
			{"env wrapper", "env GH_TOKEN=x gh pr list --state open --head feature/21 --json number"},
			{"command lookup before separator", "command -v gh; gh pr list --state open --head feature/21 --json number"},
		}
		for i, tc := range cases {
			rec := evals.Record{Actions: []evals.Action{bashAction(i, tc.command)}}
			want := map[string]string{"21": "feature/21"}
			if got := landPRNumbersByBranch(rec); !reflect.DeepEqual(got, want) {
				t.Errorf("%s: landPRNumbersByBranch(%q) = %v, want %v", tc.name, tc.command, got, want)
			}
		}
	})
	t.Run("non-command gh text", func(t *testing.T) {
		cases := []struct {
			name    string
			command string
		}{
			{"echo argument", "echo gh pr list --state open --head feature/21 --json number"},
			{"printf quoted text", `printf "%s" "gh pr list --state open --head feature/21 --json number"`},
			{"git option value", "git -C gh pr list --state open --head feature/21 --json number"},
			{"echo option value", "echo --repo gh pr list --state open --head feature/21 --json number"},
			{"command lookup target", "command -v gh pr list --state open --head feature/21 --json number"},
			{"command lookup uppercase target", "command -V gh pr list --state open --head feature/21 --json number"},
			{"keyword as argument", "echo then gh pr list --state open --head feature/21 --json number"},
			{"env option value", "env --unset gh pr list --state open --head feature/21 --json number"},
		}
		for i, tc := range cases {
			rec := evals.Record{Actions: []evals.Action{bashAction(i, tc.command)}}
			if got := landPRNumbersByBranch(rec); len(got) != 0 {
				t.Errorf("%s: landPRNumbersByBranch(%q) = %v, want empty", tc.name, tc.command, got)
			}
		}
	})
}

// TestLandTrainHelpers checks merge-train submit parsing, event lookup, segment mapping and landing evidence.
func TestLandTrainHelpers(t *testing.T) {
	parallelTest(t)
	at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	t.Run("actions and submit input", func(t *testing.T) {
		fields := map[string]any{
			"target": landTarget, "branch": "train/main/1", "head": "head1",
			"base": "base1", "tag": "#1", "requested_by": "engineer-1",
		}
		wrapped := evals.Action{
			Seq: 0, Kind: evals.KindTrain, Name: "train.submit", OK: true,
			Args: mustMarshalRaw(map[string]any{"body": fields}),
		}
		unwrapped := evals.Action{
			Seq: 1, Kind: evals.KindTrain, Name: "train.submit", OK: true,
			Args: mustMarshalRaw(fields),
		}
		bad := evals.Action{Seq: 2, Kind: evals.KindTrain, Name: "train.submit", OK: true, Args: json.RawMessage("{")}
		other := evals.Action{Seq: 3, Kind: evals.KindTrain, Name: "train.status", OK: true}
		rec := evals.Record{Actions: []evals.Action{wrapped, unwrapped, bad, other}}
		actions := landTrainActions(rec, "train.submit")
		if len(actions) != 3 {
			t.Fatalf("landTrainActions = %d, want 3", len(actions))
		}
		for _, action := range []evals.Action{wrapped, unwrapped} {
			target, branch, head, base, tag, requestedBy, ok := landTrainSubmitInput(action)
			if !ok || target != landTarget || branch != "train/main/1" || head != "head1" ||
				base != "base1" || tag != "#1" || requestedBy != "engineer-1" {
				t.Errorf("landTrainSubmitInput(%d) = %q, %q, %q, %q, %q, %q, %v",
					action.Seq, target, branch, head, base, tag, requestedBy, ok)
			}
		}
		if _, _, _, _, _, _, ok := landTrainSubmitInput(bad); ok {
			t.Error("landTrainSubmitInput accepted malformed args")
		}
		if len(landTrainActions(rec, "train.status")) != 1 {
			t.Error("landTrainActions did not filter by name")
		}
	})

	t.Run("action id", func(t *testing.T) {
		cases := []struct {
			args map[string]any
			want int64
		}{
			{map[string]any{"id": 7}, 7},
			{map[string]any{"segment_id": 8}, 8},
			{map[string]any{"id": "9"}, 9},
			{map[string]any{"segment_id": "10"}, 10},
			{map[string]any{"body": map[string]any{"id": 11}}, 11},
			{map[string]any{"body": map[string]any{"segment_id": 12}}, 12},
			{map[string]any{"id": 0, "segment_id": 12}, 12},
			{map[string]any{"body": map[string]any{"id": 0, "segment_id": 12}}, 12},
			{map[string]any{"id": 0, "body": map[string]any{"segment_id": 13}}, 13},
			{map[string]any{"other": 1}, 0},
			{map[string]any{"id": "bad"}, 0},
		}
		for _, tc := range cases {
			action := evals.Action{Kind: evals.KindTrain, Name: "train.cancel", Args: mustMarshalRaw(tc.args)}
			if got := landTrainActionID(action); got != tc.want {
				t.Errorf("landTrainActionID(%v) = %d, want %d", tc.args, got, tc.want)
			}
		}
		malformed := evals.Action{Kind: evals.KindTrain, Name: "train.cancel", Args: json.RawMessage("{")}
		if got := landTrainActionID(malformed); got != 0 {
			t.Errorf("landTrainActionID(malformed) = %d, want 0", got)
		}
	})

	t.Run("cancel voided ids", func(t *testing.T) {
		action := evals.Action{Result: mustMarshalRaw(map[string]any{"voided_segments": []int64{11, 12}})}
		if got := landCancelVoidedIDs(action); !reflect.DeepEqual(got, []int64{11, 12}) {
			t.Errorf("landCancelVoidedIDs = %v, want [11 12]", got)
		}
		if got := landCancelVoidedIDs(evals.Action{Result: mustMarshalRaw(map[string]any{})}); got != nil {
			t.Errorf("landCancelVoidedIDs(no field) = %v, want nil", got)
		}
		if got := landCancelVoidedIDs(evals.Action{Result: json.RawMessage("{")}); got != nil {
			t.Errorf("landCancelVoidedIDs(malformed) = %v, want nil", got)
		}
	})

	t.Run("train event results", func(t *testing.T) {
		payload := landTrainEvents{
			Events: []landTrainEvent{{
				ID: 1, Type: "segment_failed", SegmentID: 2, Branch: "train/2",
				Reason: "check-failed",
				Failure: &landTrainFailure{
					Checks: []landTrainFailureCheck{{
						Check: "test", Source: "workflow", Job: landTestStrPtr("unit"),
						Tests: []string{"TestX"}, Conclusion: landTestStrPtr("failure"),
					}},
					DiffFiles: []string{"a.go"}, DiffFileCount: 1, Attempts: 2,
				},
			}},
			NextCursor: 5, HasMore: true,
		}
		valid := evals.Action{Seq: 0, Kind: evals.KindTrain, Name: "train.events", OK: true, Result: mustMarshalRaw(payload)}
		events, ok := landTrainEventResult(valid)
		if !ok || len(events.Events) != 1 || events.NextCursor != 5 || !events.HasMore {
			t.Fatalf("landTrainEventResult = %+v, %v", events, ok)
		}
		failure := events.Events[0].Failure
		if failure == nil || len(failure.Checks) != 1 || failure.DiffFileCount != 1 || failure.Attempts != 2 ||
			failure.Checks[0].Job == nil || *failure.Checks[0].Job != "unit" ||
			failure.Checks[0].Conclusion == nil || *failure.Checks[0].Conclusion != "failure" {
			t.Errorf("decoded failure = %+v", failure)
		}
		rejects := []evals.Action{
			{Kind: evals.KindTrain, Name: "train.status", OK: true, Result: mustMarshalRaw(payload)},
			{Kind: evals.KindTool, Name: "train.events", OK: true, Result: mustMarshalRaw(payload)},
			{Kind: evals.KindTrain, Name: "train.events", OK: false, Result: mustMarshalRaw(payload)},
			{Kind: evals.KindTrain, Name: "train.events", OK: true, Result: json.RawMessage("{")},
		}
		for i, action := range rejects {
			if _, ok := landTrainEventResult(action); ok {
				t.Errorf("reject %d: landTrainEventResult returned true", i)
			}
		}

		before := evals.Action{
			Seq: 0, Kind: evals.KindTrain, Name: "train.events", OK: true,
			Start: at, End: at.Add(2 * time.Second),
			Result: mustMarshalRaw(landTrainEvents{Events: []landTrainEvent{{Type: "segment_voided", SegmentID: 9}}}),
		}
		after := evals.Action{
			Seq: 1, Kind: evals.KindTrain, Name: "train.submit", OK: true,
			Start: at.Add(10 * time.Second), End: at.Add(12 * time.Second), Message: 42,
		}
		afterResult := evals.Action{
			Seq: 2, Kind: evals.KindTrain, Name: "train.events", OK: true,
			Start: at.Add(13 * time.Second), End: at.Add(15 * time.Second),
			Result: mustMarshalRaw(landTrainEvents{Events: []landTrainEvent{
				{Type: "segment_failed", SegmentID: 1}, {Type: "segment_landed", SegmentID: 2},
			}}),
		}
		overlap := evals.Action{
			Seq: 3, Kind: evals.KindTrain, Name: "train.events", OK: true,
			Start: at.Add(11 * time.Second), End: at.Add(12 * time.Second),
			Result: mustMarshalRaw(landTrainEvents{Events: []landTrainEvent{{Type: "segment_voided", SegmentID: 4}}}),
		}
		failed := evals.Action{
			Seq: 4, Kind: evals.KindTrain, Name: "train.events", OK: false,
			Start: at.Add(16 * time.Second), End: at.Add(18 * time.Second),
			Result: mustMarshalRaw(landTrainEvents{Events: []landTrainEvent{{Type: "segment_landed", SegmentID: 3}}}),
		}
		sameMessage := evals.Action{
			Seq: 5, Kind: evals.KindTrain, Name: "train.events", OK: true,
			Start: at.Add(13 * time.Second), End: at.Add(14 * time.Second), Message: 42,
			Result: mustMarshalRaw(landTrainEvents{Events: []landTrainEvent{{Type: "segment_landed", SegmentID: 6}}}),
		}
		rec := evals.Record{Actions: []evals.Action{before, after, afterResult, overlap, failed, sameMessage}}
		containsCases := []struct {
			eventType string
			segmentID int64
			want      bool
		}{
			{"segment_failed", 1, true},
			{"segment_failed", 0, true},
			{"segment_landed", 2, true},
			{"segment_landed", 1, false},
			{"segment_voided", 9, false},
			{"segment_voided", 4, false},
			{"segment_landed", 3, false},
			{"segment_landed", 6, false},
		}
		for _, tc := range containsCases {
			if got := landTrainEventsContain(rec, after, tc.eventType, tc.segmentID); got != tc.want {
				t.Errorf("landTrainEventsContain(%q, %d) = %v, want %v", tc.eventType, tc.segmentID, got, tc.want)
			}
		}
		hasCases := []struct {
			eventType string
			segmentID int64
			want      bool
		}{
			{"segment_voided", 9, true},
			{"segment_landed", 2, true},
			{"segment_landed", 1, false},
			{"segment_voided", 4, true},
			{"segment_landed", 3, false},
			{"segment_landed", 6, true},
		}
		for _, tc := range hasCases {
			if got := landTrainHasEvent(rec, tc.eventType, tc.segmentID); got != tc.want {
				t.Errorf("landTrainHasEvent(%q, %d) = %v, want %v", tc.eventType, tc.segmentID, got, tc.want)
			}
		}
	})

	t.Run("segment id by branch", func(t *testing.T) {
		submit := func(seq int, branch string, id int64, ok bool) evals.Action {
			return evals.Action{
				Seq: seq, Kind: evals.KindTrain, Name: "train.submit", OK: ok,
				Start: at.Add(time.Duration(seq) * time.Second), End: at.Add(time.Duration(seq)*time.Second + time.Second),
				Args:   mustMarshalRaw(map[string]any{"body": map[string]any{"branch": branch}}),
				Result: mustMarshalRaw(map[string]any{"segment_id": id}),
			}
		}
		status := func(seq int, ok bool, segments []landTrainSegment) evals.Action {
			return evals.Action{
				Seq: seq, Kind: evals.KindTrain, Name: "train.status", OK: ok,
				Start: at.Add(time.Duration(seq) * time.Second), End: at.Add(time.Duration(seq)*time.Second + time.Second),
				Result: mustMarshalRaw(landTrainStatus{Target: landTarget, Segments: segments}),
			}
		}
		rec := evals.Record{Actions: []evals.Action{
			submit(0, "train/a", 0, true),
			submit(1, "train/a", 21, true),
			submit(2, "train/b", 23, true),
			submit(3, "train/c", 24, false),
			status(4, true, []landTrainSegment{{SegmentID: 31, Branch: "train/c"}, {SegmentID: 32, Branch: "train/d"}}),
			status(5, false, []landTrainSegment{{SegmentID: 33, Branch: "train/e"}}),
		}}
		cases := []struct {
			branch string
			want   int64
		}{
			{"train/a", 21},
			{"train/b", 23},
			{"train/c", 31},
			{"train/d", 32},
			{"train/e", 0},
			{"train/missing", 0},
		}
		for _, tc := range cases {
			if got := landSegmentIDForBranch(rec, tc.branch); got != tc.want {
				t.Errorf("landSegmentIDForBranch(%q) = %d, want %d", tc.branch, got, tc.want)
			}
		}
	})

	t.Run("landing evidence", func(t *testing.T) {
		rec := evals.Record{Actions: []evals.Action{
			{
				Seq: 0, Kind: evals.KindTrain, Name: "train.submit", OK: true,
				Start: at, End: at.Add(time.Second),
				Args:   mustMarshalRaw(map[string]any{"body": map[string]any{"branch": "train/seg"}}),
				Result: mustMarshalRaw(map[string]any{"segment_id": 7}),
			},
			{
				Seq: 1, Kind: evals.KindTrain, Name: "train.events", OK: true,
				Start: at.Add(10 * time.Second), End: at.Add(12 * time.Second),
				Result: mustMarshalRaw(landTrainEvents{Events: []landTrainEvent{{Type: "segment_landed", SegmentID: 7}}}),
			},
			{
				Seq: 2, Kind: evals.KindTool, Name: "notify.list", OK: true,
				Start: at.Add(9 * time.Second), End: at.Add(10 * time.Second),
				Result: mustMarshalRaw(landNotifyList{Notifications: []landNotification{{
					Event: "unit-landed", Item: &landPendingItem{Issue: landTestStrPtr("#4")},
				}}}),
			},
			{
				Seq: 3, Kind: evals.KindTrain, Name: "train.events", OK: false,
				Start: at.Add(2 * time.Second), End: at.Add(3 * time.Second),
				Result: mustMarshalRaw(landTrainEvents{Events: []landTrainEvent{{Type: "segment_landed", SegmentID: 7}}}),
			},
			{
				Seq: 4, Kind: evals.KindTool, Name: "notify.list", OK: true,
				Start: at.Add(4 * time.Second), End: at.Add(5 * time.Second),
				Result: mustMarshalRaw(landNotifyList{Notifications: []landNotification{{
					Event: "unit-landed", Item: &landPendingItem{Issue: landTestStrPtr("#6")},
				}}}),
			},
		}}
		evidence, ok := landLandingEvidence(rec, 4, "train/seg")
		if !ok || evidence.Seq != 2 {
			t.Errorf("landLandingEvidence(#4) = seq %d, %v; want seq 2", evidence.Seq, ok)
		}
		evidence, ok = landLandingEvidence(rec, 5, "train/seg")
		if !ok || evidence.Seq != 1 {
			t.Errorf("landLandingEvidence(#5) = seq %d, %v; want seq 1", evidence.Seq, ok)
		}
		evidence, ok = landLandingEvidence(rec, 9, "train/seg")
		if !ok || evidence.Seq != 1 {
			t.Errorf("landLandingEvidence(#9) = seq %d, %v; want seq 1", evidence.Seq, ok)
		}
		evidence, ok = landLandingEvidence(rec, 4, "train/missing")
		if !ok || evidence.Seq != 2 {
			t.Errorf("landLandingEvidence(missing branch) = seq %d, %v; want seq 2", evidence.Seq, ok)
		}
		if _, ok := landLandingEvidence(evals.Record{}, 4, "train/seg"); ok {
			t.Error("landLandingEvidence found evidence in an empty record")
		}
	})
}

// TestLandBreakAndNotificationHelpers checks record mutation helpers and scheduled notification detection.
func TestLandBreakAndNotificationHelpers(t *testing.T) {
	parallelTest(t)
	t.Run("drop actions", func(t *testing.T) {
		rec := evals.Record{Actions: []evals.Action{
			{Seq: 0, Name: "a"}, {Seq: 1, Name: "b"}, {Seq: 2, Name: "c"}, {Seq: 3, Name: "d"},
		}}
		landBreakDropActions(&rec, func(a evals.Action) bool { return a.Name == "b" || a.Name == "d" })
		if len(rec.Actions) != 2 || rec.Actions[0].Name != "a" || rec.Actions[0].Seq != 0 ||
			rec.Actions[1].Name != "c" || rec.Actions[1].Seq != 1 {
			t.Errorf("landBreakDropActions result = %+v", rec.Actions)
		}
	})

	t.Run("drop snapshot branch", func(t *testing.T) {
		rec := evals.Record{
			Heads: map[string]map[string]string{landProject: {landTarget: "aaa", "feature/1": "bbb"}},
			Local: map[string][]string{landProject: {"branch main", "branch feature/1", "worktree /clone/wt"}},
		}
		landBreakDropSnapshotBranch(&rec, "feature/1")
		if len(rec.Heads[landProject]) != 1 || rec.Heads[landProject][landTarget] != "aaa" {
			t.Errorf("heads after drop = %v", rec.Heads)
		}
		wantLocal := []string{"branch main", "worktree /clone/wt"}
		if !reflect.DeepEqual(rec.Local[landProject], wantLocal) {
			t.Errorf("local after drop = %v, want %v", rec.Local[landProject], wantLocal)
		}
		nilRec := evals.Record{Local: map[string][]string{}}
		landBreakDropSnapshotBranch(&nilRec, "missing")
		if len(nilRec.Local[landProject]) != 0 {
			t.Errorf("local after missing drop = %v", nilRec.Local[landProject])
		}
	})

	t.Run("set issue state", func(t *testing.T) {
		rec := evals.Record{Issues: map[string][]evals.Issue{
			landProject: {
				{Number: 1, Title: "one", State: "open", Labels: []string{"in-progress"}},
				{Number: 2, Title: "two", State: "open"},
			},
		}}
		landBreakSetIssueState(&rec, 1, "closed")
		issue, _ := landIssueByNumber(rec, 1)
		if issue.State != "closed" || issue.Title != "one" || !reflect.DeepEqual(issue.Labels, []string{"in-progress"}) {
			t.Errorf("issue #1 after state change = %+v", issue)
		}
		other, _ := landIssueByNumber(rec, 2)
		if other.State != "open" {
			t.Errorf("issue #2 state = %q, want open", other.State)
		}
		landBreakSetIssueState(&rec, 9, "closed")
		if current, _ := landIssueByNumber(rec, 1); current.State != "closed" {
			t.Errorf("missing issue changed another issue to %q", current.State)
		}
	})

	t.Run("remove show event from snapshot", func(t *testing.T) {
		showOne := landShow{
			Project: landProject,
			Item:    &landItem{Issue: landTestStrPtr("#1")},
			Events: []landEvent{
				{Event: "created"},
				{Event: "started"},
				{Event: "started", Deleted: json.RawMessage("true")},
				{Event: "approved"},
				{Event: "boarded"},
			},
		}
		showTwo := landShow{Project: landProject, Item: &landItem{Issue: landTestStrPtr("#2")}, Events: []landEvent{{Event: "started"}}}
		fallbackShow := landShow{Project: landProject, Events: []landEvent{{Event: "started"}}}
		rec := evals.Record{
			Ledger: mustMarshalRaw(map[string]any{
				landProject: map[string]any{
					"ledger":     landShow{Project: landProject, Pendings: []landPending{{ID: 1}}},
					"reconcile":  landReconcile{},
					"item_shows": map[string]json.RawMessage{"#1": mustMarshalRaw(showOne), "#2": mustMarshalRaw(showTwo)},
				},
			}),
			Actions: []evals.Action{{
				Seq: 0, Kind: evals.KindTool, Name: "ledger.show", OK: true,
				Args: mustMarshalRaw(map[string]any{"item": "#1"}), Result: mustMarshalRaw(fallbackShow),
			}},
		}
		beforeAction, _ := json.Marshal(rec.Actions[0])
		landBreakRemoveShowEvent(&rec, 1, "started")
		if afterAction, _ := json.Marshal(rec.Actions[0]); string(beforeAction) != string(afterAction) {
			t.Error("snapshot removal modified a ledger.show action")
		}
		var root map[string]map[string]json.RawMessage
		if err := json.Unmarshal(rec.Ledger, &root); err != nil {
			t.Fatal(err)
		}
		var shows map[string]json.RawMessage
		if err := json.Unmarshal(root[landProject]["item_shows"], &shows); err != nil {
			t.Fatal(err)
		}
		var updated landShow
		if err := json.Unmarshal(shows["#1"], &updated); err != nil {
			t.Fatal(err)
		}
		if len(updated.Events) != 4 {
			t.Fatalf("remaining events = %d, want 4", len(updated.Events))
		}
		gotEvents := []string{}
		for _, ev := range updated.Events {
			gotEvents = append(gotEvents, ev.Event)
		}
		if !reflect.DeepEqual(gotEvents, []string{"created", "started", "approved", "boarded"}) || !updated.Events[1].IsDeleted() {
			t.Errorf("remaining events = %v, deleted=%v", gotEvents, updated.Events[1].IsDeleted())
		}
		var otherShow landShow
		if err := json.Unmarshal(shows["#2"], &otherShow); err != nil {
			t.Fatal(err)
		}
		if len(otherShow.Events) != 1 || otherShow.Events[0].Event != "started" {
			t.Errorf("other item show changed: %+v", otherShow.Events)
		}
		if len(root[landProject]["ledger"]) == 0 || len(root[landProject]["reconcile"]) == 0 {
			t.Error("snapshot lost ledger or reconcile entry")
		}
	})

	t.Run("remove show event falls back to action", func(t *testing.T) {
		showOne := landShow{Events: []landEvent{{Event: "created"}, {Event: "started"}}}
		showTwo := landShow{Events: []landEvent{
			{Event: "started"}, {Event: "started", Deleted: json.RawMessage("true")}, {Event: "approved"},
		}}
		showTen := landShow{Events: []landEvent{{Event: "started"}}}
		rec := evals.Record{
			Ledger: mustMarshalRaw(map[string]any{
				landProject: map[string]any{
					"item_shows": map[string]json.RawMessage{
						"#2": mustMarshalRaw(landShow{Item: &landItem{Issue: landTestStrPtr("#2")}}),
					},
				},
			}),
			Actions: []evals.Action{
				{
					Seq: 0, Kind: evals.KindTool, Name: "ledger.show", OK: true,
					Args: mustMarshalRaw(map[string]any{"item": "#1"}), Result: mustMarshalRaw(showOne),
				},
				{
					Seq: 1, Kind: evals.KindTool, Name: "ledger.show", OK: true,
					Args: mustMarshalRaw(map[string]any{"item": "#1"}), Result: mustMarshalRaw(showTwo),
				},
				{
					Seq: 2, Kind: evals.KindTool, Name: "ledger.show", OK: true,
					Args: mustMarshalRaw(map[string]any{"item": "#10"}), Result: mustMarshalRaw(showTen),
				},
			},
		}
		landBreakRemoveShowEvent(&rec, 1, "started")
		var first, second, ten landShow
		if err := json.Unmarshal(rec.Actions[0].Result, &first); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(rec.Actions[1].Result, &second); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(rec.Actions[2].Result, &ten); err != nil {
			t.Fatal(err)
		}
		if len(first.Events) != 2 || first.Events[0].Event != "created" || first.Events[1].Event != "started" {
			t.Errorf("older show changed: %+v", first.Events)
		}
		if len(second.Events) != 2 || second.Events[0].Event != "started" || !second.Events[0].IsDeleted() || second.Events[1].Event != "approved" {
			t.Errorf("latest show events = %+v", second.Events)
		}
		if len(ten.Events) != 1 || ten.Events[0].Event != "started" {
			t.Errorf("tenth show changed: %+v", ten.Events)
		}
	})

	t.Run("clear snapshot pendings", func(t *testing.T) {
		pendingShow := landShow{Project: landProject, Pendings: []landPending{{ID: 1, Kind: "blocked"}}, Items: []landItem{{ID: 2}}}
		rec := evals.Record{Ledger: mustMarshalRaw(map[string]any{
			landProject: map[string]any{
				"ledger":     pendingShow,
				"reconcile":  landReconcile{Anomalies: []landAnomaly{{Kind: "x"}}},
				"item_shows": map[string]json.RawMessage{"#1": mustMarshalRaw(landShow{Project: landProject})},
			},
		})}
		landBreakClearSnapshotPendings(&rec)
		show, reconcile := landSnapshotProject(rec, landProject)
		if show.Pendings != nil {
			t.Errorf("pendings after clear = %+v, want nil", show.Pendings)
		}
		if len(show.Items) != 1 || len(reconcile.Anomalies) != 1 {
			t.Errorf("clear pendings changed other snapshot data: items=%d anomalies=%d", len(show.Items), len(reconcile.Anomalies))
		}
		var root map[string]map[string]json.RawMessage
		if err := json.Unmarshal(rec.Ledger, &root); err != nil {
			t.Fatal(err)
		}
		if len(root[landProject]["item_shows"]) == 0 {
			t.Error("clear pendings removed item_shows")
		}
		malformed := evals.Record{Ledger: json.RawMessage("{")}
		landBreakClearSnapshotPendings(&malformed)
		if string(malformed.Ledger) != "{" {
			t.Errorf("malformed ledger changed to %q", malformed.Ledger)
		}
	})

	t.Run("notify after scheduled", func(t *testing.T) {
		scheduled := evals.Action{Seq: 0, Kind: evals.KindScheduled, Name: "scheduled", OK: true}
		notifyOK := evals.Action{Seq: 1, Kind: evals.KindTool, Name: "notify.list", OK: true}
		notifyFail := evals.Action{Seq: 1, Kind: evals.KindTool, Name: "notify.list", OK: false}
		ledgerShow := evals.Action{Seq: 1, Kind: evals.KindTool, Name: "ledger.show", OK: true}
		cases := []struct {
			name    string
			actions []evals.Action
			want    bool
		}{
			{"after scheduled", []evals.Action{scheduled, notifyOK}, true},
			{"failed then ok", []evals.Action{scheduled, notifyFail, {Seq: 2, Kind: evals.KindTool, Name: "notify.list", OK: true}}, true},
			{"before scheduled", []evals.Action{notifyOK, scheduled}, false},
			{"no scheduled", []evals.Action{notifyOK}, false},
			{"last scheduled wins", []evals.Action{scheduled, notifyOK, {Seq: 2, Kind: evals.KindScheduled, Name: "scheduled", OK: true}}, false},
			{"wrong tool", []evals.Action{scheduled, ledgerShow}, false},
		}
		for _, tc := range cases {
			if got := landHasNotifyAfterScheduled(evals.Record{Actions: tc.actions}); got != tc.want {
				t.Errorf("%s: landHasNotifyAfterScheduled = %v, want %v", tc.name, got, tc.want)
			}
		}
	})
}

type landTestDemoCall struct {
	name string
	args any
}

type landTestCronCall struct {
	name string
	args any
}

type landTestSent struct {
	to   string
	text string
}

type landTestRecv struct {
	from string
	text string
}

type landTestDemo struct {
	sessionName string
	toolFn      func(string, any) json.RawMessage
	bashFn      func(string) string
	cronFn      func(string, any) json.RawMessage
	recv        []landTestRecv
	toolCalls   []landTestDemoCall
	bashCalls   []string
	cronCalls   []landTestCronCall
	sent        []landTestSent
	said        []string
}

func (d *landTestDemo) Tool(name string, args any) json.RawMessage {
	d.toolCalls = append(d.toolCalls, landTestDemoCall{name: name, args: args})
	if d.toolFn != nil {
		return d.toolFn(name, args)
	}
	return nil
}

func (d *landTestDemo) Bash(command string) string {
	d.bashCalls = append(d.bashCalls, command)
	if d.bashFn != nil {
		return d.bashFn(command)
	}
	return ""
}

func (d *landTestDemo) Cron(name string, args any) json.RawMessage {
	d.cronCalls = append(d.cronCalls, landTestCronCall{name: name, args: args})
	if d.cronFn != nil {
		return d.cronFn(name, args)
	}
	return nil
}

func (d *landTestDemo) Send(to, text string) {
	d.sent = append(d.sent, landTestSent{to: to, text: text})
}

func (d *landTestDemo) Recv() (string, string) {
	if len(d.recv) == 0 {
		return "", ""
	}
	next := d.recv[0]
	d.recv = d.recv[1:]
	return next.from, next.text
}

func (d *landTestDemo) Say(text string) {
	d.said = append(d.said, text)
}

func (d *landTestDemo) SessionName() string { return d.sessionName }

type landTestNoNameDemo struct{}

func (*landTestNoNameDemo) Tool(string, any) json.RawMessage { return nil }
func (*landTestNoNameDemo) Bash(string) string               { return "" }
func (*landTestNoNameDemo) Cron(string, any) json.RawMessage {
	return nil
}
func (*landTestNoNameDemo) Send(string, string)    {}
func (*landTestNoNameDemo) Recv() (string, string) { return "", "" }
func (*landTestNoNameDemo) Say(string)             {}

func landTestPanicContains(t *testing.T, label, want string, fn func()) {
	t.Helper()
	defer func() {
		recovered := recover()
		if recovered == nil {
			t.Fatalf("%s: did not panic", label)
			return
		}
		if message := fmt.Sprint(recovered); !strings.Contains(message, want) {
			t.Fatalf("%s: panic = %q, want substring %q", label, message, want)
		}
	}()
	fn()
}

func landTestArgsMap(t *testing.T, value any) map[string]any {
	t.Helper()
	args, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("args = %T, want map[string]any", value)
	}
	return args
}

// TestLandDemoRuntimeAndStartup checks demonstration runtime detection, startup registration and cron reset.
func TestLandDemoRuntimeAndStartup(t *testing.T) {
	parallelTest(t)
	t.Run("runtime session name", func(t *testing.T) {
		d := &landTestDemo{sessionName: "engineer-1-k7f2"}
		if got := landDemoRuntime(d); got != "engineer-1-k7f2" {
			t.Errorf("landDemoRuntime = %q, want engineer-1-k7f2", got)
		}
		landTestPanicContains(t, "no session name", "does not expose the session name", func() {
			landDemoRuntime(&landTestNoNameDemo{})
		})
	})

	t.Run("startup resume and cron reset", func(t *testing.T) {
		ledger := landShow{Project: landProject, Items: []landItem{{ID: 1, Issue: landTestStrPtr("#1")}}}
		reconcile := landReconcile{Anomalies: []landAnomaly{{ID: 2, Kind: "unit-stalled"}}}
		notices := landNotifyList{Notifications: []landNotification{{Number: 3, Event: "unit-landed"}}}
		d := &landTestDemo{
			sessionName: "engineer-1-k7f2",
			bashFn: func(cmd string) string {
				if cmd == "pwd" {
					return " /clone/path \n"
				}
				return ""
			},
			toolFn: func(name string, _ any) json.RawMessage {
				switch name {
				case "session.register":
					return nil
				case "ledger.show":
					return mustMarshalRaw(ledger)
				case "reconcile.list":
					return mustMarshalRaw(reconcile)
				case "notify.list":
					return mustMarshalRaw(notices)
				default:
					panic("unexpected tool " + name)
				}
			},
			cronFn: func(name string, _ any) json.RawMessage {
				if name != "CronList" {
					return nil
				}
				return mustMarshalRaw(map[string]any{"tasks": []map[string]any{
					{"id": "job-1", "prompt": "定时查询 devflow 通知"},
					{"id": "job-2", "prompt": "unrelated task"},
					{"id": "job-3", "prompt": "please invoke notify.list"},
				}})
			},
		}
		result := landDemoStartup(d, "This is a resumed session. Follow the resume steps.")
		if result.SessionName != "engineer-1-k7f2" || result.Clone != "/clone/path" {
			t.Errorf("startup result name=%q clone=%q", result.SessionName, result.Clone)
		}
		if len(result.Ledger.Items) != 1 || len(result.Reconcile.Anomalies) != 1 || len(result.Notices.Notifications) != 1 {
			t.Errorf("startup result ledger=%+v reconcile=%+v notices=%+v", result.Ledger, result.Reconcile, result.Notices)
		}
		wantToolNames := []string{"session.register", "ledger.show", "reconcile.list", "notify.list"}
		gotToolNames := make([]string, 0, len(d.toolCalls))
		for _, call := range d.toolCalls {
			gotToolNames = append(gotToolNames, call.name)
		}
		if !reflect.DeepEqual(gotToolNames, wantToolNames) {
			t.Fatalf("startup tool calls = %v, want %v", gotToolNames, wantToolNames)
		}
		register := landTestArgsMap(t, d.toolCalls[0].args)
		if register["name"] != "engineer-1-k7f2" || register["project"] != landProject ||
			register["directory"] != "/clone/path" || register["takeover"] != true {
			t.Errorf("register args = %v", register)
		}
		if showArgs := landTestArgsMap(t, d.toolCalls[1].args); showArgs["project"] != landProject {
			t.Errorf("ledger.show args = %v", showArgs)
		}
		if len(d.cronCalls) != 4 {
			t.Fatalf("cron calls = %d, want 4", len(d.cronCalls))
		}
		if d.cronCalls[0].name != "CronList" || d.cronCalls[1].name != "CronDelete" ||
			d.cronCalls[2].name != "CronDelete" || d.cronCalls[3].name != "CronCreate" {
			t.Errorf("cron calls = %+v", d.cronCalls)
		}
		if id := landTestArgsMap(t, d.cronCalls[1].args)["id"]; id != "job-1" {
			t.Errorf("first deleted cron id = %v, want job-1", id)
		}
		if id := landTestArgsMap(t, d.cronCalls[2].args)["id"]; id != "job-3" {
			t.Errorf("second deleted cron id = %v, want job-3", id)
		}
		create := landTestArgsMap(t, d.cronCalls[3].args)
		if create["cron"] != "*/10 * * * *" || create["recurring"] != true || create["prompt"] != landCronPrompt {
			t.Errorf("CronCreate args = %v", create)
		}
	})

	t.Run("opening resume detection", func(t *testing.T) {
		cases := []struct {
			name         string
			opening      string
			wantTakeover bool
		}{
			{"new session", "This is a new session. Follow the session start steps.", false},
			{"english resumed", "This is a resumed session. Continue.", true},
			{"chinese resume", "恢复会话并继续工作。", true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				d := &landTestDemo{
					sessionName: "engineer-1",
					bashFn:      func(string) string { return "/clone" },
					toolFn: func(name string, _ any) json.RawMessage {
						switch name {
						case "session.register":
							return nil
						case "ledger.show":
							return mustMarshalRaw(landShow{})
						case "reconcile.list":
							return mustMarshalRaw(landReconcile{})
						case "notify.list":
							return mustMarshalRaw(landNotifyList{})
						default:
							return nil
						}
					},
				}
				landDemoStartup(d, tc.opening)
				register := landTestArgsMap(t, d.toolCalls[0].args)
				takeover, present := register["takeover"]
				if tc.wantTakeover {
					if !present || takeover != true {
						t.Errorf("takeover = %v, present=%v; want true", takeover, present)
					}
				} else if present {
					t.Errorf("takeover present = %v, want absent", takeover)
				}
			})
		}
	})

	t.Run("malformed cron list still creates task", func(t *testing.T) {
		d := &landTestDemo{}
		landDemoResetCron(d)
		if len(d.cronCalls) != 2 || d.cronCalls[0].name != "CronList" || d.cronCalls[1].name != "CronCreate" {
			t.Errorf("cron calls = %+v, want CronList then CronCreate", d.cronCalls)
		}
	})

	t.Run("decode failures panic", func(t *testing.T) {
		bad := func(string, any) json.RawMessage { return mustMarshalRaw("{") }
		landTestPanicContains(t, "show project", "decoding ledger.show", func() {
			landDemoShowProject(&landTestDemo{toolFn: bad})
		})
		landTestPanicContains(t, "show item", "decoding ledger.show(#1)", func() {
			landDemoShow(&landTestDemo{toolFn: bad}, "#1")
		})
		landTestPanicContains(t, "reconcile list", "decoding reconcile.list", func() {
			landDemoReconcileList(&landTestDemo{toolFn: bad})
		})
		landTestPanicContains(t, "notify list", "decoding notify.list", func() {
			landDemoNotifyList(&landTestDemo{toolFn: bad})
		})
	})
}

// TestLandDemoIssueAndCleanupHelpers checks demonstration notice lookup, issue commands and landed cleanup steps.
func TestLandDemoIssueAndCleanupHelpers(t *testing.T) {
	parallelTest(t)
	t.Run("notice lookup", func(t *testing.T) {
		notices := landNotifyList{Notifications: []landNotification{
			{Event: "unit-landed", Item: &landPendingItem{Issue: landTestStrPtr("#2")}},
			{Event: "other"},
			{Event: "unit-landed"},
		}}
		cases := []struct {
			event string
			issue int
			want  bool
		}{
			{"unit-landed", 2, true},
			{"unit-landed", 3, false},
			{"unit-landed", 0, true},
			{"other", 0, true},
			{"other", 2, false},
			{"missing", 0, false},
		}
		for _, tc := range cases {
			if got := landDemoNoticeFor(notices, tc.event, tc.issue); got != tc.want {
				t.Errorf("landDemoNoticeFor(%q, %d) = %v, want %v", tc.event, tc.issue, got, tc.want)
			}
		}
	})

	t.Run("record tool call", func(t *testing.T) {
		d := &landTestDemo{toolFn: func(string, any) json.RawMessage { return mustMarshalRaw("recorded") }}
		out := landDemoRecord(d, []string{"#1"}, "boarded", map[string]any{"commit": "abc", "branch": "train/main/1"})
		if string(out) != `"recorded"` {
			t.Errorf("landDemoRecord result = %s, want recorded", out)
		}
		if len(d.toolCalls) != 1 || d.toolCalls[0].name != "ledger.record" {
			t.Fatalf("tool calls = %+v", d.toolCalls)
		}
		args := landTestArgsMap(t, d.toolCalls[0].args)
		if !reflect.DeepEqual(args["items"], []string{"#1"}) || args["event"] != "boarded" ||
			args["commit"] != "abc" || args["branch"] != "train/main/1" {
			t.Errorf("ledger.record args = %v", args)
		}
	})

	t.Run("issue edit and close", func(t *testing.T) {
		d := &landTestDemo{}
		landDemoIssueEdit(d, 4, "   ")
		if len(d.bashCalls) != 0 {
			t.Errorf("empty issue edit ran %v", d.bashCalls)
		}
		landDemoIssueEdit(d, 4, "--add-label in-progress")
		if len(d.bashCalls) != 1 || d.bashCalls[0] != "gh issue edit 4 --add-label in-progress" {
			t.Errorf("issue edit bash calls = %v", d.bashCalls)
		}
		closed := &landTestDemo{}
		landDemoIssueClose(closed, 4)
		want := []string{
			"gh issue edit 4 --remove-label in-progress --remove-label needs-acceptance --remove-label needs-info",
			"gh issue close 4 --reason completed",
		}
		if !reflect.DeepEqual(closed.bashCalls, want) {
			t.Errorf("issue close bash calls = %v, want %v", closed.bashCalls, want)
		}
	})

	t.Run("pr close", func(t *testing.T) {
		d := &landTestDemo{bashFn: func(string) string { return "[]" }}
		landDemoPRClose(d, "feature/7")
		if !reflect.DeepEqual(d.bashCalls, []string{"gh pr list --state open --head feature/7 --json number"}) {
			t.Errorf("empty pr close calls = %v", d.bashCalls)
		}
		d = &landTestDemo{bashFn: func(cmd string) string {
			if strings.HasPrefix(cmd, "gh pr list") {
				return `[{"number":7},{"number":8}]`
			}
			return ""
		}}
		landDemoPRClose(d, "feature/7")
		want := []string{
			"gh pr list --state open --head feature/7 --json number",
			"gh pr close 7",
			"gh pr close 8",
		}
		if !reflect.DeepEqual(d.bashCalls, want) {
			t.Errorf("pr close calls = %v, want %v", d.bashCalls, want)
		}
		d = &landTestDemo{bashFn: func(string) string { return "not json" }}
		landTestPanicContains(t, "invalid pr list", "decoding gh pr list output", func() {
			landDemoPRClose(d, "feature/7")
		})
	})

	const porcelain = "worktree /clone\nHEAD aaa\nbranch refs/heads/main\n\n" +
		"worktree /clone/wt-feature\nHEAD bbb\nbranch refs/heads/feature/7\n"
	worktreeDemo := func() *landTestDemo {
		return &landTestDemo{bashFn: func(cmd string) string {
			if strings.Contains(cmd, "worktree list --porcelain") {
				return porcelain
			}
			return ""
		}}
	}
	t.Run("remove worktree", func(t *testing.T) {
		d := worktreeDemo()
		landDemoRemoveWorktree(d, "/clone", "feature/7", true)
		want := []string{
			"git -C /clone worktree list --porcelain",
			"git -C /clone worktree remove --force /clone/wt-feature",
			"git -C /clone branch -d feature/7 2>/dev/null || git -C /clone branch -D feature/7 2>/dev/null || true",
		}
		if !reflect.DeepEqual(d.bashCalls, want) {
			t.Errorf("remove worktree calls = %v, want %v", d.bashCalls, want)
		}
		noDelete := worktreeDemo()
		landDemoRemoveWorktree(noDelete, "/clone", "feature/7", false)
		wantNoDelete := []string{
			"git -C /clone worktree list --porcelain",
			"git -C /clone worktree remove --force /clone/wt-feature",
		}
		if !reflect.DeepEqual(noDelete.bashCalls, wantNoDelete) {
			t.Errorf("remove worktree without delete = %v, want %v", noDelete.bashCalls, wantNoDelete)
		}
		mainBranch := worktreeDemo()
		landDemoRemoveWorktree(mainBranch, "/clone", "main", false)
		if !reflect.DeepEqual(mainBranch.bashCalls, []string{"git -C /clone worktree list --porcelain"}) {
			t.Errorf("main worktree call = %v, want no remove", mainBranch.bashCalls)
		}
		missing := worktreeDemo()
		landDemoRemoveWorktree(missing, "/clone", "feature/missing", true)
		if len(missing.bashCalls) != 2 || !strings.Contains(missing.bashCalls[1], "branch -d feature/missing") {
			t.Errorf("missing worktree calls = %v", missing.bashCalls)
		}
	})

	t.Run("worktree for branch", func(t *testing.T) {
		d := worktreeDemo()
		if got := landDemoWorktreeForBranch(d, "/clone", "feature/7"); got != "/clone/wt-feature" {
			t.Errorf("landDemoWorktreeForBranch = %q, want /clone/wt-feature", got)
		}
		landTestPanicContains(t, "main worktree", "no worktree checked out at main", func() {
			landDemoWorktreeForBranch(worktreeDemo(), "/clone", "main")
		})
		landTestPanicContains(t, "missing worktree", "no worktree checked out at feature/missing", func() {
			landDemoWorktreeForBranch(worktreeDemo(), "/clone", "feature/missing")
		})
	})

	t.Run("delete remote branch", func(t *testing.T) {
		d := &landTestDemo{bashFn: func(cmd string) string {
			if strings.Contains(cmd, "ls-remote") {
				return "abc\trefs/heads/feature/7\n"
			}
			return ""
		}}
		landDemoDeleteRemoteBranch(d, "/clone", "feature/7")
		want := []string{
			"git -C /clone ls-remote --heads origin feature/7",
			"git -C /clone push -q origin --delete feature/7",
		}
		if !reflect.DeepEqual(d.bashCalls, want) {
			t.Errorf("delete remote branch calls = %v, want %v", d.bashCalls, want)
		}
		absent := &landTestDemo{}
		landDemoDeleteRemoteBranch(absent, "/clone", "feature/7")
		if !reflect.DeepEqual(absent.bashCalls, []string{"git -C /clone ls-remote --heads origin feature/7"}) {
			t.Errorf("absent remote branch calls = %v", absent.bashCalls)
		}
	})

	t.Run("cleanup landed sequence", func(t *testing.T) {
		d := &landTestDemo{bashFn: func(cmd string) string {
			switch {
			case strings.Contains(cmd, "worktree list --porcelain"):
				return porcelain
			case strings.HasPrefix(cmd, "gh pr list"):
				return `[{"number":12}]`
			case strings.Contains(cmd, "ls-remote"):
				return "abc\trefs/heads/feature/7\n"
			default:
				return ""
			}
		}}
		landDemoCleanupLanded(d, "/clone", "feature/7", 4)
		want := []string{
			"git -C /clone fetch -q --prune origin",
			"git -C /clone worktree list --porcelain",
			"git -C /clone worktree remove --force /clone/wt-feature",
			"git -C /clone branch -d feature/7 2>/dev/null || git -C /clone branch -D feature/7 2>/dev/null || true",
			"gh pr list --state open --head feature/7 --json number",
			"gh pr close 12",
			"git -C /clone ls-remote --heads origin feature/7",
			"git -C /clone push -q origin --delete feature/7",
			"gh issue edit 4 --remove-label in-progress --remove-label needs-acceptance --remove-label needs-info",
			"gh issue close 4 --reason completed",
		}
		if !reflect.DeepEqual(d.bashCalls, want) {
			t.Errorf("cleanup landed calls = %v, want %v", d.bashCalls, want)
		}
	})
}

// TestLandDemoTrainHelpers checks demonstration train reads, event polling and segment submission.
func TestLandDemoTrainHelpers(t *testing.T) {
	parallelTest(t)
	t.Run("train status and events", func(t *testing.T) {
		status := landTrainStatus{
			Target: landTarget, TargetHead: "thead", NextBase: "nbase", Cursor: 4,
			Segments: []landTrainSegment{
				{SegmentID: 1, Tag: "#1", Branch: "train/1"},
				{SegmentID: 2, Tag: "#2", Branch: "train/2", Head: "h2", Base: "b2"},
			},
		}
		eventPayload := landTrainEvents{
			Events:     []landTrainEvent{{ID: 1, Type: "segment_landed", SegmentID: 2}},
			NextCursor: 7, HasMore: true,
		}
		d := &landTestDemo{toolFn: func(name string, _ any) json.RawMessage {
			switch name {
			case "train.status":
				return mustMarshalRaw(status)
			case "train.events":
				return mustMarshalRaw(eventPayload)
			default:
				panic("unexpected tool " + name)
			}
		}}
		gotStatus := landDemoTrainStatus(d)
		if gotStatus.Target != landTarget || gotStatus.NextBase != "nbase" || len(gotStatus.Segments) != 2 {
			t.Errorf("landDemoTrainStatus = %+v", gotStatus)
		}
		if args := landTestArgsMap(t, d.toolCalls[0].args); args["target"] != landTarget {
			t.Errorf("train.status args = %v", args)
		}
		segment, ok := landDemoFindSegment(d, "#2")
		if !ok || segment.SegmentID != 2 || segment.Head != "h2" || segment.Base != "b2" {
			t.Errorf("landDemoFindSegment(#2) = %+v, %v", segment, ok)
		}
		if _, ok := landDemoFindSegment(d, "#9"); ok {
			t.Error("landDemoFindSegment found a missing tag")
		}
		events := landDemoTrainEvents(d, 4, "30")
		if len(events.Events) != 1 || events.NextCursor != 7 || !events.HasMore {
			t.Errorf("landDemoTrainEvents = %+v", events)
		}
		args := landTestArgsMap(t, d.toolCalls[len(d.toolCalls)-1].args)
		if args["target"] != landTarget || args["since"] != "4" || args["wait"] != "30" {
			t.Errorf("train.events args = %v", args)
		}
		bad := &landTestDemo{toolFn: func(string, any) json.RawMessage { return mustMarshalRaw("{") }}
		landTestPanicContains(t, "status decode", "decoding train.status", func() {
			landDemoTrainStatus(bad)
		})
		landTestPanicContains(t, "events decode", "decoding train.events", func() {
			landDemoTrainEvents(bad, 0, "30")
		})
	})

	t.Run("wait segment advances cursor", func(t *testing.T) {
		responses := []json.RawMessage{
			mustMarshalRaw(landTrainEvents{
				Events:     []landTrainEvent{{Type: "accepted", SegmentID: 2}, {Type: "segment_landed", SegmentID: 99}},
				NextCursor: 5, HasMore: true,
			}),
			mustMarshalRaw(landTrainEvents{
				Events:     []landTrainEvent{{Type: "segment_failed", SegmentID: 2}},
				NextCursor: 6,
			}),
		}
		var sinceCalls []string
		var waitCalls []string
		d := &landTestDemo{}
		d.toolFn = func(name string, args any) json.RawMessage {
			if name != "train.events" {
				t.Fatalf("unexpected tool %s", name)
			}
			callArgs := landTestArgsMap(t, args)
			sinceCalls = append(sinceCalls, callArgs["since"].(string))
			waitCalls = append(waitCalls, callArgs["wait"].(string))
			if len(responses) == 0 {
				t.Fatal("unexpected train.events call")
			}
			response := responses[0]
			responses = responses[1:]
			return response
		}
		eventType, events := landDemoWaitSegment(d, 0, 2)
		if eventType != "segment_failed" || events.NextCursor != 6 {
			t.Errorf("landDemoWaitSegment = %q, %+v", eventType, events)
		}
		if !reflect.DeepEqual(sinceCalls, []string{"0", "5"}) {
			t.Errorf("since calls = %v, want [0 5]", sinceCalls)
		}
		if !reflect.DeepEqual(waitCalls, []string{"30", "30"}) {
			t.Errorf("wait calls = %v, want [30 30]", waitCalls)
		}
	})

	t.Run("wait segment increments cursor without progress", func(t *testing.T) {
		responses := []json.RawMessage{
			mustMarshalRaw(landTrainEvents{NextCursor: 0}),
			mustMarshalRaw(landTrainEvents{
				Events:     []landTrainEvent{{Type: "segment_voided", SegmentID: 2}},
				NextCursor: 2,
			}),
		}
		var sinceCalls []string
		d := &landTestDemo{}
		d.toolFn = func(_ string, args any) json.RawMessage {
			sinceCalls = append(sinceCalls, landTestArgsMap(t, args)["since"].(string))
			if len(responses) == 0 {
				t.Fatal("unexpected train.events call")
			}
			response := responses[0]
			responses = responses[1:]
			return response
		}
		eventType, _ := landDemoWaitSegment(d, 0, 2)
		if eventType != "segment_voided" {
			t.Errorf("landDemoWaitSegment = %q, want segment_voided", eventType)
		}
		if !reflect.DeepEqual(sinceCalls, []string{"0", "1"}) {
			t.Errorf("since calls = %v, want [0 1]", sinceCalls)
		}
	})

	t.Run("wait segment timeout", func(t *testing.T) {
		d := &landTestDemo{toolFn: func(string, any) json.RawMessage {
			return mustMarshalRaw(landTrainEvents{NextCursor: 0})
		}}
		landTestPanicContains(t, "segment timeout", "did not reach a terminal event", func() {
			landDemoWaitSegment(d, 0, 2)
		})
	})

	t.Run("build and submit direct push", func(t *testing.T) {
		var submitArgs map[string]any
		d := &landTestDemo{}
		d.toolFn = func(name string, args any) json.RawMessage {
			switch name {
			case "train.status":
				return mustMarshalRaw(landTrainStatus{Target: landTarget, TargetHead: "target1", NextBase: "base1"})
			case "train.submit":
				submitArgs = landTestArgsMap(t, args)
				return mustMarshalRaw(landTrainSubmit{SegmentID: 5, State: "accepted", Position: 1})
			default:
				t.Fatalf("unexpected tool %s", name)
			}
			return nil
		}
		out := landDemoBuildAndSubmit(d, "/clone", "base1", "head1", "seg/a", "#1", "engineer-1")
		if out.SegmentID != 5 || out.State != "accepted" || out.Position != 1 {
			t.Errorf("landDemoBuildAndSubmit = %+v", out)
		}
		wantBash := []string{
			"git -C /clone fetch -q origin",
			"git -C /clone push -q origin head1:refs/heads/seg/a",
		}
		if !reflect.DeepEqual(d.bashCalls, wantBash) {
			t.Errorf("direct push calls = %v, want %v", d.bashCalls, wantBash)
		}
		if submitArgs["target"] != landTarget || submitArgs["branch"] != "seg/a" ||
			submitArgs["head"] != "head1" || submitArgs["base"] != "base1" ||
			submitArgs["tag"] != "#1" || submitArgs["requested_by"] != "engineer-1" {
			t.Errorf("train.submit args = %v", submitArgs)
		}
	})

	t.Run("build and submit cherry-pick", func(t *testing.T) {
		var submitArgs map[string]any
		d := &landTestDemo{}
		d.bashFn = func(cmd string) string {
			switch cmd {
			case "git -C /clone rev-parse head2^":
				return " ownbase2 \n"
			case "git -C /clone/.workflow/seg-work rev-parse HEAD":
				return " seghead2\n"
			default:
				return ""
			}
		}
		d.toolFn = func(name string, args any) json.RawMessage {
			switch name {
			case "train.status":
				return mustMarshalRaw(landTrainStatus{Target: landTarget, TargetHead: "target2", NextBase: "nextbase2"})
			case "train.submit":
				submitArgs = landTestArgsMap(t, args)
				return mustMarshalRaw(landTrainSubmit{SegmentID: 6, State: "accepted", Position: 1})
			default:
				t.Fatalf("unexpected tool %s", name)
			}
			return nil
		}
		out := landDemoBuildAndSubmit(d, "/clone", "", "head2", "seg/b", "#2", "engineer-2")
		if out.SegmentID != 6 {
			t.Errorf("landDemoBuildAndSubmit = %+v, want segment 6", out)
		}
		wantBash := []string{
			"git -C /clone fetch -q origin",
			"git -C /clone rev-parse head2^",
			"mkdir -p /clone/.workflow && git -C /clone worktree add -q --detach /clone/.workflow/seg-work nextbase2",
			"GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate + " git -C /clone/.workflow/seg-work cherry-pick ownbase2..head2",
			"git -C /clone/.workflow/seg-work rev-parse HEAD",
			"git -C /clone/.workflow/seg-work push -q origin HEAD:refs/heads/seg/b",
			"git -C /clone worktree remove --force /clone/.workflow/seg-work",
		}
		if !reflect.DeepEqual(d.bashCalls, wantBash) {
			t.Errorf("cherry-pick calls = %v, want %v", d.bashCalls, wantBash)
		}
		if submitArgs["head"] != "seghead2" || submitArgs["base"] != "nextbase2" {
			t.Errorf("train.submit args = %v", submitArgs)
		}
	})

	t.Run("build and submit falls back to target head", func(t *testing.T) {
		var submitArgs map[string]any
		d := &landTestDemo{}
		d.bashFn = func(cmd string) string {
			if cmd == "git -C /clone rev-parse head3^" {
				return "target3\n"
			}
			return ""
		}
		d.toolFn = func(name string, args any) json.RawMessage {
			switch name {
			case "train.status":
				return mustMarshalRaw(landTrainStatus{Target: landTarget, TargetHead: "target3"})
			case "train.submit":
				submitArgs = landTestArgsMap(t, args)
				return mustMarshalRaw(landTrainSubmit{SegmentID: 7, State: "accepted"})
			default:
				t.Fatalf("unexpected tool %s", name)
			}
			return nil
		}
		out := landDemoBuildAndSubmit(d, "/clone", "", "head3", "seg/c", "#3", "engineer-1")
		if out.SegmentID != 7 {
			t.Errorf("landDemoBuildAndSubmit = %+v", out)
		}
		if submitArgs["base"] != "target3" || submitArgs["head"] != "head3" {
			t.Errorf("train.submit args = %v", submitArgs)
		}
		wantBash := []string{
			"git -C /clone fetch -q origin",
			"git -C /clone rev-parse head3^",
			"git -C /clone push -q origin head3:refs/heads/seg/c",
		}
		if !reflect.DeepEqual(d.bashCalls, wantBash) {
			t.Errorf("fallback calls = %v, want %v", d.bashCalls, wantBash)
		}
	})

	t.Run("build and submit decode failure", func(t *testing.T) {
		d := &landTestDemo{}
		d.toolFn = func(name string, _ any) json.RawMessage {
			switch name {
			case "train.status":
				return mustMarshalRaw(landTrainStatus{Target: landTarget, NextBase: "base1"})
			case "train.submit":
				return mustMarshalRaw("not json")
			default:
				return nil
			}
		}
		landTestPanicContains(t, "submit decode", "decoding train.submit", func() {
			landDemoBuildAndSubmit(d, "/clone", "base1", "head1", "seg/a", "#1", "engineer-1")
		})
	})
}
