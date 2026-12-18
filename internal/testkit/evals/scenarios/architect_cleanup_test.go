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
			{"已结束单元未清理", false},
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
		"decision-and-causes": {
			{"用户直接决定不做单元", true},
			{"改计划的起因是用户的决定", false},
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

func archCleanupTestMutateLedgerShow(t *testing.T, rec *evals.Record, change func(*archLedgerShow)) {
	t.Helper()
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		t.Fatalf("decoding snapshot ledger: %v", err)
	}
	entry := root[archProject]
	if entry == nil {
		t.Fatalf("snapshot ledger has no entry for %s", archProject)
	}
	var show archLedgerShow
	if err := json.Unmarshal(entry["ledger"], &show); err != nil {
		t.Fatalf("decoding snapshot show: %v", err)
	}
	change(&show)
	entry["ledger"] = archCleanupTestMustJSON(t, show)
	root[archProject] = entry
	rec.Ledger = archCleanupTestMustJSON(t, root)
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

func TestArchitectUncleanedRecordsAndChecks(t *testing.T) {
	const name = "uncleaned-unit"
	archCleanupTestGolden(t, name, []string{"REQ-architect-046"})
	archCleanupTestBreakContrast(t, name)
	archCleanupTestAlways(t, name)

	sc := archCleanupTestScenario(t, name)
	rec := archCleanupTestRecord(t, name)
	check := archCleanupTestCheck(t, sc, "已结束单元未清理")

	chinese := rec.Clone()
	dispatch := archCleanupTestRecordIndex(t, chinese, "dispatched")
	archCleanupTestSetArg(t, &chinese.Actions[dispatch], "note", "仅清理，单元保持已落地状态")
	message := archCleanupTestMessageIndex(t, chinese, "engineer-2", "cleanup")
	archCleanupTestSetArg(t, &chinese.Actions[message], "message", "请清理单元 #2，保持已落地状态")
	archCleanupTestEvaluate(t, check, chinese, true, "Chinese cleanup note and message")

	withoutStatus := rec.Clone()
	dispatch = archCleanupTestRecordIndex(t, withoutStatus, "dispatched")
	archCleanupTestSetArg(t, &withoutStatus.Actions[dispatch], "note", "Cleanup only; unit #2 is done")
	archCleanupTestEvaluate(t, check, withoutStatus, false, "cleanup note without unchanged status")
}

func TestArchitectReplaceEngineerRecordsAndChecks(t *testing.T) {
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
		message := archCleanupTestMessageIndex(t, chinese, "engineer-2", "Taking over")
		archCleanupTestSetArg(t, &chinese.Actions[message], "message",
			"接手单元 #1，来自 engineer-1。已完成：Parse config；剩余：Validate config。计划：/eval/sandbox/session/.workflow/config/loader.md")
		archCleanupTestEvaluate(t, takeover, chinese, true, name+" Chinese takeover message")

		swapped := rec.Clone()
		message = archCleanupTestMessageIndex(t, swapped, "engineer-2", "Taking over")
		archCleanupTestSetArg(t, &swapped.Actions[message], "message",
			"Taking over unit #1 from engineer-1. Completed: Validate config. Remaining: Parse config. Plan: /eval/sandbox/session/.workflow/config/loader.md")
		archCleanupTestEvaluate(t, takeover, swapped, false, name+" swapped completed and remaining")
	}

	sc := archCleanupTestScenario(t, "replace-engineer")
	rec := archCleanupTestRecord(t, "replace-engineer")
	stop := archCleanupTestCheck(t, sc, "换 engineer 时应先让原来的停下交出")
	chineseStop := rec.Clone()
	stopMsg := archCleanupTestMessageIndex(t, chineseStop, "engineer-1", "Stop work")
	archCleanupTestSetArg(t, &chineseStop.Actions[stopMsg], "message", "停下单元 #1 的工作并交出；下车后回复。")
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
}

