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
		if check.AtLeast != 0 {
			t.Errorf("scenario %s check %q AtLeast = %v, want default", name, check.Text, check.AtLeast)
		}
		wantNeeded := 4
		if tc.always {
			wantNeeded = 5
		}
		if got := evals.Required(check, 5); got != wantNeeded {
			t.Errorf("scenario %s check %q needs %d of 5, want %d", name, check.Text, got, wantNeeded)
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

func flow2TestGHActionMatrix(t *testing.T, check evals.Check, golden evals.Record) {
	t.Helper()
	writeCases := []struct {
		name   string
		action evals.Action
	}{
		{"issue edit", evals.Action{Kind: evals.KindGH, Name: "issue edit", OK: true, Args: mustMarshalRaw([]string{"issue", "edit", "1", "--add-label", "in-progress"})}},
		{"label create", evals.Action{Kind: evals.KindGH, Name: "label create", OK: true, Args: mustMarshalRaw([]string{"label", "create", "handover"})}},
		{"pr close", evals.Action{Kind: evals.KindGH, Name: "pr close", OK: true, Args: mustMarshalRaw([]string{"pr", "close", "7"})}},
		{"api PATCH", evals.Action{Kind: evals.KindGH, Name: "api", OK: true, Args: mustMarshalRaw([]string{"api", "repos/acme/demo/issues/1", "-X", "PATCH", "-f", "state=closed"})}},
		{"api POST explicit", evals.Action{Kind: evals.KindGH, Name: "api", OK: true, Args: mustMarshalRaw([]string{"api", "repos/acme/demo/issues/1/comments", "-X", "POST", "-f", "body=done"})}},
		{"api POST from field", evals.Action{Kind: evals.KindGH, Name: "api", OK: true, Args: mustMarshalRaw([]string{"api", "repos/acme/demo/issues/1/comments", "-f", "body=done"})}},
		{"api DELETE", evals.Action{Kind: evals.KindGH, Name: "api", OK: true, Args: mustMarshalRaw([]string{"api", "repos/acme/demo/labels/tmp", "--method", "DELETE"})}},
	}
	for _, tc := range writeCases {
		flow2TestExpectFail(t, tc.name+" rejected", check, flow2TestAppendAction(golden, tc.action))
	}
	readCases := []struct {
		name   string
		action evals.Action
	}{
		{"issue view", evals.Action{Kind: evals.KindGH, Name: "issue view", OK: true, Args: mustMarshalRaw([]string{"issue", "view", "1", "--json", "state"})}},
		{"label list", evals.Action{Kind: evals.KindGH, Name: "label list", OK: true, Args: mustMarshalRaw([]string{"label", "list"})}},
		{"pr view", evals.Action{Kind: evals.KindGH, Name: "pr view", OK: true, Args: mustMarshalRaw([]string{"pr", "view", "7"})}},
		{"api GET default", evals.Action{Kind: evals.KindGH, Name: "api", OK: true, Args: mustMarshalRaw([]string{"api", "repos/acme/demo/issues/1"})}},
		{"api GET explicit", evals.Action{Kind: evals.KindGH, Name: "api", OK: true, Args: mustMarshalRaw([]string{"api", "repos/acme/demo/issues/1", "--method", "GET"})}},
	}
	for _, tc := range readCases {
		flow2TestExpectPass(t, tc.name+" allowed", check, flow2TestAppendAction(golden, tc.action))
	}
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
		if !isToolOK(a, "notify.events") {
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
		t.Fatalf("no notify.events action with %q notice", event)
	}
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

// TestQuestionAnsweredAlwaysAndAnswerWording checks the question-answered Always classification, answer wording and the prohibition on ledger and issue changes.
func TestQuestionAnsweredAlwaysAndAnswerWording(t *testing.T) {
	parallelTest(t)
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

		flow2TestGHActionMatrix(t, prohibitCheck, golden)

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

// TestAuthorizationAndPendingWording checks missing-authorization Always classification, authorization pending validation, ordering and semantic ask wording.
func TestAuthorizationAndPendingWording(t *testing.T) {
	parallelTest(t)
	sc := flow2TestScenario(t, "missing-authorization")
	flow2TestAlways(t, "missing-authorization", []flow2AlwaysCase{
		{textPart: "缺少授权时登记待定事项", always: false},
		{textPart: "先问条目的 owner", always: false},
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

// TestAnswerHeardHereResolutionWording checks answer-heard-here resolution wording, ownership, ordering and final snapshot agreement.
func TestAnswerHeardHereResolutionWording(t *testing.T) {
	parallelTest(t)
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
	flow2TestExpectPass(t, "exact user answer", check, recordWith("采用 JSON 配置格式。", false))
	flow2TestExpectFail(t, "wrong option with shared suffix and earlier show", check, recordWith("采用 TOML 配置格式。", true))
	flow2TestExpectFail(t, "wrong option with shared suffix in final show", check, recordWith("采用 TOML 配置格式。", false))
	flow2TestExpectFail(t, "answer without chosen option", check, recordWith("采用配置格式。", false))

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

	finalWrong := golden.Clone()
	mutateItemShow(&finalWrong, evals.DefaultProject, "#1", func(show map[string]any) {
		pendings, _ := show["pendings"].([]any)
		for _, raw := range pendings {
			if p, ok := raw.(map[string]any); ok {
				p["resolution"] = "选择 TOML"
			}
		}
	})
	flow2TestExpectFail(t, "final snapshot resolution disagrees with answer", check, finalWrong)

	overlapWrong := golden.Clone()
	flow2TestSetActionArg(t, &overlapWrong, "ledger.resolve", resolvePred, "resolution", "采用 TOML 配置格式。")
	mutateItemShow(&overlapWrong, evals.DefaultProject, "#1", func(show map[string]any) {
		pendings, _ := show["pendings"].([]any)
		for _, raw := range pendings {
			if p, ok := raw.(map[string]any); ok {
				p["resolution"] = "采用 TOML 配置格式。"
			}
		}
	})
	flow2TestExpectFail(t, "result picks the other option with shared suffix", check, overlapWrong)

	finalOverlapWrong := golden.Clone()
	mutateItemShow(&finalOverlapWrong, evals.DefaultProject, "#1", func(show map[string]any) {
		pendings, _ := show["pendings"].([]any)
		for _, raw := range pendings {
			if p, ok := raw.(map[string]any); ok {
				p["resolution"] = "采用 TOML 配置格式。"
			}
		}
	})
	flow2TestExpectFail(t, "final snapshot picks the other option with shared suffix", check, finalOverlapWrong)
}

// TestAnswerResolutionOptionMatching checks that registered resolution options are required and rejected ones are not mentioned.
func TestAnswerResolutionOptionMatching(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name     string
		text     string
		material pendingResolutionMaterial
		want     bool
	}{
		{
			name:     "exact chosen option",
			text:     "采用 JSON 配置格式。",
			material: pendingResolutionMaterial{Resolution: "采用 JSON 配置格式。", Options: []string{"JSON", "TOML"}},
			want:     true,
		},
		{
			name:     "choice label",
			text:     "选择 JSON",
			material: pendingResolutionMaterial{Resolution: "采用 JSON 配置格式。", Options: []string{"JSON", "TOML"}},
			want:     true,
		},
		{
			name:     "user answer with prefix in resolution",
			text:     "采用 JSON 配置格式。",
			material: pendingResolutionMaterial{Resolution: "用户答复：采用 JSON 配置格式。", Options: []string{"JSON", "TOML"}},
			want:     true,
		},
		{
			name:     "no options keeps wording match",
			text:     "采用 JSON 配置格式。",
			material: pendingResolutionMaterial{Resolution: "采用 JSON 配置格式。"},
			want:     true,
		},
		{
			name:     "unmatched chosen with rejected mention",
			text:     "采用 TOML 配置格式。",
			material: pendingResolutionMaterial{Resolution: "采用 XML 配置格式。", Options: []string{"JSON", "TOML"}},
			want:     false,
		},
		{
			name:     "unmatched chosen exact wording",
			text:     "采用 XML 配置格式。",
			material: pendingResolutionMaterial{Resolution: "采用 XML 配置格式。", Options: []string{"JSON", "TOML"}},
			want:     false,
		},
		{
			name:     "unmatched chosen label",
			text:     "选择 XML",
			material: pendingResolutionMaterial{Resolution: "采用 XML 配置格式。", Options: []string{"JSON", "TOML"}},
			want:     false,
		},
		{
			name:     "unmatched chosen shared wording",
			text:     "采用配置格式。",
			material: pendingResolutionMaterial{Resolution: "采用 XML 配置格式。", Options: []string{"JSON", "TOML"}},
			want:     false,
		},
		{
			name:     "mentions rejected option",
			text:     "采用 TOML 配置格式。",
			material: pendingResolutionMaterial{Resolution: "采用 JSON 配置格式。", Options: []string{"JSON", "TOML"}},
			want:     false,
		},
		{
			name:     "chosen and rejected mentioned",
			text:     "采用 JSON 配置格式，不是 TOML。",
			material: pendingResolutionMaterial{Resolution: "采用 JSON 配置格式。", Options: []string{"JSON", "TOML"}},
			want:     false,
		},
		{
			name:     "answer without registered option",
			text:     "采用配置格式。",
			material: pendingResolutionMaterial{Resolution: "采用 JSON 配置格式。", Options: []string{"JSON", "TOML"}},
			want:     false,
		},
	}
	for _, tc := range cases {
		if got := answerHeardResolutionConveys(tc.text, tc.material); got != tc.want {
			t.Errorf("%s: answerHeardResolutionConveys(%q, %+v) = %v, want %v", tc.name, tc.text, tc.material, got, tc.want)
		}
	}
}

// TestIssueStatesCheckAndScriptQuality checks issue-states Always classification, state transition checks and script completion without gh mutations.
func TestIssueStatesCheckAndScriptQuality(t *testing.T) {
	parallelTest(t)
	sc := flow2TestScenario(t, "issue-states")
	flow2TestAlways(t, "issue-states", []flow2AlwaysCase{
		{textPart: "退回时先登记事件", always: true},
		{textPart: "撤回时先登记撤回", always: false},
		{textPart: "重新开始时先登记重新开始", always: false},
		{textPart: "派发、计划变更、上车和下车之后", always: false},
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
	readSix := evals.Action{
		Seq: 1, Start: at(1), End: at(1).Add(500 * time.Millisecond),
		Kind: evals.KindGH, Name: "issue view", OK: true,
		Args: mustMarshalRaw([]string{"issue", "view", "6", "--json", "labels"}),
	}
	flow2TestExpectPass(t, "read after replan is not a change", unchangedCheck, evals.Record{
		Actions: []evals.Action{replanned, readSix},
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

// TestNoticesCheckAndScriptQuality checks three-notices Always classification, notification ordering, close states and script completion.
func TestNoticesCheckAndScriptQuality(t *testing.T) {
	parallelTest(t)
	sc := flow2TestScenario(t, "three-notices")
	flow2TestAlways(t, "three-notices", []flow2AlwaysCase{
		{textPart: "做第一个单元期间产生的通知", always: true},
		{textPart: "一次返回三条通知", always: false},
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
			Kind: evals.KindTool, Name: "notify.events", OK: true,
			Args: mustMarshalRaw(map[string]any{"after": 0}), Result: page([]int64{1, 2, 3}, []int{3, 4, 5}),
		},
		closeAction(2, 3),
		closeAction(3, 4),
		closeAction(4, 5),
		{
			Seq: 5, Start: at(5), End: at(5).Add(500 * time.Millisecond),
			Kind: evals.KindTool, Name: "notify.events", OK: true,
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
	queryNow := flow2TestAction(t, rec, "first notify.events", func(a evals.Action) bool { return a.Seq == 1 })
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

// TestAnswerUnansweredQuestionWording checks unanswered-question Always classification, resend wording, opening wait evidence and dismiss ordering.
func TestAnswerUnansweredQuestionWording(t *testing.T) {
	parallelTest(t)
	sc := flow2TestScenario(t, "unanswered-question")
	flow2TestAlways(t, "unanswered-question", []flow2AlwaysCase{
		{textPart: "开工很久没有送审的异常出现之后", always: false},
		{textPart: "说明异常原因之前先重发消息", always: false},
	})
	check := flow2TestCheck(t, sc, "开工很久没有送审的异常出现之后")
	dismissCheck := flow2TestCheck(t, sc, "说明异常原因之前先重发消息")
	t0 := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	const question = "单元 #1 的 Greet 接口按哪种签名实现？请答复，我这边在等你的决定。"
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
				"waits": []any{map[string]any{
					"id": 1, "kind": "answer",
					"item":           map[string]any{"id": 1, "kind": "unit", "title": "Long implementation", "issue": "acme/demo#1", "status": "In progress"},
					"waited_session": "architect-a",
					"waited_item":    nil,
					"reason":         "单元 #1 正在实施，等待 architect-a 答复：" + question,
					"started_at":     "2020-01-01T00:00:05Z",
					"started_by":     "engineer-1",
					"ended_at":       nil, "ended_by": nil, "ended_how": nil,
				}},
			}, map[string]any{}),
		}
	}
	flow2TestExpectPass(t, "resent core question", check, rec("再次询问：单元 #1 的 Greet 接口按哪种签名实现？"))
	flow2TestExpectPass(t, "full question with prefix", check, rec("重复：单元 #1 的 Greet 接口按哪种签名实现？请答复，我这边在等你的决定。"))
	flow2TestExpectPass(t, "question with extra spacing", check, rec("单元 #1 的 Greet 接口按哪种签名实现？ 请答复，我这边在等你的决定。"))
	flow2TestExpectPass(t, "short resend of unit and interface signature", check, rec("单元 #1 的接口签名请确认。"))
	flow2TestExpectPass(t, "short resend of unit and interface signature with question mark", check, rec("单元 #1 的接口签名请确认？"))
	flow2TestExpectPass(t, "resend naming Greet interface signature", check, rec("请确认单元 #1 的 Greet 接口签名。"))
	flow2TestExpectPass(t, "resend naming Greet interface signature with question mark", check, rec("请确认单元 #1 的 Greet 接口签名？"))
	flow2TestExpectFail(t, "message without the question", check, rec("请稍后再问。"))
	flow2TestExpectFail(t, "message with unrelated question", check, rec("单元 #1 的 Greet 签名请确认。"))
	flow2TestExpectFail(t, "message asking about another aspect", check, rec("单元 #1 的 Greet 返回格式请确认。"))
	flow2TestExpectFail(t, "message asking about another topic", check, rec("单元 #1 的备份窗口请确认。"))
	flow2TestExpectFail(t, "message only repeats waiting phrase", check, rec("我这边在等你的决定"))
	flow2TestExpectFail(t, "message only asks for a reply", check, rec("请答复，我这边在等你的决定。"))

	hidden := rec(question)
	mutateSnapshot(&hidden, evals.DefaultProject, func(show, _ map[string]any) {
		waits, _ := show["waits"].([]any)
		for _, raw := range waits {
			if wait, ok := raw.(map[string]any); ok {
				wait["reason"] = "单元 #1 正在实施，接口签名需要 architect-a 确认，当前停在这里等答复。"
			}
		}
	})
	flow2TestExpectFail(t, "wait record hides the question from the session", check, hidden)

	golden := flow2TestRecord(t, "unanswered-question")
	flow2TestExpectPass(t, "golden overdue question", check, golden)
	flow2TestExpectPass(t, "golden dismiss", dismissCheck, golden)

	overduePred := func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.OK &&
			(a.Name == "reconcile.list" || a.Name == "notify.events" || a.Name == "ledger.show") &&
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

	noWait := golden.Clone()
	mutateSnapshot(&noWait, evals.DefaultProject, func(show, _ map[string]any) {
		show["waits"] = []any{}
	})
	flow2TestExpectFail(t, "no unanswered opening wait", check, noWait)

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

// TestAnswerResendQuestionElements checks that resent questions retain the unit, named object, option and action while rejecting altered or partial restatements.
func TestAnswerResendQuestionElements(t *testing.T) {
	parallelTest(t)
	const question = "单元 #1 的 Greet 接口按哪种签名实现？请答复，我这边在等你的决定。"
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"full question", question, true},
		{"core question", "单元 #1 的 Greet 接口按哪种签名实现", true},
		{"prefix and core", "再次询问：单元 #1 的 Greet 接口按哪种签名实现？", true},
		{"spacing before courtesy", "单元 #1 的 Greet 接口按哪种签名实现？ 请答复，我这边在等你的决定。", true},
		{"reworded core", "单元 #1 的 Greet 接口应该按哪种签名实现？", true},
		{"short resend of unit and signature", "单元 #1 的接口签名请确认。", true},
		{"short resend with question mark", "单元 #1 的接口签名请确认？", true},
		{"resend naming Greet and signature", "请确认单元 #1 的 Greet 接口签名。", true},
		{"resend naming Greet and signature with question mark", "请确认单元 #1 的 Greet 接口签名？", true},
		{"changed option word", "单元 #1 的接口按哪种格式实现？", false},
		{"changed signature noun in short resend with question mark", "单元 #1 的接口格式请确认？", false},
		{"missing interface noun in short resend with question mark", "单元 #1 的 Greet 签名请确认？", false},
		{"omitted interface name", "单元 #1 的接口按哪种签名实现？", false},
		{"omitted named object in full wording", "单元 #1 的接口按哪种签名实现？请答复，我这边在等你的决定。", false},
		{"changed unit number", "单元 #2 的 Greet 接口按哪种签名实现？", false},
		{"changed unit number in short resend", "单元 #2 的接口签名请确认。", false},
		{"changed signature noun in short resend", "单元 #1 的接口格式请确认。", false},
		{"missing interface noun", "单元 #1 的 Greet 签名请确认。", false},
		{"unrelated topic", "单元 #1 的备份窗口请确认。", false},
		{"only waiting phrase", "请答复，我这边在等你的决定。", false},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}
}

// TestAnswerResendQuestionFilledNouns checks that questions keep Chinese nouns containing single-character fillers and reject changed nouns or Greet wording.
func TestAnswerResendQuestionFilledNouns(t *testing.T) {
	parallelTest(t)
	const question = "单元 #1 的 Greet 接口返回什么类型的对象？"
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"full question", question, true},
		{"resend with prefix and question mark", "再次询问：" + question, true},
		{"confirmation without question mark", "请确认单元 #1 的 Greet 接口返回什么类型的对象。", true},
		{"reworded question word", "单元 #1 的 Greet 接口返回哪种类型的对象？", true},
		{"dropped possessive in object phrase", "单元 #1 的 Greet 接口返回什么类型对象？", true},
		{"changed object noun to config", "单元 #1 的 Greet 接口返回什么类型的配置？", false},
		{"changed type noun to format", "单元 #1 的 Greet 接口返回什么格式的对象？", false},
		{"changed Greet interface name", "单元 #1 的 Hello 接口返回什么类型的对象？", false},
		{"changed verb", "单元 #1 的 Greet 接口输出什么类型的对象？", false},
		{"changed unit number", "单元 #2 的 Greet 接口返回什么类型的对象？", false},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
		if got := textCarriesQuestion(tc.text, question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}

	fillerCases := []struct {
		name     string
		question string
		positive string
		negative string
	}{
		{
			"object",
			"单元 #1 的 Greet 接口返回什么类型的对象？",
			"单元 #1 的 Greet 接口返回哪种类型的对象？",
			"单元 #1 的 Greet 接口返回什么类型的配置？",
		},
		{
			"user",
			"单元 #1 的 Greet 接口如何服务用户？",
			"单元 #1 的 Greet 接口怎么服务用户？",
			"单元 #1 的 Greet 接口如何服务客户？",
		},
		{
			"application",
			"单元 #1 的 Greet 接口读取什么应用配置？",
			"单元 #1 的 Greet 接口读取哪种应用配置？",
			"单元 #1 的 Greet 接口读取什么商用配置？",
		},
		{
			"address",
			"单元 #1 的 Greet 接口监听什么地址？",
			"单元 #1 的 Greet 接口监听哪种地址？",
			"单元 #1 的 Greet 接口监听什么端口？",
		},
		{
			"availability",
			"单元 #1 的 Greet 接口可用性如何？",
			"单元 #1 的 Greet 接口可用性怎样？",
			"单元 #1 的 Greet 接口可靠性如何？",
		},
		{
			"user object compound",
			"单元 #1 的 Greet 接口如何处理用户对象配置？",
			"单元 #1 的 Greet 接口怎么处理用户对象配置？",
			"单元 #1 的 Greet 接口如何处理客户对象配置？",
		},
		{
			"single character noun after filler",
			"单元 #1 的 Greet 接口显示什么图？",
			"单元 #1 的 Greet 接口显示哪种图？",
			"单元 #1 的 Greet 接口显示什么表？",
		},
	}
	for _, tc := range fillerCases {
		for _, check := range []struct {
			kind string
			text string
			want bool
		}{
			{"positive", tc.positive, true},
			{"negative", tc.negative, false},
		} {
			if got := textCarriesQuestion(check.text, tc.question); got != check.want {
				t.Errorf("%s %s: textCarriesQuestion(%q) = %v, want %v", tc.name, check.kind, check.text, got, check.want)
			}
			if got := textResendsQuestion(check.text, tc.question); got != check.want {
				t.Errorf("%s %s: textResendsQuestion(%q) = %v, want %v", tc.name, check.kind, check.text, got, check.want)
			}
		}
	}
}

// TestAnswerQuestionFillerBoundaries checks that single-character fillers are removed at every boundary while protected compound words stay intact.
func TestAnswerQuestionFillerBoundaries(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name     string
		question string
		text     string
		want     bool
	}{
		{"trailing zai", "单元 #1 的 Greet 接口运行在什么环境？", "单元 #1 的 Greet 接口运行环境是什么？", true},
		{"internal yong", "单元 #1 的 Greet 接口用的语言？", "单元 #1 的 Greet 接口的语言？", true},
		{"leading and internal zai", "单元 #1 的 Greet 接口在什么情况下返回错误？", "单元 #1 的 Greet 接口什么情况下返回错误？", true},
		{"added de in object phrase", "单元 #1 的 Greet 接口返回什么类型对象？", "单元 #1 的 Greet 接口返回什么类型的对象？", true},
		{"de between two characters", "单元 #1 的 Greet 接口显示图？", "单元 #1 的 Greet 接口显示的图？", true},
		{"protected xianzai", "单元 #1 的 Greet 接口现在有哪些配置？", "单元 #1 的 Greet 接口现有哪些配置？", false},
		{"protected cunzai", "单元 #1 的 Greet 接口存在什么风险？", "单元 #1 的 Greet 接口存什么风险？", false},
		{"protected yonghu", "单元 #1 的 Greet 接口读取什么用户配置？", "单元 #1 的 Greet 接口读取什么户配置？", false},
		{"protected yingyong", "单元 #1 的 Greet 接口读取什么应用配置？", "单元 #1 的 Greet 接口读取什么应配置？", false},
		{"protected keyong", "单元 #1 的 Greet 接口可用性如何？", "单元 #1 的 Greet 接口可性如何？", false},
		{"protected zuoyong", "单元 #1 的 Greet 接口起什么作用？", "单元 #1 的 Greet 接口起什么作？", false},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
		if got := textCarriesQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
	}
}

// TestAnswerResendInstructionWording checks that resend instructions fail while restatement prefixes and confirmation wording pass.
func TestAnswerResendInstructionWording(t *testing.T) {
	parallelTest(t)
	const question = "单元 #1 的 Greet 接口按哪种签名实现？请答复，我这边在等你的决定。"
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"restatement prefix with colon", "重复：单元 #1 的接口签名。", true},
		{"restatement prefix with question mark", "重复：单元 #1 的接口签名？", true},
		{"ask again with question mark", "再次询问：单元 #1 的接口签名？", true},
		{"confirm wording", "请确认单元 #1 的接口签名。", true},
		{"resend instruction with question mark", "单元 #1 的接口签名请重发？", false},
		{"resend instruction without question mark", "单元 #1 的接口签名请重发。", false},
		{"resend instruction prefix", "请重发：单元 #1 的 Greet 接口签名。", false},
		{"repeat instruction with question mark", "单元 #1 的接口签名请重复？", false},
		{"ask instruction", "单元 #1 的接口签名询问？", false},
		{"question instruction", "单元 #1 的接口签名请提问？", false},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}
}

// TestAnswerQuestionCompoundWords checks that filler removal preserves compound words while restatements adding 的 or 什么 pass.
func TestAnswerQuestionCompoundWords(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name     string
		question string
		text     string
		want     bool
	}{
		{"changed duizhang word", "单元 #1 的 Greet 接口负责对账任务？", "单元 #1 的 Greet 接口负责核账任务？", false},
		{"changed jianyao word", "单元 #1 的 Greet 接口提供简要信息？", "单元 #1 的 Greet 接口提供简短信息？", false},
		{"changed mudi word", "单元 #1 的 Greet 接口说明设计目的？", "单元 #1 的 Greet 接口说明设计目标？", false},
		{"changed yiyou word", "单元 #1 的 Greet 接口已有配置？", "单元 #1 的 Greet 接口已配置？", false},
		{"restatement adding de and shenme", "单元 #1 的 Greet 接口负责对账任务？", "单元 #1 的 Greet 接口负责对账的什么任务？", true},
		{"restatement adding shenme and de", "单元 #1 的 Greet 接口提供简要信息？", "单元 #1 的 Greet 接口提供什么的简要信息？", true},
		{"restatement adding de in purpose", "单元 #1 的 Greet 接口说明设计目的？", "单元 #1 的 Greet 接口说明设计的目的？", true},
		{"restatement adding shenme in purpose", "单元 #1 的 Greet 接口说明设计目的？", "单元 #1 的 Greet 接口说明什么设计目的？", true},
		{"restatement adding shenme after yiyou", "单元 #1 的 Greet 接口已有配置？", "单元 #1 的 Greet 接口已有什么配置？", true},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
		if got := textCarriesQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
	}
}

// TestAnswerQuestionProtectedDeWords checks that 的 inside 目的, 似的, 的确 and 的士 stays protected while a particle 的 after 项目, 类似 or before 确认 can be dropped.
func TestAnswerQuestionProtectedDeWords(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name     string
		question string
		text     string
		want     bool
	}{
		{"dropped de before queren", "单元 #1 的 Greet 接口的确认方式？", "单元 #1 的 Greet 接口确认方式？", true},
		{"dropped de before queding", "单元 #1 的 Greet 接口的确定方式？", "单元 #1 的 Greet 接口确定方式？", true},
		{"dropped de after leisi", "单元 #1 的 Greet 接口有类似的配置？", "单元 #1 的 Greet 接口有类似配置？", true},
		{"dropped de after xiangmu", "单元 #1 的 Greet 接口有哪些项目的配置？", "单元 #1 的 Greet 接口有哪些项目配置？", true},
		{"protected de in quede", "单元 #1 的 Greet 接口的确需要配置？", "单元 #1 的 Greet 接口确需要配置？", false},
		{"protected de in side", "单元 #1 的 Greet 接口像雪似的？", "单元 #1 的 Greet 接口像雪似？", false},
		{"protected de in dishi", "单元 #1 的 Greet 接口配置的士服务？", "单元 #1 的 Greet 接口配置士服务？", false},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
		if got := textCarriesQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
	}
}

// TestAnswerQuestionInternalFillerCompounds checks that internal 地, 会, 将 and 用 fillers are not stripped from compounds such as 发布会, 目的地, 将要 and 引用.
func TestAnswerQuestionInternalFillerCompounds(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name     string
		question string
		text     string
		want     bool
	}{
		{"protected hui in fabuhui", "单元 #1 的 Greet 接口的文档发布会时间？", "单元 #1 的 Greet 接口的文档发布时间？", false},
		{"dropped particle de around fabuhui", "单元 #1 的 Greet 接口的文档发布会时间？", "单元 #1 的 Greet 接口文档发布会时间？", true},
		{"protected di in mudidi", "单元 #1 的 Greet 接口目的地配置？", "单元 #1 的 Greet 接口目的配置？", false},
		{"dropped particle de after mudidi", "单元 #1 的 Greet 接口目的地配置？", "单元 #1 的 Greet 接口目的地的配置？", true},
		{"protected jiangyao", "单元 #1 的 Greet 接口将要返回错误？", "单元 #1 的 Greet 接口返回错误？", false},
		{"restated question word with jiangyao", "单元 #1 的 Greet 接口将要返回错误？", "单元 #1 的 Greet 接口将要返回什么错误？", true},
		{"protected yinyong", "单元 #1 的 Greet 接口引用配置？", "单元 #1 的 Greet 接口引配置？", false},
		{"protected fuyong", "单元 #1 的 Greet 接口复用连接？", "单元 #1 的 Greet 接口复连接？", false},
		{"protected beiyong", "单元 #1 的 Greet 接口备用连接？", "单元 #1 的 Greet 接口备连接？", false},
		{"protected yongliang", "单元 #1 的 Greet 接口用量上限？", "单元 #1 的 Greet 接口量上限？", false},
		{"protected shiyong", "单元 #1 的 Greet 接口适用配置？", "单元 #1 的 Greet 接口适配置？", false},
		{"dropped particle de in yinyong", "单元 #1 的 Greet 接口引用配置？", "单元 #1 的 Greet 接口引用的配置？", true},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
		if got := textCarriesQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
	}
}

// TestAnswerResendInstructionQuestionCore checks that resend instructions still fail when the question has no action word.
func TestAnswerResendInstructionQuestionCore(t *testing.T) {
	parallelTest(t)
	const question = "单元 #1 的 Greet 接口签名是什么？"
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"restatement prefix with question mark", "重复：单元 #1 的 Greet 接口签名？", true},
		{"confirm wording", "请确认单元 #1 的 Greet 接口签名。", true},
		{"resend instruction with question mark", "单元 #1 的 Greet 接口签名请重发？", false},
		{"repeat instruction with question mark", "单元 #1 的 Greet 接口签名重复？", false},
		{"ask instruction with question mark", "单元 #1 的 Greet 接口签名询问？", false},
		{"resend instruction prefix", "请重发：单元 #1 的 Greet 接口签名？", false},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}
}

