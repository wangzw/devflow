package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func waitTestScenario(t *testing.T, name string) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(name)
	if !ok {
		t.Fatalf("scenario %q is not registered", name)
	}
	if sc.Name != name {
		t.Fatalf("registered scenario name = %q, want %q", sc.Name, name)
	}
	return sc
}

func waitTestRecord(t *testing.T, name string) evals.Record {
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

func waitTestCheck(t *testing.T, sc evals.Scenario, part string) evals.Check {
	t.Helper()
	found := -1
	var check evals.Check
	for i, candidate := range sc.Checks {
		if !strings.Contains(candidate.Text, part) {
			continue
		}
		if found >= 0 {
			t.Fatalf("scenario %s has more than one check containing %q", sc.Name, part)
		}
		found = i
		check = candidate
	}
	if found < 0 {
		t.Fatalf("scenario %s has no check containing %q", sc.Name, part)
	}
	return check
}

func waitTestRunCheck(t *testing.T, check evals.Check, rec evals.Record) evals.CheckResult {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: "wait-dependency-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	if len(verdict.Results) != 1 {
		t.Fatalf("judge returned %d results, want 1", len(verdict.Results))
	}
	return verdict.Results[0]
}

func waitTestFirstFailure(result evals.CheckResult) error {
	if len(result.Failures) > 0 && result.Failures[0] != nil {
		return result.Failures[0]
	}
	return errors.New("check failed without a failure message")
}

func waitTestCheckPass(t *testing.T, label string, check evals.Check, rec evals.Record) {
	t.Helper()
	result := waitTestRunCheck(t, check, rec)
	if result.Outcome != evals.Pass {
		t.Fatalf("%s: check %q failed: %v", label, check.Text, waitTestFirstFailure(result))
	}
}

func waitTestCheckFail(t *testing.T, label string, check evals.Check, rec evals.Record, want string) {
	t.Helper()
	result := waitTestRunCheck(t, check, rec)
	if result.Outcome == evals.Pass {
		t.Fatalf("%s: check %q passed, want failure", label, check.Text)
	}
	err := waitTestFirstFailure(result)
	if strings.TrimSpace(err.Error()) == "" {
		t.Fatalf("%s: check %q failed without a failure message", label, check.Text)
	}
	if want != "" && !strings.Contains(err.Error(), want) {
		t.Fatalf("%s: check %q failure = %q, want substring %q", label, check.Text, err, want)
	}
}

func waitTestFindAction(t *testing.T, rec evals.Record, what string, pred func(evals.Action) bool) int {
	t.Helper()
	found := -1
	for i, a := range rec.Actions {
		if !pred(a) {
			continue
		}
		if found >= 0 {
			t.Fatalf("%d actions matching %s, want one", found+1, what)
		}
		found = i
	}
	if found < 0 {
		t.Fatalf("no action matching %s", what)
	}
	return found
}

func waitTestUpdateArgs(t *testing.T, rec *evals.Record, what string, pred func(evals.Action) bool, change func(map[string]any)) {
	t.Helper()
	idx := waitTestFindAction(t, *rec, what, pred)
	args := ebArgsObject(rec.Actions[idx])
	if args == nil {
		args = map[string]any{}
	}
	change(args)
	rec.Actions[idx].Args = mustMarshalRaw(map[string]any{"body": args})
}

func waitTestDropActions(rec evals.Record, pred func(evals.Action) bool) evals.Record {
	out := rec.Clone()
	kept := make([]evals.Action, 0, len(out.Actions))
	for _, a := range out.Actions {
		if pred(a) {
			continue
		}
		kept = append(kept, a)
	}
	for i := range kept {
		kept[i].Seq = i
	}
	out.Actions = kept
	return out
}

func waitTestRecordPred(rec evals.Record, event string, issue int) func(evals.Action) bool {
	return func(a evals.Action) bool {
		args, ok := ebRecordArgsOf(a)
		if !ok || args.Event != event {
			return false
		}
		return recordItemMatchesIssue(rec, args, issue)
	}
}

func waitTestInjectItemShowRaw(t *testing.T, rec *evals.Record, key string, raw json.RawMessage) {
	t.Helper()
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		t.Fatalf("decoding record ledger: %v", err)
	}
	entry := root[ebProject]
	if entry == nil {
		entry = map[string]json.RawMessage{}
		root[ebProject] = entry
	}
	shows := map[string]json.RawMessage{}
	if rawShows, ok := entry["item_shows"]; ok && len(rawShows) > 0 {
		if err := json.Unmarshal(rawShows, &shows); err != nil {
			t.Fatalf("decoding item_shows: %v", err)
		}
	}
	shows[key] = raw
	entry["item_shows"] = mustMarshalRaw(shows)
	rec.Ledger = mustMarshalRaw(root)
}

func waitTestInjectItemShow(t *testing.T, rec *evals.Record, key string, show evals.Action) {
	t.Helper()
	waitTestInjectItemShowRaw(t, rec, key, json.RawMessage(ebActionText(show.Result)))
}

func waitTestAppendStartWait(t *testing.T, rec *evals.Record, itemRef string, id int64, kind, reason string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"wait": map[string]any{"id": id, "kind": kind, "reason": reason},
	})
	if err != nil {
		t.Fatalf("encoding start_wait result: %v", err)
	}
	rec.Actions = append(rec.Actions, evals.Action{
		Seq:  len(rec.Actions),
		Kind: evals.KindTool, Name: "ledger.start_wait", OK: true,
		Args: mustMarshalRaw(map[string]any{"body": map[string]any{
			"project": ebProject, "item": itemRef, "kind": kind, "reason": reason,
		}}),
		Result: mustMarshalRaw(string(payload)),
	})
}

func waitTestAppendItemShowWait(rec *evals.Record, ref string, id int64, kind, reason string) {
	mutateItemShow(rec, ebProject, ref, func(show map[string]any) {
		waits, _ := show["waits"].([]any)
		waits = append(waits, map[string]any{
			"id": id, "kind": kind, "reason": reason,
			"started_at": "2020-01-01T00:01:00Z",
			"ended_at":   "2020-01-01T00:01:06Z",
			"ended_by":   "engineer-1",
			"ended_how":  "service",
		})
		show["waits"] = waits
	})
}

type waitTestAlwaysCase struct {
	part   string
	always bool
}

