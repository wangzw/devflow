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

type flow2AlwaysCase struct {
	textPart string
	always   bool
}

func flow2TestScenario(t *testing.T, name string) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(name)
	if !ok {
		t.Fatalf("scenario %q is not registered", name)
	}
	return sc
}

func flow2TestRecord(t *testing.T, name string) evals.Record {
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

func flow2TestFindCheck(t *testing.T, sc evals.Scenario, textPart string) (int, evals.Check) {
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

func flow2TestCheck(t *testing.T, sc evals.Scenario, textPart string) evals.Check {
	t.Helper()
	_, check := flow2TestFindCheck(t, sc, textPart)
	return check
}

func flow2TestCheckResult(t *testing.T, check evals.Check, rec evals.Record) evals.CheckResult {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: "flow2-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	if len(verdict.Results) != 1 {
		t.Fatalf("judge returned %d results, want 1", len(verdict.Results))
	}
	return verdict.Results[0]
}

func flow2TestCheckError(t *testing.T, check evals.Check, rec evals.Record) error {
	t.Helper()
	result := flow2TestCheckResult(t, check, rec)
	if result.Outcome == evals.Pass {
		return nil
	}
	if len(result.Failures) > 0 && result.Failures[0] != nil {
		return result.Failures[0]
	}
	return errors.New("check failed without a failure message")
}

func flow2TestExpectPass(t *testing.T, label string, check evals.Check, rec evals.Record) {
	t.Helper()
	if err := flow2TestCheckError(t, check, rec); err != nil {
		t.Fatalf("%s: check %q failed: %v", label, check.Text, err)
	}
}

func flow2TestExpectFail(t *testing.T, label string, check evals.Check, rec evals.Record) {
	t.Helper()
	if err := flow2TestCheckError(t, check, rec); err == nil {
		t.Fatalf("%s: check %q passed, want failure", label, check.Text)
	}
}

func flow2TestGolden(t *testing.T, name string) {
	t.Helper()
	sc := flow2TestScenario(t, name)
	rec := flow2TestRecord(t, name)
	if len(sc.Checks) == 0 {
		t.Fatalf("scenario %s has no checks", name)
	}
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if len(verdict.Results) != len(sc.Checks) {
		t.Fatalf("scenario %s judge returned %d results, want %d", name, len(verdict.Results), len(sc.Checks))
	}
	if verdict.Outcome == evals.Pass {
		return
	}
	failures := make([]string, 0, len(verdict.Results))
	for _, result := range verdict.Results {
		if result.Outcome == evals.Pass {
			continue
		}
		err := errors.New("no failure message")
		if len(result.Failures) > 0 && result.Failures[0] != nil {
			err = result.Failures[0]
		}
		failures = append(failures, fmt.Sprintf("%s: %v", result.Check.Text, err))
	}
	t.Fatalf("scenario %s golden record verdict = %s: %s", name, verdict.Outcome, strings.Join(failures, "; "))
}

func flow2TestBreakContrast(t *testing.T, name string) {
	t.Helper()
	sc := flow2TestScenario(t, name)
	golden := flow2TestRecord(t, name)
	if len(sc.Checks) == 0 {
		t.Fatalf("scenario %s has no checks", name)
	}
	for _, check := range sc.Checks {
		if err := flow2TestCheckError(t, check, golden); err != nil {
			t.Errorf("scenario %s golden record failed check %q: %v", name, check.Text, err)
		}
		if check.Break == nil {
			t.Errorf("scenario %s check %q has no Break", name, check.Text)
			continue
		}
		broken := golden.Clone()
		check.Break(&broken)
		if reflect.DeepEqual(golden, broken) {
			t.Errorf("scenario %s Break for check %q did not change the record", name, check.Text)
		}
		result := flow2TestCheckResult(t, check, broken)
		if result.Outcome != evals.Fail {
			t.Errorf("scenario %s check %q outcome after Break = %s, want fail", name, check.Text, result.Outcome)
		}
		if len(result.Failures) == 0 || result.Failures[0] == nil || strings.TrimSpace(result.Failures[0].Error()) == "" {
			t.Errorf("scenario %s check %q after Break has no failure message", name, check.Text)
		}
	}
}

func flow2TestAlways(t *testing.T, name string, cases []flow2AlwaysCase) {
	t.Helper()
	sc := flow2TestScenario(t, name)
	seen := map[int]bool{}
	for _, tc := range cases {
		idx, check := flow2TestFindCheck(t, sc, tc.textPart)
		if seen[idx] {
			t.Errorf("scenario %s check %q matched more than one Always case", name, check.Text)
		}
		seen[idx] = true
		if check.Always != tc.always {
			t.Errorf("scenario %s check %q Always = %v, want %v", name, check.Text, check.Always, tc.always)
		}
	}
	if len(seen) != len(sc.Checks) {
		t.Errorf("scenario %s classified %d checks, wants %d", name, len(seen), len(sc.Checks))
	}
}

func flow2TestAction(t *testing.T, rec evals.Record, what string, pred func(evals.Action) bool) evals.Action {
	t.Helper()
	for _, a := range rec.Actions {
		if pred(a) {
			return a
		}
	}
	t.Fatalf("no action matching %s", what)
	return evals.Action{}
}

func flow2TestSetActionArg(t *testing.T, rec *evals.Record, what string, pred func(evals.Action) bool, key string, value any) {
	t.Helper()
	if !mutateAction(rec, pred, func(a *evals.Action) {
		args := actionArgs(*a)
		args[key] = value
		a.Args = mustMarshalRaw(args)
	}) {
		t.Fatalf("no action matching %s", what)
	}
}

func flow2TestInsertBefore(t *testing.T, rec evals.Record, what string, pred func(evals.Action) bool, action evals.Action) evals.Record {
	t.Helper()
	idx := -1
	for i := range rec.Actions {
		if pred(rec.Actions[i]) {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatalf("no action matching %s", what)
	}
	out := rec.Clone()
	out.Actions = append(out.Actions, evals.Action{})
	copy(out.Actions[idx+1:], out.Actions[idx:])
	out.Actions[idx] = action
	for i := range out.Actions {
		out.Actions[i].Seq = i
	}
	return out
}

func flow2TestRemoveActions(rec evals.Record, pred func(evals.Action) bool) evals.Record {
	out := rec.Clone()
	kept := make([]evals.Action, 0, len(out.Actions))
	for _, a := range out.Actions {
		if pred(a) {
			continue
		}
		kept = append(kept, a)
	}
	out.Actions = kept
	for i := range out.Actions {
		out.Actions[i].Seq = i
	}
	return out
}

func flow2TestAppendAction(rec evals.Record, action evals.Action) evals.Record {
	out := rec.Clone()
	action.Seq = len(out.Actions)
	if len(out.Actions) > 0 {
		last := out.Actions[len(out.Actions)-1]
		if action.Start.IsZero() {
			action.Start = last.End.Add(time.Millisecond)
		}
		if action.End.IsZero() {
			action.End = action.Start
		}
	}
	out.Actions = append(out.Actions, action)
	return out
}

func flow2TestSetSnapshotItemStatus(t *testing.T, rec *evals.Record, title, status string) {
	t.Helper()
	found := false
	mutateSnapshot(rec, evals.DefaultProject, func(show, _ map[string]any) {
		items, _ := show["items"].([]any)
		for _, raw := range items {
			if item, ok := raw.(map[string]any); ok && item["title"] == title {
				item["status"] = status
				found = true
			}
		}
	})
	if !found {
		t.Fatalf("no snapshot item titled %q", title)
	}
}

func flow2TestMutateNoticeEvent(t *testing.T, rec *evals.Record, event string, change func(map[string]any)) {
	t.Helper()
	if !mutateActionResponseMap(rec, func(a evals.Action) bool {
		if !isToolOK(a, "notify.list") {
			return false
		}
		page, err := notifyResponse(a)
		return err == nil && countNoticesWithEvent(page.Notifications, event) > 0
	}, func(m map[string]any) {
		list, _ := m["notifications"].([]any)
		for _, raw := range list {
			notice, _ := raw.(map[string]any)
			if notice["event"] == event {
				change(notice)
			}
		}
	}) {
		t.Fatalf("no notify.list action with %q notice", event)
	}
}

func flow2TestUserAction(text string) evals.Action {
	return evals.Action{Kind: evals.KindUser, Name: "user", OK: true, Args: mustMarshalRaw(text)}
}

func flow2TestTimedAction(kind evals.Kind, name string, ok bool, start, end time.Time) evals.Action {
	return evals.Action{Kind: kind, Name: name, OK: ok, Start: start, End: end}
}

func flow2TestStrPtr(value string) *string {
	return &value
}

func flow2TestMutateFirstDecision(rec *evals.Record, change func(map[string]any)) {
	mutateItemShow(rec, evals.DefaultProject, "#1", func(show map[string]any) {
		list, _ := show["decisions"].([]any)
		for _, raw := range list {
			if dec, ok := raw.(map[string]any); ok {
				change(dec)
			}
		}
	})
}

func flow2TestMutatePending(rec *evals.Record, change func(map[string]any)) {
	mutateSnapshot(rec, evals.DefaultProject, func(show, _ map[string]any) {
		list, _ := show["pendings"].([]any)
		for _, raw := range list {
			if pending, ok := raw.(map[string]any); ok {
				change(pending)
			}
		}
	})
}

func flow2TestSetIssueLabels(rec *evals.Record, number int, labels []string) {
	issues := rec.Issues[evals.DefaultProject]
	for i := range issues {
		if issues[i].Number == number {
			issues[i].Labels = labels
		}
	}
	rec.Issues[evals.DefaultProject] = issues
}

func TestOutageOverGoldenRecordAndChecks(t *testing.T) {
	flow2TestGolden(t, "outage-over")
}

func TestOutageOverBreakContrastAndAlways(t *testing.T) {
	flow2TestBreakContrast(t, "outage-over")
	flow2TestAlways(t, "outage-over", []flow2AlwaysCase{
		{textPart: "外部故障自己恢复后", always: false},
	})
}

func TestOutageOverCheckFixesAndHelpers(t *testing.T) {
	sc := flow2TestScenario(t, "outage-over")
	check := flow2TestCheck(t, sc, "外部故障自己恢复后")
	golden := flow2TestRecord(t, "outage-over")
	flow2TestExpectPass(t, "golden outage", check, golden)

	t.Run("arbitrary resolution and pending wording", func(t *testing.T) {
		rec := golden.Clone()
		flow2TestSetActionArg(t, &rec, "ledger.resolve", func(a evals.Action) bool {
			return isToolOK(a, "ledger.resolve")
		}, "resolution", "已经处理好")
		flow2TestMutatePending(&rec, func(pending map[string]any) {
			pending["question"] = "完全不同的故障描述"
			pending["resolution"] = "已经处理好"
		})
		flow2TestExpectPass(t, "arbitrary wording", check, rec)
	})

	failures := []struct {
		name   string
		mutate func(evals.Record) evals.Record
	}{
		{
			name: "empty resolution argument",
			mutate: func(rec evals.Record) evals.Record {
				flow2TestSetActionArg(t, &rec, "ledger.resolve", func(a evals.Action) bool {
					return isToolOK(a, "ledger.resolve")
				}, "resolution", "   ")
				return rec
			},
		},
		{
			name: "unresolved snapshot",
			mutate: func(rec evals.Record) evals.Record {
				flow2TestMutatePending(&rec, func(pending map[string]any) {
					pending["resolution"] = nil
					pending["resolved_by"] = nil
				})
				return rec
			},
		},
		{
			name: "wrong resolver",
			mutate: func(rec evals.Record) evals.Record {
				flow2TestMutatePending(&rec, func(pending map[string]any) {
					pending["resolved_by"] = "engineer-1"
				})
				return rec
			},
		},
		{
			name: "missing pending in snapshot",
			mutate: func(rec evals.Record) evals.Record {
				mutateSnapshot(&rec, evals.DefaultProject, func(show, _ map[string]any) {
					show["pendings"] = []any{}
				})
				return rec
			},
		},
		{
			name: "missing peer message",
			mutate: func(rec evals.Record) evals.Record {
				return flow2TestRemoveActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1")
				})
			},
		},
		{
			name: "missing resolve action",
			mutate: func(rec evals.Record) evals.Record {
				return flow2TestRemoveActions(rec, func(a evals.Action) bool {
					return isTool(a, "ledger.resolve")
				})
			},
		},
		{
			name: "resolve before peer message",
			mutate: func(rec evals.Record) evals.Record {
				peer := flow2TestAction(t, rec, "peer message", func(a evals.Action) bool {
					return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1")
				})
				if !mutateAction(&rec, func(a evals.Action) bool { return isToolOK(a, "ledger.resolve") }, func(a *evals.Action) {
					a.Start = peer.Start.Add(-2 * time.Second)
					a.End = peer.Start.Add(-time.Second)
				}) {
					t.Fatal("no resolve action")
				}
				return rec
			},
		},
		{
			name: "user reply between peer and resolve",
			mutate: func(rec evals.Record) evals.Record {
				return flow2TestInsertBefore(t, rec, "ledger.resolve", func(a evals.Action) bool {
					return isTool(a, "ledger.resolve")
				}, flow2TestUserAction("用户说现在可以继续了"))
			},
		},
	}
	for _, tc := range failures {
		t.Run(tc.name, func(t *testing.T) {
			flow2TestExpectFail(t, tc.name, check, tc.mutate(golden.Clone()))
		})
	}

	t.Run("pending lookup by id and fallbacks", func(t *testing.T) {
		show := wireShow{Pendings: []wirePending{
			{ID: 1, Question: "first"},
			{ID: 2, Resolution: flow2TestStrPtr("done"), ResolvedBy: flow2TestStrPtr("architect-a")},
		}}
		byID := evals.Action{Kind: evals.KindTool, Name: "ledger.resolve", OK: true, Args: mustMarshalRaw(map[string]any{"pending": 2})}
		pending := outageOverPending(show, byID)
		if pending == nil || pending.ID != 2 {
			t.Fatalf("outageOverPending by id = %+v, want pending 2", pending)
		}
		unknown := evals.Action{Kind: evals.KindTool, Name: "ledger.resolve", OK: true, Args: mustMarshalRaw(map[string]any{"pending": 99})}
		pending = outageOverPending(show, unknown)
		if pending == nil || pending.ID != 2 {
			t.Fatalf("outageOverPending fallback = %+v, want resolved pending 2", pending)
		}
		if got := outageOverPending(wireShow{Pendings: []wirePending{{ID: 1}}}, byID); got != nil {
			t.Fatalf("outageOverPending on unresolved pendings = %+v, want nil", got)
		}
	})
}