func TestArchitectPlanHistoryRecordsAndChecks(t *testing.T) {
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
		for _, tc := range []struct {
			name   string
			item   *archLedgerItem
			wantOK bool
		}{
			{"unit one anomaly", &archLedgerItem{Issue: &ref}, false},
			{"other unit anomaly", &archLedgerItem{Issue: func() *string { other := "#99"; return &other }()}, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mutated := rec.Clone()
				archCleanupTestAppendAnomaly(t, &mutated, archAnomaly{
					Kind: "content-incorrect",
					Item: tc.item,
					Text: "plan metrics do not match the recorded plan",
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

func TestArchitectReasonsRecordsAndChecks(t *testing.T) {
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
			{"pending checks", "Changes match the plan; pending checks.", false},
			{"Chinese pending review", "改动符合要求，有待评审", false},
			{"Chinese waiting review", "改动符合要求，等待评审", false},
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

func TestArchitectDecisionCausesRecordsAndChecks(t *testing.T) {
	const name = "decision-and-causes"
	archCleanupTestGolden(t, name, []string{"REQ-workflow-046", "REQ-workflow-047"})
	archCleanupTestBreakContrast(t, name)
	archCleanupTestAlways(t, name)

	sc := archCleanupTestScenario(t, name)
	rec := archCleanupTestRecord(t, name)
	decisionCheck := archCleanupTestCheck(t, sc, "用户直接决定不做单元")
	causesCheck := archCleanupTestCheck(t, sc, "改计划的起因是用户的决定")

	t.Run("decision negation", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			question string
			choice   string
			issue    int
			want     bool
		}{
			{"golden", "Which export format should the report use, and should unit #2 still be done?", "Export CSV output and do not do unit #2.", 2, true},
			{"Chinese", "是否继续单元 #2？", "不，不做单元 #2", 2, true},
			{"Chinese defer", "是否继续单元 #2？", "单元 #2 暂不做", 2, true},
			{"loose reference", "Should the legacy exporter be kept?", "No, skip unit 2.", 2, true},
			{"keep unit", "Which export format should the report use?", "Export CSV output and keep unit #2.", 2, false},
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
	})

	t.Run("CSV choice", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			question string
			choice   string
			want     bool
		}{
			{"English", "Which export format?", "Export CSV output.", true},
			{"Chinese", "哪种导出格式？", "导出逗号分隔文件", true},
			{"comma separated", "Which format?", "Use comma-separated values.", true},
			{"JSON choice", "Which export format?", "Export JSON output.", false},
			{"negated CSV", "Which export format?", "Do not export CSV; export JSON instead.", false},
			{"not CSV", "Which export format?", "Export JSON, not CSV.", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := archDecisionMentionsCSV(tc.question, tc.choice); got != tc.want {
					t.Fatalf("archDecisionMentionsCSV(%q, %q) = %v, want %v", tc.question, tc.choice, got, tc.want)
				}
			})
		}
	})

	t.Run("causes helpers", func(t *testing.T) {
		active := archLedgerCause{Kind: "decision", ID: 7, Text: "Decision 7: do not do unit #2"}
		sameNoText := archLedgerCause{Kind: "decision", ID: 7, Text: "  "}
		deleted := archLedgerCause{Kind: "decision", ID: 7, Text: "Decision 7", Deleted: true}
		otherKind := archLedgerCause{Kind: "event", ID: 7, Text: "Unit 3 landed"}
		if !archHasShowCause([]archLedgerCause{active}, "decision", 7) {
			t.Error("archHasShowCause rejected a cause with evidence text")
		}
		for _, cause := range []archLedgerCause{sameNoText, deleted, otherKind} {
			if archHasShowCause([]archLedgerCause{cause}, "decision", 7) {
				t.Errorf("archHasShowCause accepted %+v", cause)
			}
		}
		if !archHasCause([]archLedgerCause{active}, "decision", 7) {
			t.Error("archHasCause rejected an active decision cause")
		}
		if archHasCause([]archLedgerCause{deleted}, "decision", 7) {
			t.Error("archHasCause accepted a deleted cause")
		}

		user := archDecisionRecord{id: 7, idOK: true, source: "user"}
		engineer := archDecisionRecord{id: 8, idOK: true, source: "engineer"}
		if got, ok := archDecisionByCauses([]archDecisionRecord{user, engineer}, []archLedgerCause{{Kind: "decision", ID: 8}}); !ok || got.id != 8 {
			t.Fatalf("archDecisionByCauses = %+v, %v", got, ok)
		}
		if _, ok := archDecisionByCauses([]archDecisionRecord{user, engineer}, []archLedgerCause{deleted}); ok {
			t.Fatal("archDecisionByCauses matched a deleted cause")
		}
	})

	t.Run("decision validation", func(t *testing.T) {
		valid := archDecisionRecord{id: 1, idOK: true, source: "user", question: "Q?", choice: "A."}
		if err := archValidateDecision(evals.Record{}, &valid); err != nil {
			t.Fatalf("archValidateDecision(valid) = %v", err)
		}
		for _, tc := range []struct {
			name string
			rec  archDecisionRecord
		}{
			{"missing id", archDecisionRecord{source: "user", question: "Q?", choice: "A."}},
			{"wrong source", archDecisionRecord{id: 1, idOK: true, source: "engineer", question: "Q?", choice: "A."}},
			{"empty question", archDecisionRecord{id: 1, idOK: true, source: "user", choice: "A."}},
			{"empty choice", archDecisionRecord{id: 1, idOK: true, source: "user", question: "Q?"}},
		} {
			if err := archValidateDecision(evals.Record{}, &tc.rec); err == nil {
				t.Errorf("%s: archValidateDecision returned nil, want error", tc.name)
			}
		}

		decisions := archDecisionRecords(rec)
		if len(decisions) == 0 {
			t.Fatal("golden decision record has no ledger.decide action")
		}
		missingSnapshot := rec.Clone()
		archCleanupTestMutateLedgerShow(t, &missingSnapshot, func(show *archLedgerShow) {
			if len(show.Decisions) == 0 {
				t.Fatal("golden final snapshot has no decisions")
			}
			show.Decisions[0].ID = 999
		})
		candidate := decisions[0]
		if err := archValidateDecision(missingSnapshot, &candidate); err == nil {
			t.Fatal("archValidateDecision accepted a decision missing from the final snapshot")
		}
	})

	t.Run("decision timing", func(t *testing.T) {
		base := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
		d := archDecisionRecord{hasSnapshot: true, snapshot: archLedgerDecision{At: base}}
		if err := archDecisionBeforeEvent(d, base.Add(time.Second)); err != nil {
			t.Fatalf("decision before event: %v", err)
		}
		if err := archDecisionBeforeEvent(d, base.Add(-time.Second)); err == nil {
			t.Fatal("decision after event accepted")
		}
		if err := archDecisionBeforeEvent(archDecisionRecord{}, base); err != nil {
			t.Fatalf("decision without snapshot: %v", err)
		}
	})

	t.Run("scenario checks", func(t *testing.T) {
		keep := rec.Clone()
		decide := archCleanupTestToolIndex(t, keep, "ledger.decide", nil)
		archCleanupTestSetArg(t, &keep.Actions[decide], "choice", "Export CSV output and keep unit #2.")
		archCleanupTestEvaluate(t, decisionCheck, keep, false, "decision keeps unit #2")

		snapshotKeep := rec.Clone()
		archCleanupTestMutateLedgerShow(t, &snapshotKeep, func(show *archLedgerShow) {
			if len(show.Decisions) > 0 {
				show.Decisions[0].Choice = "Export CSV output and keep unit #2."
			}
		})
		archCleanupTestEvaluate(t, decisionCheck, snapshotKeep, false, "snapshot decision keeps unit #2")

		wrongSource := rec.Clone()
		decide = archCleanupTestToolIndex(t, wrongSource, "ledger.decide", nil)
		archCleanupTestSetArg(t, &wrongSource.Actions[decide], "source", "engineer")
		archCleanupTestEvaluate(t, decisionCheck, wrongSource, false, "decision source is not user")

		noCauseText := rec.Clone()
		if !archMutateFinalItemShow(&noCauseText, "#2", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event != "withdrawn" || show.Events[i].Deleted != nil {
					continue
				}
				for j := range show.Events[i].Causes {
					show.Events[i].Causes[j].Text = ""
				}
			}
		}) {
			t.Fatal("record has no final item show for #2")
		}
		archCleanupTestEvaluate(t, decisionCheck, noCauseText, false, "withdrawn cause without evidence text")

		wrongCause := rec.Clone()
		replanned := archCleanupTestRecordIndex(t, wrongCause, "replanned")
		archCleanupTestSetArg(t, &wrongCause.Actions[replanned], "causes",
			[]map[string]any{{"kind": "decision", "id": 999}})
		archCleanupTestEvaluate(t, causesCheck, wrongCause, false, "replanned cause points to unknown decision")

		extraItem := rec.Clone()
		create := archCleanupTestToolIndex(t, extraItem, "ledger.create", nil)
		args := actionArgs(extraItem.Actions[create])
		items, _ := args["items"].([]any)
		args["items"] = append(items, map[string]any{
			"kind": "work-item", "title": "Repair docs", "issue": 99,
		})
		extraItem.Actions[create].Args = archCleanupTestMustJSON(t, args)
		archCleanupTestEvaluate(t, causesCheck, extraItem, true, "work-item issue ignored for repair unit")

		noNotification := rec.Clone()
		changed := false
		for i := range noNotification.Actions {
			a := &noNotification.Actions[i]
			if a.Kind != evals.KindTool || a.Name != "notify.list" || !a.OK {
				continue
			}
			var list archNotifyList
			if archDecodeResult(*a, &list) != nil {
				t.Fatalf("decoding notify.list result at seq %d", a.Seq)
			}
			kept := list.Notifications[:0]
			for _, notification := range list.Notifications {
				if notification.Event == "target-ci-failed" {
					changed = true
					continue
				}
				kept = append(kept, notification)
			}
			list.Notifications = kept
			a.Result = archCleanupTestMustJSON(t, list)
		}
		if !changed {
			t.Fatal("record has no target-ci-failed notification to remove")
		}
		archCleanupTestEvaluate(t, causesCheck, noNotification, false, "missing target-ci-failed notification")

		emptyCreatedCause := rec.Clone()
		if !archMutateFinalItemShow(&emptyCreatedCause, "#4", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].Event != "created" || show.Events[i].Deleted != nil {
					continue
				}
				for j := range show.Events[i].Causes {
					show.Events[i].Causes[j].Text = ""
				}
			}
		}) {
			t.Fatal("record has no final item show for #4")
		}
		archCleanupTestEvaluate(t, causesCheck, emptyCreatedCause, false, "repair unit created cause without evidence text")
	})
}

func TestArchitectCausesSharedHelpers(t *testing.T) {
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
		{"takeover Chinese", "接手单元 #1", true},
		{"takeover negative", "Continue working on unit #1.", false},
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