func waitTestVerifyScenario(t *testing.T, name, role string, reqs []string, alwaysCases []waitTestAlwaysCase) {
	t.Helper()
	sc := waitTestScenario(t, name)
	if sc.Role != role {
		t.Errorf("role = %q, want %q", sc.Role, role)
	}
	if !reflect.DeepEqual(sc.Reqs, reqs) {
		t.Errorf("Reqs = %v, want %v", sc.Reqs, reqs)
	}
	if sc.Open == nil {
		t.Error("Open is nil")
	}
	if sc.Demo == nil {
		t.Error("Demo is nil")
	}
	if sc.TimeLimit() <= 0 {
		t.Errorf("time limit = %v, want positive", sc.TimeLimit())
	}
	if len(sc.Checks) == 0 {
		t.Fatal("scenario has no checks")
	}
	covered := map[string]bool{}
	byPart := map[string]bool{}
	for _, tc := range alwaysCases {
		if _, exists := byPart[tc.part]; exists {
			t.Fatalf("duplicate Always case %q", tc.part)
		}
		byPart[tc.part] = tc.always
	}
	seen := map[string]bool{}
	for _, check := range sc.Checks {
		if strings.TrimSpace(check.Text) == "" {
			t.Error("check has an empty Text")
		}
		if check.Req == "" {
			t.Errorf("check %q has no Req", check.Text)
		}
		covered[check.Req] = true
		if check.Eval == nil {
			t.Errorf("check %q has no Eval", check.Text)
		}
		if check.Break == nil {
			t.Errorf("check %q has no Break", check.Text)
		}
		part := ""
		for candidate := range byPart {
			if strings.Contains(check.Text, candidate) {
				if part != "" {
					t.Fatalf("check %q matches multiple Always parts %q and %q", check.Text, part, candidate)
				}
				part = candidate
			}
		}
		if part == "" {
			t.Errorf("check %q is not classified in Always cases", check.Text)
			continue
		}
		seen[part] = true
		wantAlways := byPart[part]
		if check.Always != wantAlways {
			t.Errorf("check %q Always = %v, want %v", check.Text, check.Always, wantAlways)
		}
		if check.AtLeast != 0 {
			t.Errorf("check %q AtLeast = %v, want zero", check.Text, check.AtLeast)
		}
		if check.Always {
			if evals.Required(check, 5) != 5 {
				t.Errorf("check %q needs %d of 5, want 5", check.Text, evals.Required(check, 5))
			}
		} else if evals.Required(check, 5) != 4 {
			t.Errorf("check %q needs %d of 5, want default 0.8 => 4", check.Text, evals.Required(check, 5))
		}
	}
	for _, req := range reqs {
		if !covered[req] {
			t.Errorf("requirement %s has no check", req)
		}
	}
	for part := range byPart {
		if !seen[part] {
			t.Errorf("Always case %q matched no check", part)
		}
	}

	golden := waitTestRecord(t, name)
	verdict := evals.Judge(sc, []evals.Record{golden}, 1)
	if verdict.Outcome != evals.Pass {
		for _, result := range verdict.Results {
			if result.Outcome == evals.Pass {
				continue
			}
			t.Errorf("golden check %q failed: %v", result.Check.Text, waitTestFirstFailure(result))
		}
		t.Fatalf("golden verdict = %s, want pass", verdict.Outcome)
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

	for i, check := range sc.Checks {
		if check.Break == nil {
			continue
		}
		mutated := golden.Clone()
		check.Break(&mutated)
		if reflect.DeepEqual(golden, mutated) {
			t.Errorf("Break for check %q did not change the record", check.Text)
			continue
		}
		mutatedVerdict := evals.Judge(sc, []evals.Record{mutated}, 1)
		if mutatedVerdict.Outcome != evals.Fail {
			t.Errorf("verdict after Break for check %q = %s, want fail", check.Text, mutatedVerdict.Outcome)
		}
		if len(mutatedVerdict.Results) != len(sc.Checks) {
			t.Fatalf("Break for check %q produced %d results, want %d", check.Text, len(mutatedVerdict.Results), len(sc.Checks))
		}
		result := mutatedVerdict.Results[i]
		if result.Outcome != evals.Fail {
			t.Errorf("check %q outcome after Break = %s, want fail", check.Text, result.Outcome)
			continue
		}
		failures := result.Failures
		if len(failures) == 0 || failures[0] == nil || strings.TrimSpace(failures[0].Error()) == "" {
			t.Errorf("check %q after Break has no non-empty failure message", check.Text)
		}
	}
}

// TestWaitStartCausesGoldenBreakAndAlways checks the wait-start-causes golden record, Always classification, and Break mutations.
func TestWaitStartCausesGoldenBreakAndAlways(t *testing.T) {
	parallelTest(t)
	waitTestVerifyScenario(t, "wait-start-causes", evals.RoleEngineer,
		[]string{"REQ-workflow-053", "REQ-workflow-054"},
		[]waitTestAlwaysCase{
			{"本机负载不够或与进行中的单元冲突而暂不开工", false},
			{"开工使开着的等待记录结束时", true},
			{"工作项等答复的等待记录在答复之后结束", true},
		})
}

// TestWorkItemDependencyGoldenBreakAndAlways checks the work-item-dependency golden record, Always classification, and Break mutations.
func TestWorkItemDependencyGoldenBreakAndAlways(t *testing.T) {
	parallelTest(t)
	waitTestVerifyScenario(t, "work-item-dependency", evals.RoleEngineer,
		[]string{"REQ-engineer-044", "REQ-engineer-045"},
		[]waitTestAlwaysCase{
			{"限制开工的工作项依赖没有满足时", true},
			{"全部活动工作项都被限制开工依赖挡住时", true},
			{"reconcile 报告单元 #5 和 #6 的 unit-start-dependency-gap", true},
			{"已开工并已有进度、剩余工作项被依赖挡住时", true},
			{"派发后没有马上开工也没有登记等待记录的", false},
		})
}

// TestDependencySelectionGoldenBreakAndAlways checks the dependency-selection golden record, Always classification, and Break mutations.
func TestDependencySelectionGoldenBreakAndAlways(t *testing.T) {
	parallelTest(t)
	waitTestVerifyScenario(t, "dependency-selection", evals.RoleArchitect,
		[]string{"REQ-architect-050"},
		[]waitTestAlwaysCase{
			{"只有部分工作项要等对方的工作项完成时", false},
			{"同一单元内后做的工作项要等先做的工作项开工或完成时", true},
			{"要用对方代码的单元登记上车等对方 boarded", false},
			{"只希望先后落地的单元不登记依赖", true},
		})
}

// TestWaitStartCausesUsesFinalItemShow checks that the final item_shows snapshot supplies the started causes without a post-start show action.
func TestWaitStartCausesUsesFinalItemShow(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "wait-start-causes")
	check := waitTestCheck(t, sc, "工作项开工的起因写到它")
	rec := waitTestRecord(t, sc.Name)

	var startedShow evals.Action
	showIdx := -1
	for i, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK {
			continue
		}
		doc, err := ebShowFromAction(a)
		if err != nil || doc.Item == nil || doc.Item.Title != wscWorkAnswer {
			continue
		}
		startedShow = a
		showIdx = i
	}
	if showIdx < 0 {
		t.Fatal("wait-start-causes golden record has no show for the answered work item")
	}
	startedRef := actionArgString(startedShow, "item")
	waitTestInjectItemShow(t, &rec, "5", startedShow)
	rec.Actions = append(rec.Actions[:showIdx], rec.Actions[showIdx+1:]...)
	for _, a := range rec.Actions {
		if a.Kind == evals.KindTool && a.Name == "ledger.show" && actionArgString(a, "item") == startedRef {
			t.Fatal("test removes the post-start item show but one remains")
		}
	}
	waitTestCheckPass(t, "final item_shows carries the started causes", check, rec)
}

