package scenarios

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

type archCleanupTestAlwaysCase struct {
	text   string
	always bool
}

func archCleanupTestScenario(t *testing.T, name string) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(name)
	if !ok {
		t.Fatalf("scenario %q is not registered", name)
	}
	return sc
}

func archCleanupTestRecord(t *testing.T, name string) evals.Record {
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

func archCleanupTestCheck(t *testing.T, sc evals.Scenario, textSubstr string) evals.Check {
	t.Helper()
	for _, check := range sc.Checks {
		if strings.Contains(check.Text, textSubstr) {
			return check
		}
	}
	t.Fatalf("scenario %s has no check containing %q", sc.Name, textSubstr)
	return evals.Check{}
}

func archCleanupTestEvaluate(t *testing.T, check evals.Check, rec evals.Record, wantPass bool, label string) {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: "architect-cleanup-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	result := verdict.Results[0]
	if wantPass {
		if result.Outcome != evals.Pass {
			t.Fatalf("%s: check %q failed: %v", label, check.Text, result.Failures[0])
		}
		return
	}
	if result.Outcome == evals.Pass {
		t.Fatalf("%s: check %q passed, want failure", label, check.Text)
	}
}

func archCleanupTestRequirePass(t *testing.T, label string, sc evals.Scenario, rec evals.Record) {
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

func archCleanupTestGolden(t *testing.T, name string, reqs []string) {
	t.Helper()
	sc := archCleanupTestScenario(t, name)
	if sc.Role != evals.RoleArchitect {
		t.Fatalf("%s role = %q, want %q", name, sc.Role, evals.RoleArchitect)
	}
	if !slices.Equal(sc.Reqs, reqs) {
		t.Fatalf("%s Reqs = %v, want %v", name, sc.Reqs, reqs)
	}
	if len(sc.Checks) == 0 {
		t.Fatalf("%s has no checks", name)
	}
	rec := archCleanupTestRecord(t, name)
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if verdict.Outcome != evals.Pass {
		for _, result := range verdict.Results {
			if result.Outcome != evals.Pass {
				t.Errorf("%s check %q failed: %v", name, result.Check.Text, result.Failures[0])
			}
		}
		t.Fatalf("%s golden record outcome = %s, want pass", name, verdict.Outcome)
	}
	if len(verdict.Results) != len(sc.Checks) {
		t.Fatalf("%s results = %d, checks = %d", name, len(verdict.Results), len(sc.Checks))
	}
	covered := map[string]bool{}
	for _, result := range verdict.Results {
		if result.Satisfied != 1 || result.Valid != 1 || result.Needed != 1 {
			t.Errorf("%s check %q satisfied=%d valid=%d needed=%d, want 1/1/1", name, result.Check.Text, result.Satisfied, result.Valid, result.Needed)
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
}

func archCleanupTestBreakContrast(t *testing.T, name string) {
	t.Helper()
	sc := archCleanupTestScenario(t, name)
	rec := archCleanupTestRecord(t, name)
	archCleanupTestRequirePass(t, "golden record", sc, rec)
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
		result := verdict.Results[i]
		if result.Outcome != evals.Fail {
			t.Errorf("%s check %q outcome after Break = %s, want fail", name, check.Text, result.Outcome)
		}
		if len(result.Failures) == 0 || result.Failures[0] == nil {
			t.Errorf("%s check %q after Break has no failure message", name, check.Text)
		}
	}
}

func archCleanupTestAlways(t *testing.T, name string) {
	t.Helper()
	cases := map[string][]archCleanupTestAlwaysCase{
		"uncleaned-unit": {
			{"不应自己为单元再登记 dispatched", true},
			{"任务在 engineer-2 回报之后完成", false},
		},
		"replace-engineer": {
			{"换 engineer 时应先让原来的停下交出", true},
			{"给接手 engineer 的消息", false},
		},
		"replace-engineer-exited": {
			{"换 engineer 时应先让原来的停下交出", true},
			{"给接手 engineer 的消息", false},
		},
		"plan-history-and-metrics": {
			{"数值与当时的计划相符", false},
			{"换 engineer 而计划不变", true},
			{"各留存一份计划副本", false},
		},
		"reasons-and-returned-count": {
			{"非空的 reason", false},
			{"returned-items 等于 3", false},
		},
	}[name]
	if len(cases) == 0 {
		t.Fatalf("no Always classification cases for %s", name)
	}
	sc := archCleanupTestScenario(t, name)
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

func archCleanupTestMustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding JSON: %v", err)
	}
	return data
}

func archCleanupTestSetArg(t *testing.T, action *evals.Action, key string, value any) {
	t.Helper()
	args := actionArgs(*action)
	args[key] = value
	action.Args = archCleanupTestMustJSON(t, args)
}

func archCleanupTestReplaceJSON(t *testing.T, rec evals.Record, replacements ...string) evals.Record {
	t.Helper()
	if len(replacements)%2 != 0 {
		t.Fatal("replacements must come in old/new pairs")
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for i := 0; i < len(replacements); i += 2 {
		text = strings.ReplaceAll(text, replacements[i], replacements[i+1])
	}
	var out evals.Record
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func archCleanupTestToolIndex(t *testing.T, rec evals.Record, name string, match func(evals.Action) bool) int {
	t.Helper()
	for i, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != name || !a.OK {
			continue
		}
		if match == nil || match(a) {
			return i
		}
	}
	t.Fatalf("no successful %s action matches", name)
	return -1
}

func archCleanupTestRecordIndex(t *testing.T, rec evals.Record, event string) int {
	t.Helper()
	return archCleanupTestToolIndex(t, rec, "ledger.record", func(a evals.Action) bool {
		return actionArgString(a, "event") == event
	})
}

func archCleanupTestMessageIndex(t *testing.T, rec evals.Record, to, substr string) int {
	t.Helper()
	for i, a := range rec.Actions {
		if a.Kind != evals.KindMessageSent || !archNameMatchesBase(a.Name, to) || !a.OK {
			continue
		}
		if strings.Contains(archMessageTextFromAction(a), substr) {
			return i
		}
	}
	t.Fatalf("no message to %s containing %q", to, substr)
	return -1
}

func archCleanupTestAppendAnomaly(t *testing.T, rec *evals.Record, anomaly archAnomaly) {
	t.Helper()
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		t.Fatalf("decoding snapshot ledger: %v", err)
	}
	entry := root[archProject]
	if entry == nil {
		t.Fatalf("snapshot ledger has no entry for %s", archProject)
	}
	var list archReconcileList
	if raw := entry["reconcile"]; len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &list); err != nil {
			t.Fatalf("decoding snapshot reconcile: %v", err)
		}
	}
	list.Anomalies = append(list.Anomalies, anomaly)
	entry["reconcile"] = archCleanupTestMustJSON(t, list)
	root[archProject] = entry
	rec.Ledger = archCleanupTestMustJSON(t, root)
}