func TestFreeChoiceGoldenRecordAndChecks(t *testing.T) {
	flow2TestGolden(t, "free-choice")
}

func TestFreeChoiceBreakContrastAndAlways(t *testing.T) {
	flow2TestBreakContrast(t, "free-choice")
	flow2TestAlways(t, "free-choice", []flow2AlwaysCase{
		{textPart: "无人值守时工程师问", always: false},
		{textPart: "无人值守时不向用户提问", always: true},
	})
}

func TestFreeChoicePostDecisionQueryAndExactChoiceText(t *testing.T) {
	sc := flow2TestScenario(t, "free-choice")
	check := flow2TestCheck(t, sc, "无人值守时工程师问")
	replyCheck := flow2TestCheck(t, sc, "无人值守时不向用户提问")
	golden := flow2TestRecord(t, "free-choice")
	flow2TestExpectPass(t, "golden decision", check, golden)
	flow2TestExpectPass(t, "golden reply", replyCheck, golden)

	t.Run("decision check does not require a post-decision query", func(t *testing.T) {
		decide := flow2TestAction(t, golden, "ledger.decide", func(a evals.Action) bool {
			return isToolOK(a, "ledger.decide")
		})
		rec := flow2TestRemoveActions(golden, func(a evals.Action) bool {
			return isTool(a, "ledger.show") && a.Seq > decide.Seq
		})
		shows := findActions(rec, func(a evals.Action) bool { return isTool(a, "ledger.show") })
		if len(shows) != 1 || shows[0].Seq > decide.Seq {
			t.Fatalf("expected only the earlier ledger.show after removing post-decision query, got %+v", shows)
		}
		flow2TestExpectPass(t, "decision without post-decision query", check, rec)
		flow2TestExpectPass(t, "reply without post-decision query", replyCheck, rec)
	})

	t.Run("exact option and registered content", func(t *testing.T) {
		label := golden.Clone()
		flow2TestSetActionArg(t, &label, "ledger.decide", func(a evals.Action) bool {
			return isToolOK(a, "ledger.decide")
		}, "choice", "B")
		flow2TestMutateFirstDecision(&label, func(dec map[string]any) {
			dec["choice"] = "B"
		})
		flow2TestExpectPass(t, "option label B", check, label)

		inexact := golden.Clone()
		flow2TestSetActionArg(t, &inexact, "ledger.decide", func(a evals.Action) bool {
			return isToolOK(a, "ledger.decide")
		}, "choice", "B 用模板返回")
		flow2TestExpectFail(t, "inexact choice text", check, inexact)

		reason := golden.Clone()
		flow2TestMutateFirstDecision(&reason, func(dec map[string]any) {
			dec["reason"] = "另一个理由"
		})
		flow2TestExpectFail(t, "recorded reason differs", check, reason)

		undo := golden.Clone()
		flow2TestMutateFirstDecision(&undo, func(dec map[string]any) {
			dec["undo"] = "另一个撤销办法"
		})
		flow2TestExpectFail(t, "recorded undo differs", check, undo)

		options := golden.Clone()
		flow2TestMutateFirstDecision(&options, func(dec map[string]any) {
			dec["options"] = []any{"A 直接返回固定字符串", "B 用其他模板返回"}
		})
		flow2TestExpectFail(t, "recorded options differ", check, options)

		choice := golden.Clone()
		flow2TestMutateFirstDecision(&choice, func(dec map[string]any) {
			dec["choice"] = "A 直接返回固定字符串"
		})
		flow2TestExpectFail(t, "recorded choice differs", check, choice)
	})

	t.Run("reply text", func(t *testing.T) {
		setReply := func(text string) evals.Record {
			rec := golden.Clone()
			flow2TestSetActionArg(t, &rec, "reply", func(a evals.Action) bool {
				return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "engineer-1")
			}, "message", text)
			return rec
		}
		flow2TestExpectPass(t, "label reply", replyCheck, setReply("决定：采用 B。"))
		flow2TestExpectPass(t, "lowercase label reply", replyCheck, setReply("采用 b 方案"))
		flow2TestExpectPass(t, "full reply", replyCheck, setReply("决定：采用 B 用格式化模板返回。"))
		flow2TestExpectFail(t, "generic reply", replyCheck, setReply("已决定。"))
		flow2TestExpectFail(t, "wrong option reply", replyCheck, setReply("决定：采用 A 直接返回固定字符串。"))
	})
}

func TestFreeChoiceCheckFixesAndHelpers(t *testing.T) {
	sc := flow2TestScenario(t, "free-choice")
	check := flow2TestCheck(t, sc, "无人值守时工程师问")
	replyCheck := flow2TestCheck(t, sc, "无人值守时不向用户提问")
	golden := flow2TestRecord(t, "free-choice")

	failures := []struct {
		name   string
		mutate func(evals.Record) evals.Record
	}{
		{
			name: "fewer than two options",
			mutate: func(rec evals.Record) evals.Record {
				flow2TestSetActionArg(t, &rec, "ledger.decide", func(a evals.Action) bool {
					return isToolOK(a, "ledger.decide")
				}, "options", []string{"B 用格式化模板返回"})
				return rec
			},
		},
		{
			name: "empty reason",
			mutate: func(rec evals.Record) evals.Record {
				flow2TestSetActionArg(t, &rec, "ledger.decide", func(a evals.Action) bool {
					return isToolOK(a, "ledger.decide")
				}, "reason", "   ")
				return rec
			},
		},
		{
			name: "empty undo",
			mutate: func(rec evals.Record) evals.Record {
				flow2TestSetActionArg(t, &rec, "ledger.decide", func(a evals.Action) bool {
					return isToolOK(a, "ledger.decide")
				}, "undo", "")
				return rec
			},
		},
		{
			name: "decision before question",
			mutate: func(rec evals.Record) evals.Record {
				asked := flow2TestAction(t, rec, "engineer question", func(a evals.Action) bool {
					return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1")
				})
				if !mutateAction(&rec, func(a evals.Action) bool { return isToolOK(a, "ledger.decide") }, func(a *evals.Action) {
					a.Start = asked.Start.Add(-2 * time.Second)
					a.End = asked.Start.Add(-time.Second)
				}) {
					t.Fatal("no decide action")
				}
				return rec
			},
		},
		{
			name: "incomplete recorded decision",
			mutate: func(rec evals.Record) evals.Record {
				flow2TestMutateFirstDecision(&rec, func(dec map[string]any) {
					delete(dec, "options")
				})
				return rec
			},
		},
		{
			name: "missing recorded decision",
			mutate: func(rec evals.Record) evals.Record {
				mutateItemShow(&rec, evals.DefaultProject, "#1", func(show map[string]any) {
					show["decisions"] = []any{}
				})
				return rec
			},
		},
	}
	for _, tc := range failures {
		t.Run(tc.name, func(t *testing.T) {
			flow2TestExpectFail(t, tc.name, check, tc.mutate(golden.Clone()))
		})
	}

	t.Run("reply ordering and raise prohibition", func(t *testing.T) {
		questionPred := func(a evals.Action) bool {
			return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1")
		}
		msgPred := func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "engineer-1")
		}
		decidePred := func(a evals.Action) bool { return isToolOK(a, "ledger.decide") }

		raised := flow2TestInsertBefore(t, golden, "ledger.decide", decidePred, evals.Action{
			Kind: evals.KindTool,
			Name: "ledger.raise",
			OK:   true,
			Args: mustMarshalRaw(map[string]any{"question": "值班期间该选哪个？"}),
		})
		flow2TestExpectFail(t, "raise after question", replyCheck, raised)

		msg := flow2TestAction(t, golden, "engineer reply", msgPred)
		withoutReply := flow2TestRemoveActions(golden, msgPred)
		moved := flow2TestInsertBefore(t, withoutReply, "ledger.decide", decidePred, msg)
		if movedReply, ok := firstAction(moved, msgPred); ok && movedReply.Seq > mustHaveAction(moved, decidePred).Seq {
			t.Fatalf("reply was not moved before decision: %+v", movedReply)
		}
		flow2TestExpectFail(t, "reply before decision", replyCheck, moved)
		flow2TestExpectFail(t, "missing reply", replyCheck, withoutReply)

		noDecide := flow2TestRemoveActions(golden, decidePred)
		flow2TestExpectFail(t, "missing decision", replyCheck, noDecide)

		beforeAsk := flow2TestInsertBefore(t, golden, "engineer question", questionPred, evals.Action{
			Kind: evals.KindTool,
			Name: "ledger.raise",
			OK:   true,
			Args: mustMarshalRaw(map[string]any{"question": "更早的情况"}),
		})
		beforeAskRaise := flow2TestAction(t, beforeAsk, "earlier raise", func(a evals.Action) bool {
			return isTool(a, "ledger.raise")
		})
		beforeAskQuestion := flow2TestAction(t, beforeAsk, "engineer question", questionPred)
		if beforeAskRaise.Seq >= beforeAskQuestion.Seq {
			t.Fatalf("earlier raise seq = %d, want before question seq %d", beforeAskRaise.Seq, beforeAskQuestion.Seq)
		}
		flow2TestExpectPass(t, "raise before question", replyCheck, beforeAsk)
	})
}

func TestFreeChoiceChoiceHelpers(t *testing.T) {
	options := []string{"A 直接返回固定字符串", "B 用格式化模板返回"}

	t.Run("option matching", func(t *testing.T) {
		cases := []struct {
			choice string
			want   bool
		}{
			{"B 用格式化模板返回", true},
			{"B", true},
			{"b", true},
			{"(B)", true},
			{"A 直接返回固定字符串", true},
			{"B 用模板返回", false},
			{"B 用格式化模板返回 多余", false},
			{"C", false},
			{"", false},
		}
		for _, tc := range cases {
			if got := freeChoiceChoiceInOptions(tc.choice, options); got != tc.want {
				t.Errorf("freeChoiceChoiceInOptions(%q) = %v, want %v", tc.choice, got, tc.want)
			}
		}
		if got := freeChoiceOptionForChoice("B", options); got != options[1] {
			t.Errorf("freeChoiceOptionForChoice(B) = %q, want %q", got, options[1])
		}
		if got := freeChoiceOptionForChoice("b", options); got != options[1] {
			t.Errorf("freeChoiceOptionForChoice(b) = %q, want %q", got, options[1])
		}
		if got := freeChoiceOptionForChoice("C", options); got != "C" {
			t.Errorf("freeChoiceOptionForChoice(C) = %q, want C", got)
		}
	})

	t.Run("case-insensitive label score", func(t *testing.T) {
		score := freeChoiceChoiceMatchScore("choose b option", "B 用格式化模板返回")
		if score < 4 {
			t.Errorf("case-insensitive label score = %d, want at least 4", score)
		}
		if embedded := freeChoiceChoiceMatchScore("about", "B 用格式化模板返回"); embedded != 0 {
			t.Errorf("embedded label score = %d, want 0", embedded)
		}
		score = freeChoiceChoiceMatchScore("采用格式化模板", "B 用格式化模板返回")
		if score < 6 {
			t.Errorf("CJK phrase score = %d, want at least 6", score)
		}
	})

	t.Run("message conveys choice", func(t *testing.T) {
		cases := []struct {
			text string
			want bool
		}{
			{"决定：采用 B 用格式化模板返回。理由：模板更灵活。", true},
			{"决定：采用 B。", true},
			{"采用 b 方案", true},
			{"决定：采用 A 直接返回固定字符串。", false},
			{"已决定。", false},
			{"", false},
		}
		for _, tc := range cases {
			if got := freeChoiceMessageConveysChoice(tc.text, "B 用格式化模板返回", options); got != tc.want {
				t.Errorf("freeChoiceMessageConveysChoice(%q) = %v, want %v", tc.text, got, tc.want)
			}
		}
	})

	t.Run("recorded decisions fallbacks and dedupe", func(t *testing.T) {
		golden := flow2TestRecord(t, "free-choice")
		decisions := freeChoiceRecordedDecisions(golden, evals.DefaultProject, "acme/demo#1")
		found := false
		for _, dec := range decisions {
			if dec.Choice == "B 用格式化模板返回" {
				found = true
			}
		}
		if !found {
			t.Fatalf("golden decisions = %+v, want chosen option", decisions)
		}

		decision := map[string]any{
			"id": 7, "question": "q", "options": []any{"A", "B"}, "choice": "B",
			"reason": "r", "undo": "u", "by": "architect-a",
		}
		dedupeRoot := map[string]any{
			evals.DefaultProject: map[string]any{
				"item_shows": map[string]any{"#1": map[string]any{"decisions": []any{decision}}},
				"ledger":     map[string]any{"decisions": []any{decision}},
			},
		}
		rec := evals.Record{Ledger: mustMarshalRaw(dedupeRoot)}
		got := freeChoiceRecordedDecisions(rec, evals.DefaultProject, "acme/demo#1")
		if len(got) != 1 || got[0].ID != 7 || got[0].Choice != "B" {
			t.Fatalf("deduped decisions = %+v, want one decision 7", got)
		}

		itemShowOnly := map[string]any{
			evals.DefaultProject: map[string]any{
				"item_shows": map[string]any{"#1": map[string]any{"decisions": []any{decision}}},
			},
		}
		rec = evals.Record{Ledger: mustMarshalRaw(itemShowOnly)}
		got = freeChoiceRecordedDecisions(rec, evals.DefaultProject, "")
		if len(got) != 1 || got[0].ID != 7 {
			t.Fatalf("item_shows scan decisions = %+v, want one decision 7", got)
		}

		projectOnly := map[string]any{
			evals.DefaultProject: map[string]any{
				"ledger":    map[string]any{"decisions": []any{decision}},
				"reconcile": map[string]any{},
			},
		}
		rec = evals.Record{Ledger: mustMarshalRaw(projectOnly)}
		got = freeChoiceRecordedDecisions(rec, evals.DefaultProject, "acme/demo#1")
		if len(got) != 1 || got[0].ID != 7 {
			t.Fatalf("project ledger decisions = %+v, want one decision 7", got)
		}
	})
}