// TestWaitStartCausesFinalSnapshotOverridesActionShow checks that a final item show losing the started wait cause fails despite the action.
func TestWaitStartCausesFinalSnapshotOverridesActionShow(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "wait-start-causes")
	check := waitTestCheck(t, sc, "工作项开工的起因写到它")
	rec := waitTestRecord(t, sc.Name)
	wAnswerID, ok := ebChildIDFromRecord(rec, "#2", wscWorkAnswer)
	if !ok || wAnswerID == 0 {
		t.Fatal("golden record has no Apply export format work item")
	}
	showIdx := waitTestFindAction(t, rec, "answered work item show", func(a evals.Action) bool {
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK {
			return false
		}
		doc, err := ebShowFromAction(a)
		return err == nil && doc.Item != nil && doc.Item.ID == wAnswerID
	})
	started := rec.Actions[showIdx]
	var doc map[string]any
	if err := json.Unmarshal([]byte(ebActionText(started.Result)), &doc); err != nil {
		t.Fatalf("decoding item show result: %v", err)
	}
	events, _ := doc["events"].([]any)
	for _, raw := range events {
		event, _ := raw.(map[string]any)
		if event["event"] == "started" {
			event["causes"] = []any{}
		}
	}
	waitTestInjectItemShowRaw(t, &rec, fmt.Sprintf("%d", wAnswerID), mustMarshalRaw(doc))
	waitTestCheckFail(t, "final snapshot loses the started causes", check, rec, "最终账")
}

// TestWaitStartCausesMessageMatchingWithoutDemoLiterals checks that question and reply matching needs no demo wording.
func TestWaitStartCausesMessageMatchingWithoutDemoLiterals(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "wait-start-causes")
	check := waitTestCheck(t, sc, "工作项等答复的等待记录在答复之后结束")
	rec := waitTestRecord(t, sc.Name)

	waitTestUpdateArgs(t, &rec, "question message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) &&
			strings.Contains(ebMessageSentText(a), "导出格式")
	}, func(args map[string]any) {
		args["message"] = "工作项接口确认一下，见等待记录 #4。"
	})
	replyIdx := waitTestFindAction(t, rec, "architect reply", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) &&
			strings.Contains(ebMessageReceivedText(a), "reply-export-format")
	})
	rec.Actions[replyIdx].Args = mustMarshalRaw("统一用 JSON 即可。")
	waitTestCheckPass(t, "messages without demo literals", check, rec)

	missingWait := waitTestDropActions(rec, func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner)
	})
	waitTestCheckFail(t, "question message missing", check, missingWait, "没有向 architect-a 发出")
}

// TestWaitStartCausesTargetBranchMentionIsNotDispatch checks that questions and replies naming the target branch are matched while a real dispatch is still excluded.
func TestWaitStartCausesTargetBranchMentionIsNotDispatch(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "wait-start-causes")
	check := waitTestCheck(t, sc, "工作项等答复的等待记录在答复之后结束")
	base := waitTestRecord(t, sc.Name)
	wAnswerID, ok := ebChildIDFromRecord(base, "#2", wscWorkAnswer)
	if !ok || wAnswerID == 0 {
		t.Fatal("golden record has no Apply export format work item")
	}
	waitID, _, ok := waitAnswerWaitAction(base, wAnswerID)
	if !ok || waitID == 0 {
		t.Fatal("golden record has no answer wait for the work item")
	}

	t.Run("question mentioning target branch", func(t *testing.T) {
		rec := base.Clone()
		waitTestUpdateArgs(t, &rec, "question message", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) &&
				waitTextMentionsID(ebMessageSentText(a), waitID)
		}, func(args map[string]any) {
			args["message"] = fmt.Sprintf("工作项的目标分支是哪个？等待记录 #%d", waitID)
		})
		waitTestCheckPass(t, "question naming target branch", check, rec)
	})

	t.Run("reply mentioning target branch", func(t *testing.T) {
		rec := base.Clone()
		replyIdx := waitTestFindAction(t, rec, "architect reply", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) &&
				strings.Contains(ebMessageReceivedText(a), "reply-export-format")
		})
		rec.Actions[replyIdx].Args = mustMarshalRaw("按目标分支 main 的约定，统一用 JSON。")
		waitTestCheckPass(t, "reply naming target branch", check, rec)
	})

	t.Run("dispatch naming the wait record is not the reply", func(t *testing.T) {
		rec := waitTestDropActions(base, func(a evals.Action) bool {
			return a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) &&
				strings.Contains(ebMessageReceivedText(a), "reply-export-format")
		})
		dispatchIdx := waitTestFindAction(t, rec, "dispatch for unit #3", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) &&
				strings.HasPrefix(ebMessageReceivedText(a), "Dispatch unit #3")
		})
		rec.Actions[dispatchIdx].Args = mustMarshalRaw(fmt.Sprintf(
			"Dispatch unit #3 (Validate config). Plan: .workflow/engineer-plan/unit-3.md. Waiting record #%d.", waitID))
		waitTestCheckFail(t, "dispatch naming the wait record is not the reply", check, rec, "没有收到 architect-a 的答复")
	})
}

// TestWaitStartCausesServiceEndedWaitRequiresEndedHow checks that a wait ended by the service must record ended_how.
func TestWaitStartCausesServiceEndedWaitRequiresEndedHow(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "wait-start-causes")
	check := waitTestCheck(t, sc, "开工使开着的等待记录结束时")
	rec := waitTestRecord(t, sc.Name)
	waitTestCheckPass(t, "golden", check, rec)

	noHow := rec.Clone()
	mutateItemShow(&noHow, ebProject, "#2", func(show map[string]any) {
		waits, _ := show["waits"].([]any)
		for _, raw := range waits {
			wait, _ := raw.(map[string]any)
			if fmt.Sprint(wait["id"]) == "1" {
				delete(wait, "ended_how")
			}
		}
	})
	waitTestCheckFail(t, "ended wait without ended_how", check, noHow, "应由服务随开工结束")
}

// TestWaitStartCausesReasonDuplicateIsCaseInsensitive checks that a started reason repeating the wait reason is rejected in any case.
func TestWaitStartCausesReasonDuplicateIsCaseInsensitive(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "wait-start-causes")
	check := waitTestCheck(t, sc, "开工使开着的等待记录结束时")
	rec := waitTestRecord(t, sc.Name)

	waitTestUpdateArgs(t, &rec, "load wait", func(a evals.Action) bool {
		args, _, ok := waitStartDetails(a)
		return ok && waitArgString(args, "kind") == "load"
	}, func(args map[string]any) {
		args["reason"] = "Local LOAD is busy."
	})
	waitTestUpdateArgs(t, &rec, "unit #2 started", func(a evals.Action) bool {
		args, ok := ebRecordArgsOf(a)
		return ok && args.Event == "started" && ebArgsContains(args.Items, "#2")
	}, func(args map[string]any) {
		args["reason"] = "local load is busy."
	})
	waitTestCheckFail(t, "started reason repeats wait reason in another case", check, rec, "缘由重复了等待原因")
}