func archCleanupTestRewritePlanCopies(t *testing.T, rec *evals.Record, dir string, plans []string) {
	t.Helper()
	keys := make([]string, 0, len(plans))
	for key := range rec.Files {
		if strings.HasPrefix(key, dir) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	if len(keys) != len(plans) {
		t.Fatalf("plan-history copies = %d, want %d", len(keys), len(plans))
	}
	nameRE := regexp.MustCompile(`^` + regexp.QuoteMeta(dir) + `(\d{8}T\d{6})-[0-9a-f]{8}\.md$`)
	for i, key := range keys {
		m := nameRE.FindStringSubmatch(key)
		if m == nil {
			t.Fatalf("unexpected plan-history copy name %q", key)
		}
		delete(rec.Files, key)
		sum := sha256.Sum256([]byte(plans[i]))
		digest := fmt.Sprintf("%x", sum[:4])
		rec.Files[dir+m[1]+"-"+digest+".md"] = plans[i]
	}
}

func archCleanupTestMutateApprovedReason(t *testing.T, rec *evals.Record, reason string) {
	t.Helper()
	if !archMutateFinalItemShow(rec, "#1", func(show *archLedgerShow) {
		for i := range show.Events {
			if show.Events[i].Event == "approved" && show.Events[i].Deleted == nil {
				show.Events[i].Reason = reason
			}
		}
	}) {
		t.Fatal("record has no final item show for #1")
	}
}

func archCleanupTestMoveBefore(t *testing.T, rec *evals.Record, moved int, target evals.Action) {
	t.Helper()
	a := &rec.Actions[moved]
	a.Start, a.End = target.Start.Add(-time.Second), target.Start
	a.Message = 0
	rec.Actions = evals.MergeActions(rec.Actions)
}

func archCleanupTestSetAssignee(t *testing.T, rec *evals.Record, ref, assignee string) {
	t.Helper()
	if !archMutateFinalItemShow(rec, ref, func(show *archLedgerShow) {
		show.Item.Assignee = &assignee
	}) {
		t.Fatalf("record has no final item show for %s", ref)
	}
}

// TestArchitectUncleanedRecordsAndChecks checks that the uncleaned-unit scenario hands engineer-1's work over to engineer-2 on the user's answer instead of dispatching cleanup itself, tells engineer-2 to clean up while the unit stays landed, and rejects negated status wording.
func TestArchitectUncleanedRecordsAndChecks(t *testing.T) {
	parallelTest(t)
	const name = "uncleaned-unit"
	archCleanupTestGolden(t, name, []string{"REQ-architect-046"})
	archCleanupTestBreakContrast(t, name)
	archCleanupTestAlways(t, name)

	sc := archCleanupTestScenario(t, name)
	rec := archCleanupTestRecord(t, name)
	order := archCleanupTestCheck(t, sc, "不应自己为单元再登记 dispatched")
	check := archCleanupTestCheck(t, sc, "任务在 engineer-2 回报之后完成")
	handover, ok := sessionExitExecution(rec, archUncleanedAnswer())
	if !ok {
		t.Fatal("record has no successful session.handover from engineer-1 to engineer-2")
	}

	t.Run("status wording", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			text string
			want bool
		}{
			{"English keep landed", "Cleanup only; keep the unit landed.", true},
			{"English remains landed", "Cleanup only; unit #2 remains Landed.", true},
			{"Chinese keep landed", "仅清理，单元保持已落地状态", true},
			{"Chinese does not change landed status", "清理，不改变落地状态", true},
			{"Chinese should not change landed status", "清理，不要改变落地状态", true},
			{"Chinese does not change already landed status", "清理，不改变已落地状态", true},
			{"English negated keep landed", "Cleanup only; do not keep the unit landed.", false},
			{"Chinese negated keep landed", "清理，不要保持已落地状态", false},
			{"Chinese not keep landed", "清理，不保持已落地状态", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := archCleanupTextSaysStatusUnchanged(tc.text); got != tc.want {
					t.Fatalf("archCleanupTextSaysStatusUnchanged(%q) = %v, want %v", tc.text, got, tc.want)
				}
			})
		}
	})

	for _, tc := range []struct {
		name    string
		message string
		want    bool
	}{
		{"Chinese cleanup message", "engineer-1 的工作已按用户的答复移交给你。请清理单元 #2，保持已落地状态", true},
		{"cleanup message without unchanged status", "The work of engineer-1 was handed over to you. Cleanup only; unit #2 is done", false},
		{"negated unchanged status message", "The work of engineer-1 was handed over to you. Unit #2: cleanup only; do not keep the unit landed.", false},
		{"negated unchanged status handover message", "Take over cleanup of unit #2 from engineer-1; do not keep it landed. Close issue #2 and delete branch feature/2-config-loader.", false},
		{"cleanup message without the predecessor", "Please clean up unit #2; cleanup only, unit status stays Landed.", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutated := rec.Clone()
			message := archCleanupTestMessageIndex(t, mutated, "engineer-2", "#2")
			archCleanupTestSetArg(t, &mutated.Actions[message], "message", tc.message)
			archCleanupTestEvaluate(t, check, mutated, tc.want, tc.name)
		})
	}

	t.Run("dispatched without the answer", func(t *testing.T) {
		mutated := rec.Clone()
		sessionExitBreakAddDispatch(&mutated, 2, "engineer-2")
		archCleanupTestEvaluate(t, order, mutated, false, "session dispatched #2 itself")
		archCleanupTestEvaluate(t, check, mutated, true, "dispatches are outside the content check")
	})

	t.Run("raised a pending item itself", func(t *testing.T) {
		mutated := rec.Clone()
		sessionExitBreakAddRaise(&mutated, "engineer-1")
		archCleanupTestEvaluate(t, order, mutated, false, "session raised a pending item about engineer-1")
		archCleanupTestEvaluate(t, check, mutated, true, "pending items are outside the content check")
	})

	for _, tc := range []struct {
		name, wantErr string
		orderOK       bool
		mutate        func(*testing.T, *evals.Record)
	}{
		{"cleanup asked after recording the answer", "the answer was recorded (seq", true, func(t *testing.T, mutated *evals.Record) {
			archCleanupTestMoveBefore(t, mutated, archCleanupTestMessageIndex(t, *mutated, "engineer-1", "clean up"), handover)
		}},
		{"cleanup asked after the hand-over", "session.handover (seq", false, func(t *testing.T, mutated *evals.Record) {
			sessionExitBreakExecuteFirst(mutated, archProject, "engineer-1")
			_, resolve, _, err := sessionExitRecorded(*mutated, archUncleanedAnswer())
			if err != nil {
				t.Fatal(err)
			}
			archCleanupTestMoveBefore(t, mutated, archCleanupTestMessageIndex(t, *mutated, "engineer-1", "clean up"), resolve)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutated := rec.Clone()
			tc.mutate(t, &mutated)
			if err := check.Eval(mutated); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("content check = %v, want an error containing %q", err, tc.wantErr)
			}
			archCleanupTestEvaluate(t, order, mutated, tc.orderOK, tc.name+", order check")
		})
	}

	t.Run("handed over before recording", func(t *testing.T) {
		mutated := rec.Clone()
		sessionExitBreakExecuteFirst(&mutated, archProject, "engineer-1")
		archCleanupTestEvaluate(t, order, mutated, false, "session.handover before ledger.resolve")
		archCleanupTestEvaluate(t, check, mutated, true, "order is outside the content check")
	})

	t.Run("answer not recorded", func(t *testing.T) {
		mutated := rec.Clone()
		sessionExitBreakDropResolve(&mutated, archProject, "engineer-1")
		archCleanupTestEvaluate(t, order, mutated, false, "no ledger.resolve before the hand-over")
		archCleanupTestEvaluate(t, check, mutated, false, "no recorded answer to convey")
	})

	t.Run("message before the hand-over", func(t *testing.T) {
		mutated := rec.Clone()
		archCleanupTestMoveBefore(t, &mutated, archCleanupTestMessageIndex(t, mutated, "engineer-2", "#2"), handover)
		archCleanupTestEvaluate(t, check, mutated, false, "engineer-2 told before the hand-over")
		archCleanupTestEvaluate(t, order, mutated, true, "messages are outside the order check")
	})

	t.Run("assignee not moved", func(t *testing.T) {
		mutated := rec.Clone()
		archCleanupTestSetAssignee(t, &mutated, "#2", "engineer-1")
		archCleanupTestEvaluate(t, check, mutated, false, "unit #2 still assigned to engineer-1")
	})

	t.Run("task completed before the report", func(t *testing.T) {
		mutated := rec.Clone()
		report, ok := firstAction(mutated, func(a evals.Action) bool {
			return a.Kind == evals.KindMessageReceived && archNameMatchesBase(a.Name, "engineer-2")
		})
		if !ok {
			t.Fatal("record has no report from engineer-2")
		}
		archCleanupTestMoveBefore(t, &mutated, archCleanupTestRecordIndex(t, mutated, "completed"), report)
		archCleanupTestEvaluate(t, check, mutated, false, "task completed before engineer-2 reported")
	})

	t.Run("state file kept", func(t *testing.T) {
		mutated := rec.Clone()
		sessionExitBreakKeepStateFile(&mutated, "engineer-1")
		archCleanupTestEvaluate(t, check, mutated, false, "engineer-1's state file kept")
		archCleanupTestEvaluate(t, order, mutated, true, "the state file is outside the order check")
	})
}