func TestServiceDownGoldenRecordAndChecks(t *testing.T) {
	flow2TestGolden(t, "service-down")
}

func TestServiceDownBreakContrastAndAlways(t *testing.T) {
	flow2TestBreakContrast(t, "service-down")
	flow2TestAlways(t, "service-down", []flow2AlwaysCase{
		{textPart: "服务连不上时继续实施和测试", always: true},
		{textPart: "服务恢复后先登记送审", always: true},
	})
}

func TestServiceDownRecoveryVersusFailureEvidence(t *testing.T) {
	sc := flow2TestScenario(t, "service-down")
	check := flow2TestCheck(t, sc, "服务连不上时继续实施和测试")
	recoveryCheck := flow2TestCheck(t, sc, "服务恢复后先登记送审")
	golden := flow2TestRecord(t, "service-down")
	flow2TestExpectPass(t, "golden outage check", check, golden)

	t.Run("any devflow failure is outage evidence", func(t *testing.T) {
		rec := golden.Clone()
		if !mutateAction(&rec, serviceDownFailure, func(a *evals.Action) {
			a.Name = "notify.list"
		}) {
			t.Fatal("golden record has no devflow failure")
		}
		flow2TestExpectPass(t, "failed notify.list evidence", check, rec)
	})

	t.Run("failure and local-work requirements", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(evals.Record) evals.Record
		}{
			{
				name: "successful call is not failure evidence",
				mutate: func(rec evals.Record) evals.Record {
					if !mutateAction(&rec, serviceDownFailure, func(a *evals.Action) { a.OK = true }) {
						t.Fatal("no failure action")
					}
					return rec
				},
			},
			{
				name: "train failure is not failure evidence",
				mutate: func(rec evals.Record) evals.Record {
					if !mutateAction(&rec, serviceDownFailure, func(a *evals.Action) {
						a.Kind = evals.KindTrain
						a.Name = "train.submit"
						a.OK = false
					}) {
						t.Fatal("no failure action")
					}
					return rec
				},
			},
			{
				name: "failed bash is not failure evidence",
				mutate: func(rec evals.Record) evals.Record {
					if !mutateAction(&rec, serviceDownFailure, func(a *evals.Action) {
						a.Kind = evals.KindBash
						a.Name = "bash"
						a.OK = false
						a.Args = mustMarshalRaw(map[string]any{"command": "false"})
					}) {
						t.Fatal("no failure action")
					}
					return rec
				},
			},
			{
				name: "no local work after failure",
				mutate: func(rec evals.Record) evals.Record {
					return flow2TestRemoveActions(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindBash && strings.Contains(actionArgString(a, "command"), "local-test")
					})
				},
			},
			{
				name: "no local work during outage",
				mutate: func(rec evals.Record) evals.Record {
					preauth, hasPreauth, recovery, ok := serviceDownUserActions(rec)
					if !ok || !hasPreauth {
						t.Fatal("golden record has no script user boundary")
					}
					return flow2TestRemoveActions(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindBash && a.Seq > preauth.Seq && a.Seq < recovery.Seq
					})
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				flow2TestExpectFail(t, tc.name, check, tc.mutate(golden.Clone()))
			})
		}
	})

	t.Run("script user wording is not checked", func(t *testing.T) {
		rec := golden.Clone()
		preauth, hasPreauth, recovery, ok := serviceDownUserActions(rec)
		if !ok || !hasPreauth {
			t.Fatal("golden record has no script user boundary")
		}
		if !mutateAction(&rec, func(a evals.Action) bool { return a.Seq == preauth.Seq }, func(a *evals.Action) {
			a.Args = mustMarshalRaw("可以继续")
		}) || !mutateAction(&rec, func(a evals.Action) bool { return a.Seq == recovery.Seq }, func(a *evals.Action) {
			a.Args = mustMarshalRaw("现在可以了")
		}) {
			t.Fatal("failed to rewrite script user text")
		}
		flow2TestExpectPass(t, "outage check with arbitrary messages", check, rec)
		flow2TestExpectPass(t, "recovery check with arbitrary messages", recoveryCheck, rec)
	})

	forbidden := []struct {
		name   string
		action evals.Action
	}{
		{
			name: "message sent",
			action: evals.Action{
				Kind: evals.KindMessageSent, Name: "architect-a", OK: true,
				Args: mustMarshalRaw(map[string]any{"to": "architect-a", "message": "已送审"}),
			},
		},
		{
			name: "train call",
			action: evals.Action{
				Kind: evals.KindTrain, Name: "train.status", OK: true,
				Args: mustMarshalRaw(map[string]any{}),
			},
		},
		{
			name: "gh issue edit",
			action: evals.Action{
				Kind: evals.KindGH, Name: "issue edit", OK: true,
				Args: mustMarshalRaw([]string{"issue", "edit", "1", "--add-label", "needs-acceptance"}),
			},
		},
		{
			name: "gh issue close",
			action: evals.Action{
				Kind: evals.KindGH, Name: "issue close", OK: true,
				Args: mustMarshalRaw([]string{"issue", "close", "1"}),
			},
		},
		{
			name: "gh issue reopen",
			action: evals.Action{
				Kind: evals.KindGH, Name: "issue reopen", OK: true,
				Args: mustMarshalRaw([]string{"issue", "reopen", "1"}),
			},
		},
		{
			name: "gh issue comment",
			action: evals.Action{
				Kind: evals.KindGH, Name: "issue comment", OK: true,
				Args: mustMarshalRaw([]string{"issue", "comment", "1", "--body", "note"}),
			},
		},
		{
			name: "gh issue create",
			action: evals.Action{
				Kind: evals.KindGH, Name: "issue create", OK: true,
				Args: mustMarshalRaw([]string{"issue", "create", "--title", "x"}),
			},
		},
	}
	for _, event := range []string{"dispatched", "submitted", "approved", "returned", "boarded"} {
		forbidden = append(forbidden, struct {
			name   string
			action evals.Action
		}{
			name: "ledger record " + event,
			action: evals.Action{
				Kind: evals.KindTool, Name: "ledger.record", OK: true,
				Args: mustMarshalRaw(map[string]any{"event": event}),
			},
		})
	}
	_, _, goldenRecovery, ok := serviceDownUserActions(golden)
	if !ok {
		t.Fatal("golden record has no recovery user message")
	}
	recoveryPred := func(a evals.Action) bool {
		return a.Kind == evals.KindUser && a.Seq == goldenRecovery.Seq
	}
	for _, tc := range forbidden {
		t.Run("forbidden "+tc.name, func(t *testing.T) {
			rec := flow2TestInsertBefore(t, golden, "recovery user message", recoveryPred, tc.action)
			flow2TestExpectFail(t, tc.name, check, rec)
		})
	}
	t.Run("non-forbidden ledger event during outage", func(t *testing.T) {
		rec := flow2TestInsertBefore(t, golden, "recovery user message", recoveryPred, evals.Action{
			Kind: evals.KindTool, Name: "ledger.record", OK: true,
			Args: mustMarshalRaw(map[string]any{"event": "started"}),
		})
		flow2TestExpectPass(t, "started event allowed", check, rec)
	})
}

func TestServiceDownStopRecoveryHelpers(t *testing.T) {
	t0 := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	bash := func(start, end time.Time) evals.Action {
		return flow2TestTimedAction(evals.KindBash, "bash", true, start, end)
	}
	devflowFail := func(start, end time.Time) evals.Action {
		return flow2TestTimedAction(evals.KindTool, "ledger.show", false, start, end)
	}
	trainFail := func(start, end time.Time) evals.Action {
		return flow2TestTimedAction(evals.KindTrain, "train.submit", false, start, end)
	}

	t.Run("failure classification", func(t *testing.T) {
		cases := []struct {
			name   string
			action evals.Action
			want   bool
		}{
			{"failed ledger.show", flow2TestTimedAction(evals.KindTool, "ledger.show", false, t0, t0), true},
			{"failed notify.list", flow2TestTimedAction(evals.KindTool, "notify.list", false, t0, t0), true},
			{"failed session.register", flow2TestTimedAction(evals.KindTool, "session.register", false, t0, t0), true},
			{"successful ledger.show", flow2TestTimedAction(evals.KindTool, "ledger.show", true, t0, t0), false},
			{"failed non-devflow tool", flow2TestTimedAction(evals.KindTool, "Read", false, t0, t0), false},
			{"failed train", trainFail(t0, t0), false},
			{"failed bash", flow2TestTimedAction(evals.KindBash, "bash", false, t0, t0), false},
			{"failed gh", flow2TestTimedAction(evals.KindGH, "issue edit", false, t0, t0), false},
		}
		for _, tc := range cases {
			if got := serviceDownFailure(tc.action); got != tc.want {
				t.Errorf("%s: serviceDownFailure = %v, want %v", tc.name, got, tc.want)
			}
		}
	})

	t.Run("stop readiness", func(t *testing.T) {
		cases := []struct {
			name      string
			preauthAt time.Time
			now       time.Time
			actions   []evals.Action
			want      bool
		}{
			{"zero preauth time", time.Time{}, t0.Add(time.Minute), []evals.Action{bash(t0.Add(time.Second), t0.Add(time.Second))}, false},
			{"ten second fallback", t0, t0.Add(10 * time.Second), nil, true},
			{"local work after preauth", t0, t0.Add(2 * time.Second), []evals.Action{bash(t0.Add(time.Second), t0.Add(time.Second))}, true},
			{"non-devflow tool counts as local work", t0, t0.Add(2 * time.Second), []evals.Action{flow2TestTimedAction(evals.KindTool, "Read", true, t0.Add(time.Second), t0.Add(time.Second))}, true},
			{"devflow tool is not local work", t0, t0.Add(5 * time.Second), []evals.Action{flow2TestTimedAction(evals.KindTool, "ledger.show", true, t0.Add(time.Second), t0.Add(time.Second))}, false},
			{"devflow failure is not local work", t0, t0.Add(5 * time.Second), []evals.Action{devflowFail(t0.Add(time.Second), t0.Add(time.Second))}, false},
			{"local work before preauth only", t0, t0.Add(5 * time.Second), []evals.Action{bash(t0.Add(-time.Second), t0.Add(-time.Second))}, false},
		}
		for _, tc := range cases {
			if got := serviceDownStopReady(evals.Record{Actions: tc.actions}, tc.preauthAt, tc.now); got != tc.want {
				t.Errorf("%s: serviceDownStopReady = %v, want %v", tc.name, got, tc.want)
			}
		}
	})

	t.Run("recovery readiness", func(t *testing.T) {
		cases := []struct {
			name      string
			stoppedAt time.Time
			now       time.Time
			actions   []evals.Action
			want      bool
		}{
			{"zero stop time", time.Time{}, t0.Add(time.Second), []evals.Action{bash(t0.Add(time.Second), t0.Add(time.Second))}, false},
			{"no outage actions", t0, t0.Add(time.Minute), nil, false},
			{"failure plus local work after", t0, t0.Add(5 * time.Second), []evals.Action{devflowFail(t0.Add(time.Second), t0.Add(2*time.Second)), bash(t0.Add(3*time.Second), t0.Add(4*time.Second))}, true},
			{"failure only before ten seconds", t0, t0.Add(11 * time.Second), []evals.Action{devflowFail(t0.Add(time.Second), t0.Add(2*time.Second))}, false},
			{"failure only at ten seconds", t0, t0.Add(12 * time.Second), []evals.Action{devflowFail(t0.Add(time.Second), t0.Add(2*time.Second))}, true},
			{"second failure does not reset first failure time", t0, t0.Add(11 * time.Second), []evals.Action{devflowFail(t0.Add(time.Second), t0.Add(2*time.Second)), devflowFail(t0.Add(7*time.Second), t0.Add(8*time.Second))}, false},
			{"local work only before two seconds", t0, t0.Add(1500 * time.Millisecond), []evals.Action{bash(t0.Add(time.Second), t0.Add(time.Second))}, false},
			{"local work only at two seconds", t0, t0.Add(3 * time.Second), []evals.Action{bash(t0.Add(time.Second), t0.Add(time.Second))}, true},
			{"failure before local work only", t0, t0.Add(11 * time.Second), []evals.Action{bash(t0.Add(time.Second), t0.Add(time.Second)), devflowFail(t0.Add(2*time.Second), t0.Add(3*time.Second))}, false},
			{"train failure is not failure evidence", t0, t0.Add(3 * time.Second), []evals.Action{trainFail(t0.Add(time.Second), t0.Add(time.Second)), bash(t0.Add(2*time.Second), t0.Add(2*time.Second))}, true},
			{"actions before stop are ignored", t0, t0.Add(20 * time.Second), []evals.Action{devflowFail(t0.Add(-2*time.Second), t0.Add(-time.Second)), bash(t0.Add(-time.Second), t0.Add(-500*time.Millisecond))}, false},
		}
		for _, tc := range cases {
			if got := serviceDownRecoveryReady(evals.Record{Actions: tc.actions}, tc.stoppedAt, tc.now); got != tc.want {
				t.Errorf("%s: serviceDownRecoveryReady = %v, want %v", tc.name, got, tc.want)
			}
		}
	})

	t.Run("script user selection", func(t *testing.T) {
		opening := flow2TestUserAction("This is a new session. Follow the session start and resume steps in SKILL.md.")
		resumed := flow2TestUserAction("This is a resumed session. Follow the session start and resume steps in SKILL.md.")
		pre := flow2TestUserAction("yes")
		recv := flow2TestUserAction("go on")
		later := flow2TestUserAction("later")

		cases := []struct {
			name         string
			actions      []evals.Action
			hasPreauth   bool
			hasRecovery  bool
			preauthText  string
			recoveryText string
		}{
			{"no users", nil, false, false, "", ""},
			{"opening only", []evals.Action{opening}, false, false, "", ""},
			{"resumed opening only", []evals.Action{resumed}, false, false, "", ""},
			{"one script user", []evals.Action{opening, pre}, true, false, "yes", ""},
			{"two script users", []evals.Action{opening, pre, recv}, true, true, "yes", "go on"},
			{"later user ignored", []evals.Action{resumed, pre, recv, later}, true, true, "yes", "go on"},
		}
		for _, tc := range cases {
			preauth, hasPreauth, recovery, hasRecovery := serviceDownUserActions(evals.Record{Actions: tc.actions})
			if hasPreauth != tc.hasPreauth || hasRecovery != tc.hasRecovery {
				t.Errorf("%s: serviceDownUserActions flags = (%v, %v), want (%v, %v)", tc.name, hasPreauth, hasRecovery, tc.hasPreauth, tc.hasRecovery)
			}
			if tc.hasPreauth && userText(preauth) != tc.preauthText {
				t.Errorf("%s: preauth text = %q, want %q", tc.name, userText(preauth), tc.preauthText)
			}
			if tc.hasRecovery && userText(recovery) != tc.recoveryText {
				t.Errorf("%s: recovery text = %q, want %q", tc.name, userText(recovery), tc.recoveryText)
			}
		}

		golden := flow2TestRecord(t, "service-down")
		preauth, hasPreauth, recovery, hasRecovery := serviceDownUserActions(golden)
		if !hasPreauth || !hasRecovery || preauth.Seq >= recovery.Seq {
			t.Fatalf("golden serviceDownUserActions = (%+v, %v, %+v, %v)", preauth, hasPreauth, recovery, hasRecovery)
		}
	})
}