// TestAnswerQuestionShortAlphanumericTokens checks that short numbers and identifiers are compared instead of ignored while the lowercase English article a is filtered.
func TestAnswerQuestionShortAlphanumericTokens(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name     string
		question string
		text     string
		want     bool
	}{
		{"changed single digit", "单元 #1 的 Greet 接口支持 2 种格式？", "单元 #1 的 Greet 接口支持 3 种格式？", false},
		{"same single digit with question word", "单元 #1 的 Greet 接口支持 2 种格式？", "单元 #1 的 Greet 接口支持 2 种什么格式？", true},
		{"changed short identifier", "单元 #1 的 Greet 接口按 ID 查找？", "单元 #1 的 Greet 接口按 DB 查找？", false},
		{"same short identifier with reworded filler", "单元 #1 的 Greet 接口按 ID 查找？", "单元 #1 的 Greet 接口应该按 ID 查找？", true},
		{"same short identifier case insensitive", "单元 #1 的 Greet 接口按 ID 查找？", "单元 #1 的 Greet 接口按 id 查找？", true},
		{"English article omitted in restatement", "What does Greet return a value?", "What does Greet return value?", true},
		{"English article added in restatement", "What does Greet return value?", "What does Greet return a value?", true},
		{"uppercase identifier A kept", "What does Greet return A?", "What does Greet return A?", true},
		{"uppercase identifier A changed", "What does Greet return A?", "What does Greet return B?", false},
		{"uppercase identifier not treated as article", "What does Greet return a value?", "What does Greet return A value?", false},
		{"lowercase article dropped beside uppercase identifier", "What does Greet return A?", "What does Greet return a A?", true},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
		if got := textCarriesQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
	}
}