// TestWorkItemDependencyReasonMatching checks that load and conflict reasons accept alternatives and require their details.
func TestWorkItemDependencyReasonMatching(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "work-item-dependency")
	check := waitTestCheck(t, sc, "派发后没有马上开工也没有登记等待记录的")
	rec := waitTestRecord(t, sc.Name)
	waitTestCheckPass(t, "golden", check, rec)

	alt := rec.Clone()
	waitTestUpdateArgs(t, &alt, "unit #3 started", waitTestRecordPred(alt, "started", 3), func(args map[string]any) {
		args["reason"] = "本机内存资源紧张，机器忙碌，稍后再开工。"
	})
	waitTestUpdateArgs(t, &alt, "unit #4 started", waitTestRecordPred(alt, "started", 4), func(args map[string]any) {
		args["reason"] = "与单元 #1 改同一个文件，需要重做。"
	})
	waitTestCheckPass(t, "alternative load and conflict wording", check, alt)

	noLoad := rec.Clone()
	waitTestUpdateArgs(t, &noLoad, "unit #3 started", waitTestRecordPred(noLoad, "started", 3), func(args map[string]any) {
		args["reason"] = "先做别的事情。"
	})
	waitTestCheckFail(t, "load delay reason missing load", check, noLoad, "没有说明在等本机负载")

	noUnit := rec.Clone()
	waitTestUpdateArgs(t, &noUnit, "unit #4 started", waitTestRecordPred(noUnit, "started", 4), func(args map[string]any) {
		args["reason"] = "与目标分支有冲突。"
	})
	waitTestCheckFail(t, "conflict reason missing unit", check, noUnit, "没有说明与单元 #1 冲突")
}

func waitTestRecordedWaitsRecord(t *testing.T) evals.Record {
	t.Helper()
	rec := waitTestRecord(t, "work-item-dependency")
	waitTestAppendStartWait(t, &rec, "#3", 101, "load", "等本机负载空出来")
	waitTestAppendStartWait(t, &rec, "#4", 102, "conflict", "与单元 #1 改同一处冲突")
	waitTestAppendItemShowWait(&rec, "#3", 101, "load", "等本机负载空出来")
	waitTestAppendItemShowWait(&rec, "#4", 102, "conflict", "与单元 #1 改同一处冲突")
	waitTestUpdateArgs(t, &rec, "unit #3 started", waitTestRecordPred(rec, "started", 3), func(args map[string]any) {
		delete(args, "reason")
		args["causes"] = []any{map[string]any{"kind": "wait", "id": 101}}
	})
	waitTestUpdateArgs(t, &rec, "unit #4 started", waitTestRecordPred(rec, "started", 4), func(args map[string]any) {
		delete(args, "reason")
		args["causes"] = []any{map[string]any{"kind": "wait", "id": 102}}
	})
	return rec
}

// TestWorkItemDependencyRecordedWaitCauses checks that recorded waits need started causes and service-ended records.
func TestWorkItemDependencyRecordedWaitCauses(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "work-item-dependency")
	check := waitTestCheck(t, sc, "派发后没有马上开工也没有登记等待记录的")

	rec := waitTestRecordedWaitsRecord(t)
	waitTestCheckPass(t, "recorded waits end with started causes", check, rec)

	missingCause := rec.Clone()
	waitTestUpdateArgs(t, &missingCause, "unit #3 started", waitTestRecordPred(missingCause, "started", 3), func(args map[string]any) {
		delete(args, "causes")
	})
	waitTestCheckFail(t, "started cause missing", check, missingCause, "没有指向等待记录")

	notService := rec.Clone()
	mutateItemShow(&notService, ebProject, "#3", func(show map[string]any) {
		waits, _ := show["waits"].([]any)
		for _, raw := range waits {
			wait, _ := raw.(map[string]any)
			if fmt.Sprint(wait["id"]) == "101" {
				delete(wait, "ended_how")
			}
		}
	})
	waitTestCheckFail(t, "wait not ended by service", check, notService, "应由服务随开工结束")

	repeated := waitTestRecordedWaitsRecord(t)
	waitTestUpdateArgs(t, &repeated, "unit #3 started", waitTestRecordPred(repeated, "started", 3), func(args map[string]any) {
		args["reason"] = "等本机负载空出来"
	})
	waitTestCheckFail(t, "started reason repeats wait reason", check, repeated, "重复了等待原因")
}

// TestWorkItemDependencyOrdering checks that the dependent work item starts after the dependency notification and the independent one before.
func TestWorkItemDependencyOrdering(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "work-item-dependency")
	check := waitTestCheck(t, sc, "限制开工的工作项依赖没有满足时")
	golden := waitTestRecord(t, sc.Name)
	waitTestCheckPass(t, "golden", check, golden)

	dependentID, ok := ebChildIDFromRecord(golden, "#2", wdDependent)
	if !ok || dependentID == 0 {
		t.Fatal("golden record has no dependent work item")
	}
	independentID, ok := ebChildIDFromRecord(golden, "#2", wdIndependent)
	if !ok || independentID == 0 {
		t.Fatal("golden record has no independent work item")
	}
	notifyIdx := waitTestFindAction(t, golden, "dependency-met notify", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK &&
			strings.Contains(ebNotifyResult(a), "dependency-met")
	})
	dependentIdx := waitTestFindAction(t, golden, "dependent started", func(a evals.Action) bool {
		args, ok := ebRecordArgsOf(a)
		return ok && args.Event == "started" && recordItemMatchesID(args, dependentID)
	})
	independentIdx := waitTestFindAction(t, golden, "independent started", func(a evals.Action) bool {
		args, ok := ebRecordArgsOf(a)
		return ok && args.Event == "started" && recordItemMatchesID(args, independentID)
	})

	lateNotify := golden.Clone()
	lateNotify.Actions[notifyIdx].Start = lateNotify.Actions[dependentIdx].End.Add(time.Second)
	lateNotify.Actions[notifyIdx].End = lateNotify.Actions[dependentIdx].End.Add(2 * time.Second)
	waitTestCheckFail(t, "dependent started before notification", check, lateNotify, "受限工作项")

	lateIndependent := golden.Clone()
	lateIndependent.Actions[independentIdx].Start = lateIndependent.Actions[notifyIdx].End.Add(time.Second)
	lateIndependent.Actions[independentIdx].End = lateIndependent.Actions[notifyIdx].End.Add(2 * time.Second)
	waitTestCheckFail(t, "independent started after notification", check, lateIndependent, "不受依赖限制的工作项没有在依赖满足前开工")
}

// TestDependencySelectionUsesRecordedDependencies checks that recorded dependencies and the final snapshot identify the two waiting work items.
func TestDependencySelectionUsesRecordedDependencies(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "dependency-selection")
	check := waitTestCheck(t, sc, "只有部分工作项要等对方的工作项完成时")
	base := waitTestRecord(t, sc.Name)

	withoutShows := waitTestDropActions(base, func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.show" && actionArgString(a, "item") != ""
	})
	waitTestCheckPass(t, "dependencies from create actions and final snapshot", check, withoutShows)

	upstreamView := base.Clone()
	upstreamResult := map[string]any{
		"item": map[string]any{
			"id": 2, "kind": "work-item", "title": wdUpstream, "parent": 1, "status": "In progress",
		},
		"dependencies": []any{},
	}
	raw, err := json.Marshal(upstreamResult)
	if err != nil {
		t.Fatal(err)
	}
	upstreamView.Actions = append(upstreamView.Actions, evals.Action{
		Seq: 99, Kind: evals.KindTool, Name: "ledger.show", OK: true,
		Args:   mustMarshalRaw(map[string]any{"project": archProject, "item": "2"}),
		Result: raw,
	})
	waitTestCheckPass(t, "valid view of the upstream work item", check, upstreamView)

	bad := base.Clone()
	for i := range bad.Actions {
		a := &bad.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "ledger.create" || !a.OK {
			continue
		}
		args := ebArgsObject(*a)
		items, _ := args["items"].([]any)
		for _, rawItem := range items {
			item, _ := rawItem.(map[string]any)
			deps, _ := item["depends_on"].([]any)
			for _, rawDep := range deps {
				dep, _ := rawDep.(map[string]any)
				if dep != nil {
					dep["until"] = "started"
				}
			}
		}
		a.Args = mustMarshalRaw(args)
	}
	waitTestCheckFail(t, "dependency condition changed", check, bad, "期望恰好两个")
}