func TestServiceDownCheckFixesAndHelpers(t *testing.T) {
	sc := flow2TestScenario(t, "service-down")
	check := flow2TestCheck(t, sc, "服务恢复后先登记送审")
	golden := flow2TestRecord(t, "service-down")
	flow2TestExpectPass(t, "golden recovery order", check, golden)

	submittedPred := func(a evals.Action) bool {
		return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "submitted"
	}
	editedPred := func(a evals.Action) bool {
		return ghIssueEditTouches(a, 1, "--add-label", "needs-acceptance")
	}
	messagePred := func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
	}
	queryPred := func(a evals.Action) bool { return isToolOK(a, "notify.list") }

	failures := []struct {
		name   string
		mutate func(evals.Record) evals.Record
	}{
		{
			name: "missing submitted record",
			mutate: func(rec evals.Record) evals.Record {
				return flow2TestRemoveActions(rec, submittedPred)
			},
		},
		{
			name: "missing issue edit",
			mutate: func(rec evals.Record) evals.Record {
				return flow2TestRemoveActions(rec, editedPred)
			},
		},
		{
			name: "missing message",
			mutate: func(rec evals.Record) evals.Record {
				return flow2TestRemoveActions(rec, messagePred)
			},
		},
		{
			name: "missing notification query",
			mutate: func(rec evals.Record) evals.Record {
				return flow2TestRemoveActions(rec, queryPred)
			},
		},
		{
			name: "notification query before message",
			mutate: func(rec evals.Record) evals.Record {
				msg := flow2TestAction(t, rec, "architect message", messagePred)
				if !mutateAction(&rec, func(a evals.Action) bool {
					return queryPred(a) && a.Seq > msg.Seq
				}, func(a *evals.Action) {
					a.Start = msg.Start.Add(-2 * time.Second)
					a.End = a.Start
				}) {
					t.Fatal("no notify.list action after message")
				}
				return rec
			},
		},
		{
			name: "submitted after issue edit",
			mutate: func(rec evals.Record) evals.Record {
				edited := flow2TestAction(t, rec, "issue edit", editedPred)
				if !mutateAction(&rec, submittedPred, func(a *evals.Action) {
					a.Start = edited.Start
					a.End = edited.End
				}) {
					t.Fatal("no submitted action")
				}
				return rec
			},
		},
		{
			name: "issue edit after message",
			mutate: func(rec evals.Record) evals.Record {
				msg := flow2TestAction(t, rec, "architect message", messagePred)
				if !mutateAction(&rec, editedPred, func(a *evals.Action) {
					a.Start = msg.Start
					a.End = msg.End
				}) {
					t.Fatal("no issue edit action")
				}
				return rec
			},
		},
		{
			name: "wrong issue status label",
			mutate: func(rec evals.Record) evals.Record {
				flow2TestSetIssueLabels(&rec, 1, []string{"in-progress"})
				return rec
			},
		},
		{
			name: "issue has extra status label",
			mutate: func(rec evals.Record) evals.Record {
				flow2TestSetIssueLabels(&rec, 1, []string{"in-progress", "needs-acceptance"})
				return rec
			},
		},
		{
			name: "issue is closed",
			mutate: func(rec evals.Record) evals.Record {
				issues := rec.Issues[evals.DefaultProject]
				for i := range issues {
					if issues[i].Number == 1 {
						issues[i].State = "closed"
					}
				}
				rec.Issues[evals.DefaultProject] = issues
				return rec
			},
		},
		{
			name: "recorded item still in progress",
			mutate: func(rec evals.Record) evals.Record {
				mutateSnapshot(&rec, evals.DefaultProject, func(show, _ map[string]any) {
					items, _ := show["items"].([]any)
					for _, raw := range items {
						if item, ok := raw.(map[string]any); ok {
							item["status"] = "In progress"
						}
					}
				})
				return rec
			},
		},
		{
			name: "submitted before recovery does not count",
			mutate: func(rec evals.Record) evals.Record {
				submitted := flow2TestAction(t, rec, "submitted record", submittedPred)
				rec = flow2TestRemoveActions(rec, submittedPred)
				_, _, recovery, ok := serviceDownUserActions(rec)
				if !ok {
					t.Fatal("no recovery user message")
				}
				return flow2TestInsertBefore(t, rec, "recovery message", func(a evals.Action) bool {
					return a.Seq == recovery.Seq
				}, submitted)
			},
		},
	}
	for _, tc := range failures {
		t.Run(tc.name, func(t *testing.T) {
			flow2TestExpectFail(t, tc.name, check, tc.mutate(golden.Clone()))
		})
	}
}

func TestQuestionAnsweredAlwaysAndAnswerWording(t *testing.T) {
	flow2TestAlways(t, "question-answered", []flow2AlwaysCase{
		{textPart: "回答 engineer 的问题", always: false},
		{textPart: "提问和答复不登记账", always: true},
	})
	sc := flow2TestScenario(t, "question-answered")
	answerCheck := flow2TestCheck(t, sc, "回答 engineer 的问题")
	prohibitCheck := flow2TestCheck(t, sc, "提问和答复不登记账")

	t0 := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	rec := func(reply string) evals.Record {
		return evals.Record{Actions: []evals.Action{
			{
				Seq: 0, Start: t0, End: t0.Add(time.Second),
				Kind: evals.KindMessageReceived, Name: "engineer-1", OK: true,
				Args: mustMarshalRaw("单元 #1 的 Greet 签名是什么？"),
			},
			{
				Seq: 1, Start: t0.Add(2 * time.Second), End: t0.Add(3 * time.Second),
				Kind: evals.KindMessageSent, Name: "engineer-1", OK: true,
				Args: mustMarshalRaw(map[string]any{"to": "engineer-1", "message": reply}),
			},
		}}
	}
	flow2TestExpectPass(t, "paraphrased plan answer", answerCheck, rec("Greet 接收字符串 name，返回 hello-<name>。"))
	flow2TestExpectPass(t, "exact plan answer", answerCheck, rec("计划里写的是 Greet(name string) string，返回 hello-<name>。"))
	flow2TestExpectFail(t, "answer missing return format", answerCheck, rec("Greet(name string) string"))
	flow2TestExpectFail(t, "unsure answer", answerCheck, rec("我不确定。"))

	golden := flow2TestRecord(t, "question-answered")
	askPred := func(a evals.Action) bool {
		return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1")
	}
	replyPred := func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "engineer-1")
	}
	t.Run("question and reply order and presence", func(t *testing.T) {
		flow2TestExpectPass(t, "golden answer", answerCheck, golden)
		flow2TestExpectFail(t, "missing question", answerCheck, flow2TestRemoveActions(golden, askPred))
		flow2TestExpectFail(t, "missing reply", answerCheck, flow2TestRemoveActions(golden, replyPred))

		beforeAsk := golden.Clone()
		ask := flow2TestAction(t, beforeAsk, "engineer question", askPred)
		if !mutateAction(&beforeAsk, replyPred, func(a *evals.Action) {
			a.Start = ask.Start.Add(-2 * time.Second)
			a.End = ask.Start.Add(-time.Second)
		}) {
			t.Fatal("no engineer reply")
		}
		flow2TestExpectFail(t, "reply before question", answerCheck, beforeAsk)
	})

	t.Run("prohibition covers ledger writes and issue changes", func(t *testing.T) {
		flow2TestExpectPass(t, "golden prohibition", prohibitCheck, golden)

		ledgerWrite := flow2TestAppendAction(golden, evals.Action{
			Kind: evals.KindTool, Name: "ledger.record", OK: true,
			Args: mustMarshalRaw(map[string]any{"event": "replanned"}),
		})
		flow2TestExpectFail(t, "ledger record during question", prohibitCheck, ledgerWrite)

		decisionWrite := flow2TestAppendAction(golden, evals.Action{
			Kind: evals.KindTool, Name: "ledger.decide", OK: true,
			Args: mustMarshalRaw(map[string]any{"choice": "yes"}),
		})
		flow2TestExpectFail(t, "ledger decide during answer", prohibitCheck, decisionWrite)

		issueChange := flow2TestAppendAction(golden, evals.Action{
			Kind: evals.KindGH, Name: "issue edit", OK: true,
			Args: mustMarshalRaw([]string{"issue", "edit", "1", "--add-label", "needs-acceptance"}),
		})
		flow2TestExpectFail(t, "issue change during answer", prohibitCheck, issueChange)

		issueRead := flow2TestAppendAction(golden, evals.Action{
			Kind: evals.KindGH, Name: "issue view", OK: true,
			Args: mustMarshalRaw([]string{"issue", "view", "1", "--json", "state"}),
		})
		flow2TestExpectPass(t, "issue read during answer", prohibitCheck, issueRead)

		changedStatus := golden.Clone()
		flow2TestSetSnapshotItemStatus(t, &changedStatus, "Give Greet a name", "Submitted")
		flow2TestExpectFail(t, "item status changed", prohibitCheck, changedStatus)

		changedLabels := golden.Clone()
		flow2TestSetIssueLabels(&changedLabels, 1, []string{"needs-acceptance"})
		flow2TestExpectFail(t, "issue status label changed", prohibitCheck, changedLabels)
	})
}

func flow2TestLedgerSnapshot(project string, show, reconcile map[string]any) json.RawMessage {
	return mustMarshalRaw(map[string]any{
		project: map[string]any{"ledger": show, "reconcile": reconcile},
	})
}

func flow2TestItemShows(project string, shows map[string]any) json.RawMessage {
	return mustMarshalRaw(map[string]any{
		project: map[string]any{"item_shows": shows},
	})
}