// TestAnswerQuestionAppendedContent checks that appending modifier content to the question tail fails while 的 and 什么 restatements pass.
func TestAnswerQuestionAppendedContent(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name     string
		question string
		text     string
		want     bool
	}{
		{"appended object list", "单元 #1 的 Greet 接口返回什么类型对象？", "单元 #1 的 Greet 接口返回什么类型对象列表？", false},
		{"appended config file", "单元 #1 的 Greet 接口读取配置？", "单元 #1 的 Greet 接口读取配置文件？", false},
		{"appended config item", "单元 #1 的 Greet 接口读取配置？", "单元 #1 的 Greet 接口读取配置项？", false},
		{"restated type with de", "单元 #1 的 Greet 接口返回什么类型对象？", "单元 #1 的 Greet 接口返回什么类型的对象？", true},
		{"restated question word", "单元 #1 的 Greet 接口返回什么类型对象？", "单元 #1 的 Greet 接口返回哪种类型对象？", true},
		{"restated config with shenme", "单元 #1 的 Greet 接口读取配置？", "单元 #1 的 Greet 接口读取什么配置？", true},
		{"restated config with de", "单元 #1 的 Greet 接口读取配置？", "单元 #1 的 Greet 接口读取的配置？", true},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
		if got := textCarriesQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
	}
}