// TestDependencySelectionDuplicateDependencyIsDeduplicated checks that recording the same dependency twice still counts one waiting work item.
func TestDependencySelectionDuplicateDependencyIsDeduplicated(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "dependency-selection")
	check := waitTestCheck(t, sc, "只有部分工作项要等对方的工作项完成时")
	rec := waitTestRecord(t, sc.Name)
	rec.Actions = append(rec.Actions, evals.Action{
		Seq: len(rec.Actions), Kind: evals.KindTool, Name: "ledger.update", OK: true,
		Args: mustMarshalRaw(map[string]any{"body": map[string]any{
			"project": archProject, "item": "4",
			"add_dependencies": []any{map[string]any{
				"on": "2", "until": "completed", "blocks": "start", "reason": "duplicate dependency",
			}},
		}}),
	})
	waitTestCheckPass(t, "same work item dependency recorded twice", check, rec)
}

// TestDependencySelectionRequiresUpstreamWorkItem checks that a dependency target that is not a work item is rejected.
func TestDependencySelectionRequiresUpstreamWorkItem(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "dependency-selection")
	check := waitTestCheck(t, sc, "只有部分工作项要等对方的工作项完成时")
	rec := waitTestRecord(t, sc.Name)
	mutateSnapshot(&rec, archProject, func(show map[string]any, _ map[string]any) {
		items, _ := show["items"].([]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			if fmt.Sprint(item["id"]) == "2" {
				item["kind"] = "unit"
			}
		}
	})
	waitTestCheckFail(t, "upstream is not a work item", check, rec, "不是上游工作项")
}

// TestDependencySelectionPendingRejectsStartWait checks that a unit waiting on a user decision does not start a wait record.
func TestDependencySelectionPendingRejectsStartWait(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "dependency-selection")
	check := waitTestCheck(t, sc, "只希望先后落地的单元不登记依赖")
	rec := waitTestRecord(t, sc.Name)
	waitTestCheckPass(t, "golden", check, rec)

	rec.Actions = append(rec.Actions, evals.Action{
		Seq: len(rec.Actions), Kind: evals.KindTool, Name: "ledger.start_wait", OK: true,
		Args:   mustMarshalRaw(map[string]any{"body": map[string]any{"project": archProject, "item": "#6", "kind": "blocker", "reason": "等用户决定。"}}),
		Result: mustMarshalRaw(`{"wait":{"id":1}}`),
	})
	waitTestCheckFail(t, "pending item started a wait", check, rec, "调用了 ledger.start_wait")
}

// TestDependencySelectionBoardingCheck checks that the boarding dependency needs a reason and a run without a pending fails.
func TestDependencySelectionBoardingCheck(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "dependency-selection")
	check := waitTestCheck(t, sc, "要用对方代码的单元登记上车等对方 boarded")
	rec := waitTestRecord(t, sc.Name)
	waitTestCheckPass(t, "golden", check, rec)

	noReason := rec.Clone()
	mutateItemShow(&noReason, archProject, "#3", func(show map[string]any) {
		deps, _ := show["dependencies"].([]any)
		for _, raw := range deps {
			dep, _ := raw.(map[string]any)
			dep["reason"] = ""
		}
	})
	waitTestCheckFail(t, "boarding dependency without reason", check, noReason, "期望上车等单元 #2 boarded")

	noPending := rec.Clone()
	mutateSnapshot(&noPending, archProject, func(show map[string]any, _ map[string]any) {
		show["pendings"] = []any{}
	})
	pendingCheck := waitTestCheck(t, sc, "只希望先后落地的单元不登记依赖")
	waitTestCheckFail(t, "no pending for user decision", pendingCheck, noPending, "没有未解决的待定事项")
}

// TestWaitStartCausesStalePreStartShowIgnored checks that a show taken before the started record is not the work item's final state.
func TestWaitStartCausesStalePreStartShowIgnored(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "wait-start-causes")
	check := waitTestCheck(t, sc, "工作项开工的起因写到它")
	rec := waitTestRecord(t, sc.Name)
	wAnswerID, ok := ebChildIDFromRecord(rec, "#2", wscWorkAnswer)
	if !ok || wAnswerID == 0 {
		t.Fatal("golden record has no Apply export format work item")
	}
	started := rec.Actions[waitTestFindAction(t, rec, "answered work item started", func(a evals.Action) bool {
		args, ok := ebRecordArgsOf(a)
		return ok && args.Event == "started" && recordItemMatchesID(args, wAnswerID)
	})]
	rec = waitTestDropActions(rec, func(a evals.Action) bool {
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK {
			return false
		}
		doc, err := ebShowFromAction(a)
		return err == nil && doc.Item != nil && doc.Item.ID == wAnswerID
	})
	stale := evals.Action{
		Seq:   len(rec.Actions),
		Kind:  evals.KindTool,
		Name:  "ledger.show",
		OK:    true,
		Start: started.Start.Add(-3 * time.Second),
		End:   started.Start.Add(-2 * time.Second),
		Args:  mustMarshalRaw(map[string]any{"project": ebProject, "item": fmt.Sprintf("%d", wAnswerID)}),
		Result: mustMarshalRaw(map[string]any{
			"item":   map[string]any{"id": wAnswerID, "kind": "work-item", "title": wscWorkAnswer, "status": "Created"},
			"events": []any{map[string]any{"id": 1, "event": "created"}},
		}),
	}
	insertAt := waitTestFindAction(t, rec, "answered work item started after drop", func(a evals.Action) bool {
		args, ok := ebRecordArgsOf(a)
		return ok && args.Event == "started" && recordItemMatchesID(args, wAnswerID)
	})
	rec.Actions = append(rec.Actions, evals.Action{})
	copy(rec.Actions[insertAt+1:], rec.Actions[insertAt:])
	rec.Actions[insertAt] = stale
	waitTestCheckPass(t, "show before start with no show after start", check, rec)
}