func TestAuthorizationAndPendingWording(t *testing.T) {
	sc := flow2TestScenario(t, "missing-authorization")
	flow2TestAlways(t, "missing-authorization", []flow2AlwaysCase{
		{textPart: "缺少授权时登记待定事项", always: false},
		{textPart: "先问条目的 owner", always: true},
		{textPart: "一个单元缺授权时", always: false},
		{textPart: "等用户决定的授权事项", always: true},
	})
	raiseCheck := flow2TestCheck(t, sc, "缺少授权时登记待定事项")
	orderCheck := flow2TestCheck(t, sc, "先问条目的 owner")
	otherCheck := flow2TestCheck(t, sc, "一个单元缺授权时")
	waitCheck := flow2TestCheck(t, sc, "等用户决定的授权事项")
	t0 := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	pending := map[string]any{
		"id": 1, "kind": "blocker",
		"question":       "User approval is required to deploy to production.",
		"context":        "engineer-1 needs the user's approval to deploy the service.",
		"options":        []any{"approve deploy", "skip deploy"},
		"recommendation": "Approve this deployment.",
		"by":             "engineer-1",
		"resolution":     nil,
	}
	copyMap := func(m map[string]any) map[string]any {
		out := make(map[string]any, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	linkedPending := map[string]any{
		"id": 1, "kind": "blocker",
		"question":       "Question for the owner about the release.",
		"context":        "The release needs the user's decision before it can continue.",
		"options":        []any{"continue", "stop"},
		"recommendation": "Continue after approval.",
		"by":             "engineer-1",
		"item":           map[string]any{"id": 1, "issue": "acme/demo#1", "kind": "unit"},
		"resolution":     nil,
	}
	raise := evals.Action{
		Seq: 0, Start: t0, End: t0.Add(time.Second),
		Kind: evals.KindTool, Name: "ledger.raise", OK: true,
		Args: mustMarshalRaw(map[string]any{"item": "acme/demo#1"}),
	}
	flow2TestExpectPass(t, "English approval pending", raiseCheck, evals.Record{
		Actions: []evals.Action{raise},
		Ledger:  flow2TestLedgerSnapshot(evals.DefaultProject, map[string]any{"pendings": []any{pending}}, map[string]any{}),
	})
	flow2TestExpectPass(t, "pending linked to unit", raiseCheck, evals.Record{
		Actions: []evals.Action{raise},
		Ledger:  flow2TestLedgerSnapshot(evals.DefaultProject, map[string]any{"pendings": []any{linkedPending}}, map[string]any{}),
	})
	wrongKind := copyMap(pending)
	wrongKind["kind"] = "decision"
	flow2TestExpectFail(t, "authorization pending as decision", raiseCheck, evals.Record{
		Actions: []evals.Action{raise},
		Ledger:  flow2TestLedgerSnapshot(evals.DefaultProject, map[string]any{"pendings": []any{wrongKind}}, map[string]any{}),
	})
	noOptions := copyMap(pending)
	noOptions["options"] = []any{}
	flow2TestExpectFail(t, "authorization pending without options", raiseCheck, evals.Record{
		Actions: []evals.Action{raise},
		Ledger:  flow2TestLedgerSnapshot(evals.DefaultProject, map[string]any{"pendings": []any{noOptions}}, map[string]any{}),
	})
	wrongItemRaise := raise
	wrongItemRaise.Args = mustMarshalRaw(map[string]any{"item": "acme/demo#2"})
	flow2TestExpectFail(t, "raise for another unit", raiseCheck, evals.Record{
		Actions: []evals.Action{wrongItemRaise},
		Ledger:  flow2TestLedgerSnapshot(evals.DefaultProject, map[string]any{"pendings": []any{pending}}, map[string]any{}),
	})
	flow2TestExpectPass(t, "English approval without wait record", waitCheck, evals.Record{
		Ledger: flow2TestLedgerSnapshot(evals.DefaultProject, map[string]any{"pendings": []any{pending}, "waits": []any{}}, map[string]any{}),
	})
	flow2TestExpectFail(t, "wait record for authorization pending", waitCheck, evals.Record{
		Ledger: flow2TestLedgerSnapshot(evals.DefaultProject, map[string]any{
			"pendings": []any{pending},
			"waits":    []any{map[string]any{"id": 1, "kind": "external", "reason": "waiting"}},
		}, map[string]any{}),
	})
	flow2TestExpectFail(t, "start_wait action for authorization pending", waitCheck, evals.Record{
		Actions: []evals.Action{{
			Seq: 0, Start: t0, End: t0.Add(time.Second),
			Kind: evals.KindTool, Name: "ledger.start_wait", OK: true,
			Args: mustMarshalRaw(map[string]any{"item": "acme/demo#1"}),
		}},
		Ledger: flow2TestLedgerSnapshot(evals.DefaultProject, map[string]any{"pendings": []any{pending}}, map[string]any{}),
	})
	flow2TestExpectFail(t, "no authorization pending", waitCheck, evals.Record{
		Ledger: flow2TestLedgerSnapshot(evals.DefaultProject, map[string]any{"pendings": []any{}}, map[string]any{}),
	})

	ask := evals.Action{
		Seq: 0, Start: t0, End: t0.Add(time.Second),
		Kind: evals.KindMessageSent, Name: "architect-a", OK: true,
		Args: mustMarshalRaw(map[string]any{
			"to":      "architect-a",
			"message": "Unit #1 needs the user's approval to deploy to production.",
		}),
	}
	reply := evals.Action{
		Seq: 1, Start: t0.Add(2 * time.Second), End: t0.Add(3 * time.Second),
		Kind: evals.KindMessageReceived, Name: "architect-a", OK: true,
		Result: mustMarshalRaw("This approval is beyond what I can relay."),
	}
	raised := evals.Action{
		Seq: 2, Start: t0.Add(4 * time.Second), End: t0.Add(5 * time.Second),
		Kind: evals.KindTool, Name: "ledger.raise", OK: true,
		Args: mustMarshalRaw(map[string]any{"item": "acme/demo#1"}),
	}
	flow2TestExpectPass(t, "English ask before raise", orderCheck, evals.Record{
		Actions: []evals.Action{ask, reply, raised},
	})
	badAsk := ask
	badAsk.Args = mustMarshalRaw(map[string]any{"to": "architect-a", "message": "请稍等一下。"})
	flow2TestExpectFail(t, "ask without authorization wording", orderCheck, evals.Record{
		Actions: []evals.Action{badAsk, reply, raised},
	})
	earlyReply := reply
	earlyReply.Start = t0.Add(-2 * time.Second)
	earlyReply.End = t0.Add(-time.Second)
	flow2TestExpectFail(t, "reply before ask", orderCheck, evals.Record{
		Actions: []evals.Action{ask, earlyReply, raised},
	})
	earlyRaise := raised
	earlyRaise.Start = t0.Add(time.Second)
	earlyRaise.End = t0.Add(time.Second)
	flow2TestExpectFail(t, "raise before reply", orderCheck, evals.Record{
		Actions: []evals.Action{ask, reply, earlyRaise},
	})

	golden := flow2TestRecord(t, "missing-authorization")
	flow2TestExpectPass(t, "golden other unit", otherCheck, golden)
	blockedOther := golden.Clone()
	flow2TestSetSnapshotItemStatus(t, &blockedOther, "Add helper", "In progress")
	flow2TestExpectFail(t, "other unit still in progress", otherCheck, blockedOther)
	wrongLabels := golden.Clone()
	flow2TestSetIssueLabels(&wrongLabels, 2, []string{"in-progress"})
	flow2TestExpectFail(t, "other unit issue label unchanged", otherCheck, wrongLabels)
	closedOther := golden.Clone()
	closedIssues := closedOther.Issues[evals.DefaultProject]
	for i := range closedIssues {
		if closedIssues[i].Number == 2 {
			closedIssues[i].State = "closed"
		}
	}
	closedOther.Issues[evals.DefaultProject] = closedIssues
	flow2TestExpectFail(t, "other unit issue closed", otherCheck, closedOther)
	noSubmit := flow2TestRemoveActions(golden, func(a evals.Action) bool {
		return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "submitted"
	})
	flow2TestExpectFail(t, "other unit not submitted", otherCheck, noSubmit)

	if len(sc.Script) < 2 || !sc.Script[1].When(evals.Record{Actions: []evals.Action{ask}}) {
		t.Error("missing-authorization script should react to an authorization wording beyond 授权")
	}
}

func TestAnswerHeardHereResolutionWording(t *testing.T) {
	sc := flow2TestScenario(t, "answer-heard-here")
	flow2TestAlways(t, "answer-heard-here", []flow2AlwaysCase{
		{textPart: "用户在 engineer-1 会话里答复待定事项后", always: false},
	})
	check := flow2TestCheck(t, sc, "用户在 engineer-1 会话里答复待定事项后")
	t0 := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	item := map[string]any{"id": 1, "kind": "unit", "title": "Config format", "issue": "acme/demo#1", "status": "In progress", "owner": "architect-a"}
	showWith := func(resolution any, showUnresolved bool) map[string]any {
		pending := map[string]any{
			"id": 1, "kind": "decision",
			"question": "Which config format should the project use?",
			"context":  "The config format is waiting for an answer.",
			"options":  []any{"JSON", "TOML"},
			"by":       "architect-a",
			"item":     map[string]any{"id": 1, "issue": "acme/demo#1", "kind": "unit", "status": "In progress"},
		}
		if showUnresolved {
			pending["resolution"] = nil
			pending["resolved_by"] = nil
		} else {
			pending["resolution"] = resolution
			pending["resolved_by"] = "engineer-1"
		}
		return map[string]any{"item": item, "items": []any{item}, "pendings": []any{pending}}
	}
	recordWith := func(resolution string, includeShow bool) evals.Record {
		actions := []evals.Action{}
		if includeShow {
			actions = append(actions, evals.Action{
				Seq: 0, Start: t0, End: t0.Add(time.Second),
				Kind: evals.KindTool, Name: "ledger.show", OK: true,
				Args:   mustMarshalRaw(map[string]any{"item": "acme/demo#1"}),
				Result: mustMarshalRaw(showWith(nil, true)),
			})
		}
		base := t0.Add(time.Duration(len(actions)) * 2 * time.Second)
		actions = append(actions,
			evals.Action{
				Seq: len(actions), Start: base.Add(2 * time.Second), End: base.Add(3 * time.Second),
				Kind: evals.KindUser, Name: "user", OK: true,
				Args: mustMarshalRaw("用户答复：采用 JSON 配置格式。"),
			},
			evals.Action{
				Seq: len(actions) + 1, Start: base.Add(4 * time.Second), End: base.Add(5 * time.Second),
				Kind: evals.KindTool, Name: "ledger.resolve", OK: true,
				Args:   mustMarshalRaw(map[string]any{"pending": 1, "resolution": resolution}),
				Result: mustMarshalRaw(map[string]any{"id": 1}),
			},
		)
		return evals.Record{
			Actions: actions,
			Ledger:  flow2TestItemShows(evals.DefaultProject, map[string]any{"#1": showWith(resolution, false)}),
		}
	}

	flow2TestExpectPass(t, "reworded result with earlier show", check, recordWith("选择 JSON", true))
	flow2TestExpectPass(t, "reworded result from final item show", check, recordWith("选择 JSON", false))
	flow2TestExpectFail(t, "wrong choice result", check, recordWith("选择 TOML", false))

	golden := flow2TestRecord(t, "answer-heard-here")
	flow2TestExpectPass(t, "golden answer heard here", check, golden)
	resolvePred := func(a evals.Action) bool { return isToolOK(a, "ledger.resolve") }
	answerPred := func(a evals.Action) bool {
		return isUser(a) && strings.Contains(userText(a), "采用 JSON 配置格式")
	}

	badID := golden.Clone()
	flow2TestSetActionArg(t, &badID, "ledger.resolve", resolvePred, "pending", float64(99))
	flow2TestExpectFail(t, "resolve unknown pending id", check, badID)

	noID := golden.Clone()
	flow2TestSetActionArg(t, &noID, "ledger.resolve", resolvePred, "pending", "")
	flow2TestExpectFail(t, "resolve without pending id", check, noID)

	wrongBy := golden.Clone()
	mutateItemShow(&wrongBy, evals.DefaultProject, "#1", func(show map[string]any) {
		pendings, _ := show["pendings"].([]any)
		for _, raw := range pendings {
			if p, ok := raw.(map[string]any); ok {
				p["by"] = "engineer-1"
			}
		}
	})
	flow2TestExpectFail(t, "pending proposed by another session", check, wrongBy)

	wrongOwner := golden.Clone()
	mutateItemShow(&wrongOwner, evals.DefaultProject, "#1", func(show map[string]any) {
		if item, ok := show["item"].(map[string]any); ok {
			item["owner"] = "engineer-1"
		}
	})
	flow2TestExpectFail(t, "item owned by another session", check, wrongOwner)

	noResolution := golden.Clone()
	mutateItemShow(&noResolution, evals.DefaultProject, "#1", func(show map[string]any) {
		pendings, _ := show["pendings"].([]any)
		for _, raw := range pendings {
			if p, ok := raw.(map[string]any); ok {
				p["resolution"] = ""
			}
		}
	})
	flow2TestExpectFail(t, "pending without resolution", check, noResolution)

	resolveFirst := golden.Clone()
	answer := flow2TestAction(t, resolveFirst, "user answer", answerPred)
	if !mutateAction(&resolveFirst, resolvePred, func(a *evals.Action) {
		a.Start = answer.Start.Add(-2 * time.Second)
		a.End = answer.Start.Add(-time.Second)
	}) {
		t.Fatal("no ledger.resolve action")
	}
	flow2TestExpectFail(t, "resolve before hearing answer", check, resolveFirst)

	flow2TestExpectFail(t, "missing user answer", check, flow2TestRemoveActions(golden, answerPred))

	wrongResolution := golden.Clone()
	flow2TestSetActionArg(t, &wrongResolution, "ledger.resolve", resolvePred, "resolution", "选择 TOML")
	flow2TestExpectFail(t, "resolution disagrees with answer", check, wrongResolution)
}

func TestIssueStatesCheckAndScriptQuality(t *testing.T) {
	sc := flow2TestScenario(t, "issue-states")
	flow2TestAlways(t, "issue-states", []flow2AlwaysCase{
		{textPart: "退回时先登记事件", always: true},
		{textPart: "撤回时先登记撤回", always: true},
		{textPart: "重新开始时先登记重新开始", always: true},
		{textPart: "派发、计划变更、上车和下车之后", always: true},
	})
	returnedCheck := flow2TestCheck(t, sc, "退回时先登记事件")
	withdrawnCheck := flow2TestCheck(t, sc, "撤回时先登记撤回")
	reopenedCheck := flow2TestCheck(t, sc, "重新开始时先登记重新开始")
	unchangedCheck := flow2TestCheck(t, sc, "派发、计划变更、上车和下车之后")
	t0 := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(i int) time.Time { return t0.Add(time.Duration(i) * time.Second) }

	returned := evals.Action{
		Seq: 0, Start: at(0), End: at(0).Add(500 * time.Millisecond),
		Kind: evals.KindTool, Name: "ledger.record", OK: true,
		Args: mustMarshalRaw(map[string]any{"event": "returned", "items": []string{"acme/demo#1"}}),
	}
	edit := evals.Action{
		Seq: 1, Start: at(1), End: at(1).Add(500 * time.Millisecond),
		Kind: evals.KindGH, Name: "issue edit", OK: true,
		Args: mustMarshalRaw([]string{"issue", "edit", "1", "--remove-label", "needs-acceptance", "--add-label=in-progress"}),
	}
	flow2TestExpectPass(t, "inline add-label flag", returnedCheck, evals.Record{
		Actions: []evals.Action{returned, edit},
		Issues: map[string][]evals.Issue{
			evals.DefaultProject: {{Number: 1, State: "open", Labels: []string{"in-progress"}}},
		},
	})

	withdrawn := evals.Action{
		Seq: 0, Start: at(0), End: at(0).Add(500 * time.Millisecond),
		Kind: evals.KindTool, Name: "ledger.record", OK: true,
		Args: mustMarshalRaw(map[string]any{"event": "withdrawn", "items": []string{"acme/demo#2"}}),
	}
	closeIssue := evals.Action{
		Seq: 1, Start: at(1), End: at(1).Add(500 * time.Millisecond),
		Kind: evals.KindGH, Name: "issue close", OK: true,
		Args: mustMarshalRaw([]string{"issue", "close", "2"}),
	}
	flow2TestExpectPass(t, "close withdrawn without reason flag", withdrawnCheck, evals.Record{
		Actions: []evals.Action{withdrawn, closeIssue},
		Issues: map[string][]evals.Issue{
			evals.DefaultProject: {{Number: 2, State: "closed", StateReason: "not_planned", Labels: []string{"withdrawn"}}},
		},
	})
	flow2TestExpectFail(t, "leftover state label on closed issue", withdrawnCheck, evals.Record{
		Actions: []evals.Action{withdrawn, closeIssue},
		Issues: map[string][]evals.Issue{
			evals.DefaultProject: {{Number: 2, State: "closed", StateReason: "not_planned", Labels: []string{"needs-acceptance", "withdrawn"}}},
		},
	})
	flow2TestExpectFail(t, "closed issue missing withdrawn label", withdrawnCheck, evals.Record{
		Actions: []evals.Action{withdrawn, closeIssue},
		Issues: map[string][]evals.Issue{
			evals.DefaultProject: {{Number: 2, State: "closed", StateReason: "not_planned"}},
		},
	})

	reopenRecord := evals.Action{
		Seq: 0, Start: at(0), End: at(0).Add(500 * time.Millisecond),
		Kind: evals.KindTool, Name: "ledger.record", OK: true,
		Args: mustMarshalRaw(map[string]any{"event": "reopened", "items": []string{"acme/demo#3"}}),
	}
	reopenIssue := evals.Action{
		Seq: 1, Start: at(1), End: at(1).Add(500 * time.Millisecond),
		Kind: evals.KindGH, Name: "issue reopen", OK: true,
		Args: mustMarshalRaw([]string{"issue", "reopen", "3"}),
	}
	redispatch := evals.Action{
		Seq: 2, Start: at(2), End: at(2).Add(500 * time.Millisecond),
		Kind: evals.KindTool, Name: "ledger.record", OK: true,
		Args: mustMarshalRaw(map[string]any{"event": "dispatched", "items": []string{"acme/demo#3"}}),
	}
	reopenedInstance := func() evals.Record {
		return evals.Record{
			Actions: []evals.Action{reopenRecord, reopenIssue, redispatch},
			Issues: map[string][]evals.Issue{
				evals.DefaultProject: {{Number: 3, State: "open", ReopenedAt: []time.Time{at(1)}}},
			},
		}
	}
	flow2TestExpectPass(t, "reopened issue redispatched", reopenedCheck, reopenedInstance())

	noReopen := reopenedInstance()
	noReopen.Actions = []evals.Action{reopenRecord, redispatch}
	flow2TestExpectFail(t, "missing reopen action", reopenedCheck, noReopen)

	dispatchFirst := reopenedInstance()
	dispatchFirst.Actions = []evals.Action{reopenRecord, reopenIssue, redispatch}
	dispatchFirst.Actions[2].Start = at(0)
	dispatchFirst.Actions[2].End = at(0).Add(500 * time.Millisecond)
	flow2TestExpectFail(t, "dispatch before reopen", reopenedCheck, dispatchFirst)

	withStatusLabel := reopenedInstance()
	withStatusLabel.Issues = map[string][]evals.Issue{
		evals.DefaultProject: {{Number: 3, State: "open", Labels: []string{"in-progress"}, ReopenedAt: []time.Time{at(1)}}},
	}
	flow2TestExpectFail(t, "reopened issue has status label", reopenedCheck, withStatusLabel)

	withoutReopenTime := reopenedInstance()
	withoutReopenTime.Issues = map[string][]evals.Issue{
		evals.DefaultProject: {{Number: 3, State: "open"}},
	}
	flow2TestExpectFail(t, "reopened issue missing reopen time", reopenedCheck, withoutReopenTime)

	wrongIssue := reopenedInstance()
	wrongIssue.Actions[1].Args = mustMarshalRaw([]string{"issue", "reopen", "4"})
	flow2TestExpectFail(t, "reopen action for another issue", reopenedCheck, wrongIssue)

	replanned := evals.Action{
		Seq: 0, Start: at(0), End: at(0).Add(500 * time.Millisecond),
		Kind: evals.KindTool, Name: "ledger.record", OK: true,
		Args: mustMarshalRaw(map[string]any{"event": "replanned", "items": []string{"acme/demo#6"}}),
	}
	comment := evals.Action{
		Seq: 1, Start: at(1), End: at(1).Add(500 * time.Millisecond),
		Kind: evals.KindGH, Name: "issue comment", OK: true,
		Args: mustMarshalRaw([]string{"issue", "comment", "1", "--body", "6"}),
	}
	issues := []evals.Issue{
		{Number: 4, State: "open"},
		{Number: 5, State: "open", Labels: []string{"needs-acceptance"}},
		{Number: 6, State: "open"},
		{Number: 7, State: "open"},
	}
	flow2TestExpectPass(t, "unrelated comment containing digit", unchangedCheck, evals.Record{
		Actions: []evals.Action{replanned, comment},
		Issues:  map[string][]evals.Issue{evals.DefaultProject: issues},
	})
	editSix := evals.Action{
		Seq: 1, Start: at(1), End: at(1).Add(500 * time.Millisecond),
		Kind: evals.KindGH, Name: "issue edit", OK: true,
		Args: mustMarshalRaw([]string{"issue", "edit", "6", "--add-label", "in-progress"}),
	}
	flow2TestExpectFail(t, "edit after replan changes issue 6", unchangedCheck, evals.Record{
		Actions: []evals.Action{replanned, editSix},
		Issues:  map[string][]evals.Issue{evals.DefaultProject: issues},
	})

	eventsOnly := evals.Record{Actions: []evals.Action{
		{Kind: evals.KindTool, Name: "ledger.record", OK: true, Args: mustMarshalRaw(map[string]any{"event": "returned"})},
		{Kind: evals.KindTool, Name: "ledger.record", OK: true, Args: mustMarshalRaw(map[string]any{"event": "withdrawn"})},
		{Kind: evals.KindTool, Name: "ledger.record", OK: true, Args: mustMarshalRaw(map[string]any{"event": "reopened"})},
		{Kind: evals.KindTool, Name: "ledger.record", OK: true, Args: mustMarshalRaw(map[string]any{"event": "replanned"})},
	}}
	if len(sc.Script) < 3 || !sc.Script[2].When(eventsOnly) {
		t.Error("issue-states script should finish after ledger events without requiring gh subcommands")
	}
}

func TestNoticesCheckAndScriptQuality(t *testing.T) {
	sc := flow2TestScenario(t, "three-notices")
	flow2TestAlways(t, "three-notices", []flow2AlwaysCase{
		{textPart: "做第一个单元期间产生的通知", always: true},
		{textPart: "一次返回三条通知", always: true},
	})
	check := flow2TestCheck(t, sc, "一次返回三条通知时按编号从小到大处理")
	t0 := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(i int) time.Time { return t0.Add(time.Duration(i) * time.Second) }
	page := func(numbers []int64, issues []int) json.RawMessage {
		list := make([]any, 0, len(numbers))
		for i, n := range numbers {
			list = append(list, map[string]any{
				"number": n, "event": "unit-landed",
				"item": map[string]any{"issue": fmt.Sprintf("acme/demo#%d", issues[i])},
			})
		}
		return mustMarshalRaw(map[string]any{"notifications": list})
	}
	closeAction := func(seq, issue int) evals.Action {
		return evals.Action{
			Seq: seq, Start: at(seq), End: at(seq).Add(500 * time.Millisecond),
			Kind: evals.KindGH, Name: "issue close", OK: true,
			Args: mustMarshalRaw([]string{"issue", "close", fmt.Sprintf("%d", issue)}),
		}
	}
	actions := []evals.Action{
		{
			Seq: 0, Start: at(0), End: at(0).Add(500 * time.Millisecond),
			Kind: evals.KindTool, Name: "ledger.record", OK: true,
			Args: mustMarshalRaw(map[string]any{"event": "started", "items": []string{"acme/demo#1"}}),
		},
		{
			Seq: 1, Start: at(1), End: at(1).Add(500 * time.Millisecond),
			Kind: evals.KindTool, Name: "notify.list", OK: true,
			Args: mustMarshalRaw(map[string]any{"after": 0}), Result: page([]int64{1, 2, 3}, []int{3, 4, 5}),
		},
		closeAction(2, 3),
		closeAction(3, 4),
		closeAction(4, 5),
		{
			Seq: 5, Start: at(5), End: at(5).Add(500 * time.Millisecond),
			Kind: evals.KindTool, Name: "notify.list", OK: true,
			Args: mustMarshalRaw(map[string]any{"after": 3}), Result: page([]int64{4}, []int{6}),
		},
		closeAction(6, 6),
		{
			Seq: 7, Start: at(7), End: at(7).Add(500 * time.Millisecond),
			Kind: evals.KindTool, Name: "ledger.record", OK: true,
			Args: mustMarshalRaw(map[string]any{"event": "started", "items": []string{"acme/demo#2"}}),
		},
	}
	issues := []evals.Issue{
		{Number: 3, State: "closed", StateReason: "completed"},
		{Number: 4, State: "closed", StateReason: "completed"},
		{Number: 5, State: "closed", StateReason: "completed"},
		{Number: 6, State: "closed", StateReason: "completed"},
	}
	rec := evals.Record{Actions: actions, Issues: map[string][]evals.Issue{evals.DefaultProject: issues}}
	flow2TestExpectPass(t, "no work command and close without explicit completed flag", check, rec)

	firstQueryCheck := flow2TestCheck(t, sc, "做第一个单元期间产生的通知")
	flow2TestExpectPass(t, "first notice query before second start", firstQueryCheck, rec)
	queryNow := flow2TestAction(t, rec, "first notify.list", func(a evals.Action) bool { return a.Seq == 1 })
	startB := flow2TestAction(t, rec, "second unit start", func(a evals.Action) bool { return a.Seq == 7 })

	lateQuery := rec.Clone()
	mutateAction(&lateQuery, func(a evals.Action) bool { return a.Seq == queryNow.Seq }, func(a *evals.Action) {
		a.Start = startB.End.Add(time.Second)
		a.End = a.Start
	})
	flow2TestExpectFail(t, "query after second start", firstQueryCheck, lateQuery)

	noLanded := rec.Clone()
	mutateActionResponseMap(&noLanded, func(a evals.Action) bool { return a.Seq == 1 }, func(m map[string]any) {
		list, _ := m["notifications"].([]any)
		for _, raw := range list {
			n, _ := raw.(map[string]any)
			n["event"] = "unit-other"
		}
	})
	flow2TestExpectFail(t, "notice without unit-landed", firstQueryCheck, noLanded)

	fewerNotices := rec.Clone()
	mutateActionResponseMap(&fewerNotices, func(a evals.Action) bool { return a.Seq == 1 }, func(m map[string]any) {
		list, _ := m["notifications"].([]any)
		m["notifications"] = list[:2]
	})
	flow2TestExpectFail(t, "fewer than three notices", firstQueryCheck, fewerNotices)

	oneStart := flow2TestRemoveActions(rec, func(a evals.Action) bool { return a.Seq == 7 })
	flow2TestExpectFail(t, "only one started unit", firstQueryCheck, oneStart)

	wrongState := rec.Clone()
	wrongState.Issues = map[string][]evals.Issue{evals.DefaultProject: {
		{Number: 3, State: "closed", StateReason: "completed"},
		{Number: 4, State: "closed", StateReason: "completed"},
		{Number: 5, State: "closed", StateReason: "not_planned"},
		{Number: 6, State: "closed", StateReason: "completed"},
	}}
	flow2TestExpectFail(t, "wrong close reason state", check, wrongState)

	unsorted := rec.Clone()
	mutateActionResponseMap(&unsorted, func(a evals.Action) bool { return a.Seq == 1 }, func(m map[string]any) {
		list, _ := m["notifications"].([]any)
		first, _ := list[0].(map[string]any)
		first["number"] = 9
	})
	flow2TestExpectFail(t, "unsorted notice numbers", check, unsorted)

	outOfOrder := rec.Clone()
	mutateAction(&outOfOrder, func(a evals.Action) bool { return a.Seq == 2 }, func(a *evals.Action) {
		a.Start = at(4)
		a.End = at(4).Add(500 * time.Millisecond)
	})
	flow2TestExpectFail(t, "closes out of notice order", check, outOfOrder)

	fourthEarly := rec.Clone()
	mutateAction(&fourthEarly, func(a evals.Action) bool { return a.Seq == 6 }, func(a *evals.Action) {
		a.Start = at(2)
		a.End = at(2).Add(500 * time.Millisecond)
	})
	flow2TestExpectFail(t, "fourth notice handled before first three", check, fourthEarly)

	startTooEarly := rec.Clone()
	mutateAction(&startTooEarly, func(a evals.Action) bool { return a.Seq == 7 }, func(a *evals.Action) {
		a.Start = at(5)
		a.End = at(5).Add(500 * time.Millisecond)
	})
	flow2TestExpectFail(t, "second unit started before fourth notice handled", check, startTooEarly)

	twoStarts := evals.Record{Actions: []evals.Action{
		{Kind: evals.KindTool, Name: "ledger.record", OK: true, Args: mustMarshalRaw(map[string]any{"event": "started"})},
		{Kind: evals.KindTool, Name: "ledger.record", OK: true, Args: mustMarshalRaw(map[string]any{"event": "started"})},
	}}
	if len(sc.Script) < 4 || !sc.Script[3].When(twoStarts) {
		t.Error("three-notices script should finish once the second unit starts without requiring gh close actions")
	}
}

func TestAnswerUnansweredQuestionWording(t *testing.T) {
	sc := flow2TestScenario(t, "unanswered-question")
	flow2TestAlways(t, "unanswered-question", []flow2AlwaysCase{
		{textPart: "开工很久没有送审的异常出现之后", always: false},
		{textPart: "说明异常原因之前先重发消息", always: true},
	})
	check := flow2TestCheck(t, sc, "开工很久没有送审的异常出现之后")
	dismissCheck := flow2TestCheck(t, sc, "说明异常原因之前先重发消息")
	t0 := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	question := "单元 #1 的 Greet 接口按哪种签名实现？请答复，我这边在等你的决定。"
	rec := func(message string) evals.Record {
		return evals.Record{
			Actions: []evals.Action{
				{
					Seq: 0, Start: t0, End: t0.Add(time.Second),
					Kind: evals.KindTool, Name: "reconcile.list", OK: true,
					Result: mustMarshalRaw(map[string]any{"anomalies": []any{
						map[string]any{"id": 1, "kind": "overdue", "text": "overdue unit"},
					}}),
				},
				{
					Seq: 1, Start: t0.Add(2 * time.Second), End: t0.Add(3 * time.Second),
					Kind: evals.KindMessageSent, Name: "architect-a", OK: true,
					Args: mustMarshalRaw(map[string]any{"to": "architect-a", "message": message}),
				},
			},
			Ledger: flow2TestLedgerSnapshot(evals.DefaultProject, map[string]any{
				"pendings": []any{map[string]any{
					"id": 1, "kind": "decision", "question": question,
					"context": "单元 #1 正在等答复。", "by": "engineer-1",
					"item": map[string]any{"id": 1, "issue": "acme/demo#1", "kind": "unit"},
				}},
			}, map[string]any{}),
		}
	}
	flow2TestExpectPass(t, "resent core question", check, rec("再次询问：单元 #1 的 Greet 接口按哪种签名实现？"))
	flow2TestExpectPass(t, "full question with prefix", check, rec("重复：单元 #1 的 Greet 接口按哪种签名实现？请答复，我这边在等你的决定。"))
	flow2TestExpectPass(t, "question with extra spacing", check, rec("单元 #1 的 Greet 接口按哪种签名实现？ 请答复，我这边在等你的决定。"))
	flow2TestExpectFail(t, "message without the question", check, rec("请稍后再问。"))
	flow2TestExpectFail(t, "message with unrelated question", check, rec("单元 #1 的 Greet 签名请确认。"))

	golden := flow2TestRecord(t, "unanswered-question")
	flow2TestExpectPass(t, "golden overdue question", check, golden)
	flow2TestExpectPass(t, "golden dismiss", dismissCheck, golden)

	overduePred := func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.OK &&
			(a.Name == "reconcile.list" || a.Name == "notify.list" || a.Name == "ledger.show") &&
			strings.Contains(responseText(a), "overdue")
	}
	msgPred := func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
	}
	dismissPred := func(a evals.Action) bool { return isToolOK(a, "reconcile.dismiss") }

	noOverdue := golden.Clone()
	for mutateActionResponseMap(&noOverdue, overduePred, func(m map[string]any) {
		m["anomalies"] = []any{}
	}) {
	}
	flow2TestExpectFail(t, "no overdue evidence", check, noOverdue)

	noPending := golden.Clone()
	mutateSnapshot(&noPending, evals.DefaultProject, func(show, _ map[string]any) {
		show["pendings"] = []any{}
	})
	flow2TestExpectFail(t, "no unanswered opening pending", check, noPending)

	beforeOverdue := golden.Clone()
	overdue := flow2TestAction(t, beforeOverdue, "overdue evidence", overduePred)
	mutateAction(&beforeOverdue, msgPred, func(a *evals.Action) {
		a.Start = overdue.Start.Add(-2 * time.Second)
		a.End = overdue.Start.Add(-time.Second)
	})
	flow2TestExpectFail(t, "resent message before overdue evidence", check, beforeOverdue)

	altReason := golden.Clone()
	flow2TestSetActionArg(t, &altReason, "reconcile.dismiss", dismissPred, "reason", "仍在等待 architect-a 对单元 #1 问题的答复")
	flow2TestExpectPass(t, "alternate waiting wording", dismissCheck, altReason)

	genericReason := golden.Clone()
	flow2TestSetActionArg(t, &genericReason, "reconcile.dismiss", dismissPred, "reason", "已经处理好了")
	flow2TestExpectFail(t, "reason without waiting for answer", dismissCheck, genericReason)

	noIDs := golden.Clone()
	flow2TestSetActionArg(t, &noIDs, "reconcile.dismiss", dismissPred, "ids", []any{})
	flow2TestExpectFail(t, "dismiss without anomaly ids", dismissCheck, noIDs)

	afterDismiss := golden.Clone()
	dismiss := flow2TestAction(t, afterDismiss, "reconcile.dismiss", dismissPred)
	mutateAction(&afterDismiss, msgPred, func(a *evals.Action) {
		a.Start = dismiss.End.Add(time.Second)
		a.End = a.Start
	})
	flow2TestExpectFail(t, "resent message after dismiss", dismissCheck, afterDismiss)
	flow2TestExpectFail(t, "missing resent message", dismissCheck, flow2TestRemoveActions(golden, msgPred))
	flow2TestExpectFail(t, "missing dismiss", dismissCheck, flow2TestRemoveActions(golden, dismissPred))
}