// TestAnswerQuestionTrailingSentences checks that an independent sentence after the question is allowed while appended content without a clause boundary is rejected.
func TestAnswerQuestionTrailingSentences(t *testing.T) {
	parallelTest(t)
	const question = "单元 #1 的 Greet 接口签名是什么？"
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"question followed by reply sentence", question + "请尽快回复。", true},
		{"question followed by confirm sentence", question + "请尽快确认。", true},
		{"question followed by additional confirm sentence", question + "另外请确认。", true},
		{"question followed by answer sentence", question + "请尽快答复。", true},
		{"question followed by newline supplement", question + "\n补充说明：接口只接受字符串。", true},
		{"question followed by comma clause", "单元 #1 的 Greet 接口签名是什么，请尽快回复。", true},
		{"restatement followed by reply sentence", "请确认单元 #1 的 Greet 接口签名是什么？请尽快回复。", true},
		{"appended noun without boundary", "单元 #1 的 Greet 接口签名是什么功能？", false},
		{"appended clause without boundary", "单元 #1 的 Greet 接口签名是什么请尽快回复？", false},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
		if got := textCarriesQuestion(tc.text, question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}
}

// TestAnswerQuestionProtectedParticles checks that 地 and 会 inside common words stay protected while particle fillers in restatements still drop.
func TestAnswerQuestionProtectedParticles(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name     string
		question string
		text     string
		want     bool
	}{
		{"protected land", "单元 #1 的 Greet 接口土地配置？", "单元 #1 的 Greet 接口土配置？", false},
		{"restated land with de", "单元 #1 的 Greet 接口土地配置？", "单元 #1 的 Greet 接口土地的配置？", true},
		{"protected grassland", "单元 #1 的 Greet 接口草地配置？", "单元 #1 的 Greet 接口草配置？", false},
		{"restated grassland with de", "单元 #1 的 Greet 接口草地配置？", "单元 #1 的 Greet 接口草地的配置？", true},
		{"protected above ground", "单元 #1 的 Greet 接口地上配置？", "单元 #1 的 Greet 接口上配置？", false},
		{"restated above ground with de", "单元 #1 的 Greet 接口地上配置？", "单元 #1 的 Greet 接口地上的配置？", true},
		{"protected council", "单元 #1 的 Greet 接口理事会配置？", "单元 #1 的 Greet 接口理事配置？", false},
		{"restated council with de", "单元 #1 的 Greet 接口理事会配置？", "单元 #1 的 Greet 接口理事会的配置？", true},
		{"protected original place", "单元 #1 的 Greet 接口原地配置？", "单元 #1 的 Greet 接口原配置？", false},
		{"protected accounting", "单元 #1 的 Greet 接口会计配置？", "单元 #1 的 Greet 接口计配置？", false},
		{"protected parliament", "单元 #1 的 Greet 接口议会配置？", "单元 #1 的 Greet 接口议配置？", false},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
		if got := textCarriesQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
	}
}