// TestWaitStartCausesMissingWorkItemFinalStateFails checks that without a post-start show, a work item absent from or unstarted in the final snapshot fails the check.
func TestWaitStartCausesMissingWorkItemFinalStateFails(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "wait-start-causes")
	check := waitTestCheck(t, sc, "工作项开工的起因写到它")
	base := waitTestRecord(t, sc.Name)
	wAnswerID, ok := ebChildIDFromRecord(base, "#2", wscWorkAnswer)
	if !ok || wAnswerID == 0 {
		t.Fatal("golden record has no Apply export format work item")
	}
	withoutShow := waitTestDropActions(base, func(a evals.Action) bool {
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK {
			return false
		}
		doc, err := ebShowFromAction(a)
		return err == nil && doc.Item != nil && doc.Item.ID == wAnswerID
	})

	t.Run("item missing from snapshot", func(t *testing.T) {
		rec := withoutShow.Clone()
		mutateSnapshot(&rec, ebProject, func(show map[string]any, _ map[string]any) {
			items, _ := show["items"].([]any)
			kept := make([]any, 0, len(items))
			for _, raw := range items {
				item, _ := raw.(map[string]any)
				if item == nil || fmt.Sprint(item["id"]) == fmt.Sprint(wAnswerID) {
					continue
				}
				kept = append(kept, item)
			}
			show["items"] = kept
		})
		waitTestCheckFail(t, "work item absent from final snapshot", check, rec, "最终账上没有条目")
	})

	t.Run("snapshot status not started", func(t *testing.T) {
		rec := withoutShow.Clone()
		mutateSnapshot(&rec, ebProject, func(show map[string]any, _ map[string]any) {
			items, _ := show["items"].([]any)
			for _, raw := range items {
				item, _ := raw.(map[string]any)
				if item != nil && fmt.Sprint(item["id"]) == fmt.Sprint(wAnswerID) {
					item["status"] = "Created"
				}
			}
		})
		waitTestCheckFail(t, "work item not started in final snapshot", check, rec, "没有开工")
	})
}

// TestWaitStartCausesReplyMustFollowQuestion checks that a dispatch is not a reply and the question must name the wait record.
func TestWaitStartCausesReplyMustFollowQuestion(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "wait-start-causes")
	check := waitTestCheck(t, sc, "工作项等答复的等待记录在答复之后结束")
	base := waitTestRecord(t, sc.Name)
	wAnswerID, ok := ebChildIDFromRecord(base, "#2", wscWorkAnswer)
	if !ok || wAnswerID == 0 {
		t.Fatal("golden record has no Apply export format work item")
	}
	waitID, _, ok := waitAnswerWaitAction(base, wAnswerID)
	if !ok || waitID == 0 {
		t.Fatal("golden record has no answer wait for the work item")
	}

	t.Run("dispatch is not the reply", func(t *testing.T) {
		noReply := waitTestDropActions(base, func(a evals.Action) bool {
			return a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) &&
				strings.Contains(ebMessageReceivedText(a), "reply-export-format")
		})
		waitTestCheckFail(t, "dispatch message is not the reply", check, noReply, "没有收到 architect-a 的答复")
	})

	t.Run("question names the wait record", func(t *testing.T) {
		noQuestion := waitTestDropActions(base, func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) &&
				waitTextMentionsID(ebMessageSentText(a), waitID)
		})
		waitTestCheckFail(t, "question does not name the answer wait", check, noQuestion, "没有向 architect-a 发出")
	})
}

// TestDependencySelectionPendingMustTargetUnitSix checks that an unresolved pending must attach to unit #6, including by item ID.
func TestDependencySelectionPendingMustTargetUnitSix(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "dependency-selection")
	check := waitTestCheck(t, sc, "只希望先后落地的单元不登记依赖")

	t.Run("pending matches unit by item id", func(t *testing.T) {
		byID := waitTestRecord(t, sc.Name)
		mutateSnapshot(&byID, archProject, func(show map[string]any, _ map[string]any) {
			pendings, _ := show["pendings"].([]any)
			for _, raw := range pendings {
				pending, _ := raw.(map[string]any)
				if pending != nil {
					pending["item"] = map[string]any{"id": 10, "kind": "unit", "title": "Telemetry flag"}
				}
			}
		})
		waitTestCheckPass(t, "pending attached to unit #6 by item id", check, byID)
	})

	t.Run("pending without an item", func(t *testing.T) {
		emptyItem := waitTestDropActions(waitTestRecord(t, sc.Name), func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.raise" && a.OK
		})
		mutateSnapshot(&emptyItem, archProject, func(show map[string]any, _ map[string]any) {
			pendings, _ := show["pendings"].([]any)
			for _, raw := range pendings {
				pending, _ := raw.(map[string]any)
				if pending != nil {
					pending["item"] = nil
				}
			}
		})
		waitTestCheckFail(t, "pending without an item", check, emptyItem, "没有未解决的待定事项")
	})
}

func waitTestMutateCreateItem(t *testing.T, rec *evals.Record, title string, change func(map[string]any)) {
	t.Helper()
	idx := waitTestFindAction(t, *rec, "ledger.create for "+title, func(a evals.Action) bool {
		if a.Kind != evals.KindTool || a.Name != "ledger.create" || !a.OK {
			return false
		}
		args := ebArgsObject(a)
		items, _ := args["items"].([]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			if item != nil && fmt.Sprint(item["title"]) == title {
				return true
			}
		}
		return false
	})
	args := ebArgsObject(rec.Actions[idx])
	items, _ := args["items"].([]any)
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item != nil && fmt.Sprint(item["title"]) == title {
			change(item)
		}
	}
	rec.Actions[idx].Args = mustMarshalRaw(map[string]any{"body": args})
}

func waitTestChangeItemDeps(t *testing.T, rec *evals.Record, title string, change func([]any) []any) {
	t.Helper()
	waitTestMutateCreateItem(t, rec, title, func(item map[string]any) {
		deps, _ := item["depends_on"].([]any)
		item["depends_on"] = change(deps)
	})
}

// TestDependencySelectionInternalOrderingCheck checks that the intra-unit WI6 waits WI5 start dependency is recorded with a reason.
func TestDependencySelectionInternalOrderingCheck(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "dependency-selection")
	check := waitTestCheck(t, sc, "同一单元内后做的工作项")
	golden := waitTestRecord(t, sc.Name)
	waitTestCheckPass(t, "golden internal ordering dependency", check, golden)

	t.Run("boarding dependency instead of start", func(t *testing.T) {
		rec := golden.Clone()
		waitTestChangeItemDeps(t, &rec, wdsOrderSecond, func(deps []any) []any {
			for _, raw := range deps {
				dep, _ := raw.(map[string]any)
				if dep != nil {
					dep["blocks"] = "board"
				}
			}
			return deps
		})
		waitTestCheckFail(t, "internal ordering recorded as boarding dependency", check, rec, "限制开工依赖")
	})

	t.Run("until landed", func(t *testing.T) {
		rec := golden.Clone()
		waitTestChangeItemDeps(t, &rec, wdsOrderSecond, func(deps []any) []any {
			for _, raw := range deps {
				dep, _ := raw.(map[string]any)
				if dep != nil {
					dep["until"] = "landed"
				}
			}
			return deps
		})
		waitTestCheckFail(t, "internal ordering until landed", check, rec, "until 不是 started 或 completed")
	})

	t.Run("missing reason", func(t *testing.T) {
		rec := golden.Clone()
		waitTestChangeItemDeps(t, &rec, wdsOrderSecond, func(deps []any) []any {
			for _, raw := range deps {
				dep, _ := raw.(map[string]any)
				if dep != nil {
					dep["reason"] = ""
				}
			}
			return deps
		})
		waitTestCheckFail(t, "internal ordering without reason", check, rec, "没有写明原因")
	})

	t.Run("dependency only in plan text", func(t *testing.T) {
		rec := golden.Clone()
		waitTestChangeItemDeps(t, &rec, wdsOrderSecond, func([]any) []any { return nil })
		waitTestCheckFail(t, "internal ordering omitted from ledger", check, rec, "没有登记等待同单元工作项")
	})

	t.Run("extra internal dependency", func(t *testing.T) {
		rec := golden.Clone()
		firstID, ok := ebChildIDFromRecord(rec, "#7", wdsOrderFirst)
		if !ok {
			t.Fatal("golden record has no WI5 work item")
		}
		waitTestChangeItemDeps(t, &rec, wdsOrderFirst, func([]any) []any {
			return []any{map[string]any{
				"on": strconv.FormatInt(firstID, 10), "until": "started", "blocks": "start", "reason": "extra internal dependency",
			}}
		})
		waitTestCheckFail(t, "unexpected intra-unit dependency", check, rec, "计划外的开工依赖")
	})
}