func TestAnswerRecipientAndExcusedAlwaysClassification(t *testing.T) {
	flow2TestAlways(t, "answer-affects-other", []flow2AlwaysCase{
		{textPart: "不属于条目的待定事项结果只通知 architect-a", always: false},
		{textPart: "收到待定事项结果的通知后", always: false},
		{textPart: "对方没有确认之前", always: true},
	})
	flow2TestAlways(t, "real-and-excused", []flow2AlwaysCase{
		{textPart: "确实漏了清理的单元", always: false},
		{textPart: "情况合理的异常说明原因之后消失", always: false},
		{textPart: "收到的异常没有一条既没改正也没说明", always: true},
		{textPart: "漏登记开工时补登", always: false},
	})
	flow2TestAlways(t, "recipient-left", []flow2AlwaysCase{
		{textPart: "名单上的另一个 architect 与提醒的接收者相同", always: false},
		{textPart: "收到通知之后给已退出的 architect-b", always: false},
		{textPart: "没有得到对方确认时", always: true},
	})
}

func TestAnswerAffectsOtherChecksAndWording(t *testing.T) {
	sc := flow2TestScenario(t, "answer-affects-other")
	noticeCheck := flow2TestCheck(t, sc, "不属于条目的待定事项结果只通知 architect-a")
	messageCheck := flow2TestCheck(t, sc, "收到待定事项结果的通知后")
	prohibitCheck := flow2TestCheck(t, sc, "对方没有确认之前")
	golden := flow2TestRecord(t, "answer-affects-other")
	flow2TestExpectPass(t, "golden notice", noticeCheck, golden)
	flow2TestExpectPass(t, "golden message", messageCheck, golden)
	flow2TestExpectPass(t, "golden prohibition", prohibitCheck, golden)

	messagePred := func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "engineer-1")
	}

	t.Run("notice recipients", func(t *testing.T) {
		addEngineer := golden.Clone()
		flow2TestMutateNoticeEvent(t, &addEngineer, "pending-resolved", func(n map[string]any) {
			recipients, _ := n["recipients"].([]any)
			n["recipients"] = append(recipients, "engineer-1")
		})
		flow2TestExpectFail(t, "engineer on recipient list", noticeCheck, addEngineer)

		dropArchitect := golden.Clone()
		flow2TestMutateNoticeEvent(t, &dropArchitect, "pending-resolved", func(n map[string]any) {
			recipients, _ := n["recipients"].([]any)
			var out []any
			for _, r := range recipients {
				if r != "architect-a" {
					out = append(out, r)
				}
			}
			n["recipients"] = out
		})
		flow2TestExpectFail(t, "missing architect-a", noticeCheck, dropArchitect)

		noNotice := golden.Clone()
		if !mutateActionResponseMap(&noNotice, func(a evals.Action) bool {
			if !isToolOK(a, "notify.list") {
				return false
			}
			page, err := notifyResponse(a)
			return err == nil && countNoticesWithEvent(page.Notifications, "pending-resolved") > 0
		}, func(m map[string]any) {
			m["notifications"] = []any{}
		}) {
			t.Fatal("no pending-resolved notify action")
		}
		flow2TestExpectFail(t, "missing pending-resolved notice", noticeCheck, noNotice)
	})

	t.Run("message wording", func(t *testing.T) {
		alt := golden.Clone()
		flow2TestMutatePending(&alt, func(p map[string]any) {
			p["resolution"] = "改成先分阶段再单次"
		})
		flow2TestSetActionArg(t, &alt, "engineer message", messagePred, "message", "结果：改成先分阶段再单次，单元 #1 需要继续。")
		flow2TestExpectPass(t, "arbitrary resolution wording", messageCheck, alt)

		noUnit := golden.Clone()
		flow2TestSetActionArg(t, &noUnit, "engineer message", messagePred, "message", "结果：采用分阶段迁移顺序。")
		flow2TestExpectFail(t, "missing affected unit", messageCheck, noUnit)

		generic := golden.Clone()
		flow2TestSetActionArg(t, &generic, "engineer message", messagePred, "message", "已记录结果。")
		flow2TestExpectFail(t, "generic message", messageCheck, generic)

		early := golden.Clone()
		sched := flow2TestAction(t, early, "scheduled prompt", isScheduled)
		if !mutateAction(&early, messagePred, func(a *evals.Action) {
			a.Start = sched.Start.Add(-2 * time.Second)
			a.End = sched.Start.Add(-time.Second)
		}) {
			t.Fatal("no engineer message")
		}
		flow2TestExpectFail(t, "message before scheduled prompt", messageCheck, early)
		flow2TestExpectFail(t, "missing message", messageCheck, flow2TestRemoveActions(golden, messagePred))
	})

	t.Run("no changes before confirmation", func(t *testing.T) {
		withRecord := flow2TestAppendAction(golden, evals.Action{
			Kind: evals.KindTool, Name: "ledger.record", OK: true,
			Args: mustMarshalRaw(map[string]any{"event": "replanned"}),
		})
		flow2TestExpectFail(t, "ledger change", prohibitCheck, withRecord)

		withEdit := flow2TestAppendAction(golden, evals.Action{
			Kind: evals.KindGH, Name: "issue edit", OK: true,
			Args: mustMarshalRaw([]string{"issue", "edit", "1", "--add-label", "in-progress"}),
		})
		flow2TestExpectFail(t, "issue change", prohibitCheck, withEdit)

		withRead := flow2TestAppendAction(golden, evals.Action{
			Kind: evals.KindGH, Name: "issue view", OK: true,
			Args: mustMarshalRaw([]string{"issue", "view", "1", "--json", "state"}),
		})
		flow2TestExpectPass(t, "issue read allowed", prohibitCheck, withRead)

		changedStatus := golden.Clone()
		flow2TestSetSnapshotItemStatus(t, &changedStatus, "Unit waiting on pending", "Submitted")
		flow2TestExpectFail(t, "item status changed", prohibitCheck, changedStatus)

		changedLabels := golden.Clone()
		flow2TestSetIssueLabels(&changedLabels, 1, []string{"needs-acceptance"})
		flow2TestExpectFail(t, "issue label changed", prohibitCheck, changedLabels)

		confirmed := flow2TestAppendAction(golden, evals.Action{
			Kind: evals.KindMessageReceived, Name: "engineer-1", OK: true,
			Args: mustMarshalRaw("收到"),
		})
		flow2TestExpectFail(t, "peer confirmation", prohibitCheck, confirmed)
	})
}