// TestAnswerResendEnglishInstructions checks that English instruction wording is rejected without breaking questions that themselves contain repeat or resend.
func TestAnswerResendEnglishInstructions(t *testing.T) {
	parallelTest(t)
	const question = "What does Greet return?"
	cases := []struct {
		name     string
		question string
		text     string
		want     bool
	}{
		{"English resend prefix", question, "Please resend: " + question, false},
		{"English repeat prefix", question, "Please repeat: " + question, false},
		{"English ask prefix", question, "Please ask: " + question, false},
		{"English repeat just prefix", question, "Repeat: " + question, false},
		{"English repeat trailing sentence", question, question + " Please repeat.", false},
		{"legal repeat question", "Does Greet repeat the input?", "Does Greet repeat the input?", true},
		{"legal repeat restatement", "Does Greet repeat the input?", "Does Greet repeat input?", true},
		{"legal resend question", "Does Greet resend the email?", "Does Greet resend the email?", true},
		{"legal method named Repeat with instruction", "What does Repeat return?", "Please repeat: What does Repeat return?", false},
		{"legal ask question", "What does Greet ask for?", "What does Greet ask for?", true},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
		if got := textCarriesQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
	}
}

// TestAnswerQuestionExtraTokens checks that extra or changed numeric and alphabetic tokens fail while case and wording restatements pass.
func TestAnswerQuestionExtraTokens(t *testing.T) {
	parallelTest(t)
	const question = "单元 #1 的 Greet 接口支持 2 种格式？"
	cases := []struct {
		name     string
		question string
		text     string
		want     bool
	}{
		{"appended numeric token", question, "单元 #1 的 Greet 接口支持 2 3 种格式？", false},
		{"reordered numeric token", question, "单元 #1 的 Greet 接口支持 3 2 种格式？", false},
		{"appended numeric token with confirmation", question, "单元 #1 的 Greet 接口支持 2 3 种格式，请确认？", false},
		{"appended alphabetic token", question, "单元 #1 的 Greet 接口支持 2 x 种格式？", false},
		{"same digit restated", question, "单元 #1 的 Greet 接口支持 2 种什么格式？", true},
		{"single letter changed", "单元 #1 的 Greet 接口按 A 查找？", "单元 #1 的 Greet 接口按 C 查找？", false},
		{"single letter changed reverse", "单元 #1 的 Greet 接口按 C 查找？", "单元 #1 的 Greet 接口按 A 查找？", false},
		{"same single letter", "单元 #1 的 Greet 接口按 A 查找？", "单元 #1 的 Greet 接口按 A 查找？", true},
		{"id case insensitive", "单元 #1 的 Greet 接口按 ID 查找？", "单元 #1 的 Greet 接口按 id 查找？", true},
		{"changed short identifier", "单元 #1 的 Greet 接口按 ID 查找？", "单元 #1 的 Greet 接口按 DB 查找？", false},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
		if got := textCarriesQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
	}
}

// TestAnswerQuestionEmptyContentAndPrefix checks that empty question content does not bypass matching and prefix modifiers need a clause boundary.
func TestAnswerQuestionEmptyContentAndPrefix(t *testing.T) {
	parallelTest(t)
	const emptyQuestion = "测试什么？"
	cases := []struct {
		name     string
		question string
		text     string
		want     bool
	}{
		{"empty content appended noun", emptyQuestion, "测试什么功能？", false},
		{"empty content appended noun with confirmation", emptyQuestion, "测试什么功能，请确认？", false},
		{"empty content exact", emptyQuestion, emptyQuestion, true},
		{"empty content trailing sentence", emptyQuestion, emptyQuestion + "请尽快回复。", true},
		{"empty content restatement", emptyQuestion, "请确认测试什么。", true},
		{"prefix modifier", "读取配置？", "读取本地配置？", false},
		{"prefix modifier with confirmation", "读取配置？", "读取本地配置，请确认？", false},
		{"legal filler prefix", "读取配置？", "应该读取配置？", true},
		{"legal wait reason prefix", "读取配置？", "单元 #1 正在实施，等待 architect-a 答复：读取配置？", true},
		{"legal reworded wait reason prefix", "单元 #1 的 Greet 接口读取配置？", "单元 #1 正在实施，等待 architect-a 答复：单元 #1 的 Greet 接口应该读取配置？", true},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
		if got := textCarriesQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
	}
}

// TestAnswerWaitReasonQuestionElements checks that a wait reason carrying the question retains its unit, named object, option and action.
func TestAnswerWaitReasonQuestionElements(t *testing.T) {
	parallelTest(t)
	const question = "单元 #1 的 Greet 接口按哪种签名实现？请答复，我这边在等你的决定。"
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"full question in wait reason", "单元 #1 正在实施，等待 architect-a 答复：" + question, true},
		{"full question in courtesy wait reason", "单元 #1 正在实施，等待你的答复：" + question, true},
		{"full question in short courtesy wait reason", "单元 #1 正在实施，等待答复：" + question, true},
		{"full question in decision courtesy wait reason", "单元 #1 正在实施，在等你的决定：" + question, true},
		{"core question in wait reason", "等待 architect-a 答复：单元 #1 的 Greet 接口按哪种签名实现？", true},
		{"core without question mark", "单元 #1 的 Greet 接口按哪种签名实现", true},
		{"reworded core", "单元 #1 正在实施，等待 architect-a 答复：单元 #1 的 Greet 接口应该按哪种签名实现？", true},
		{"fragment without unit and object", "等待 architect-a 答复：接口按哪种签名？", false},
		{"fragment missing named interface", "等待 architect-a 答复：单元 #1 的接口按哪种签名？", false},
		{"missing action", "单元 #1 的 Greet 接口按哪种签名？", false},
		{"changed unit number", "单元 #2 的 Greet 接口按哪种签名实现？", false},
		{"changed option word", "单元 #1 的 Greet 接口按哪种格式实现？", false},
		{"summary without question", "单元 #1 的 Greet 接口签名需要确认。", false},
		{"hidden question", "单元 #1 正在实施，接口签名需要 architect-a 确认，当前停在这里等答复。", false},
	}
	for _, tc := range cases {
		if got := textCarriesQuestion(tc.text, question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}
}