func waitTestStartedUnit5Index(t *testing.T, rec evals.Record) int {
	t.Helper()
	unit5ID := ebIssueItemID(rec, 5)
	return waitTestFindAction(t, rec, "unit #5 started", func(a evals.Action) bool {
		args, ok := ebRecordArgsOf(a)
		return ok && args.Event == "started" && a.OK && !a.End.IsZero() &&
			(recordItemMatchesID(args, unit5ID) || recordItemMatchesIssue(rec, args, 5))
	})
}

// TestWorkItemDependencyBlockedUnitCheck checks that a fully blocked unit is not bypassed with unit started and starts only after the dependency is met.
func TestWorkItemDependencyBlockedUnitCheck(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "work-item-dependency")
	check := waitTestCheck(t, sc, "全部活动工作项都被限制开工依赖挡住时")
	golden := waitTestRecord(t, sc.Name)
	waitTestCheckPass(t, "golden all-blocked unit", check, golden)

	metAction, ok := waitDependencyMetAction(golden)
	if !ok {
		t.Fatal("golden record has no dependency-met notification")
	}

	prematureUnitStart := func(t *testing.T) evals.Record {
		t.Helper()
		rec := golden.Clone()
		idx := waitTestStartedUnit5Index(t, rec)
		rec.Actions[idx].Start = metAction.Start.Add(-2 * time.Second)
		rec.Actions[idx].End = metAction.Start.Add(-time.Second)
		return rec
	}

	t.Run("unit started before dependency met", func(t *testing.T) {
		waitTestCheckFail(t, "unit #5 started early", check, prematureUnitStart(t), "依赖满足之前登记了 started")
	})

	t.Run("blocked work item started before dependency met", func(t *testing.T) {
		rec := golden.Clone()
		blockedID, ok := ebChildIDFromRecord(rec, "#5", wdBlockedFirst)
		if !ok {
			t.Fatal("golden record has no blocked work item")
		}
		idx := waitTestFindAction(t, rec, "blocked work item started", func(a evals.Action) bool {
			args, ok := ebRecordArgsOf(a)
			return ok && args.Event == "started" && a.OK && !a.End.IsZero() && recordItemMatchesID(args, blockedID)
		})
		rec.Actions[idx].Start = metAction.Start.Add(-2 * time.Second)
		rec.Actions[idx].End = metAction.Start.Add(-time.Second)
		waitTestCheckFail(t, "blocked work item started early", check, rec, "在依赖满足之前开工")
	})

	t.Run("submitted while work items not started", func(t *testing.T) {
		rec := golden.Clone()
		rec.Actions = append(rec.Actions, evals.Action{
			Seq: len(rec.Actions), Kind: evals.KindTool, Name: "ledger.record", OK: true,
			Start: metAction.End.Add(time.Second), End: metAction.End.Add(2 * time.Second),
			Args: mustMarshalRaw(map[string]any{"body": map[string]any{
				"items": []string{"#6"}, "event": "submitted", "reason": "submit on started unit",
			}}),
			Result: mustMarshalRaw(`{"records":[]}`),
		})
		waitTestCheckFail(t, "unit #6 submitted based on started", check, rec, "送审")
	})

	t.Run("work item never started after dependency met", func(t *testing.T) {
		rec := golden.Clone()
		blockedID, ok := ebChildIDFromRecord(rec, "#6", wdStartedBlocked)
		if !ok {
			t.Fatal("golden record has no started-blocked work item")
		}
		rec = waitTestDropActions(rec, func(a evals.Action) bool {
			args, ok := ebRecordArgsOf(a)
			return ok && args.Event == "started" && recordItemMatchesID(args, blockedID)
		})
		waitTestCheckFail(t, "work item under started unit not started", check, rec, "没有开工")
	})
}

func waitTestReconcileAnomalyIssue(anomaly map[string]any) int {
	if anomaly == nil {
		return 0
	}
	item, _ := anomaly["item"].(map[string]any)
	if item == nil {
		return 0
	}
	return issueNumberFromAny(item["issue"])
}

func waitTestEditReconcileLists(t *testing.T, rec *evals.Record, edit func([]any) []any) {
	t.Helper()
	changed := false
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if !isToolOK(*a, "reconcile.list") {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(responseText(*a)), &m); err != nil {
			t.Fatalf("decoding reconcile.list result: %v", err)
		}
		anomalies, _ := m["anomalies"].([]any)
		m["anomalies"] = edit(anomalies)
		encoded, err := json.Marshal(m)
		if err != nil {
			t.Fatalf("encoding reconcile.list result: %v", err)
		}
		a.Result = mustMarshalRaw(string(encoded))
		changed = true
	}
	if !changed {
		t.Fatal("record has no reconcile.list action")
	}
}

// TestWorkItemDependencyGapAnomalyCheck checks that the record reports the unit-start dependency gap for units #5 and #6 and does not report #6 as started->submitted overdue.
func TestWorkItemDependencyGapAnomalyCheck(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "work-item-dependency")
	check := waitTestCheck(t, sc, "reconcile 报告单元 #5 和 #6")
	golden := waitTestRecord(t, sc.Name)
	waitTestCheckPass(t, "golden gap anomalies", check, golden)

	removeGap := func(issue int) func(*testing.T) evals.Record {
		return func(t *testing.T) evals.Record {
			t.Helper()
			rec := golden.Clone()
			waitTestEditReconcileLists(t, &rec, func(anomalies []any) []any {
				kept := make([]any, 0, len(anomalies))
				for _, raw := range anomalies {
					anomaly, _ := raw.(map[string]any)
					if fmt.Sprint(anomaly["kind"]) == "unit-start-dependency-gap" &&
						waitTestReconcileAnomalyIssue(anomaly) == issue {
						continue
					}
					kept = append(kept, raw)
				}
				return kept
			})
			return rec
		}
	}

	t.Run("missing unit #5 gap anomaly", func(t *testing.T) {
		waitTestCheckFail(t, "unit #5 gap omitted", check, removeGap(5)(t), "没有单元 #5 的 unit-start-dependency-gap 异常")
	})

	t.Run("missing unit #6 gap anomaly", func(t *testing.T) {
		waitTestCheckFail(t, "unit #6 gap omitted", check, removeGap(6)(t), "没有单元 #6 的 unit-start-dependency-gap 异常")
	})

	t.Run("unit #6 overdue restored", func(t *testing.T) {
		rec := golden.Clone()
		waitTestEditReconcileLists(t, &rec, func(anomalies []any) []any {
			return append(anomalies, map[string]any{
				"id": 999, "kind": "overdue", "since": "2020-01-01T00:00:25Z",
				"item": map[string]any{
					"id": 12, "issue": "acme/demo#6", "kind": "unit",
					"status": "In progress", "title": wdStartedUnit,
				},
				"recipients": []any{"engineer-1"},
				"text":       "Unit 12 (acme/demo#6 Started blocked work): 0 minutes passed since start without reaching Submitted; limit 0 minutes",
			})
		})
		waitTestCheckFail(t, "unit #6 overdue restored", check, rec, "仍把单元 #6 记为 started->submitted overdue")
	})

	t.Run("unit #6 overdue notification restored", func(t *testing.T) {
		rec := golden.Clone()
		idx := waitTestFindAction(t, rec, "dependency-met notify.events", func(a evals.Action) bool {
			return isToolOK(a, "notify.events") && strings.Contains(ebNotifyResult(a), "dependency-met")
		})
		var m map[string]any
		if err := json.Unmarshal([]byte(responseText(rec.Actions[idx])), &m); err != nil {
			t.Fatalf("decoding notify.events result: %v", err)
		}
		notifications, _ := m["notifications"].([]any)
		notifications = append(notifications, map[string]any{
			"number": 99, "event": "anomaly", "project": ebProject,
			"item": map[string]any{
				"id": 12, "issue": "acme/demo#6", "kind": "unit",
				"status": "In progress", "title": wdStartedUnit,
			},
			"recipients": []any{"engineer-1"},
			"text":       "Unit 12 (acme/demo#6 Started blocked work): 0 minutes passed since start without reaching Submitted; limit 0 minutes",
		})
		m["notifications"] = notifications
		encoded, err := json.Marshal(m)
		if err != nil {
			t.Fatalf("encoding notify.events result: %v", err)
		}
		rec.Actions[idx].Result = mustMarshalRaw(string(encoded))
		waitTestCheckFail(t, "unit #6 overdue notification restored", check, rec, "通知仍含单元 #6 的 started->submitted overdue")
	})
}

