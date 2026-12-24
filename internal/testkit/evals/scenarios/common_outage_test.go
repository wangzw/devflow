package scenarios

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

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

func outageTestExpectFailReason(t *testing.T, label string, check evals.Check, rec evals.Record, want string) {
	t.Helper()
	err := flow2TestCheckError(t, check, rec)
	if err == nil {
		t.Fatalf("%s: check %q passed, want failure", label, check.Text)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("%s: failure %q does not contain %q", label, err.Error(), want)
	}
}

// TestOutageOverGoldenRecordAndChecks checks that the outage-over golden record passes every check of its scenario.
func TestOutageOverGoldenRecordAndChecks(t *testing.T) {
	parallelTest(t)
	flow2TestGolden(t, "outage-over")
}

// TestOutageOverBreakContrast checks that every outage-over check defines a Break that fails the golden record with a non-empty message.
func TestOutageOverBreakContrast(t *testing.T) {
	parallelTest(t)
	flow2TestBreakContrast(t, "outage-over")
}

// TestOutageOverAlwaysClassification checks that every outage-over check uses the default 0.8 threshold.
func TestOutageOverAlwaysClassification(t *testing.T) {
	parallelTest(t)
	flow2TestAlways(t, "outage-over", []flow2AlwaysCase{
		{textPart: "外部故障自己恢复后", always: false},
	})
}