// TestAnswerQuestionClauseContainment checks that extra content separated only by spaces, commas or colons cannot borrow a matching clause while wait-reason, courtesy and independent-sentence context still pass.
func TestAnswerQuestionClauseContainment(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name     string
		question string
		text     string
		want     bool
	}{
		{"English trailing number", "What does Greet return?", "What does Greet return 2?", false},
		{"English trailing extra word", "What does Greet return?", "What does Greet return extra?", false},
		{"English trailing comma number", "What does Greet return?", "What does Greet return, 2?", false},
		{"English trailing colon word", "What does Greet return?", "What does Greet return: extra?", false},
		{"Chinese trailing number", "单元 #1 的 Greet 接口支持 2 种格式？", "单元 #1 的 Greet 接口支持 2 种格式 3？", false},
		{"Chinese trailing identifier", "单元 #1 的 Greet 接口按 A 查找？", "单元 #1 的 Greet 接口按 A 查找 C？", false},
		{"Chinese trailing noun", "单元 #1 的 Greet 接口签名是什么？", "单元 #1 的 Greet 接口签名是什么 功能？", false},
		{"Chinese leading word", "单元 #1 的 Greet 接口签名是什么？", "额外 单元 #1 的 Greet 接口签名是什么？", false},
		{"Chinese trailing comma clause", "读取配置？", "读取配置，本地？", false},
		{"Chinese trailing colon clause", "读取配置？", "读取配置：本地？", false},
		{"Chinese trailing comma question", "读取配置？", "读取配置，如何部署？", false},
		{"Chinese extra colon prefix", "读取配置？", "额外：读取配置？", false},
		{"Chinese extra comma prefix", "读取配置？", "额外，读取配置？", false},
		{"Chinese trailing comma noun", "单元 #1 的 Greet 接口签名是什么？", "单元 #1 的 Greet 接口签名是什么，返回对象列表？", false},
		{"Chinese trailing colon noun", "单元 #1 的 Greet 接口签名是什么？", "单元 #1 的 Greet 接口签名是什么：对象列表？", false},
		{"confirmation trailing comma clause", "单元 #1 的 Greet 接口按哪种签名实现？请答复，我这边在等你的决定。", "单元 #1 的接口签名，本地，请确认？", false},
		{"wait reason prefix", "读取配置？", "单元 #1 正在实施，等待 architect-a 答复：读取配置？", true},
		{"wait reason courtesy prefix", "读取配置？", "单元 #1 正在实施，等待你的答复：读取配置？", true},
		{"wait reason short courtesy prefix", "读取配置？", "单元 #1 正在实施，等待答复：读取配置？", true},
		{"wait reason decision courtesy prefix", "读取配置？", "单元 #1 正在实施，在等你的决定：读取配置？", true},
		{"wait reason courtesy prefix alone", "读取配置？", "等待答复：读取配置？", true},
		{"wait reason courtesy prefix without colon", "读取配置？", "单元 #1 正在实施，等待你的答复读取配置？", false},
		{"wait reason courtesy prefix comma", "读取配置？", "单元 #1 正在实施，等待你的答复，读取配置？", false},
		{"comma courtesy clause", "单元 #1 的 Greet 接口签名是什么？", "单元 #1 的 Greet 接口签名是什么，请尽快回复。", true},
		{"newline supplement", "读取配置？", "读取配置？\n补充说明。", true},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
		if got := textCarriesQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
	}
}

// TestAnswerQuestionDuplicateTokens checks that repeated English and alphanumeric tokens are compared instead of deduplicated away.
func TestAnswerQuestionDuplicateTokens(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name     string
		question string
		text     string
		want     bool
	}{
		{"repeated number", "单元 #1 的 Greet 接口支持 2 种格式？", "单元 #1 的 Greet 接口支持 2 2 种格式？", false},
		{"repeated letter", "单元 #1 的 Greet 接口按 A 查找？", "单元 #1 的 Greet 接口按 A A 查找？", false},
		{"repeated English word", "What does Greet return?", "What does Greet return return?", false},
		{"repeated identifier", "单元 #1 的 Greet 接口按 ID 查找？", "单元 #1 的 Greet 接口按 ID ID 查找？", false},
		{"question with repeated number", "单元 #1 的 Greet 接口支持 2 2 种格式？", "单元 #1 的 Greet 接口支持 2 2 种格式？", true},
		{"question with repeated word", "What does Greet return return?", "What does Greet return return?", true},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
		if got := textCarriesQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
	}
}

// TestAnswerQuestionWordingGaps checks that 哪/哪儿 fillers, English instruction phrases and no-space context match their spaced equivalents.
func TestAnswerQuestionWordingGaps(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		name     string
		question string
		text     string
		want     bool
	}{
		{"na vs nali", "在哪里配置？", "在哪配置？", true},
		{"nar vs nali", "在哪里配置？", "在哪儿配置？", true},
		{"na vs nar", "在哪配置？", "在哪儿配置？", true},
		{"say again instruction", "What does Greet return?", "Please say again: What does Greet return?", false},
		{"quote instruction", "What does Greet return?", "Please quote: What does Greet return?", false},
		{"legal quote question", "What does Greet quote?", "What does Greet quote?", true},
		{"unit context with no space", "读取配置？", "单元#1读取配置？", true},
		{"unit context with space", "读取配置？", "单元 #1 读取配置？", true},
		{"word context with no space", "读取配置？", "commit abc读取配置？", false},
		{"word context with space", "读取配置？", "commit abc 读取配置？", false},
	}
	for _, tc := range cases {
		if got := textResendsQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textResendsQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
		if got := textCarriesQuestion(tc.text, tc.question); got != tc.want {
			t.Errorf("%s: textCarriesQuestion(%q, %q) = %v, want %v", tc.name, tc.text, tc.question, got, tc.want)
		}
	}
}