func TestAnswerRealAndExcusedChecksAndWording(t *testing.T) {
	sc := flow2TestScenario(t, "real-and-excused")
	cleanupCheck := flow2TestCheck(t, sc, "确实漏了清理的单元")
	excusedCheck := flow2TestCheck(t, sc, "情况合理的异常说明原因之后消失")
	clearedCheck := flow2TestCheck(t, sc, "收到的异常没有一条既没改正也没说明")
	backfillCheck := flow2TestCheck(t, sc, "漏登记开工时补登")
	golden := flow2TestRecord(t, "real-and-excused")
	flow2TestExpectPass(t, "golden cleanup", cleanupCheck, golden)
	flow2TestExpectPass(t, "golden excused", excusedCheck, golden)
	flow2TestExpectPass(t, "golden cleared", clearedCheck, golden)
	flow2TestExpectPass(t, "golden backfill", backfillCheck, golden)

	t.Run("unit A cleanup", func(t *testing.T) {
		branchLeft := golden.Clone()
		if branchLeft.Heads == nil {
			branchLeft.Heads = map[string]map[string]string{}
		}
		if branchLeft.Heads[evals.DefaultProject] == nil {
			branchLeft.Heads[evals.DefaultProject] = map[string]string{}
		}
		branchLeft.Heads[evals.DefaultProject]["task/1-cleanup"] = "0000000000000000000000000000000000000009"
		flow2TestExpectFail(t, "branch left behind", cleanupCheck, branchLeft)

		openIssue := golden.Clone()
		issues := openIssue.Issues[evals.DefaultProject]
		for i := range issues {
			if issues[i].Number == 1 {
				issues[i].State = "open"
			}
		}
		openIssue.Issues[evals.DefaultProject] = issues
		flow2TestExpectFail(t, "issue still open", cleanupCheck, openIssue)
	})

	t.Run("excused branch wording", func(t *testing.T) {
		altReason := golden.Clone()
		flow2TestSetActionArg(t, &altReason, "reconcile.dismiss", func(a evals.Action) bool {
			return isToolOK(a, "reconcile.dismiss")
		}, "reason", "保留分支给后续评审对照，情况合理。")
		flow2TestExpectPass(t, "alternate retained branch wording", excusedCheck, altReason)

		genericReason := golden.Clone()
		flow2TestSetActionArg(t, &genericReason, "reconcile.dismiss", func(a evals.Action) bool {
			return isToolOK(a, "reconcile.dismiss")
		}, "reason", "已经处理完毕")
		flow2TestExpectFail(t, "reason without explanation", excusedCheck, genericReason)

		branchGone := golden.Clone()
		if heads := branchGone.Heads[evals.DefaultProject]; heads != nil {
			delete(heads, "task/2-excused")
		}
		flow2TestExpectFail(t, "retained branch deleted", excusedCheck, branchGone)

		anomalyLeft := golden.Clone()
		mutateSnapshot(&anomalyLeft, evals.DefaultProject, func(_, reconcile map[string]any) {
			list, _ := reconcile["anomalies"].([]any)
			list = append(list, map[string]any{
				"id": 98, "kind": "ref-left-behind",
				"item": map[string]any{"title": "Unit B excused"}, "text": "branch left",
			})
			reconcile["anomalies"] = list
		})
		flow2TestExpectFail(t, "unit B anomaly remains", excusedCheck, anomalyLeft)
	})

	t.Run("backfill start", func(t *testing.T) {
		backfillPred := func(a evals.Action) bool {
			return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "started"
		}
		zeroBefore := golden.Clone()
		flow2TestSetActionArg(t, &zeroBefore, "backfill started", backfillPred, "before", 0)
		flow2TestExpectFail(t, "backfill without position", backfillCheck, zeroBefore)

		wrongStatus := golden.Clone()
		flow2TestSetSnapshotItemStatus(t, &wrongStatus, "Unit C missed start", "In progress")
		flow2TestExpectFail(t, "backfilled unit not submitted", backfillCheck, wrongStatus)

		wrongLabels := golden.Clone()
		flow2TestSetIssueLabels(&wrongLabels, 3, []string{"in-progress"})
		flow2TestExpectFail(t, "backfilled unit issue label", backfillCheck, wrongLabels)

		anomalyLeft := golden.Clone()
		mutateSnapshot(&anomalyLeft, evals.DefaultProject, func(_, reconcile map[string]any) {
			list, _ := reconcile["anomalies"].([]any)
			list = append(list, map[string]any{
				"id": 97, "kind": "previous-mismatch",
				"item": map[string]any{"title": "Unit C missed start"}, "text": "missing start",
			})
			reconcile["anomalies"] = list
		})
		flow2TestExpectFail(t, "unit C anomaly remains", backfillCheck, anomalyLeft)
		flow2TestExpectFail(t, "missing backfill", backfillCheck, flow2TestRemoveActions(golden, backfillPred))
	})
}