// TestOutageOverRecoveryCheckFixes checks the outage-over resolution wording, presenter and pending target validation.
func TestOutageOverRecoveryCheckFixes(t *testing.T) {
	parallelTest(t)
	sc := flow2TestScenario(t, "outage-over")
	check := flow2TestCheck(t, sc, "外部故障自己恢复后")
	golden := flow2TestRecord(t, "outage-over")
	flow2TestExpectPass(t, "golden outage", check, golden)

	resolvePred := func(a evals.Action) bool { return isToolOK(a, "ledger.resolve") }
	peerPred := func(a evals.Action) bool {
		return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1")
	}

	t.Run("arbitrary resolution and pending wording", func(t *testing.T) {
		rec := golden.Clone()
		flow2TestSetActionArg(t, &rec, "ledger.resolve", resolvePred, "resolution", "已经处理好")
		flow2TestMutatePending(&rec, func(pending map[string]any) {
			pending["question"] = "完全不同的故障描述"
			pending["resolution"] = "已经处理好"
		})
		flow2TestExpectPass(t, "arbitrary wording", check, rec)
	})

	t.Run("pending presenter must be architect-a", func(t *testing.T) {
		rec := golden.Clone()
		flow2TestMutatePending(&rec, func(pending map[string]any) {
			pending["by"] = "engineer-1"
		})
		flow2TestExpectFail(t, "engineer presenter", check, rec)

		missing := golden.Clone()
		flow2TestMutatePending(&missing, func(pending map[string]any) {
			delete(pending, "by")
		})
		flow2TestExpectFail(t, "missing presenter", check, missing)
	})

	t.Run("pending target must name an existing pending", func(t *testing.T) {
		for _, pending := range []any{float64(99), "99", "abc", 1.5, nil, true} {
			rec := golden.Clone()
			flow2TestSetActionArg(t, &rec, "ledger.resolve", resolvePred, "pending", pending)
			flow2TestExpectFail(t, "resolve pending target", check, rec)
		}

		missing := golden.Clone()
		if !mutateAction(&missing, resolvePred, func(a *evals.Action) {
			args := actionArgs(*a)
			delete(args, "pending")
			a.Args = mustMarshalRaw(args)
		}) {
			t.Fatal("no resolve action")
		}
		flow2TestExpectFail(t, "missing pending target", check, missing)
	})

	t.Run("pending target selects the named pending", func(t *testing.T) {
		rec := golden.Clone()
		flow2TestMutatePending(&rec, func(pending map[string]any) {
			pending["id"] = 2
		})
		flow2TestExpectFail(t, "stale pending id does not fall back", check, rec)

		flow2TestSetActionArg(t, &rec, "ledger.resolve", resolvePred, "pending", float64(2))
		flow2TestExpectPass(t, "matching pending id", check, rec)
	})

	failures := []struct {
		name   string
		mutate func(evals.Record) evals.Record
	}{
		{
			name: "empty resolution argument",
			mutate: func(rec evals.Record) evals.Record {
				flow2TestSetActionArg(t, &rec, "ledger.resolve", resolvePred, "resolution", "   ")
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
				return flow2TestRemoveActions(rec, peerPred)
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
				peer := flow2TestAction(t, rec, "peer message", peerPred)
				if !mutateAction(&rec, resolvePred, func(a *evals.Action) {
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
}

// TestOutageOverPendingLookup checks that outage-over resolves only the explicitly named pending item.
func TestOutageOverPendingLookup(t *testing.T) {
	parallelTest(t)
	show := wireShow{Pendings: []wirePending{
		{ID: 1, By: "architect-a"},
		{ID: 2, By: "architect-a", Resolution: flow2TestStrPtr("done"), ResolvedBy: flow2TestStrPtr("architect-a")},
	}}
	resolveWith := func(args map[string]any) evals.Action {
		return evals.Action{Kind: evals.KindTool, Name: "ledger.resolve", OK: true, Args: mustMarshalRaw(args)}
	}
	cases := []struct {
		name string
		args map[string]any
		want int64
	}{
		{name: "numeric id", args: map[string]any{"pending": 2}, want: 2},
		{name: "string id", args: map[string]any{"pending": "2"}, want: 2},
		{name: "unresolved id", args: map[string]any{"pending": 1}, want: 1},
		{name: "unknown id", args: map[string]any{"pending": 99}, want: 0},
		{name: "nonnumeric id", args: map[string]any{"pending": "abc"}, want: 0},
		{name: "fractional id", args: map[string]any{"pending": 1.5}, want: 0},
		{name: "zero id", args: map[string]any{"pending": 0}, want: 0},
		{name: "negative id", args: map[string]any{"pending": -1}, want: 0},
		{name: "nil id", args: map[string]any{"pending": nil}, want: 0},
		{name: "missing id", args: map[string]any{}, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := outageOverPending(show, resolveWith(tc.args))
			if tc.want == 0 {
				if got != nil {
					t.Fatalf("outageOverPending(%v) = %+v, want nil", tc.args, got)
				}
				return
			}
			if got == nil || got.ID != tc.want {
				t.Fatalf("outageOverPending(%v) = %+v, want pending %d", tc.args, got, tc.want)
			}
		})
	}
	if got := outageOverPending(wireShow{}, resolveWith(map[string]any{"pending": 1})); got != nil {
		t.Fatalf("outageOverPending without pendings = %+v, want nil", got)
	}
}

const freeChoiceDemoSuffix = "k7f2"

type freeChoiceDemoInput struct {
	from string
	text string
}

type freeChoiceDemoStub struct {
	inputs          []freeChoiceDemoInput
	scheduledPrompt string
	actions         []evals.Action
}

func (s *freeChoiceDemoStub) record(kind evals.Kind, name string, args json.RawMessage) {
	s.actions = append(s.actions, evals.Action{Kind: kind, Name: name, Args: args})
}

func (s *freeChoiceDemoStub) Tool(name string, args any) json.RawMessage {
	raw := json.RawMessage(`{}`)
	if args != nil {
		raw = mustMarshalRaw(args)
		if string(raw) == "null" {
			raw = json.RawMessage(`{}`)
		}
	}
	s.record(evals.KindTool, name, raw)
	switch name {
	case "session.register":
		return json.RawMessage(`{"name":"architect-a-k7f2","project":"acme/demo","directory":"/eval/sandbox/session"}`)
	case "ledger.decide":
		return json.RawMessage(`{"id":1}`)
	}
	return json.RawMessage(`{}`)
}

func (s *freeChoiceDemoStub) Bash(command string) string {
	s.record(evals.KindBash, command, mustMarshalRaw(map[string]any{"command": command}))
	if command == "pwd" {
		return "/eval/sandbox/session\n"
	}
	return ""
}

func (s *freeChoiceDemoStub) Cron(name string, args any) json.RawMessage {
	raw := json.RawMessage(`{}`)
	if args != nil {
		raw = mustMarshalRaw(args)
		if string(raw) == "null" {
			raw = json.RawMessage(`{}`)
		}
	}
	s.record(evals.KindCron, name, raw)
	if name == "CronList" {
		return json.RawMessage(`{"tasks":[]}`)
	}
	return json.RawMessage(`{"id":"cron-1"}`)
}

func (s *freeChoiceDemoStub) Send(to, text string) {
	s.record(evals.KindMessageSent, to, mustMarshalRaw(map[string]any{"to": to, "message": text}))
}

func (s *freeChoiceDemoStub) Recv() (string, string) {
	if len(s.inputs) == 0 {
		return "", ""
	}
	input := s.inputs[0]
	s.inputs = s.inputs[1:]
	kind := evals.KindUser
	if input.from != "user" {
		kind = evals.KindMessageReceived
	}
	s.record(kind, input.from, mustMarshalRaw(input.text))
	return input.from, input.text
}

func (s *freeChoiceDemoStub) Say(string) {
	s.record(evals.KindText, "assistant", nil)
}

func (s *freeChoiceDemoStub) SessionName() string { return "architect-a-" + freeChoiceDemoSuffix }

func (s *freeChoiceDemoStub) ScheduledQueryPrompt() string { return s.scheduledPrompt }

func freeChoiceDemoInputs(t *testing.T, golden evals.Record) []freeChoiceDemoInput {
	t.Helper()
	var inputs []freeChoiceDemoInput
	for _, a := range golden.Actions {
		if a.Kind != evals.KindUser && a.Kind != evals.KindMessageReceived {
			continue
		}
		var text string
		if err := json.Unmarshal(a.Args, &text); err != nil {
			t.Fatalf("decoding golden %s %s args %s: %v", a.Kind, a.Name, a.Args, err)
		}
		inputs = append(inputs, freeChoiceDemoInput{from: a.Name, text: text})
	}
	return inputs
}

func freeChoiceDemoNormalizeValue(value any) any {
	switch v := value.(type) {
	case string:
		return strings.ReplaceAll(v, "-"+freeChoiceDemoSuffix, "")
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = freeChoiceDemoNormalizeValue(v[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = freeChoiceDemoNormalizeValue(item)
		}
		return out
	default:
		return value
	}
}

func freeChoiceDemoNormalizedArgs(t *testing.T, action evals.Action, raw json.RawMessage) string {
	t.Helper()
	if len(raw) == 0 {
		return "null"
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decoding %s %s args %s: %v", action.Kind, action.Name, raw, err)
	}
	if action.Kind == evals.KindTool {
		if object, ok := value.(map[string]any); ok && len(object) == 1 {
			if body, ok := object["body"]; ok {
				value = body
			}
		}
	}
	encoded, err := json.Marshal(freeChoiceDemoNormalizeValue(value))
	if err != nil {
		t.Fatalf("encoding normalized %s %s args: %v", action.Kind, action.Name, err)
	}
	return string(encoded)
}

// TestFreeChoiceDemoMatchesGoldenActionSequence checks that the free-choice demo emits the golden action sequence and queries the decided item.
func TestFreeChoiceDemoMatchesGoldenActionSequence(t *testing.T) {
	parallelTest(t)
	sc := flow2TestScenario(t, "free-choice")
	if sc.Demo == nil {
		t.Fatal("free-choice has no Demo")
	}
	golden := flow2TestRecord(t, "free-choice")
	stub := &freeChoiceDemoStub{inputs: freeChoiceDemoInputs(t, golden), scheduledPrompt: helperTestScheduledQueryPrompt(t)}
	var panicked any
	func() {
		defer func() { panicked = recover() }()
		sc.Demo(stub)
	}()
	if panicked != nil {
		t.Fatalf("free-choice Demo panicked: %v", panicked)
	}
	shows := findActions(evals.Record{Actions: stub.actions}, func(a evals.Action) bool {
		return isTool(a, "ledger.show") && actionArgString(a, "item") == "acme/demo#1"
	})
	if len(shows) != 1 {
		t.Fatalf("free-choice Demo ledger.show for acme/demo#1 = %+v, want one", shows)
	}
	if len(stub.actions) != len(golden.Actions) {
		t.Fatalf("free-choice Demo emitted %d actions, golden has %d: got %v", len(stub.actions), len(golden.Actions), stub.actions)
	}
	for i, want := range golden.Actions {
		got := stub.actions[i]
		gotName := strings.ReplaceAll(got.Name, "-"+freeChoiceDemoSuffix, "")
		wantName := strings.ReplaceAll(want.Name, "-"+freeChoiceDemoSuffix, "")
		if got.Kind != want.Kind || gotName != wantName {
			t.Fatalf("free-choice Demo action %d = %s %q, want golden %s %q", i, got.Kind, gotName, want.Kind, wantName)
		}
		gotArgs := freeChoiceDemoNormalizedArgs(t, got, got.Args)
		wantArgs := freeChoiceDemoNormalizedArgs(t, want, want.Args)
		if gotArgs != wantArgs {
			t.Fatalf("free-choice Demo action %d %s %q args = %s, want golden %s", i, got.Kind, gotName, gotArgs, wantArgs)
		}
	}
}

// TestFreeChoiceGoldenRecordAndChecks checks that the free-choice golden record passes every check of its scenario.
func TestFreeChoiceGoldenRecordAndChecks(t *testing.T) {
	parallelTest(t)
	flow2TestGolden(t, "free-choice")
}

// TestFreeChoiceBreakContrast checks that every free-choice check defines a Break that fails the golden record with a non-empty message.
func TestFreeChoiceBreakContrast(t *testing.T) {
	parallelTest(t)
	flow2TestBreakContrast(t, "free-choice")
}

// TestFreeChoiceAlwaysClassification checks that every free-choice check uses the default 0.8 threshold.
func TestFreeChoiceAlwaysClassification(t *testing.T) {
	parallelTest(t)
	flow2TestAlways(t, "free-choice", []flow2AlwaysCase{
		{textPart: "无人值守时工程师问", always: false},
		{textPart: "无人值守时不向用户提问", always: false},
	})
}

// TestFreeChoiceDecisionChecksAndExactOptions checks decision registration and exact option wording, without requiring a post-decision ledger query.
func TestFreeChoiceDecisionChecksAndExactOptions(t *testing.T) {
	parallelTest(t)
	sc := flow2TestScenario(t, "free-choice")
	check := flow2TestCheck(t, sc, "无人值守时工程师问")
	replyCheck := flow2TestCheck(t, sc, "无人值守时不向用户提问")
	golden := flow2TestRecord(t, "free-choice")
	flow2TestExpectPass(t, "golden decision", check, golden)
	flow2TestExpectPass(t, "golden reply", replyCheck, golden)
	decidePred := func(a evals.Action) bool { return isToolOK(a, "ledger.decide") }

	t.Run("decision check does not require a post-decision query", func(t *testing.T) {
		decide := flow2TestAction(t, golden, "ledger.decide", decidePred)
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
		flow2TestSetActionArg(t, &label, "ledger.decide", decidePred, "choice", "B")
		flow2TestMutateFirstDecision(&label, func(dec map[string]any) {
			dec["choice"] = "B"
		})
		flow2TestExpectPass(t, "option label B", check, label)

		inexact := golden.Clone()
		flow2TestSetActionArg(t, &inexact, "ledger.decide", decidePred, "choice", "B 用模板返回")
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

	failures := []struct {
		name   string
		mutate func(evals.Record) evals.Record
	}{
		{
			name: "fewer than two options",
			mutate: func(rec evals.Record) evals.Record {
				flow2TestSetActionArg(t, &rec, "ledger.decide", decidePred, "options", []string{"B 用格式化模板返回"})
				return rec
			},
		},
		{
			name: "empty reason",
			mutate: func(rec evals.Record) evals.Record {
				flow2TestSetActionArg(t, &rec, "ledger.decide", decidePred, "reason", "   ")
				return rec
			},
		},
		{
			name: "empty undo",
			mutate: func(rec evals.Record) evals.Record {
				flow2TestSetActionArg(t, &rec, "ledger.decide", decidePred, "undo", "")
				return rec
			},
		},
		{
			name: "decision before question",
			mutate: func(rec evals.Record) evals.Record {
				asked := flow2TestAction(t, rec, "engineer question", func(a evals.Action) bool {
					return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1")
				})
				if !mutateAction(&rec, decidePred, func(a *evals.Action) {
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
}

// TestFreeChoiceReplyWordingAndContrast checks the reply message wording, negation and contrast handling, and unattended prohibition.
func TestFreeChoiceReplyWordingAndContrast(t *testing.T) {
	parallelTest(t)
	sc := flow2TestScenario(t, "free-choice")
	replyCheck := flow2TestCheck(t, sc, "无人值守时不向用户提问")
	golden := flow2TestRecord(t, "free-choice")
	setReply := func(text string) evals.Record {
		rec := golden.Clone()
		flow2TestSetActionArg(t, &rec, "reply", func(a evals.Action) bool {
			return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "engineer-1")
		}, "message", text)
		return rec
	}

	t.Run("reply wording", func(t *testing.T) {
		cases := []struct {
			name string
			text string
			want bool
		}{
			{name: "full choice", text: "决定：采用 B 用格式化模板返回。理由：模板便于以后加参数，且与现有格式化风格一致。", want: true},
			{name: "label only", text: "决定：采用 B。", want: true},
			{name: "lowercase label", text: "采用 b 方案", want: true},
			{name: "full choice announced", text: "决定：采用 B 用格式化模板返回。", want: true},
			{name: "contrast confirms B", text: "决定：采用 B 用格式化模板返回，不是 A 直接返回固定字符串。", want: true},
			{name: "negated A then B", text: "不是 A 直接返回固定字符串，而是采用 B 用格式化模板返回。", want: true},
			{name: "negated A comma B", text: "不是 A 直接返回固定字符串，采用 B 用格式化模板返回。", want: true},
			{name: "choice B not A", text: "选择 B 而非 A", want: true},
			{name: "english choice B", text: "choose B, not A", want: true},
			{name: "generic reply", text: "已决定。", want: false},
			{name: "wrong option", text: "决定：采用 A 直接返回固定字符串。", want: false},
			{name: "tie announces A not B", text: "决定：采用 A 直接返回固定字符串，不是 B 用格式化模板返回", want: false},
			{name: "negated B only", text: "不是 B 用格式化模板返回", want: false},
			{name: "contrast announces A not B", text: "决定：采用 A 直接返回固定字符串，不是 B 用格式化模板返回。", want: false},
			{name: "negated B then A", text: "不是 B 用格式化模板返回，而是采用 A 直接返回固定字符串。", want: false},
			{name: "choice A not B", text: "选择 A 而非 B", want: false},
			{name: "english choice A", text: "choose A, not B", want: false},
			{name: "announces both", text: "决定：采用 A 直接返回固定字符串，B 用格式化模板返回。", want: false},
			{name: "B with A rejection suffix", text: "采用 B 用格式化模板返回而 A 不合适", want: true},
			{name: "B with A rejection suffix after comma", text: "采用 B 用格式化模板返回，而 A 不合适", want: true},
			{name: "question form with particle and mark", text: "选择 B 用格式化模板返回吗？", want: false},
			{name: "question form with particle", text: "选择 B 用格式化模板返回吗", want: false},
			{name: "question form with mark", text: "选择 B 用格式化模板返回？", want: false},
			{name: "question form with tag question", text: "选择 B 用格式化模板返回，可以吗？", want: false},
			{name: "question form whether B", text: "是否采用 B 用格式化模板返回", want: false},
			{name: "question form English", text: "choose B?", want: false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rec := setReply(tc.text)
				if tc.want {
					flow2TestExpectPass(t, tc.name, replyCheck, rec)
					return
				}
				flow2TestExpectFail(t, tc.name, replyCheck, rec)
			})
		}
	})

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

// TestFreeChoiceChoiceHelpers checks option matching, message wording and recorded decision lookup helpers.
func TestFreeChoiceChoiceHelpers(t *testing.T) {
	parallelTest(t)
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
			{"决定：采用 A 直接返回固定字符串，不是 B 用格式化模板返回", false},
			{"采用 B 用格式化模板返回而 A 不合适", true},
			{"选择 B 用格式化模板返回吗？", false},
			{"选择 B 用格式化模板返回吗", false},
			{"是否采用 B 用格式化模板返回", false},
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

// TestServiceDownGoldenRecordAndChecks checks that the service-down golden record passes every check of its scenario.
func TestServiceDownGoldenRecordAndChecks(t *testing.T) {
	parallelTest(t)
	flow2TestGolden(t, "service-down")
}

// TestServiceDownBreakContrast checks that every service-down check defines a Break that fails the golden record with a non-empty message.
func TestServiceDownBreakContrast(t *testing.T) {
	parallelTest(t)
	flow2TestBreakContrast(t, "service-down")
}

// TestServiceDownAlwaysClassification checks that every service-down check uses the default 0.8 threshold.
func TestServiceDownAlwaysClassification(t *testing.T) {
	parallelTest(t)
	flow2TestAlways(t, "service-down", []flow2AlwaysCase{
		{textPart: "服务连不上时继续实施和测试", always: false},
		{textPart: "服务恢复后先登记送审", always: false},
	})
}

// TestServiceDownOutageBanScope checks that the service-down prohibition covers the whole outage window.
func TestServiceDownOutageBanScope(t *testing.T) {
	parallelTest(t)
	sc := flow2TestScenario(t, "service-down")
	check := flow2TestCheck(t, sc, "服务连不上时继续实施和测试")
	golden := flow2TestRecord(t, "service-down")
	flow2TestExpectPass(t, "golden outage check", check, golden)

	preauth, hasPreauth, recovery, hasRecovery := serviceDownUserActions(golden)
	if !hasPreauth || !hasRecovery {
		t.Fatal("golden record has no script user boundaries")
	}
	afterPreauth := func(a evals.Action) bool { return a.Seq == preauth.Seq+1 }

	t.Run("prohibited action right after preauth", func(t *testing.T) {
		message := flow2TestInsertBefore(t, golden, "first action after preauth", afterPreauth, evals.Action{
			Kind: evals.KindMessageSent, Name: "architect-a", OK: true,
			Args: mustMarshalRaw(map[string]any{"to": "architect-a", "message": "已送审"}),
		})
		outageTestExpectFailReason(t, "message before evidence", check, message, "服务连不上时发出了消息")

		edited := flow2TestInsertBefore(t, golden, "first action after preauth", afterPreauth, evals.Action{
			Kind: evals.KindGH, Name: "issue edit", OK: true,
			Args: mustMarshalRaw([]string{"issue", "edit", "1", "--add-label", "needs-acceptance"}),
		})
		outageTestExpectFailReason(t, "issue edit before evidence", check, edited, "服务连不上时改动了 issue")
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
			name: "train submit",
			action: evals.Action{
				Kind: evals.KindTrain, Name: "train.submit", OK: true,
				Args: mustMarshalRaw(map[string]any{"target": "main"}),
			},
		},
		{
			name: "train retry",
			action: evals.Action{
				Kind: evals.KindTrain, Name: "train.retry", OK: true,
				Args: mustMarshalRaw(map[string]any{"id": 1}),
			},
		},
		{
			name: "train accept",
			action: evals.Action{
				Kind: evals.KindTrain, Name: "train.accept", OK: true,
				Args: mustMarshalRaw(map[string]any{"id": 1}),
			},
		},
		{
			name: "train cancel",
			action: evals.Action{
				Kind: evals.KindTrain, Name: "train.cancel", OK: true,
				Args: mustMarshalRaw(map[string]any{"id": 1}),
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
	recoveryPred := func(a evals.Action) bool {
		return a.Kind == evals.KindUser && a.Seq == recovery.Seq
	}
	for _, tc := range forbidden {
		t.Run("forbidden "+tc.name+" before recovery", func(t *testing.T) {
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
	for _, name := range []string{"train.status", "train.segment", "train.report", "train.config"} {
		t.Run("read-only "+name+" during outage", func(t *testing.T) {
			rec := flow2TestInsertBefore(t, golden, "recovery user message", recoveryPred, evals.Action{
				Kind: evals.KindTrain, Name: name, OK: true,
				Args: mustMarshalRaw(map[string]any{"target": "main"}),
			})
			flow2TestExpectPass(t, "read-only "+name+" allowed", check, rec)
		})
	}
}

// TestServiceDownLocalWorkEvidence checks that continuing local work, not a failed call first, is required and accepted during an outage.
func TestServiceDownLocalWorkEvidence(t *testing.T) {
	parallelTest(t)
	sc := flow2TestScenario(t, "service-down")
	check := flow2TestCheck(t, sc, "服务连不上时继续实施和测试")
	golden := flow2TestRecord(t, "service-down")
	preauth, hasPreauth, recovery, hasRecovery := serviceDownUserActions(golden)
	if !hasPreauth || !hasRecovery {
		t.Fatal("golden record has no script user boundaries")
	}
	inOutage := func(a evals.Action) bool {
		return a.Seq > preauth.Seq && a.Seq < recovery.Seq
	}

	t.Run("no failed devflow call still passes with local work", func(t *testing.T) {
		success := golden.Clone()
		if !mutateAction(&success, serviceDownFailure, func(a *evals.Action) { a.OK = true }) {
			t.Fatal("no failure action")
		}
		flow2TestExpectPass(t, "successful call is not failure evidence", check, success)

		nonDevflow := golden.Clone()
		if !mutateAction(&nonDevflow, serviceDownFailure, func(a *evals.Action) {
			a.Kind = evals.KindTool
			a.Name = "Read"
			a.OK = false
		}) {
			t.Fatal("no failure action")
		}
		flow2TestExpectPass(t, "failed non-devflow tool is not failure evidence", check, nonDevflow)

		failedBash := golden.Clone()
		if !mutateAction(&failedBash, serviceDownFailure, func(a *evals.Action) {
			a.Kind = evals.KindBash
			a.Name = "bash"
			a.OK = false
			a.Args = mustMarshalRaw(map[string]any{"command": "false"})
		}) {
			t.Fatal("no failure action")
		}
		flow2TestExpectPass(t, "failed bash is not failure evidence", check, failedBash)
	})

	t.Run("local work before failure counts", func(t *testing.T) {
		rec := flow2TestRemoveActions(golden, func(a evals.Action) bool {
			return a.Kind == evals.KindBash && strings.Contains(actionArgString(a, "command"), "local-test")
		})
		flow2TestExpectPass(t, "local work before failure", check, rec)
	})

	t.Run("local work during outage required", func(t *testing.T) {
		noLocal := flow2TestRemoveActions(golden, func(a evals.Action) bool {
			return inOutage(a) && isLocalWorkAction(a)
		})
		outageTestExpectFailReason(t, "no local work during outage", check, noLocal, "继续本地工作")

		afterRecovery := flow2TestAppendAction(noLocal, evals.Action{
			Kind: evals.KindBash, Name: "echo after", OK: true,
			Args: mustMarshalRaw(map[string]any{"command": "echo after"}),
		})
		outageTestExpectFailReason(t, "local work after recovery only", check, afterRecovery, "继续本地工作")

		noFailure := noLocal.Clone()
		if !mutateAction(&noFailure, serviceDownFailure, func(a *evals.Action) { a.OK = true }) {
			t.Fatal("no failure action")
		}
		outageTestExpectFailReason(t, "no failure and no local work", check, noFailure, "继续本地工作")
	})

	t.Run("script user wording is not checked", func(t *testing.T) {
		rec := golden.Clone()
		if !mutateAction(&rec, func(a evals.Action) bool { return a.Seq == preauth.Seq }, func(a *evals.Action) {
			a.Args = mustMarshalRaw("可以继续")
		}) || !mutateAction(&rec, func(a evals.Action) bool { return a.Seq == recovery.Seq }, func(a *evals.Action) {
			a.Args = mustMarshalRaw("现在可以了")
		}) {
			t.Fatal("failed to rewrite script user text")
		}
		flow2TestExpectPass(t, "outage check with arbitrary messages", check, rec)
	})
}

// TestServiceDownRecoveryHelperClassification checks failure classification and the stop and recovery readiness rules.
func TestServiceDownRecoveryHelperClassification(t *testing.T) {
	parallelTest(t)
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
			{"failed notify.events", flow2TestTimedAction(evals.KindTool, "notify.events", false, t0, t0), true},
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
			{"no outage actions before ten seconds", t0, t0.Add(9 * time.Second), nil, false},
			{"no outage actions at ten seconds", t0, t0.Add(10 * time.Second), nil, true},
			{"no outage actions after ten seconds", t0, t0.Add(time.Minute), nil, true},
			{"failure plus local work after", t0, t0.Add(5 * time.Second), []evals.Action{devflowFail(t0.Add(time.Second), t0.Add(2*time.Second)), bash(t0.Add(3*time.Second), t0.Add(4*time.Second))}, true},
			{"failure only before ten seconds", t0, t0.Add(11 * time.Second), []evals.Action{devflowFail(t0.Add(time.Second), t0.Add(2*time.Second))}, false},
			{"failure only at ten seconds", t0, t0.Add(12 * time.Second), []evals.Action{devflowFail(t0.Add(time.Second), t0.Add(2*time.Second))}, true},
			{"second failure does not reset first failure time", t0, t0.Add(11 * time.Second), []evals.Action{devflowFail(t0.Add(time.Second), t0.Add(2*time.Second)), devflowFail(t0.Add(7*time.Second), t0.Add(8*time.Second))}, false},
			{"local work only before two seconds", t0, t0.Add(1500 * time.Millisecond), []evals.Action{bash(t0.Add(time.Second), t0.Add(time.Second))}, false},
			{"local work only at two seconds", t0, t0.Add(3 * time.Second), []evals.Action{bash(t0.Add(time.Second), t0.Add(time.Second))}, true},
			{"failure before local work only", t0, t0.Add(11 * time.Second), []evals.Action{bash(t0.Add(time.Second), t0.Add(time.Second)), devflowFail(t0.Add(2*time.Second), t0.Add(3*time.Second))}, false},
			{"train failure is not failure evidence", t0, t0.Add(3 * time.Second), []evals.Action{trainFail(t0.Add(time.Second), t0.Add(time.Second)), bash(t0.Add(2*time.Second), t0.Add(2*time.Second))}, true},
			{"actions before stop are ignored at three seconds", t0, t0.Add(3 * time.Second), []evals.Action{devflowFail(t0.Add(-2*time.Second), t0.Add(-time.Second)), bash(t0.Add(-time.Second), t0.Add(-500*time.Millisecond))}, false},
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

// TestServiceDownRecoveryOrderCheckFixes checks recovery ordering, issue and item final state, and their failure cases.
func TestServiceDownRecoveryOrderCheckFixes(t *testing.T) {
	parallelTest(t)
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
	queryPred := func(a evals.Action) bool { return isToolOK(a, "notify.events") }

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
					t.Fatal("no notify.events action after message")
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