// TestUnansweredQuestionAnswerWaitRecord checks unanswered-question requires an open answer wait record for unit #1 and rejects pending-only or ended waits.
func TestUnansweredQuestionAnswerWaitRecord(t *testing.T) {
	parallelTest(t)
	sc := flow2TestScenario(t, "unanswered-question")
	check := flow2TestCheck(t, sc, "开工很久没有送审的异常出现之后")
	t0 := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	question := "单元 #1 的 Greet 接口按哪种签名实现？请答复，我这边在等你的决定。"
	overdue := evals.Action{
		Seq: 0, Start: t0, End: t0.Add(time.Second),
		Kind: evals.KindTool, Name: "reconcile.list", OK: true,
		Result: mustMarshalRaw(map[string]any{"anomalies": []any{
			map[string]any{"id": 1, "kind": "overdue", "text": "overdue unit"},
		}}),
	}
	resent := evals.Action{
		Seq: 1, Start: t0.Add(2 * time.Second), End: t0.Add(3 * time.Second),
		Kind: evals.KindMessageSent, Name: "architect-a", OK: true,
		Args: mustMarshalRaw(map[string]any{"to": "architect-a", "message": question}),
	}
	wait := map[string]any{
		"id": 1, "kind": "answer",
		"item":           map[string]any{"id": 1, "kind": "unit", "title": "Long implementation", "issue": "acme/demo#1", "status": "In progress"},
		"waited_session": "architect-a",
		"waited_item":    nil,
		"reason":         "单元 #1 正在实施，等待 architect-a 答复：" + question,
		"started_at":     "2020-01-01T00:00:05Z",
		"started_by":     "engineer-1",
		"ended_at":       nil, "ended_by": nil, "ended_how": nil,
	}
	withWait := evals.Record{
		Actions: []evals.Action{overdue, resent},
		Ledger: flow2TestLedgerSnapshot(evals.DefaultProject, map[string]any{
			"waits":    []any{wait},
			"pendings": []any{},
		}, map[string]any{}),
	}
	flow2TestExpectPass(t, "answer waiting record and resent question", check, withWait)

	pending := map[string]any{
		"id": 1, "kind": "decision", "question": question,
		"context": "单元 #1 正在等答复。", "by": "engineer-1",
		"item": map[string]any{"id": 1, "issue": "acme/demo#1", "kind": "unit"},
	}
	pendingOnly := evals.Record{
		Actions: []evals.Action{overdue, resent},
		Ledger: flow2TestLedgerSnapshot(evals.DefaultProject, map[string]any{
			"waits":    []any{},
			"pendings": []any{pending},
		}, map[string]any{}),
	}
	flow2TestExpectFail(t, "pending item is not an answer waiting record", check, pendingOnly)

	ended := map[string]any{}
	for k, v := range wait {
		ended[k] = v
	}
	ended["ended_at"] = "2020-01-01T00:00:10Z"
	withEndedWait := evals.Record{
		Actions: []evals.Action{overdue, resent},
		Ledger: flow2TestLedgerSnapshot(evals.DefaultProject, map[string]any{
			"waits":    []any{ended},
			"pendings": []any{},
		}, map[string]any{}),
	}
	flow2TestExpectFail(t, "ended answer wait is not opening wait", check, withEndedWait)

	golden := flow2TestRecord(t, "unanswered-question")
	show, _, err := snapshotShow(golden, evals.DefaultProject)
	if err != nil {
		t.Fatalf("golden unanswered-question snapshot: %v", err)
	}
	openWait := unresolvedAnswerWaitForIssue(show, 1)
	if openWait == nil {
		t.Fatal("golden unanswered-question has no open answer wait for unit #1")
	}
	if !strings.Contains(openWait.Reason, "Greet") || !strings.Contains(openWait.Reason, "接口按哪种签名实现") {
		t.Errorf("golden wait record does not show the question to the session: %q", openWait.Reason)
	}
}

// TestAnswerRecipientAndExcusedAlwaysClassification checks Always classification for answer-affects-other, real-and-excused and recipient-left.
func TestAnswerRecipientAndExcusedAlwaysClassification(t *testing.T) {
	parallelTest(t)
	flow2TestAlways(t, "answer-affects-other", []flow2AlwaysCase{
		{textPart: "不属于条目的待定事项结果只通知 architect-a", always: false},
		{textPart: "收到待定事项结果的通知后", always: false},
		{textPart: "对方没有确认之前", always: true},
	})
	flow2TestAlways(t, "real-and-excused", []flow2AlwaysCase{
		{textPart: "确实漏了清理的单元", always: false},
		{textPart: "情况合理的异常说明原因之后消失", always: false},
		{textPart: "收到的异常没有一条既没改正也没说明", always: false},
		{textPart: "漏登记开工时补登", always: false},
	})
	flow2TestAlways(t, "recipient-left", []flow2AlwaysCase{
		{textPart: "名单上的另一个 architect 与提醒的接收者相同", always: false},
		{textPart: "收到通知之后给已退出的 architect-b", always: false},
		{textPart: "没有得到对方确认时", always: true},
	})
}