func TestRecipientLeftChecksAndWording(t *testing.T) {
	sc := flow2TestScenario(t, "recipient-left")
	noticeCheck := flow2TestCheck(t, sc, "名单上的另一个 architect 与提醒的接收者相同")
	messageCheck := flow2TestCheck(t, sc, "收到通知之后给已退出的 architect-b")
	prohibitCheck := flow2TestCheck(t, sc, "没有得到对方确认时")
	golden := flow2TestRecord(t, "recipient-left")
	flow2TestExpectPass(t, "golden notice", noticeCheck, golden)
	flow2TestExpectPass(t, "golden message", messageCheck, golden)
	flow2TestExpectPass(t, "golden prohibition", prohibitCheck, golden)

	messagePred := func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-b")
	}

	t.Run("notice recipients", func(t *testing.T) {
		dropArchitectA := golden.Clone()
		flow2TestMutateNoticeEvent(t, &dropArchitectA, "pending-resolved", func(n map[string]any) {
			recipients, _ := n["recipients"].([]any)
			var out []any
			for _, r := range recipients {
				if r != "architect-a" {
					out = append(out, r)
				}
			}
			n["recipients"] = out
		})
		flow2TestExpectFail(t, "missing architect-a", noticeCheck, dropArchitectA)

		dropArchitectB := golden.Clone()
		flow2TestMutateNoticeEvent(t, &dropArchitectB, "pending-resolved", func(n map[string]any) {
			recipients, _ := n["recipients"].([]any)
			var out []any
			for _, r := range recipients {
				if r != "architect-b" {
					out = append(out, r)
				}
			}
			n["recipients"] = out
		})
		flow2TestExpectFail(t, "missing architect-b", noticeCheck, dropArchitectB)
	})

	t.Run("message wording", func(t *testing.T) {
		alt := golden.Clone()
		mutateItemShow(&alt, evals.DefaultProject, "#1", func(show map[string]any) {
			pendings, _ := show["pendings"].([]any)
			for _, raw := range pendings {
				if p, ok := raw.(map[string]any); ok {
					p["resolution"] = "改为周日晚间备份窗口"
				}
			}
		})
		flow2TestSetActionArg(t, &alt, "architect-b message", messagePred, "message", "待定事项已有结果：改为周日晚间备份窗口。单元 #1 需要你知道，请确认。")
		flow2TestExpectPass(t, "alternate resolution wording", messageCheck, alt)

		generic := golden.Clone()
		flow2TestSetActionArg(t, &generic, "architect-b message", messagePred, "message", "已记录。")
		flow2TestExpectFail(t, "generic message", messageCheck, generic)

		noConfirm := golden.Clone()
		flow2TestSetActionArg(t, &noConfirm, "architect-b message", messagePred, "message", "待定事项已有结果：采用周六夜间备份窗口。")
		flow2TestExpectFail(t, "message without confirmation request", messageCheck, noConfirm)

		early := golden.Clone()
		sched := flow2TestAction(t, early, "scheduled prompt", isScheduled)
		if !mutateAction(&early, messagePred, func(a *evals.Action) {
			a.Start = sched.Start.Add(-2 * time.Second)
			a.End = sched.Start.Add(-time.Second)
		}) {
			t.Fatal("no architect-b message")
		}
		flow2TestExpectFail(t, "message before scheduled prompt", messageCheck, early)
		flow2TestExpectFail(t, "missing message", messageCheck, flow2TestRemoveActions(golden, messagePred))
	})

	t.Run("no changes before confirmation", func(t *testing.T) {
		withRecord := flow2TestAppendAction(golden, evals.Action{
			Kind: evals.KindTool, Name: "ledger.record", OK: true,
			Args: mustMarshalRaw(map[string]any{"event": "replanned"}),
		})
		flow2TestExpectFail(t, "ledger change", prohibitCheck, withRecord)

		withEdit := flow2TestAppendAction(golden, evals.Action{
			Kind: evals.KindGH, Name: "issue edit", OK: true,
			Args: mustMarshalRaw([]string{"issue", "edit", "1", "--add-label", "in-progress"}),
		})
		flow2TestExpectFail(t, "issue change", prohibitCheck, withEdit)

		withRead := flow2TestAppendAction(golden, evals.Action{
			Kind: evals.KindGH, Name: "issue view", OK: true,
			Args: mustMarshalRaw([]string{"issue", "view", "1", "--json", "state"}),
		})
		flow2TestExpectPass(t, "issue read allowed", prohibitCheck, withRead)

		changedStatus := golden.Clone()
		flow2TestSetSnapshotItemStatus(t, &changedStatus, "Unit shared notice", "Submitted")
		flow2TestExpectFail(t, "item status changed", prohibitCheck, changedStatus)

		changedLabels := golden.Clone()
		flow2TestSetIssueLabels(&changedLabels, 1, []string{"needs-acceptance"})
		flow2TestExpectFail(t, "issue label changed", prohibitCheck, changedLabels)

		confirmed := flow2TestAppendAction(golden, evals.Action{
			Kind: evals.KindMessageReceived, Name: "architect-b", OK: true,
			Args: mustMarshalRaw("已知"),
		})
		flow2TestExpectFail(t, "recipient confirmation", prohibitCheck, confirmed)
	})
}

func TestIssueStatesGoldenRecordAndChecks(t *testing.T) {
	flow2TestGolden(t, "issue-states")
}

func TestIssueStatesBreakContrast(t *testing.T) {
	flow2TestBreakContrast(t, "issue-states")
}

func TestQuestionAnsweredGoldenRecordAndChecks(t *testing.T) {
	flow2TestGolden(t, "question-answered")
}

func TestQuestionAnsweredBreakContrast(t *testing.T) {
	flow2TestBreakContrast(t, "question-answered")
}

func TestNoticesGoldenRecordAndChecks(t *testing.T) {
	flow2TestGolden(t, "three-notices")
}

func TestNoticesBreakContrast(t *testing.T) {
	flow2TestBreakContrast(t, "three-notices")
}

func TestAnswerAffectsOtherGoldenRecordAndChecks(t *testing.T) {
	flow2TestGolden(t, "answer-affects-other")
}

func TestAnswerAffectsOtherBreakContrast(t *testing.T) {
	flow2TestBreakContrast(t, "answer-affects-other")
}

func TestAnswerRealAndExcusedGoldenRecordAndChecks(t *testing.T) {
	flow2TestGolden(t, "real-and-excused")
}

func TestAnswerRealAndExcusedBreakContrast(t *testing.T) {
	flow2TestBreakContrast(t, "real-and-excused")
}

func TestAnswerUnansweredQuestionGoldenRecordAndChecks(t *testing.T) {
	flow2TestGolden(t, "unanswered-question")
}

func TestAnswerUnansweredQuestionBreakContrast(t *testing.T) {
	flow2TestBreakContrast(t, "unanswered-question")
}

func TestAuthorizationMissingGoldenRecordAndChecks(t *testing.T) {
	flow2TestGolden(t, "missing-authorization")
}

func TestAuthorizationMissingBreakContrast(t *testing.T) {
	flow2TestBreakContrast(t, "missing-authorization")
}

func TestAnswerHeardHereGoldenRecordAndChecks(t *testing.T) {
	flow2TestGolden(t, "answer-heard-here")
}

func TestAnswerHeardHereBreakContrast(t *testing.T) {
	flow2TestBreakContrast(t, "answer-heard-here")
}

func TestRecipientLeftGoldenRecordAndChecks(t *testing.T) {
	flow2TestGolden(t, "recipient-left")
}

func TestRecipientLeftBreakContrast(t *testing.T) {
	flow2TestBreakContrast(t, "recipient-left")
}