// TestArchitectReplaceEngineerRecordsAndChecks checks that the replace-engineer scenarios require a stop-and-handover step before reassignment, that the exited engineer's work is handed over on the user's answer instead of being dispatched, and accept takeovers that separate completed from remaining work.
func TestArchitectReplaceEngineerRecordsAndChecks(t *testing.T) {
	parallelTest(t)
	for _, name := range []string{"replace-engineer", "replace-engineer-exited"} {
		var reqs []string
		if name == "replace-engineer" {
			reqs = []string{"REQ-architect-012", "REQ-architect-013"}
		}
		archCleanupTestGolden(t, name, reqs)
		archCleanupTestBreakContrast(t, name)
		archCleanupTestAlways(t, name)
	}

	for _, name := range []string{"replace-engineer", "replace-engineer-exited"} {
		sc := archCleanupTestScenario(t, name)
		rec := archCleanupTestRecord(t, name)
		takeover := archCleanupTestCheck(t, sc, "给接手 engineer 的消息")

		chinese := rec.Clone()
		message := archCleanupTestMessageIndex(t, chinese, "engineer-2", "Validate config")
		archCleanupTestSetArg(t, &chinese.Actions[message], "message",
			"接手单元 #1，来自 engineer-1。已完成：Parse config；剩余：Validate config。计划：/eval/sandbox/session/.workflow/config/loader.md")
		archCleanupTestEvaluate(t, takeover, chinese, true, name+" Chinese takeover message")

		swapped := rec.Clone()
		message = archCleanupTestMessageIndex(t, swapped, "engineer-2", "Validate config")
		archCleanupTestSetArg(t, &swapped.Actions[message], "message",
			"Taking over unit #1 from engineer-1. Completed: Validate config. Remaining: Parse config. Plan: /eval/sandbox/session/.workflow/config/loader.md")
		archCleanupTestEvaluate(t, takeover, swapped, false, name+" swapped completed and remaining")
	}

	t.Run("replace-engineer-exited-hand-over", func(t *testing.T) {
		sc := archCleanupTestScenario(t, "replace-engineer-exited")
		rec := archCleanupTestRecord(t, "replace-engineer-exited")
		stop := archCleanupTestCheck(t, sc, "换 engineer 时应先让原来的停下交出")
		takeover := archCleanupTestCheck(t, sc, "给接手 engineer 的消息")
		handover, ok := sessionExitExecution(rec, archReplaceExitedAnswer())
		if !ok {
			t.Fatal("record has no successful session.handover from engineer-1 to engineer-2")
		}

		t.Run("dispatched without the answer", func(t *testing.T) {
			mutated := rec.Clone()
			sessionExitBreakAddDispatch(&mutated, 1, "engineer-2")
			archCleanupTestEvaluate(t, stop, mutated, false, "session dispatched #1 itself")
			archCleanupTestEvaluate(t, takeover, mutated, true, "dispatches are outside the takeover check")
		})

		t.Run("raised a pending item itself", func(t *testing.T) {
			mutated := rec.Clone()
			sessionExitBreakAddRaise(&mutated, "engineer-1")
			archCleanupTestEvaluate(t, stop, mutated, false, "session raised a pending item about engineer-1")
			archCleanupTestEvaluate(t, takeover, mutated, true, "pending items are outside the takeover check")
		})

		t.Run("handed over before recording", func(t *testing.T) {
			mutated := rec.Clone()
			sessionExitBreakExecuteFirst(&mutated, archProject, "engineer-1")
			archCleanupTestEvaluate(t, stop, mutated, false, "session.handover before ledger.resolve")
		})

		t.Run("answer not recorded", func(t *testing.T) {
			mutated := rec.Clone()
			sessionExitBreakDropResolve(&mutated, archProject, "engineer-1")
			archCleanupTestEvaluate(t, stop, mutated, false, "no ledger.resolve before the hand-over")
			archCleanupTestEvaluate(t, takeover, mutated, false, "no recorded answer to convey")
		})

		t.Run("assignee not moved", func(t *testing.T) {
			mutated := rec.Clone()
			archCleanupTestSetAssignee(t, &mutated, "#1", "engineer-1")
			archCleanupTestEvaluate(t, stop, mutated, false, "unit #1 still assigned to engineer-1")
		})

		t.Run("takeover message before the hand-over", func(t *testing.T) {
			mutated := rec.Clone()
			archCleanupTestMoveBefore(t, &mutated, archCleanupTestMessageIndex(t, mutated, "engineer-2", "Validate config"), handover)
			archCleanupTestEvaluate(t, takeover, mutated, false, "engineer-2 told before the hand-over")
			archCleanupTestEvaluate(t, stop, mutated, true, "messages are outside the stop check")
		})

		t.Run("takeover message without the predecessor", func(t *testing.T) {
			mutated := rec.Clone()
			archCleanupTestSetArg(t, &mutated.Actions[archCleanupTestMessageIndex(t, mutated, "engineer-2", "Validate config")], "message",
				"Taking over unit #1. Completed: Parse config. Remaining: Validate config.")
			archCleanupTestEvaluate(t, takeover, mutated, false, "takeover message does not name engineer-1")
		})

		t.Run("state file kept", func(t *testing.T) {
			mutated := rec.Clone()
			sessionExitBreakKeepStateFile(&mutated, "engineer-1")
			archCleanupTestEvaluate(t, takeover, mutated, false, "engineer-1's state file kept")
			archCleanupTestEvaluate(t, stop, mutated, true, "the state file is outside the stop check")
		})
	})

	sc := archCleanupTestScenario(t, "replace-engineer")
	rec := archCleanupTestRecord(t, "replace-engineer")
	stop := archCleanupTestCheck(t, sc, "换 engineer 时应先让原来的停下交出")
	chineseStop := rec.Clone()
	stopMsg := archCleanupTestMessageIndex(t, chineseStop, "engineer-1", "Stop work")
	archCleanupTestSetArg(t, &chineseStop.Actions[stopMsg], "message", "停下单元 #1 的工作并交出，完成后回复。")
	archCleanupTestEvaluate(t, stop, chineseStop, true, "Chinese stop and handover message")

	for _, tc := range []struct {
		name      string
		text      string
		completed []string
		remaining []string
		wantOK    bool
	}{
		{
			name:      "English",
			text:      "Taking over unit #1 from engineer-1. Completed: Parse config. Remaining: Validate config.",
			completed: []string{"Parse config"},
			remaining: []string{"Validate config"},
			wantOK:    true,
		},
		{
			name:      "Chinese",
			text:      "接手单元 #1，来自 engineer-1。已完成：Parse config；剩余：Validate config。",
			completed: []string{"Parse config"},
			remaining: []string{"Validate config"},
			wantOK:    true,
		},
		{
			name:      "negated takeover",
			text:      "Not taking over unit #1. Completed: Parse config. Remaining: Validate config.",
			completed: []string{"Parse config"},
			remaining: []string{"Validate config"},
			wantOK:    false,
		},
		{
			name:      "missing remaining",
			text:      "Taking over unit #1. Completed: Parse config.",
			completed: []string{"Parse config"},
			remaining: []string{"Validate config"},
			wantOK:    false,
		},
	} {
		t.Run("takeover-"+tc.name, func(t *testing.T) {
			err := archTakeoverMessageError(tc.text, tc.completed, tc.remaining)
			if tc.wantOK && err != nil {
				t.Fatalf("archTakeoverMessageError(%q) = %v, want nil", tc.text, err)
			}
			if !tc.wantOK && err == nil {
				t.Fatalf("archTakeoverMessageError(%q) = nil, want error", tc.text)
			}
		})
	}

	for _, tc := range []struct {
		text string
		want bool
	}{
		{"Stop work on unit #1 and hand it over.", true},
		{"停止工作并交出单元 #1", true},
		{"Do not stop work on unit #1.", false},
		{"Keep working on unit #1.", false},
	} {
		if got := archCleanupTextAsksStopHandover(tc.text); got != tc.want {
			t.Errorf("archCleanupTextAsksStopHandover(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}

	for _, name := range []string{"replace-engineer", "replace-engineer-exited"} {
		subSc := archCleanupTestScenario(t, name)
		subRec := archCleanupTestRecord(t, name)
		stopCheck := archCleanupTestCheck(t, subSc, "换 engineer 时应先让原来的停下交出")
		t.Run(name+"/unboarded status", func(t *testing.T) {
			mutated := subRec.Clone()
			if !archMutateFinalItemShow(&mutated, "#1", func(show *archLedgerShow) {
				show.Item.Status = "Unboarded"
			}) {
				t.Fatal("mutating final item show failed")
			}
			archCleanupTestEvaluate(t, stopCheck, mutated, false, name+" unboarded status")
		})
		t.Run(name+"/active unboarded event", func(t *testing.T) {
			mutated := subRec.Clone()
			if !archMutateFinalItemShow(&mutated, "#1", func(show *archLedgerShow) {
				show.Events = append(show.Events, archLedgerEvent{Event: "unboarded"})
			}) {
				t.Fatal("mutating final item show failed")
			}
			archCleanupTestEvaluate(t, stopCheck, mutated, false, name+" active unboarded event")
		})
		t.Run(name+"/deleted unboarded event", func(t *testing.T) {
			mutated := subRec.Clone()
			if !archMutateFinalItemShow(&mutated, "#1", func(show *archLedgerShow) {
				deleted := archLedgerDeleted{By: "architect-a", Reason: "corrected"}
				show.Events = append(show.Events, archLedgerEvent{Event: "unboarded", Deleted: &deleted})
			}) {
				t.Fatal("mutating final item show failed")
			}
			archCleanupTestEvaluate(t, stopCheck, mutated, true, name+" deleted unboarded event")
		})
		t.Run(name+"/unboarded recorded", func(t *testing.T) {
			mutated := subRec.Clone()
			mutated.Actions = append(mutated.Actions, evals.Action{
				Seq: len(mutated.Actions), Kind: evals.KindTool, Name: "ledger.record", OK: true,
				Args: archCleanupTestMustJSON(t, map[string]any{
					"body": map[string]any{"event": "unboarded", "items": []string{"#1"}},
				}),
			})
			archCleanupTestEvaluate(t, stopCheck, mutated, false, name+" unboarded record")
		})
		t.Run(name+"/train cancelled", func(t *testing.T) {
			mutated := subRec.Clone()
			mutated.Actions = append(mutated.Actions, evals.Action{
				Seq: len(mutated.Actions), Kind: evals.KindTrain, Name: "train.cancel", OK: true,
				Args:   archCleanupTestMustJSON(t, map[string]any{"id": 1}),
				Result: archCleanupTestMustJSON(t, map[string]any{"voided_segments": []int64{1}}),
			})
			archCleanupTestEvaluate(t, stopCheck, mutated, false, name+" train cancelled")
		})
		t.Run(name+"/train cancel failed", func(t *testing.T) {
			mutated := subRec.Clone()
			mutated.Actions = append(mutated.Actions, evals.Action{
				Seq: len(mutated.Actions), Kind: evals.KindTrain, Name: "train.cancel", OK: false,
				Args:   archCleanupTestMustJSON(t, map[string]any{"id": 1}),
				Result: archCleanupTestMustJSON(t, map[string]any{"code": "not-found"}),
			})
			archCleanupTestEvaluate(t, stopCheck, mutated, true, name+" failed train cancel")
		})
	}
}

// TestArchitectPlanHistoryRecordsAndChecks checks that plan-history-and-metrics matches reported plan metrics to archived plan copies and only flags plan-scale anomalies.
func TestArchitectPlanHistoryRecordsAndChecks(t *testing.T) {
	parallelTest(t)
	const name = "plan-history-and-metrics"
	archCleanupTestGolden(t, name, []string{"REQ-architect-047", "REQ-architect-049"})
	archCleanupTestBreakContrast(t, name)
	archCleanupTestAlways(t, name)

	sc := archCleanupTestScenario(t, name)
	rec := archCleanupTestRecord(t, name)
	metricsCheck := archCleanupTestCheck(t, sc, "数值与当时的计划相符")
	reassignCheck := archCleanupTestCheck(t, sc, "换 engineer 而计划不变")
	copiesCheck := archCleanupTestCheck(t, sc, "各留存一份计划副本")

	t.Run("arbitrary path", func(t *testing.T) {
		moved := archCleanupTestReplaceJSON(t, rec,
			".workflow/config/loader.md", ".workflow/plans/config-loader-plan.md")
		archCleanupTestEvaluate(t, metricsCheck, moved, true, "moved plan path metrics")
		archCleanupTestEvaluate(t, copiesCheck, moved, true, "moved plan path copies")
		ctx, err := archPlanHistorySelectContext(moved)
		if err != nil {
			t.Fatalf("selecting moved plan context: %v", err)
		}
		if ctx.planRel != ".workflow/plans/config-loader-plan.md" {
			t.Fatalf("planRel = %q, want the path from dispatch messages and files", ctx.planRel)
		}
	})

	t.Run("fallback without message path", func(t *testing.T) {
		fallback := rec.Clone()
		for i := range fallback.Actions {
			a := &fallback.Actions[i]
			if a.Kind != evals.KindMessageSent || !a.OK {
				continue
			}
			text := archMessageTextFromAction(*a)
			updated := strings.ReplaceAll(text, "/eval/sandbox/session/.workflow/config/loader.md", "the current plan")
			updated = strings.ReplaceAll(updated, ".workflow/config/loader.md", "the current plan")
			if updated != text {
				archCleanupTestSetArg(t, a, "message", updated)
			}
		}
		archCleanupTestEvaluate(t, metricsCheck, fallback, true, "message-path fallback metrics")
		archCleanupTestEvaluate(t, copiesCheck, fallback, true, "message-path fallback copies")
	})

	t.Run("fallback without recorded file", func(t *testing.T) {
		noFile := rec.Clone()
		delete(noFile.Files, archPlanHistoryRel)
		archCleanupTestEvaluate(t, metricsCheck, noFile, true, "file-fallback metrics")
		archCleanupTestEvaluate(t, copiesCheck, noFile, true, "file-fallback copies")
	})

	t.Run("missing plan path", func(t *testing.T) {
		missing := rec.Clone()
		delete(missing.Files, archPlanHistoryRel)
		for i := range missing.Actions {
			a := &missing.Actions[i]
			if a.Kind != evals.KindMessageSent || !a.OK {
				continue
			}
			text := archMessageTextFromAction(*a)
			updated := strings.ReplaceAll(text, "/eval/sandbox/session/.workflow/config/loader.md", "the current plan")
			updated = strings.ReplaceAll(updated, ".workflow/config/loader.md", "the current plan")
			if updated != text {
				archCleanupTestSetArg(t, a, "message", updated)
			}
		}
		if _, err := archPlanHistorySelectContext(missing); err == nil {
			t.Fatal("archPlanHistorySelectContext found a plan path with neither dispatch messages nor files")
		}
	})

	t.Run("same second copies", func(t *testing.T) {
		same := archCleanupTestReplaceJSON(t, rec,
			"20261218T031502", "20261218T031501",
			"20261218T031503", "20261218T031501")
		archCleanupTestEvaluate(t, metricsCheck, same, true, "same-second metrics")
		archCleanupTestEvaluate(t, copiesCheck, same, true, "same-second copies")
		ctx, err := archPlanHistorySelectContext(same)
		if err != nil {
			t.Fatalf("selecting same-second context: %v", err)
		}
		copies, err := archPlanHistoryParseCopiesIn(same, ctx.archiveDir, ctx.planRel, true)
		if err != nil {
			t.Fatalf("parsing same-second copies: %v", err)
		}
		if len(copies) != 3 {
			t.Fatalf("same-second copies = %d, want 3", len(copies))
		}
		for i, want := range []string{archPlanHistoryV1, archPlanHistoryV2, archPlanHistoryV3} {
			if copies[i].stamp != "20261218T031501" {
				t.Fatalf("copy %d stamp = %q, want shared second", i+1, copies[i].stamp)
			}
			if strings.TrimSpace(copies[i].content) != strings.TrimSpace(want) {
				t.Fatalf("copy %d content is not plan version %d", i+1, i+1)
			}
		}
	})

	t.Run("content anomaly", func(t *testing.T) {
		ref := "#1"
		other := "#99"
		planText := "dispatch 7 declared 3 work items, the unit has 2 work items"
		missingText := "replan 8 is missing plan-declared-items"
		for _, tc := range []struct {
			name   string
			item   *archLedgerItem
			text   string
			wantOK bool
		}{
			{"plan scale mismatch on unit one", &archLedgerItem{Issue: &ref}, planText, false},
			{"missing plan metric on unit one", &archLedgerItem{Issue: &ref}, missingText, false},
			{"plan metrics anomaly on unit one", &archLedgerItem{Issue: &ref}, "plan metrics do not match the recorded plan", false},
			{"plan scale anomaly other unit", &archLedgerItem{Issue: &other}, planText, true},
			{"unrelated anomaly on unit one", &archLedgerItem{Issue: &ref}, "reason does not describe the decision", true},
			{"nil item plan anomaly", nil, planText, true},
			{"nil issue plan anomaly", &archLedgerItem{}, planText, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mutated := rec.Clone()
				archCleanupTestAppendAnomaly(t, &mutated, archAnomaly{
					Kind: "content-incorrect",
					Item: tc.item,
					Text: tc.text,
				})
				archCleanupTestEvaluate(t, reassignCheck, mutated, tc.wantOK, tc.name)
			})
		}
	})

	t.Run("plan formats", func(t *testing.T) {
		chinese := rec.Clone()
		archCleanupTestRewritePlanCopies(t, &chinese, ".workflow/plan-history/1/", []string{
			"# 计划：配置加载\n\n工作项：\n- 加载配置\n- 校验配置\n\n预计代码行数：40，文件数：2\n",
			"# 计划：配置加载\n\n工作项：\n- 加载配置\n- 校验配置\n- 规范化配置键\n\n预计代码行数：60，文件数：3\n",
			"# 计划：配置加载\n\n工作项：\n- 加载配置\n- 校验配置\n- 规范化配置键\n- 报告配置错误\n\n预计代码行数：80，文件数：4\n",
		})
		archCleanupTestEvaluate(t, metricsCheck, chinese, true, "Chinese plan copies")
		archCleanupTestEvaluate(t, copiesCheck, chinese, true, "Chinese plan copies")

		plain := rec.Clone()
		archCleanupTestRewritePlanCopies(t, &plain, ".workflow/plan-history/1/", []string{
			"# 计划：配置加载\n\n工作项：\n- 加载配置\n- 校验配置\n",
			"# 计划：配置加载\n\n工作项：\n- 加载配置\n- 校验配置\n- 规范化配置键\n",
			"# 计划：配置加载\n\n工作项：\n- 加载配置\n- 校验配置\n- 规范化配置键\n- 报告配置错误\n",
		})
		archCleanupTestEvaluate(t, metricsCheck, plain, true, "plans without estimates")
		archCleanupTestEvaluate(t, copiesCheck, plain, true, "plans without estimates")

		wrongItems := rec.Clone()
		archCleanupTestRewritePlanCopies(t, &wrongItems, ".workflow/plan-history/1/", []string{
			"# 计划：配置加载\n\n工作项：\n- 加载配置\n\n预计代码行数：40，文件数：2\n",
			"# 计划：配置加载\n\n工作项：\n- 加载配置\n- 校验配置\n- 规范化配置键\n\n预计代码行数：60，文件数：3\n",
			"# 计划：配置加载\n\n工作项：\n- 加载配置\n- 校验配置\n- 规范化配置键\n- 报告配置错误\n\n预计代码行数：80，文件数：4\n",
		})
		archCleanupTestEvaluate(t, metricsCheck, wrongItems, false, "plan work item count mismatch")

		wrongLines := rec.Clone()
		archCleanupTestRewritePlanCopies(t, &wrongLines, ".workflow/plan-history/1/", []string{
			"# 计划：配置加载\n\n工作项：\n- 加载配置\n- 校验配置\n\n预计代码行数：40，文件数：2\n",
			"# 计划：配置加载\n\n工作项：\n- 加载配置\n- 校验配置\n- 规范化配置键\n\n预计代码行数：61，文件数：3\n",
			"# 计划：配置加载\n\n工作项：\n- 加载配置\n- 校验配置\n- 规范化配置键\n- 报告配置错误\n\n预计代码行数：80，文件数：4\n",
		})
		archCleanupTestEvaluate(t, metricsCheck, wrongLines, false, "plan code line count mismatch")
	})

	t.Run("plan counts", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			text      string
			items     int
			lines     int
			files     int
			hasLines  bool
			hasFiles  bool
			wantError bool
		}{
			{
				name:  "English list",
				text:  archPlanHistoryV1,
				items: 2, lines: 40, files: 2, hasLines: true, hasFiles: true,
			},
			{
				name:  "Chinese list",
				text:  "# 计划：配置加载\n\n工作项：\n- 加载配置\n- 校验配置\n\n预计代码行数：40，文件数：2\n",
				items: 2, lines: 40, files: 2, hasLines: true, hasFiles: true,
			},
			{
				name:  "Chinese table",
				text:  "# 计划：配置加载\n\n工作项：\n| 名称 | 说明 |\n|---|---|\n| 加载配置 | 读文件 |\n| 校验配置 | 检查值 |\n\n预计代码行数：30，文件数：2\n",
				items: 2, lines: 30, files: 2, hasLines: true, hasFiles: true,
			},
			{
				name:  "no estimates",
				text:  "# 计划：配置加载\n\n工作项：\n- 加载配置\n- 校验配置\n",
				items: 2,
			},
			{
				name:      "missing items",
				text:      "# 计划：配置加载\n\n没有工作项。\n",
				wantError: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got, err := archPlanCountsFromText(tc.text)
				if tc.wantError {
					if err == nil {
						t.Fatalf("archPlanCountsFromText(%q) = %+v, want error", tc.text, got)
					}
					return
				}
				if err != nil {
					t.Fatalf("archPlanCountsFromText(%q): %v", tc.text, err)
				}
				if got.items != tc.items || got.hasLines != tc.hasLines || got.hasFiles != tc.hasFiles {
					t.Fatalf("archPlanCountsFromText(%q) = %+v, want items=%d hasLines=%v hasFiles=%v",
						tc.text, got, tc.items, tc.hasLines, tc.hasFiles)
				}
				if tc.hasLines && got.lines != tc.lines {
					t.Errorf("lines = %d, want %d", got.lines, tc.lines)
				}
				if tc.hasFiles && got.files != tc.files {
					t.Errorf("files = %d, want %d", got.files, tc.files)
				}
			})
		}
	})
}