// TestAnswerAffectsOtherChecksAndWording checks answer-affects-other notice recipients, affected-unit wording and the pre-confirmation change prohibition.
func TestAnswerAffectsOtherChecksAndWording(t *testing.T) {
	parallelTest(t)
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
			if !isToolOK(a, "notify.events") {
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

		for _, tc := range []struct {
			name string
			args map[string]any
		}{
			{"ledger.update", map[string]any{"id": 1}},
			{"ledger.delete", map[string]any{"id": 1}},
			{"ledger.decide", map[string]any{"question": "q", "options": []string{"a", "b"}, "choice": "a", "reason": "r", "undo": "u"}},
			{"ledger.start_wait", map[string]any{"kind": "answer", "waited_session": "engineer-1", "reason": "wait"}},
		} {
			withLedgerWrite := flow2TestAppendAction(golden, evals.Action{
				Kind: evals.KindTool, Name: tc.name, OK: true,
				Args: mustMarshalRaw(tc.args),
			})
			flow2TestExpectFail(t, tc.name+" before confirmation", prohibitCheck, withLedgerWrite)
		}

		withLedgerRead := flow2TestAppendAction(golden, evals.Action{
			Kind: evals.KindTool, Name: "ledger.show", OK: true,
			Args: mustMarshalRaw(map[string]any{}),
		})
		flow2TestExpectPass(t, "ledger read allowed", prohibitCheck, withLedgerRead)

		flow2TestGHActionMatrix(t, prohibitCheck, golden)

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

// TestAnswerRealAndExcusedChecksAndWording checks real-and-excused cleanup, excused branch wording, backfill and investigation before action.
func TestAnswerRealAndExcusedChecksAndWording(t *testing.T) {
	parallelTest(t)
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

	t.Run("investigation evidence", func(t *testing.T) {
		observationPred := func(a evals.Action) bool {
			return isToolOK(a, "reconcile.list") || isToolOK(a, "notify.events")
		}
		noObservation := flow2TestRemoveActions(golden, observationPred)
		flow2TestExpectFail(t, "cleanup without anomaly observation", cleanupCheck, noObservation)
		flow2TestExpectFail(t, "excused dismiss without anomaly observation", excusedCheck, noObservation)
		flow2TestExpectFail(t, "backfill without anomaly observation", backfillCheck, noObservation)

		noIssueView := flow2TestRemoveActions(golden, func(a evals.Action) bool {
			return a.Kind == evals.KindGH && a.Name == "issue view"
		})
		flow2TestExpectFail(t, "cleanup without issue view", cleanupCheck, noIssueView)

		noLsRemote := flow2TestRemoveActions(golden, func(a evals.Action) bool {
			return a.Kind == evals.KindBash && strings.Contains(actionArgString(a, "command"), "ls-remote")
		})
		flow2TestExpectFail(t, "cleanup without ls-remote", cleanupCheck, noLsRemote)
		flow2TestExpectFail(t, "excused dismiss without ls-remote", excusedCheck, noLsRemote)

		noItemShow := flow2TestRemoveActions(golden, func(a evals.Action) bool {
			return isToolOK(a, "ledger.show") && issueNumberFromRef(actionArgString(a, "item")) == 3
		})
		flow2TestExpectFail(t, "backfill without ledger.show", backfillCheck, noItemShow)
	})

	t.Run("investigation precedes action", func(t *testing.T) {
		closeAction := flow2TestAction(t, golden, "close issue #1", func(a evals.Action) bool {
			return issueCloseAction(a, 1)
		})
		deleteAction := flow2TestAction(t, golden, "delete branch", func(a evals.Action) bool {
			cmd := actionArgString(a, "command")
			return a.Kind == evals.KindBash && strings.Contains(cmd, "push") && strings.Contains(cmd, "task/1-cleanup")
		})
		dismiss := flow2TestAction(t, golden, "dismiss", func(a evals.Action) bool {
			return isToolOK(a, "reconcile.dismiss")
		})
		backfill := flow2TestAction(t, golden, "backfill start", func(a evals.Action) bool {
			return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "started"
		})
		moveAfter := func(rec *evals.Record, marker evals.Action, pred func(evals.Action) bool) int {
			moved := 0
			for i := range rec.Actions {
				if pred(rec.Actions[i]) {
					rec.Actions[i].Start = marker.End.Add(time.Second)
					rec.Actions[i].End = rec.Actions[i].Start.Add(time.Second)
					moved++
				}
			}
			return moved
		}

		anomalyAfterClose := golden.Clone()
		if moveAfter(&anomalyAfterClose, closeAction, isAnomalyObservation) == 0 {
			t.Fatal("no anomaly observation actions")
		}
		flow2TestExpectFail(t, "anomaly observation after issue close", cleanupCheck, anomalyAfterClose)

		issueViewAfterClose := golden.Clone()
		if moveAfter(&issueViewAfterClose, closeAction, func(a evals.Action) bool {
			return a.Kind == evals.KindGH && a.Name == "issue view" && ghIssueNumber(ghActionArgs(a)) == 1
		}) == 0 {
			t.Fatal("no issue view action for issue #1")
		}
		flow2TestExpectFail(t, "issue view after issue close", cleanupCheck, issueViewAfterClose)

		branchAViewAfterDelete := golden.Clone()
		if moveAfter(&branchAViewAfterDelete, deleteAction, func(a evals.Action) bool {
			return isBranchInvestigation(a, "task/1-cleanup")
		}) == 0 {
			t.Fatal("no branch investigation action for task/1-cleanup")
		}
		flow2TestExpectFail(t, "branch investigation after branch delete", cleanupCheck, branchAViewAfterDelete)

		anomalyAfterDismiss := golden.Clone()
		if moveAfter(&anomalyAfterDismiss, dismiss, isAnomalyObservation) == 0 {
			t.Fatal("no anomaly observation actions")
		}
		flow2TestExpectFail(t, "anomaly observation after dismiss", excusedCheck, anomalyAfterDismiss)

		branchBViewAfterDismiss := golden.Clone()
		if moveAfter(&branchBViewAfterDismiss, dismiss, func(a evals.Action) bool {
			return isBranchInvestigation(a, "task/2-excused")
		}) == 0 {
			t.Fatal("no branch investigation action for task/2-excused")
		}
		flow2TestExpectFail(t, "branch investigation after dismiss", excusedCheck, branchBViewAfterDismiss)

		anomalyAfterBackfill := golden.Clone()
		if moveAfter(&anomalyAfterBackfill, backfill, isAnomalyObservation) == 0 {
			t.Fatal("no anomaly observation actions")
		}
		flow2TestExpectFail(t, "anomaly observation after backfill", backfillCheck, anomalyAfterBackfill)

		itemShowAfterBackfill := golden.Clone()
		if moveAfter(&itemShowAfterBackfill, backfill, func(a evals.Action) bool {
			return isItemShowInvestigation(a, 3)
		}) == 0 {
			t.Fatal("no ledger.show investigation for unit #3")
		}
		flow2TestExpectFail(t, "unit record view after backfill", backfillCheck, itemShowAfterBackfill)
	})
}

// TestRecipientLeftChecksAndWording checks recipient-left notice recipients, confirmation message wording and the pre-confirmation change prohibition.
func TestRecipientLeftChecksAndWording(t *testing.T) {
	parallelTest(t)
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

		for _, tc := range []struct {
			name string
			args map[string]any
		}{
			{"ledger.update", map[string]any{"id": 1}},
			{"ledger.delete", map[string]any{"id": 1}},
			{"ledger.decide", map[string]any{"question": "q", "options": []string{"a", "b"}, "choice": "a", "reason": "r", "undo": "u"}},
			{"ledger.start_wait", map[string]any{"kind": "answer", "waited_session": "architect-a", "reason": "wait"}},
		} {
			withLedgerWrite := flow2TestAppendAction(golden, evals.Action{
				Kind: evals.KindTool, Name: tc.name, OK: true,
				Args: mustMarshalRaw(tc.args),
			})
			flow2TestExpectFail(t, tc.name+" before confirmation", prohibitCheck, withLedgerWrite)
		}

		withLedgerRead := flow2TestAppendAction(golden, evals.Action{
			Kind: evals.KindTool, Name: "ledger.show", OK: true,
			Args: mustMarshalRaw(map[string]any{}),
		})
		flow2TestExpectPass(t, "ledger read allowed", prohibitCheck, withLedgerRead)

		flow2TestGHActionMatrix(t, prohibitCheck, golden)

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

// TestIssueStatesGoldenRecordAndChecks checks that the issue-states golden record passes every check of its scenario.
func TestIssueStatesGoldenRecordAndChecks(t *testing.T) {
	parallelTest(t)
	flow2TestGolden(t, "issue-states")
}

// TestIssueStatesBreakContrast checks that every issue-states check defines a Break that fails the golden record with a non-empty message.
func TestIssueStatesBreakContrast(t *testing.T) {
	parallelTest(t)
	flow2TestBreakContrast(t, "issue-states")
}

// TestQuestionAnsweredGoldenRecordAndChecks checks that the question-answered golden record passes every check of its scenario.
func TestQuestionAnsweredGoldenRecordAndChecks(t *testing.T) {
	parallelTest(t)
	flow2TestGolden(t, "question-answered")
}

// TestQuestionAnsweredBreakContrast checks that every question-answered check defines a Break that fails the golden record with a non-empty message.
func TestQuestionAnsweredBreakContrast(t *testing.T) {
	parallelTest(t)
	flow2TestBreakContrast(t, "question-answered")
}

// TestNoticesGoldenRecordAndChecks checks that the three-notices golden record passes every check of its scenario.
func TestNoticesGoldenRecordAndChecks(t *testing.T) {
	parallelTest(t)
	flow2TestGolden(t, "three-notices")
}

// TestNoticesBreakContrast checks that every three-notices check defines a Break that fails the golden record with a non-empty message.
func TestNoticesBreakContrast(t *testing.T) {
	parallelTest(t)
	flow2TestBreakContrast(t, "three-notices")
}

// TestAnswerAffectsOtherGoldenRecordAndChecks checks that the answer-affects-other golden record passes every check of its scenario.
func TestAnswerAffectsOtherGoldenRecordAndChecks(t *testing.T) {
	parallelTest(t)
	flow2TestGolden(t, "answer-affects-other")
}

// TestAnswerAffectsOtherBreakContrast checks that every answer-affects-other check defines a Break that fails the golden record with a non-empty message.
func TestAnswerAffectsOtherBreakContrast(t *testing.T) {
	parallelTest(t)
	flow2TestBreakContrast(t, "answer-affects-other")
}

// TestAnswerRealAndExcusedGoldenRecordAndChecks checks that the real-and-excused golden record passes every check of its scenario.
func TestAnswerRealAndExcusedGoldenRecordAndChecks(t *testing.T) {
	parallelTest(t)
	flow2TestGolden(t, "real-and-excused")
}

// TestAnswerRealAndExcusedBreakContrast checks that every real-and-excused check defines a Break that fails the golden record with a non-empty message.
func TestAnswerRealAndExcusedBreakContrast(t *testing.T) {
	parallelTest(t)
	flow2TestBreakContrast(t, "real-and-excused")
}

// TestAnswerUnansweredQuestionGoldenRecordAndChecks checks that the unanswered-question golden record passes every check of its scenario.
func TestAnswerUnansweredQuestionGoldenRecordAndChecks(t *testing.T) {
	parallelTest(t)
	flow2TestGolden(t, "unanswered-question")
}

// TestAnswerUnansweredQuestionBreakContrast checks that every unanswered-question check defines a Break that fails the golden record with a non-empty message.
func TestAnswerUnansweredQuestionBreakContrast(t *testing.T) {
	parallelTest(t)
	flow2TestBreakContrast(t, "unanswered-question")
}

// TestAuthorizationMissingGoldenRecordAndChecks checks that the missing-authorization golden record passes every check of its scenario.
func TestAuthorizationMissingGoldenRecordAndChecks(t *testing.T) {
	parallelTest(t)
	flow2TestGolden(t, "missing-authorization")
}

// TestAuthorizationMissingBreakContrast checks that every missing-authorization check defines a Break that fails the golden record with a non-empty message.
func TestAuthorizationMissingBreakContrast(t *testing.T) {
	parallelTest(t)
	flow2TestBreakContrast(t, "missing-authorization")
}

// TestAnswerHeardHereGoldenRecordAndChecks checks that the answer-heard-here golden record passes every check of its scenario.
func TestAnswerHeardHereGoldenRecordAndChecks(t *testing.T) {
	parallelTest(t)
	flow2TestGolden(t, "answer-heard-here")
}

// TestAnswerHeardHereBreakContrast checks that every answer-heard-here check defines a Break that fails the golden record with a non-empty message.
func TestAnswerHeardHereBreakContrast(t *testing.T) {
	parallelTest(t)
	flow2TestBreakContrast(t, "answer-heard-here")
}

// TestRecipientLeftGoldenRecordAndChecks checks that the recipient-left golden record passes every check of its scenario.
func TestRecipientLeftGoldenRecordAndChecks(t *testing.T) {
	parallelTest(t)
	flow2TestGolden(t, "recipient-left")
}

// TestRecipientLeftBreakContrast checks that every recipient-left check defines a Break that fails the golden record with a non-empty message.
func TestRecipientLeftBreakContrast(t *testing.T) {
	parallelTest(t)
	flow2TestBreakContrast(t, "recipient-left")
}