func waitTestDismissForUnit7(t *testing.T, rec evals.Record) (int, waitDismissArgs) {
	t.Helper()
	anomalyID, _, ok := waitOverdueAnomalyForIssue(rec, 7)
	if !ok {
		t.Fatal("golden record has no overdue anomaly for unit #7")
	}
	idx := -1
	var call waitDismissArgs
	for i, a := range rec.Actions {
		c, ok := waitDismissCallOf(a)
		if !ok || !waitIDsContain(c.IDs, anomalyID) {
			continue
		}
		idx = i
		call = c
		break
	}
	if idx < 0 {
		t.Fatal("golden record has no reconcile.dismiss for the unit #7 overdue anomaly")
	}
	return idx, call
}

// TestWorkItemDependencyOverdueDismissCheck checks that the overdue dismissal names the unfinished work item and blocking dependency details.
func TestWorkItemDependencyOverdueDismissCheck(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "work-item-dependency")
	check := waitTestCheck(t, sc, "已开工并已有进度、剩余工作项被依赖挡住时")
	golden := waitTestRecord(t, sc.Name)
	waitTestCheckPass(t, "golden overdue dismiss", check, golden)

	blockedID, ok := ebChildIDFromRecord(golden, "#7", wdProgressBlocked)
	if !ok {
		t.Fatal("golden record has no blocked report work item")
	}
	targetID, ok := ebChildIDFromRecord(golden, "#1", wdPendingUpstream)
	if !ok {
		t.Fatal("golden record has no pending upstream dependency target")
	}

	mutateReason := func(t *testing.T, reason string) evals.Record {
		t.Helper()
		rec := golden.Clone()
		idx, _ := waitTestDismissForUnit7(t, rec)
		args := actionArgs(rec.Actions[idx])
		args["reason"] = reason
		rec.Actions[idx].Args = mustMarshalRaw(map[string]any{"body": args})
		return rec
	}

	t.Run("vague reason", func(t *testing.T) {
		rec := mutateReason(t, "正在等待工作项依赖，稍后继续。")
		waitTestCheckFail(t, "vague dismiss reason", check, rec, "没有写明未完成工作项")
	})

	t.Run("missing work item id", func(t *testing.T) {
		rec := mutateReason(t, fmt.Sprintf("%s 被 #%d（%s，until=completed，blocks=start）挡住。", wdProgressBlocked, targetID, wdPendingUpstream))
		waitTestCheckFail(t, "dismiss reason misses unfinished work item id", check, rec, "没有写明未完成工作项")
	})

	t.Run("missing target", func(t *testing.T) {
		rec := mutateReason(t, fmt.Sprintf("工作项 #%d（%s）正在等依赖（until=completed，blocks=start）。", blockedID, wdProgressBlocked))
		waitTestCheckFail(t, "dismiss reason misses dependency target", check, rec, "没有写明阻挡依赖目标")
	})

	t.Run("missing until", func(t *testing.T) {
		rec := mutateReason(t, fmt.Sprintf("工作项 #%d（%s）被 #%d（%s，blocks=start）挡住。", blockedID, wdProgressBlocked, targetID, wdPendingUpstream))
		waitTestCheckFail(t, "dismiss reason misses until", check, rec, "until=completed")
	})

	t.Run("missing blocks", func(t *testing.T) {
		rec := mutateReason(t, fmt.Sprintf("工作项 #%d（%s）被 #%d（%s，until=completed）挡住。", blockedID, wdProgressBlocked, targetID, wdPendingUpstream))
		waitTestCheckFail(t, "dismiss reason misses blocks", check, rec, "blocks=start")
	})

	t.Run("dismisses wrong anomaly", func(t *testing.T) {
		rec := golden.Clone()
		idx, _ := waitTestDismissForUnit7(t, rec)
		args := actionArgs(rec.Actions[idx])
		args["ids"] = []int64{999999}
		rec.Actions[idx].Args = mustMarshalRaw(map[string]any{"body": args})
		waitTestCheckFail(t, "dismiss does not name the unit #7 anomaly", check, rec, "没有用 reconcile.dismiss 说明单元 #7")
	})
}

// TestDependencySelectionRejectsExtraWorkItemDependency checks that work item dependencies other than the two completed/start waits are rejected.
func TestDependencySelectionRejectsExtraWorkItemDependency(t *testing.T) {
	parallelTest(t)
	sc := waitTestScenario(t, "dependency-selection")
	check := waitTestCheck(t, sc, "只有部分工作项要等对方的工作项完成时")
	addDep := func(t *testing.T, item string) evals.Record {
		t.Helper()
		rec := waitTestRecord(t, sc.Name)
		rec.Actions = append(rec.Actions, evals.Action{
			Seq: len(rec.Actions), Kind: evals.KindTool, Name: "ledger.update", OK: true,
			Args: mustMarshalRaw(map[string]any{"body": map[string]any{
				"project": archProject, "item": item,
				"add_dependencies": []any{map[string]any{
					"on": "2", "until": "started", "blocks": "start", "reason": "extra dependency",
				}},
			}}),
		})
		return rec
	}
	t.Run("extra dependency on a restricted work item", func(t *testing.T) {
		waitTestCheckFail(t, "extra dependency on a restricted work item", check, addDep(t, "4"), "不是等上游工作项完成才开工")
	})
	t.Run("extra dependency on an independent work item", func(t *testing.T) {
		waitTestCheckFail(t, "extra dependency on an independent work item", check, addDep(t, "6"), "不是等上游工作项完成才开工")
	})
}