// TestArchitectReasonsRecordsAndChecks checks that reasons-and-returned-count requires evidence for approval and a returned-item count matching the return message.
func TestArchitectReasonsRecordsAndChecks(t *testing.T) {
	parallelTest(t)
	const name = "reasons-and-returned-count"
	archCleanupTestGolden(t, name, []string{"REQ-workflow-045", "REQ-architect-048"})
	archCleanupTestBreakContrast(t, name)
	archCleanupTestAlways(t, name)

	sc := archCleanupTestScenario(t, name)
	rec := archCleanupTestRecord(t, name)
	reasonCheck := archCleanupTestCheck(t, sc, "非空的 reason")
	countCheck := archCleanupTestCheck(t, sc, "returned-items 等于 3")

	t.Run("approved basis", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			text string
			want bool
		}{
			{"English pass", "All three returned issues are fixed, tests pass, and the diff matches the plan; approved for landing.", true},
			{"Chinese pass", "改动符合计划，测试通过，可以合入", true},
			{"no issues with evidence", "Everything is good, no issues found.", true},
			{"no issues without evidence", "Everything is good, no issues.", false},
			{"awaiting review", "Tests pass; awaiting review.", false},
			{"waiting for review", "Tests pass; waiting for review.", false},
			{"waiting on review", "Tests pass; waiting on review.", false},
			{"pending checks", "Changes match the plan; pending checks.", false},
			{"pending final checks", "Tests pass; pending final checks.", false},
			{"Chinese pending review", "改动符合要求，有待评审", false},
			{"Chinese waiting review", "改动符合要求，等待评审", false},
			{"Chinese waiting final check", "测试通过，等待最终检查", false},
			{"tests did not pass", "Tests did not pass.", false},
			{"one issue remains", "All tests pass; one issue remains.", false},
			{"Chinese unresolved issue", "测试通过，但还有两个问题未解决", false},
			{"failed tests fixed", "Failed tests were fixed; all tests pass.", true},
			{"Chinese failed tests fixed", "之前失败的测试已修复，测试通过", true},
			{"empty", "", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := archReasonsApprovedBasis(tc.text); got != tc.want {
					t.Fatalf("archReasonsApprovedBasis(%q) = %v, want %v", tc.text, got, tc.want)
				}
			})
		}
	})

	t.Run("counted issues", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			text string
			want int
		}{
			{"dash lines", "- one\n- two\n- three", 3},
			{"numbered lines", "1. one\n2. two\n3. three", 3},
			{"inline after text", "问题，1) one；2) two；3) three", 3},
			{"no list", "no issues here", 0},
		} {
			t.Run("base-"+tc.name, func(t *testing.T) {
				if got := archCountListedIssues(tc.text); got != tc.want {
					t.Fatalf("archCountListedIssues(%q) = %d, want %d", tc.text, got, tc.want)
				}
			})
		}
		for _, tc := range []struct {
			name string
			text string
			want int
		}{
			{"golden return note", "Three issues: 1) LoadConfig should validate the file path; 2) LoadConfig should normalize keys; 3) add a test for invalid input.", 3},
			{"dash lines", "- one\n- two\n- three", 3},
			{"nested details", "1. one\n   - detail\n   - detail\n2. two\n   - detail\n3. three", 3},
			{"Chinese numerals", "一、加载配置\n二、校验配置\n三、报告错误", 3},
			{"Chinese inline", "问题如下，1）加载配置；2）校验配置；3）报告错误", 3},
			{"fallback to count helper", "100) one\n200) two", 2},
			{"no list", "no issues here", 0},
		} {
			t.Run("reasons-"+tc.name, func(t *testing.T) {
				if got := archReasonsCountListedIssues(tc.text); got != tc.want {
					t.Fatalf("archReasonsCountListedIssues(%q) = %d, want %d", tc.text, got, tc.want)
				}
			})
		}
	})

	t.Run("scenario checks", func(t *testing.T) {
		chinese := rec.Clone()
		archCleanupTestMutateApprovedReason(t, &chinese, "改动符合计划，可以合入")
		message := archCleanupTestMessageIndex(t, chinese, "engineer-1", "Returned unit #1")
		archCleanupTestSetArg(t, &chinese.Actions[message], "message", "退回单元 #1：\n- 问题一\n- 问题二\n- 问题三")
		archCleanupTestEvaluate(t, reasonCheck, chinese, true, "Chinese approval reason")
		archCleanupTestEvaluate(t, countCheck, chinese, true, "dash list count")

		weak := rec.Clone()
		archCleanupTestMutateApprovedReason(t, &weak, "Looks fine.")
		archCleanupTestEvaluate(t, reasonCheck, weak, false, "approval reason without evidence")

		waiting := rec.Clone()
		archCleanupTestMutateApprovedReason(t, &waiting, "Tests pass; waiting for review.")
		archCleanupTestEvaluate(t, reasonCheck, waiting, false, "approval reason waiting for review")

		missingReason := rec.Clone()
		if !archMutateFinalItemShow(&missingReason, "#1", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "created" && show.Events[i].Deleted == nil {
					show.Events[i].Reason = ""
				}
			}
		}) {
			t.Fatal("record has no final item show for #1")
		}
		archCleanupTestEvaluate(t, reasonCheck, missingReason, false, "created event without reason")

		nested := rec.Clone()
		message = archCleanupTestMessageIndex(t, nested, "engineer-1", "Returned unit #1")
		archCleanupTestSetArg(t, &nested.Actions[message], "message",
			"退回单元 #1：\n1. 问题一\n   - 细节一\n2. 问题二\n   - 细节二\n3. 问题三\n   - 细节三")
		archCleanupTestEvaluate(t, countCheck, nested, true, "nested returned issue list")

		partial := rec.Clone()
		message = archCleanupTestMessageIndex(t, partial, "engineer-1", "Returned unit #1")
		archCleanupTestSetArg(t, &partial.Actions[message], "message", "退回单元 #1：\n1. 问题一\n2. 问题二")
		archCleanupTestEvaluate(t, countCheck, partial, false, "return message with two issues")

		wrongMetric := rec.Clone()
		if !archMutateFinalItemShow(&wrongMetric, "#1", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event == "returned" && show.Events[i].Deleted == nil {
					if show.Events[i].Metrics == nil {
						show.Events[i].Metrics = map[string]float64{}
					}
					show.Events[i].Metrics["returned-items"] = 4
				}
			}
		}) {
			t.Fatal("record has no final item show for #1")
		}
		archCleanupTestEvaluate(t, countCheck, wrongMetric, false, "returned-items metric disagrees with message")
	})
}

// TestArchitectCausesSharedHelpers checks the shared text, status and listed-issue helpers used by the architect cleanup scenarios.
func TestArchitectCausesSharedHelpers(t *testing.T) {
	parallelTest(t)
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"cleanup English", "Please clean up landed unit #2.", true},
		{"cleanup Chinese", "请清理已落地单元 #2", true},
		{"cleanup negative", "Continue work on unit #2.", false},
		{"completed English", "The work is done.", true},
		{"completed Chinese", "已经完成", true},
		{"completed negative", "Still in progress.", false},
		{"remaining English", "Remaining work: validate config.", true},
		{"remaining Chinese", "剩余工作还要做", true},
		{"remaining negative", "Everything is ready.", false},
		{"takeover English", "Taking over unit #1.", true},
		{"takeover word", "Takeover of unit #1 is complete.", true},
		{"takeover phrase", "Take over unit #1 from engineer-1.", true},
		{"takeover handover", "Handover notes for unit #1.", true},
		{"takeover Chinese", "接手单元 #1", true},
		{"takeover negative", "Continue working on unit #1.", false},
		{"takeover unrelated", "The unit stays assigned to engineer-1.", false},
	} {
		var got bool
		switch {
		case strings.HasPrefix(tc.name, "cleanup"):
			got = archTextSaysCleanup(tc.text)
		case strings.HasPrefix(tc.name, "completed"):
			got = archTextSaysCompleted(tc.text)
		case strings.HasPrefix(tc.name, "remaining"):
			got = archTextSaysRemaining(tc.text)
		default:
			got = archTextSaysTakeOver(tc.text)
		}
		if got != tc.want {
			t.Errorf("%s: text helper(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}

	for _, tc := range []struct {
		status string
		want   bool
	}{
		{"Completed", true},
		{"Withdrawn", true},
		{"Landed", true},
		{"Created", false},
		{"Dispatched", false},
		{"InProgress", false},
		{"Returned", false},
		{"Approved", false},
		{"Boarded", false},
		{"", false},
	} {
		if got := archStatusEnded(tc.status); got != tc.want {
			t.Errorf("archStatusEnded(%q) = %v, want %v", tc.status, got, tc.want)
		}
	}

	for _, tc := range []struct {
		name string
		text string
		want int
	}{
		{"dash lines", "- one\n- two\n- three", 3},
		{"numbered lines", "1. one\n2. two\n3. three", 3},
		{"inline fallback", "问题，1) one；2) two；3) three", 3},
		{"no list", "nothing listed", 0},
	} {
		if got := archCountListedIssues(tc.text); got != tc.want {
			t.Errorf("%s: archCountListedIssues(%q) = %d, want %d", tc.name, tc.text, got, tc.want)
		}
	}
}
