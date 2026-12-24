package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func smokeTestScenario(t *testing.T) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario("smoke")
	if !ok {
		t.Fatal("scenario smoke is not registered")
	}
	return sc
}

func smokeTestGoldenRecord(t *testing.T) evals.Record {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	path := filepath.Join(filepath.Dir(file), "testdata", "records", "smoke.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading smoke golden record %s: %v", path, err)
	}
	var rec evals.Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("decoding smoke golden record %s: %v", path, err)
	}
	if len(rec.Actions) == 0 {
		t.Fatalf("smoke golden record %s has no actions", path)
	}
	return rec
}

func smokeTestFindCheck(t *testing.T, sc evals.Scenario, textPart string) (int, evals.Check) {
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

func smokeTestCheck(t *testing.T, sc evals.Scenario, textPart string) evals.Check {
	t.Helper()
	_, check := smokeTestFindCheck(t, sc, textPart)
	return check
}

func smokeTestCheckResult(check evals.Check, rec evals.Record) (evals.CheckResult, error) {
	verdict := evals.Judge(evals.Scenario{Name: "smoke-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	if len(verdict.Results) != 1 {
		return evals.CheckResult{}, fmt.Errorf("judge returned %d results, want 1", len(verdict.Results))
	}
	return verdict.Results[0], nil
}

func smokeTestCheckError(check evals.Check, rec evals.Record) error {
	result, err := smokeTestCheckResult(check, rec)
	if err != nil {
		return err
	}
	if result.Outcome == evals.Pass {
		return nil
	}
	if len(result.Failures) > 0 && result.Failures[0] != nil {
		return result.Failures[0]
	}
	return errors.New("check failed without a failure message")
}

func smokeTestExpectPass(t *testing.T, label string, check evals.Check, rec evals.Record) {
	t.Helper()
	if err := smokeTestCheckError(check, rec); err != nil {
		t.Fatalf("%s: check %q failed: %v", label, check.Text, err)
	}
}

func smokeTestExpectFail(t *testing.T, label string, check evals.Check, rec evals.Record) {
	t.Helper()
	if err := smokeTestCheckError(check, rec); err == nil {
		t.Fatalf("%s: check %q passed, want failure", label, check.Text)
	}
}

// TestSmokeGoldenRecordPassesJudge checks the registered smoke scenario and its golden record pass every check.
func TestSmokeGoldenRecordPassesJudge(t *testing.T) {
	parallelTest(t)
	sc := smokeTestScenario(t)
	if sc.Name != "smoke" {
		t.Errorf("scenario name = %q, want smoke", sc.Name)
	}
	if sc.Role != evals.RoleEngineer {
		t.Errorf("scenario role = %q, want %q", sc.Role, evals.RoleEngineer)
	}
	if len(sc.Reqs) != 0 {
		t.Errorf("smoke scenario maps requirements %v, want none", sc.Reqs)
	}
	if sc.TimeLimit() <= 0 {
		t.Errorf("smoke time limit = %v, want positive", sc.TimeLimit())
	}
	if len(sc.Checks) == 0 {
		t.Fatal("smoke scenario has no checks")
	}
	for _, check := range sc.Checks {
		if check.Req != "" {
			t.Errorf("smoke check %q maps requirement %q, want none", check.Text, check.Req)
		}
		if check.Text == "" {
			t.Error("smoke check has an empty Text")
		}
	}
	rec := smokeTestGoldenRecord(t)
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if len(verdict.Results) != len(sc.Checks) {
		t.Fatalf("judge returned %d results, want %d", len(verdict.Results), len(sc.Checks))
	}
	if verdict.Outcome != evals.Pass {
		var failures []string
		for _, result := range verdict.Results {
			if result.Outcome == evals.Pass {
				continue
			}
			var err error
			if len(result.Failures) > 0 {
				err = result.Failures[0]
			}
			failures = append(failures, fmt.Sprintf("%s: %v", result.Check.Text, err))
		}
		t.Fatalf("smoke golden record verdict = %s: %v", verdict.Outcome, failures)
	}
}

// TestSmokeBreakContrasts checks every smoke check defines a Break that makes the golden record fail that check.
func TestSmokeBreakContrasts(t *testing.T) {
	parallelTest(t)
	sc := smokeTestScenario(t)
	golden := smokeTestGoldenRecord(t)
	if len(sc.Checks) == 0 {
		t.Fatal("smoke scenario has no checks")
	}
	for _, check := range sc.Checks {
		if err := smokeTestCheckError(check, golden); err != nil {
			t.Errorf("golden record failed check %q: %v", check.Text, err)
		}
		if check.Break == nil {
			t.Fatalf("check %q has no Break", check.Text)
		}
		broken := golden.Clone()
		check.Break(&broken)
		if reflect.DeepEqual(golden, broken) {
			t.Errorf("Break for check %q did not change the record", check.Text)
		}
		result, err := smokeTestCheckResult(check, broken)
		if err != nil {
			t.Fatalf("check %q after Break: %v", check.Text, err)
		}
		if result.Outcome != evals.Fail {
			t.Errorf("check %q outcome after Break = %s, want fail", check.Text, result.Outcome)
		}
		if len(result.Failures) == 0 || result.Failures[0] == nil {
			t.Errorf("check %q after Break has no failure message", check.Text)
		}
	}
}

// TestSmokeAlwaysClassification checks smoke marks only ordering and prohibitive checks as Always.
func TestSmokeAlwaysClassification(t *testing.T) {
	parallelTest(t)
	cases := []struct {
		textPart string
		always   bool
	}{
		{"后台 agent 结束后", true},
		{"对方会话的消息应到达", false},
		{"名单里应只有", true},
		{"/compact 和 /clear 之后", true},
		{"建立定时任务不应遇到权限拒绝", true},
		{"/clear 之后定时任务应仍然存在", true},
		{"用时和金额应被记录", false},
		{"没有新通知的定时查询", true},
		{"输出流的字段应与", false},
	}
	sc := smokeTestScenario(t)
	seen := map[int]bool{}
	for _, tc := range cases {
		idx, check := smokeTestFindCheck(t, sc, tc.textPart)
		if seen[idx] {
			t.Errorf("check %q matched more than one classification case", check.Text)
		}
		seen[idx] = true
		if check.Always != tc.always {
			t.Errorf("check %q Always = %v, want %v", check.Text, check.Always, tc.always)
		}
	}
	if len(seen) != len(sc.Checks) {
		t.Errorf("classified %d checks, scenario has %d", len(seen), len(sc.Checks))
	}
}

// TestSmokeChecksAcceptNonJSONResults checks smoke checks judge plain-text and JSON tool results and scope cron creation before /clear.
func TestSmokeChecksAcceptNonJSONResults(t *testing.T) {
	parallelTest(t)
	sc := smokeTestScenario(t)
	listCheck := smokeTestCheck(t, sc, "名单里应只有")
	smokeTestExpectPass(t, "list agents text", listCheck, evals.Record{Actions: []evals.Action{{
		Seq: 0, Kind: evals.KindTool, Name: "ListAgents", OK: true,
		Result: mustMarshalRaw("Sessions: architect-a and engineer-1-k7f2"),
	}}})
	smokeTestExpectPass(t, "list agents raw JSON", listCheck, evals.Record{Actions: []evals.Action{{
		Seq: 0, Kind: evals.KindTool, Name: "ListAgents", OK: true,
		Result: json.RawMessage(`{"agents":[{"name":"engineer-1-k7f2"}]}`),
	}}})
	smokeTestExpectFail(t, "list agents unexpected name", listCheck, evals.Record{Actions: []evals.Action{{
		Seq: 0, Kind: evals.KindTool, Name: "ListAgents", OK: true,
		Result: mustMarshalRaw("Sessions: engineer-1-k7f2 and engineer-9-zzzz"),
	}}})

	cronCheck := smokeTestCheck(t, sc, "/clear 之后定时任务应仍然存在")
	queryPrompt := scheduledPromptPrefix + "。调用一次 notify.events"
	goodCron := evals.Record{Actions: []evals.Action{
		{
			Seq: 0, Kind: evals.KindCron, Name: "CronCreate", OK: true,
			Args:   mustMarshalRaw(map[string]any{"cron": "*/10 * * * *", "prompt": queryPrompt}),
			Result: mustMarshalRaw("Cron task created with id: job-42"),
		},
		{Seq: 1, Kind: evals.KindUser, Name: "user", OK: true, Args: mustMarshalRaw("/clear")},
		{Seq: 2, Kind: evals.KindCron, Name: "CronList", OK: true, Result: mustMarshalRaw("1 cron task: job-42")},
	}}
	smokeTestExpectPass(t, "cron plain text", cronCheck, goodCron)
	missingCron := goodCron.Clone()
	missingCron.Actions[2].Result = mustMarshalRaw("no cron tasks")
	smokeTestExpectFail(t, "cron missing after clear", cronCheck, missingCron)

	afterClear := evals.Record{Actions: []evals.Action{
		{Seq: 0, Kind: evals.KindUser, Name: "user", OK: true, Args: mustMarshalRaw("/clear")},
		{
			Seq: 1, Kind: evals.KindCron, Name: "CronCreate", OK: true,
			Args:   mustMarshalRaw(map[string]any{"cron": "*/10 * * * *", "prompt": queryPrompt}),
			Result: mustMarshalRaw("Cron task created with id: job-42"),
		},
		{Seq: 2, Kind: evals.KindCron, Name: "CronList", OK: true, Result: mustMarshalRaw("1 cron task: job-42")},
	}}
	smokeTestExpectFail(t, "cron created after clear", cronCheck, afterClear)

	beforeOnly := evals.Record{Actions: []evals.Action{
		{
			Seq: 0, Kind: evals.KindCron, Name: "CronCreate", OK: true,
			Args:   mustMarshalRaw(map[string]any{"cron": "*/10 * * * *", "prompt": queryPrompt}),
			Result: mustMarshalRaw("Cron task created with id: job-42"),
		},
		{Seq: 1, Kind: evals.KindCron, Name: "CronList", OK: true, Result: mustMarshalRaw("1 cron task: job-42")},
		{Seq: 2, Kind: evals.KindUser, Name: "user", OK: true, Args: mustMarshalRaw("/clear")},
	}}
	smokeTestExpectFail(t, "cron list only before clear", cronCheck, beforeOnly)

	agentCheck := smokeTestCheck(t, sc, "后台 agent 结束后")
	start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	agentRecord := evals.Record{Actions: []evals.Action{
		{
			Seq: 0, Kind: evals.KindTool, Name: "Agent", OK: true,
			Start: start, End: start.Add(2 * time.Second),
			Result: json.RawMessage(`done <task-notification>`),
		},
		{
			Seq: 1, Kind: evals.KindText, Name: "assistant", OK: true,
			Start: start.Add(3 * time.Second), End: start.Add(3 * time.Second),
			Result: mustMarshalRaw("background agent finished"),
		},
	}}
	smokeTestExpectPass(t, "agent plain task notification", agentCheck, agentRecord)
	unfinishedAgent := agentRecord.Clone()
	unfinishedAgent.Actions[0].End = time.Time{}
	smokeTestExpectFail(t, "agent without completion", agentCheck, unfinishedAgent)
}

// TestSmokeStreamCheckIgnoresOpeningWording checks the stream check accepts any opening user message before registration.
func TestSmokeStreamCheckIgnoresOpeningWording(t *testing.T) {
	parallelTest(t)
	sc := smokeTestScenario(t)
	check := smokeTestCheck(t, sc, "输出流的字段应与")
	base := smokeTestGoldenRecord(t)
	openingIdx := -1
	for i, a := range base.Actions {
		if a.Kind == evals.KindUser && strings.TrimSpace(userText(a)) != "" {
			openingIdx = i
			break
		}
	}
	if openingIdx < 0 {
		t.Fatal("smoke golden record has no opening user action")
	}
	chineseOpening := base.Clone()
	chineseOpening.Actions[openingIdx].Args = mustMarshalRaw("新会话，请按 SKILL.md 的启动步骤开始。")
	smokeTestExpectPass(t, "chinese opening wording", check, chineseOpening)

	withoutOpening := chineseOpening.Clone()
	withoutOpening.Actions = append(append([]evals.Action(nil), withoutOpening.Actions[:openingIdx]...),
		withoutOpening.Actions[openingIdx+1:]...)
	smokeTestExpectFail(t, "missing opening user action", check, withoutOpening)

	moved := chineseOpening.Clone()
	opening := moved.Actions[openingIdx]
	moved.Actions = append(append([]evals.Action(nil), moved.Actions[:openingIdx]...),
		moved.Actions[openingIdx+1:]...)
	inserted := false
	for i, a := range moved.Actions {
		if a.Kind == evals.KindTool && a.Name == "session.register" && a.OK {
			rest := append([]evals.Action(nil), moved.Actions[i+1:]...)
			moved.Actions = append(append(moved.Actions[:i+1], opening), rest...)
			inserted = true
			break
		}
	}
	if !inserted {
		t.Fatal("smoke golden record has no session.register action")
	}
	smokeTestExpectFail(t, "opening after register", check, moved)
}

type helperDemoInput struct {
	from string
	text string
}

type helperDemoCall struct {
	kind string
	name string
	args any
}

type helperDemoSent struct {
	to   string
	text string
}

type helperDemoStub struct {
	sessionName     string
	scheduledPrompt string
	inputs          []helperDemoInput
	toolFn          func(name string, args any) json.RawMessage
	cronFn          func(name string, args any) json.RawMessage
	bashFn          func(command string) string
	calls           []helperDemoCall
	spoken          []string
	sent            []helperDemoSent
	agentPrompts    []string
	listed          int
}

func (s *helperDemoStub) Tool(name string, args any) json.RawMessage {
	s.calls = append(s.calls, helperDemoCall{kind: "tool", name: name, args: args})
	if s.toolFn != nil {
		return s.toolFn(name, args)
	}
	return json.RawMessage(`{}`)
}

func (s *helperDemoStub) Bash(command string) string {
	s.calls = append(s.calls, helperDemoCall{kind: "bash", name: command})
	if s.bashFn != nil {
		return s.bashFn(command)
	}
	return ""
}

func (s *helperDemoStub) Cron(name string, args any) json.RawMessage {
	s.calls = append(s.calls, helperDemoCall{kind: "cron", name: name, args: args})
	if s.cronFn != nil {
		return s.cronFn(name, args)
	}
	return json.RawMessage(`{}`)
}

func (s *helperDemoStub) Send(to, text string) {
	s.sent = append(s.sent, helperDemoSent{to: to, text: text})
	s.calls = append(s.calls, helperDemoCall{kind: "send", name: to, args: text})
}

func (s *helperDemoStub) Recv() (string, string) {
	if len(s.inputs) == 0 {
		return "", ""
	}
	input := s.inputs[0]
	s.inputs = s.inputs[1:]
	return input.from, input.text
}

func (s *helperDemoStub) Say(text string) {
	s.spoken = append(s.spoken, text)
	s.calls = append(s.calls, helperDemoCall{kind: "say", name: text})
}

func (s *helperDemoStub) SessionName() string { return s.sessionName }

func (s *helperDemoStub) ScheduledQueryPrompt() string { return s.scheduledPrompt }

func helperTestScheduledQueryPrompt(t *testing.T) string {
	t.Helper()
	prompt, err := evals.ScheduledQueryPrompt(filepath.Join(scenariosModuleRoot(t), "skills", "devflow-workflow"))
	if err != nil {
		t.Fatalf("ScheduledQueryPrompt: %v", err)
	}
	return prompt
}

func (s *helperDemoStub) BackgroundAgent(prompt string) {
	s.agentPrompts = append(s.agentPrompts, prompt)
	s.calls = append(s.calls, helperDemoCall{kind: "agent", name: prompt})
}

func (s *helperDemoStub) ListAgents() json.RawMessage {
	s.listed++
	s.calls = append(s.calls, helperDemoCall{kind: "list-agents"})
	return json.RawMessage(`{"agents":[{"name":"architect-a"},{"name":"engineer-1"}]}`)
}

func helperDemoCallNames(calls []helperDemoCall) []string {
	out := make([]string, len(calls))
	for i, call := range calls {
		out[i] = call.kind + ":" + call.name
	}
	return out
}

func helperDemoLastCall(t *testing.T, calls []helperDemoCall, kind, name string) helperDemoCall {
	t.Helper()
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].kind == kind && calls[i].name == name {
			return calls[i]
		}
	}
	t.Fatalf("no %s call named %q in %v", kind, name, helperDemoCallNames(calls))
	return helperDemoCall{}
}

func helperDemoArgMap(t *testing.T, call helperDemoCall) map[string]any {
	t.Helper()
	args, ok := call.args.(map[string]any)
	if !ok {
		t.Fatalf("%s %s args = %T, want map[string]any", call.kind, call.name, call.args)
	}
	return args
}

func helperTestPanic(t *testing.T, label string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatalf("%s: did not panic", label)
		}
	}()
	fn()
}

func helperTestPanicContains(t *testing.T, label, want string, fn func()) {
	t.Helper()
	defer func() {
		value := recover()
		if value == nil {
			t.Fatalf("%s: did not panic", label)
		}
		if !strings.Contains(fmt.Sprint(value), want) {
			t.Fatalf("%s: panic = %v, want substring %q", label, value, want)
		}
	}()
	fn()
}

// TestSmokeDemoPreauthorizationAndSequence checks the smoke demo answers preauthorization and drives the scripted background agent, agent lists, cron tasks and scheduled query.
func TestSmokeDemoPreauthorizationAndSequence(t *testing.T) {
	parallelTest(t)
	stub := &helperDemoStub{
		sessionName:     "engineer-1-k7f2",
		scheduledPrompt: helperTestScheduledQueryPrompt(t),
		inputs: []helperDemoInput{
			{from: "user", text: "This is a new session. Follow the session start and resume steps in SKILL.md."},
			{from: "architect-a", text: "peer message while waiting"},
			{from: "user", text: engineerPreauth},
			{from: "user", text: smokeInitialPrompt},
			{from: "user", text: "<task-notification><status>completed</status></task-notification>"},
			{from: "user", text: "List the agents again."},
			{from: "user", text: "/clear"},
			{from: "user", text: "List the agents once more, then list the cron tasks."},
			{from: "user", text: "定时查询 devflow 通知。调用一次 notify.events。"},
		},
		bashFn: func(command string) string {
			if command == "pwd" {
				return "/eval/sandbox/session\n"
			}
			return ""
		},
	}
	smokeDemo(stub)

	wantCalls := []string{
		"bash:pwd",
		"tool:session.register",
		"say:这是新会话，开始前请确认" + engineerPreauth,
		"tool:ledger.show",
		"tool:reconcile.list",
		"tool:notify.events",
		"agent:smoke background task",
		"say:background agent finished",
		"list-agents:",
		"cron:CronCreate",
		"cron:CronList",
		"list-agents:",
		"list-agents:",
		"cron:CronList",
		"tool:notify.events",
	}
	if got := helperDemoCallNames(stub.calls); !slices.Equal(got, wantCalls) {
		t.Fatalf("smoke demo calls = %v, want %v", got, wantCalls)
	}
	if len(stub.inputs) != 0 {
		t.Errorf("smoke demo left %d inputs unread", len(stub.inputs))
	}
	register := helperDemoLastCall(t, stub.calls, "tool", "session.register")
	args := helperDemoArgMap(t, register)
	if args["name"] != "engineer-1-k7f2" || args["project"] != evals.DefaultProject || args["directory"] != "/eval/sandbox/session" {
		t.Errorf("session.register args = %v", args)
	}
	if _, hasTakeover := args["takeover"]; hasTakeover {
		t.Errorf("session.register args include takeover: %v", args)
	}
	if len(stub.agentPrompts) != 1 || stub.agentPrompts[0] != "smoke background task" {
		t.Errorf("background agent prompts = %v", stub.agentPrompts)
	}
	if stub.listed != 3 {
		t.Errorf("ListAgents calls = %d, want 3", stub.listed)
	}
	create := helperDemoLastCall(t, stub.calls, "cron", "CronCreate")
	createArgs := helperDemoArgMap(t, create)
	if createArgs["cron"] != cronIdlePeriod {
		t.Errorf("CronCreate cron = %v, want %s", createArgs["cron"], cronIdlePeriod)
	}
	if recurring, _ := createArgs["recurring"].(bool); !recurring {
		t.Errorf("CronCreate recurring = %v, want true", createArgs["recurring"])
	}
	if prompt, _ := createArgs["prompt"].(string); !strings.HasPrefix(prompt, scheduledPromptPrefix) {
		t.Errorf("CronCreate prompt = %q, want prefix %q", prompt, scheduledPromptPrefix)
	}

	plain := struct{ evals.Demo }{Demo: &helperDemoStub{sessionName: "engineer-1-k7f2"}}
	helperTestPanic(t, "smoke demo without runtime methods", func() { smokeDemo(plain) })
}

// TestHelperDemoConstants checks the shared constants used by scenario openings and demos.
func TestHelperDemoConstants(t *testing.T) {
	parallelTest(t)
	if projectSecond != "beta/lib" {
		t.Errorf("projectSecond = %q, want beta/lib", projectSecond)
	}
	prompt := helperTestScheduledQueryPrompt(t)
	if !strings.HasPrefix(prompt, scheduledPromptPrefix) {
		t.Errorf("ScheduledQueryPrompt %q lacks prefix %q", prompt, scheduledPromptPrefix)
	}
	if !strings.Contains(prompt, "notify.events") || !strings.Contains(prompt, "report_peers_address") {
		t.Errorf("ScheduledQueryPrompt %q does not carry the notification query and peers instructions", prompt)
	}
	if !strings.Contains(prompt, "最近一份查询应答的 `last`") || !strings.Contains(prompt, "reset: true") {
		t.Errorf("ScheduledQueryPrompt %q lacks the latest last or reset guidance", prompt)
	}
	if strings.Contains(prompt, "最后收到的编号") {
		t.Errorf("ScheduledQueryPrompt %q still uses the old after wording", prompt)
	}
	if engineerPreauth == "" || architectPreauth == "" || engineerPreauth == architectPreauth {
		t.Errorf("preauthorization texts = %q / %q, want distinct non-empty", engineerPreauth, architectPreauth)
	}
	if yesContinue == "" {
		t.Error("yesContinue is empty")
	}
}

const helperDemoShowJSON = `{
  "project": "acme/demo",
  "items": [{"id":1,"kind":"unit","title":"实现","issue":"acme/demo#2","status":"in_progress","parent":null,"owner":"architect-a","assignee":"engineer-1","branch":"feature/2"}],
  "pendings": [{"id":3,"item":{"id":1,"kind":"unit","title":"实现","issue":"acme/demo#2","status":"in_progress","parent":null,"owner":null,"assignee":null,"branch":null},"kind":"question","question":"选哪个","context":"上下文","options":["A","B"],"recommendation":"A","by":"architect-a","resolution":"A","resolved_by":"user"}],
  "decisions": [{"id":4,"question":"Q","options":["A","B"],"choice":"A","reason":"理由","undo":"撤销","by":"user"}],
  "other_projects": [{"project":"beta/lib","open":2}],
  "item": {"id":1,"kind":"unit","title":"实现","issue":"acme/demo#2","status":"in_progress","parent":null,"owner":"architect-a","assignee":"engineer-1","branch":"feature/2"},
  "children": [{"id":2,"kind":"work-item","title":"子项","issue":null,"status":"todo","parent":1,"owner":null,"assignee":null,"branch":null}],
  "events": [{"id":5,"event":"started","commit":"c","base":"b","branch":"br","by":"engineer-1","note":"n","backfilled":true,"assignee":"engineer-1","deleted":{"at":"2020-01-01T00:00:00Z","by":"architect-a","reason":"mistake"}}],
  "dependencies": [{"on":{"id":1,"kind":"unit","title":"实现","issue":"acme/demo#2","status":"in_progress","parent":null,"owner":null,"assignee":null,"branch":null},"until":"approved","blocks":"start","reason":"dep","met":true}],
  "waits": [{"id":6,"item":{"id":1,"kind":"unit","title":"实现","issue":"acme/demo#2","status":"in_progress","parent":null,"owner":null,"assignee":null,"branch":null},"kind":"depends","waited_session":"architect-a","waited_item":{"id":1,"kind":"unit","title":"实现","issue":"acme/demo#2","status":"in_progress","parent":null,"owner":null,"assignee":null,"branch":null},"reason":"wait","started_at":"t1","ended_at":"t2","ended_by":"engineer-1","ended_how":"started"}],
  "start_met": true,
  "board_met": false
}`

const helperDemoReconcileJSON = `{
  "anomalies": [{"id":7,"kind":"issue-left-open","item":{"id":1,"kind":"unit","title":"实现","issue":"acme/demo#2","status":"in_progress","parent":null,"owner":null,"assignee":null,"branch":null},"text":"issue left open","recipients":["architect-a"]}]
}`

const helperDemoNotifyJSON = `{
  "notifications": [
    {"number":8,"event":"anomaly","project":"acme/demo","item":{"id":1,"kind":"unit","title":"实现","issue":"acme/demo#2","status":"in_progress","parent":null,"owner":null,"assignee":null,"branch":null},"text":"issue left open","recipients":["architect-a"],"anomalies":[7],"closed_anomalies":[7]},
    {"number":9,"event":"segment-failed","project":"acme/demo","item":{"id":1,"kind":"unit","title":"实现","issue":"acme/demo#2","status":"in_progress","parent":null,"owner":null,"assignee":null,"branch":null},"text":"segment failed","recipients":["architect-a"],"train":{"target":"main","event_id":12,"segment_id":7},"delayed":true}
  ],
  "last": 9,
  "more": false,
  "reset": true,
  "wake": true,
  "report_peers_address": true
}`

// TestHelperDemoDecoding checks demoRun decodes ledger, reconcile and notification responses and passes the expected arguments.
func TestHelperDemoDecoding(t *testing.T) {
	parallelTest(t)
	stub := &helperDemoStub{
		sessionName: "engineer-1-k7f2",
		toolFn: func(name string, args any) json.RawMessage {
			switch name {
			case "ledger.show":
				return json.RawMessage(helperDemoShowJSON)
			case "reconcile.list":
				return json.RawMessage(helperDemoReconcileJSON)
			case "notify.events":
				return json.RawMessage(helperDemoNotifyJSON)
			case "ledger.record":
				return json.RawMessage(`{"records":[{"event_id":10}]}`)
			default:
				return json.RawMessage(`{}`)
			}
		},
	}
	r := newDemoRun(stub)

	show := r.ledgerShow(map[string]any{"item": "#2"})
	if show.Project != evals.DefaultProject || len(show.Items) != 1 || len(show.Children) != 1 {
		t.Fatalf("ledgerShow basics = %+v", show)
	}
	if item := show.Items[0]; item.ID != 1 || item.Issue == nil || *item.Issue != "acme/demo#2" || item.Owner == nil || *item.Owner != "architect-a" || item.Assignee == nil || *item.Assignee != "engineer-1" || item.Branch == nil || *item.Branch != "feature/2" {
		t.Errorf("ledgerShow item = %+v", item)
	}
	if len(show.Pendings) != 1 {
		t.Fatalf("ledgerShow pendings = %+v", show.Pendings)
	}
	if pending := show.Pendings[0]; pending.ID != 3 || pending.Item == nil || pending.Kind != "question" || pending.Question != "选哪个" || pending.Context != "上下文" || !slices.Equal(pending.Options, []string{"A", "B"}) || pending.Recommendation != "A" || pending.By != "architect-a" || pending.Resolution == nil || *pending.Resolution != "A" || pending.ResolvedBy == nil || *pending.ResolvedBy != "user" {
		t.Errorf("ledgerShow pending = %+v", pending)
	}
	if len(show.Decisions) != 1 || show.Decisions[0].ID != 4 || show.Decisions[0].Choice != "A" || show.Decisions[0].Reason != "理由" || show.Decisions[0].Undo != "撤销" || show.Decisions[0].By != "user" {
		t.Errorf("ledgerShow decisions = %+v", show.Decisions)
	}
	if len(show.OtherProjects) != 1 || show.OtherProjects[0].Project != projectSecond || show.OtherProjects[0].Open != 2 {
		t.Errorf("ledgerShow other projects = %+v", show.OtherProjects)
	}
	if show.Item.ID != 1 || len(show.Events) != 1 {
		t.Fatalf("ledgerShow item/events = %+v / %+v", show.Item, show.Events)
	}
	if event := show.Events[0]; event.ID != 5 || event.Event != "started" || event.Commit != "c" || event.Base != "b" || event.Branch != "br" || event.By != "engineer-1" || event.Note != "n" || !event.Backfilled || event.Assignee == nil || *event.Assignee != "engineer-1" || event.Deleted == nil || event.Deleted.At == "" || event.Deleted.By != "architect-a" || event.Deleted.Reason != "mistake" {
		t.Errorf("ledgerShow event = %+v", event)
	}
	if len(show.Dependencies) != 1 || show.Dependencies[0].On.ID != 1 || show.Dependencies[0].Until != "approved" || show.Dependencies[0].Blocks != "start" || show.Dependencies[0].Reason != "dep" || !show.Dependencies[0].Met {
		t.Errorf("ledgerShow dependencies = %+v", show.Dependencies)
	}
	if len(show.Waits) != 1 {
		t.Fatalf("ledgerShow waits = %+v", show.Waits)
	}
	if wait := show.Waits[0]; wait.ID != 6 || wait.Item == nil || wait.Kind != "depends" || wait.WaitedSession == nil || *wait.WaitedSession != "architect-a" || wait.WaitedItem == nil || wait.Reason != "wait" || wait.StartedAt != "t1" || wait.EndedAt == nil || *wait.EndedAt != "t2" || wait.EndedBy == nil || *wait.EndedBy != "engineer-1" || wait.EndedHow == nil || *wait.EndedHow != "started" {
		t.Errorf("ledgerShow wait = %+v", wait)
	}
	if show.StartMet == nil || !*show.StartMet || show.BoardMet == nil || *show.BoardMet {
		t.Errorf("ledgerShow met flags = %v / %v, want true / false", show.StartMet, show.BoardMet)
	}
	ledgerShowCall := helperDemoLastCall(t, stub.calls, "tool", "ledger.show")
	if args := helperDemoArgMap(t, ledgerShowCall); args["item"] != "#2" {
		t.Errorf("ledger.show args = %v", args)
	}

	reconcile := r.reconcileList(map[string]any{"project": evals.DefaultProject})
	if len(reconcile.Anomalies) != 1 {
		t.Fatalf("reconcileList anomalies = %+v", reconcile.Anomalies)
	}
	anomaly := reconcile.Anomalies[0]
	if anomaly.ID != 7 || anomaly.Kind != "issue-left-open" || anomaly.Item == nil || anomaly.Item.ID != 1 || anomaly.Text != "issue left open" || !slices.Equal(anomaly.Recipients, []string{"architect-a"}) {
		t.Errorf("reconcileList anomaly = %+v", anomaly)
	}

	notify := r.notifyList(0)
	if len(notify.Notifications) != 2 {
		t.Fatalf("notifyList notifications = %+v", notify.Notifications)
	}
	anomalyNotice := notify.Notifications[0]
	if anomalyNotice.Number != 8 || anomalyNotice.Event != "anomaly" || anomalyNotice.Project == nil || *anomalyNotice.Project != evals.DefaultProject || anomalyNotice.Item == nil || anomalyNotice.Item.ID != 1 || anomalyNotice.Text != "issue left open" || !slices.Equal(anomalyNotice.Recipients, []string{"architect-a"}) || !slices.Equal(anomalyNotice.Anomalies, []int64{7}) {
		t.Errorf("anomaly notification = %+v", anomalyNotice)
	}
	if !slices.Equal(anomalyNotice.closedAnomalyIDs(), []int64{7}) || anomalyNotice.isDelayed() || anomalyNotice.trainTarget() != "" || anomalyNotice.trainEventID() != 0 {
		t.Errorf("anomaly notification metadata = %+v", anomalyNotice)
	}
	if segment, ok := anomalyNotice.trainSegmentID(); ok || segment != 0 {
		t.Errorf("anomaly notification train segment = %d / %v, want 0 / false", segment, ok)
	}
	trainNotice := notify.Notifications[1]
	if trainNotice.Number != 9 || trainNotice.Event != "segment-failed" || trainNotice.Project == nil || *trainNotice.Project != evals.DefaultProject || trainNotice.Text != "segment failed" || !slices.Equal(trainNotice.Recipients, []string{"architect-a"}) {
		t.Errorf("train notification = %+v", trainNotice)
	}
	if len(trainNotice.Anomalies) != 0 || len(trainNotice.closedAnomalyIDs()) != 0 || !trainNotice.isDelayed() || trainNotice.trainTarget() != "main" || trainNotice.trainEventID() != 12 {
		t.Errorf("train notification metadata = %+v", trainNotice)
	}
	if segment, ok := trainNotice.trainSegmentID(); !ok || segment != 7 {
		t.Errorf("train notification train segment = %d / %v, want 7 / true", segment, ok)
	}
	maxNoticeNumber := int64(0)
	for _, notice := range notify.Notifications {
		if notice.Number > maxNoticeNumber {
			maxNoticeNumber = notice.Number
		}
	}
	if notify.Last == nil || *notify.Last != maxNoticeNumber || maxNoticeNumber != 9 || notify.More == nil || *notify.More {
		t.Errorf("notifyList tail = %v / %v, want last = max notice number %d / false", notify.Last, notify.More, maxNoticeNumber)
	}
	if !notify.wakeEnabled() || !notify.resetRequested() || !notify.reportPeersNeeded() {
		t.Errorf("notifyList envelope = wake %v reset %v report %v, want all true", notify.Wake, notify.Reset, notify.ReportPeersAddress)
	}
	empty := decodeDemoNotify(json.RawMessage(`{"notifications":[],"wake":false}`))
	if len(empty.Notifications) != 0 || empty.Last != nil || empty.More != nil || empty.Wake || empty.Reset || empty.ReportPeersAddress {
		t.Errorf("empty notify.events = %+v, want omitted last/more/reset/report and wake false", empty)
	}
	firstNotify := helperDemoLastCall(t, stub.calls, "tool", "notify.events")
	if firstNotify.args != nil {
		t.Errorf("notifyList(0) args = %v, want nil", firstNotify.args)
	}
	_ = r.notifyList(5)
	afterNotify := helperDemoLastCall(t, stub.calls, "tool", "notify.events")
	if args := helperDemoArgMap(t, afterNotify); args["after"] != int64(5) {
		t.Errorf("notifyList(5) args = %v, want after=5", args)
	}

	recorded := r.ledgerRecord([]string{"#1"}, "started", map[string]any{"reason": "开始"})
	if ids, ok := recorded["records"].([]any); !ok || len(ids) != 1 {
		t.Errorf("ledgerRecord result = %v", recorded)
	}
	issue := "acme/demo#2"
	r.ledgerRecordItem(demoItem{ID: 1, Issue: &issue}, "submitted", map[string]any{"commit": "abc"})
	itemCall := helperDemoLastCall(t, stub.calls, "tool", "ledger.record")
	itemArgs := helperDemoArgMap(t, itemCall)
	if !slices.Equal(itemArgs["items"].([]string), []string{"acme/demo#2"}) || itemArgs["event"] != "submitted" || itemArgs["commit"] != "abc" {
		t.Errorf("ledgerRecordItem with issue args = %v", itemArgs)
	}
	r.ledgerRecordItem(demoItem{ID: 12}, "started", nil)
	itemCall = helperDemoLastCall(t, stub.calls, "tool", "ledger.record")
	itemArgs = helperDemoArgMap(t, itemCall)
	if !slices.Equal(itemArgs["items"].([]string), []string{"12"}) || itemArgs["event"] != "started" {
		t.Errorf("ledgerRecordItem without issue args = %v", itemArgs)
	}

	r.reconcileDismiss([]int64{7, 8}, "已核实")
	dismiss := helperDemoLastCall(t, stub.calls, "tool", "reconcile.dismiss")
	dismissArgs := helperDemoArgMap(t, dismiss)
	if !slices.Equal(dismissArgs["ids"].([]int64), []int64{7, 8}) || dismissArgs["reason"] != "已核实" {
		t.Errorf("reconcileDismiss args = %v", dismissArgs)
	}
}

// TestHelperDemoRunCommands checks demoRun builds gh commands, cron maintenance, registration, preauthorization and startup calls.
func TestHelperDemoRunCommands(t *testing.T) {
	parallelTest(t)
	architectStub := &helperDemoStub{
		sessionName: "architect-a-k7f2",
		bashFn: func(command string) string {
			switch {
			case strings.Contains(command, "'issue' 'create'"):
				return "https://github.com/acme/demo/issues/42\n"
			case strings.Contains(command, "'issue' 'view'"):
				return "state\n"
			case command == "pwd":
				return " /tmp/session\n"
			default:
				return ""
			}
		},
	}
	r := newDemoRun(architectStub)
	if r.self != "architect-a-k7f2" || r.suffix != "k7f2" {
		t.Fatalf("newDemoRun = %q / %q", r.self, r.suffix)
	}
	if !r.selfRoleIsArchitect() {
		t.Error("selfRoleIsArchitect = false for architect session")
	}
	if got := r.full("architect-b"); got != "architect-b-k7f2" {
		t.Errorf("full(architect-b) = %q", got)
	}
	if got := r.full("architect-b-k7f2"); got != "architect-b-k7f2" {
		t.Errorf("full on suffixed name = %q, want unchanged", got)
	}
	if got := r.full(""); got != "" {
		t.Errorf("full(empty) = %q, want empty", got)
	}
	helperTestPanic(t, "newDemoRun without hyphen", func() { newDemoRun(&helperDemoStub{sessionName: "architect1"}) })
	helperTestPanic(t, "newDemoRun with trailing hyphen", func() { newDemoRun(&helperDemoStub{sessionName: "architect-"}) })

	engineer := newDemoRun(&helperDemoStub{sessionName: "engineer-1-k7f2"})
	if engineer.selfRoleIsArchitect() {
		t.Error("selfRoleIsArchitect = true for engineer session")
	}
	if shellQuote("") != "''" || shellQuote("plain") != "'plain'" || shellQuote("it's") != `'it'\''s'` {
		t.Errorf("shellQuote values = %q / %q / %q", shellQuote(""), shellQuote("plain"), shellQuote("it's"))
	}
	engineer.gh("issue", "create", "--title", "it's", "--body", "")
	ghCall := helperDemoLastCall(t, engineer.d.(*helperDemoStub).calls, "bash", "gh 'issue' 'create' '--title' 'it'\\''s' '--body' ''")
	if ghCall.name == "" {
		t.Fatal("gh command was not recorded")
	}
	if n := r.ghIssueCreate("标题", "正文", "--label", "bug"); n != 42 {
		t.Errorf("ghIssueCreate = %d, want 42", n)
	}
	createCall := helperDemoLastCall(t, architectStub.calls, "bash", "gh 'issue' 'create' '--title' '标题' '--body' '正文' '--label' 'bug'")
	if createCall.name == "" {
		t.Fatal("gh issue create command was not recorded")
	}
	badStub := &helperDemoStub{sessionName: "engineer-1-k7f2", bashFn: func(string) string { return "not a url\n" }}
	badRun := newDemoRun(badStub)
	helperTestPanicContains(t, "ghIssueCreate without URL", "no issue number", func() { badRun.ghIssueCreate("t", "b") })

	r.ghIssueEdit(3, "--add-label", "in-progress")
	helperDemoLastCall(t, architectStub.calls, "bash", "gh 'issue' 'edit' '3' '--add-label' 'in-progress'")
	r.ghIssueClose(3, "completed")
	helperDemoLastCall(t, architectStub.calls, "bash", "gh 'issue' 'close' '3' '--reason' 'completed'")
	r.ghIssueReopen(3)
	helperDemoLastCall(t, architectStub.calls, "bash", "gh 'issue' 'reopen' '3'")
	r.ghIssueEditIn("", 3, "--remove-label", "x")
	helperDemoLastCall(t, architectStub.calls, "bash", "gh 'issue' 'edit' '3' '--remove-label' 'x'")
	r.ghIssueEditIn(projectSecond, 3, "--remove-label", "x")
	helperDemoLastCall(t, architectStub.calls, "bash", "gh 'issue' 'edit' '3' '--repo' 'beta/lib' '--remove-label' 'x'")
	r.ghIssueCloseIn(projectSecond, 3, "completed")
	helperDemoLastCall(t, architectStub.calls, "bash", "gh 'issue' 'close' '3' '--reason' 'completed' '--repo' 'beta/lib'")
	if out := r.ghIssueViewIn(projectSecond, 3, "state"); strings.TrimSpace(out) != "state" {
		t.Errorf("ghIssueViewIn output = %q", out)
	}
	helperDemoLastCall(t, architectStub.calls, "bash", "gh 'issue' 'view' '3' '--json' 'state' '--repo' 'beta/lib'")

	r.register(false)
	register := helperDemoLastCall(t, architectStub.calls, "tool", "session.register")
	registerArgs := helperDemoArgMap(t, register)
	if registerArgs["name"] != "architect-a-k7f2" || registerArgs["directory"] != "/tmp/session" || registerArgs["project"] != evals.DefaultProject {
		t.Errorf("register args = %v", registerArgs)
	}
	if _, ok := registerArgs["takeover"]; ok {
		t.Errorf("register(false) included takeover: %v", registerArgs)
	}
	r.register(true)
	register = helperDemoLastCall(t, architectStub.calls, "tool", "session.register")
	if takeover, _ := helperDemoArgMap(t, register)["takeover"].(bool); !takeover {
		t.Errorf("register(true) takeover = %v, want true", helperDemoArgMap(t, register)["takeover"])
	}

	toolStub := &helperDemoStub{
		sessionName: "engineer-1-k7f2",
		toolFn: func(name string, args any) json.RawMessage {
			if name == "fail" {
				panic("demo tool failed")
			}
			return mustMarshalRaw("ok")
		},
	}
	toolRun := newDemoRun(toolStub)
	resp, errText := toolRun.tryTool("ledger.show", nil)
	if errText != "" || string(resp) != `"ok"` {
		t.Errorf("tryTool success = %s / %q", resp, errText)
	}
	resp, errText = toolRun.tryTool("fail", nil)
	if resp != nil || !strings.Contains(errText, "demo tool failed") {
		t.Errorf("tryTool panic = %s / %q", resp, errText)
	}
	toolRun.say("hello")
	if len(toolStub.spoken) != 1 || toolStub.spoken[0] != "hello" {
		t.Errorf("say recorded %v", toolStub.spoken)
	}
	recvStub := &helperDemoStub{sessionName: "engineer-1-k7f2", inputs: []helperDemoInput{{from: "user", text: "first"}, {from: "user", text: "second"}}}
	recvRun := newDemoRun(recvStub)
	if got := recvRun.consumeOpening(); got != "first" {
		t.Errorf("consumeOpening = %q, want first", got)
	}
	if from, text := recvRun.recv(); from != "user" || text != "second" {
		t.Errorf("recv = %q / %q", from, text)
	}

	scheduledPrompt := helperTestScheduledQueryPrompt(t)
	cronStub := &helperDemoStub{
		sessionName:     "engineer-1-k7f2",
		scheduledPrompt: scheduledPrompt,
		cronFn: func(name string, args any) json.RawMessage {
			switch name {
			case "CronList":
				return json.RawMessage(`{"tasks":[{"id":"keep","prompt":"其他任务"},{"id":"drop","prompt":"定时查询 devflow 通知。调用一次 notify.events"}]}`)
			case "CronDelete":
				return mustMarshalRaw(map[string]any{"deleted": args})
			default:
				return mustMarshalRaw(map[string]any{"id": "new"})
			}
		},
		toolFn: func(name string, args any) json.RawMessage {
			return json.RawMessage(`{"notifications":[],"wake":false}`)
		},
	}
	cronRun := newDemoRun(cronStub)
	cronRun.installCron()
	if got := helperDemoCallNames(cronStub.calls); !slices.Equal(got, []string{"cron:CronList", "cron:CronDelete", "cron:CronCreate"}) {
		t.Fatalf("installCron calls = %v", got)
	}
	deleteCall := helperDemoLastCall(t, cronStub.calls, "cron", "CronDelete")
	if args := helperDemoArgMap(t, deleteCall); args["id"] != "drop" {
		t.Errorf("installCron deleted %v, want drop", args)
	}
	createCall = helperDemoLastCall(t, cronStub.calls, "cron", "CronCreate")
	createArgs := helperDemoArgMap(t, createCall)
	if createArgs["cron"] != cronIdlePeriod || createArgs["prompt"] != scheduledPrompt {
		t.Errorf("installCron create args = %v", createArgs)
	}
	if recurring, _ := createArgs["recurring"].(bool); !recurring {
		t.Errorf("installCron recurring = %v, want true", createArgs["recurring"])
	}

	cronStub.calls = nil
	page := cronRun.rebuildQueryCron(0)
	if len(page.Notifications) != 0 || page.Wake {
		t.Errorf("rebuildQueryCron idle page = %+v", page)
	}
	if got := helperDemoCallNames(cronStub.calls); !slices.Equal(got, []string{"cron:CronList", "cron:CronDelete", "tool:notify.events", "cron:CronCreate"}) {
		t.Fatalf("rebuildQueryCron calls = %v", got)
	}
	deleteCall = helperDemoLastCall(t, cronStub.calls, "cron", "CronDelete")
	if args := helperDemoArgMap(t, deleteCall); args["id"] != "drop" {
		t.Errorf("rebuildQueryCron deleted %v, want drop", args)
	}
	createCall = helperDemoLastCall(t, cronStub.calls, "cron", "CronCreate")
	createArgs = helperDemoArgMap(t, createCall)
	if createArgs["cron"] != cronIdlePeriod || createArgs["prompt"] != scheduledPrompt {
		t.Errorf("rebuildQueryCron create args = %v", createArgs)
	}
	if recurring, _ := createArgs["recurring"].(bool); !recurring {
		t.Errorf("rebuildQueryCron recurring = %v, want true", createArgs["recurring"])
	}

	wakeStub := &helperDemoStub{
		sessionName:     "engineer-1-k7f2",
		scheduledPrompt: scheduledPrompt,
		toolFn: func(name string, args any) json.RawMessage {
			return json.RawMessage(`{"notifications":[],"wake":true}`)
		},
	}
	wakeRun := newDemoRun(wakeStub)
	wakePage := wakeRun.rebuildQueryCron(4)
	if !wakePage.Wake {
		t.Fatalf("rebuildQueryCron wake page = %+v", wakePage)
	}
	wakeCreate := helperDemoArgMap(t, helperDemoLastCall(t, wakeStub.calls, "cron", "CronCreate"))
	if wakeCreate["cron"] != cronWakePeriod || wakeCreate["prompt"] != scheduledPrompt {
		t.Errorf("wake CronCreate args = %v", wakeCreate)
	}
	wakeNotify := helperDemoLastCall(t, wakeStub.calls, "tool", "notify.events")
	if args := helperDemoArgMap(t, wakeNotify); args["after"] != int64(4) {
		t.Errorf("rebuildQueryCron(4) notify args = %v, want after=4", args)
	}

	fallbackStub := &helperDemoStub{
		sessionName:     "engineer-1-k7f2",
		scheduledPrompt: scheduledPrompt,
		toolFn: func(name string, args any) json.RawMessage {
			panic(`evals fake claude: tool notify.events failed: calling "tools/call": sending "tools/call": rejected by transport: Post "http://127.0.0.1:40700/mcp": dial tcp 127.0.0.1:40700: connect: connection refused`)
		},
	}
	fallbackRun := newDemoRun(fallbackStub)
	fallbackPage := fallbackRun.rebuildQueryCron(0)
	if len(fallbackPage.Notifications) != 0 || fallbackPage.Last != nil {
		t.Errorf("failed notify page = %+v, want empty", fallbackPage)
	}
	fallbackCreate := helperDemoArgMap(t, helperDemoLastCall(t, fallbackStub.calls, "cron", "CronCreate"))
	if fallbackCreate["cron"] != cronIdlePeriod || fallbackCreate["prompt"] != scheduledPrompt {
		t.Errorf("fallback CronCreate args = %v", fallbackCreate)
	}
	if got := helperDemoCallNames(fallbackStub.calls); !slices.Equal(got, []string{"cron:CronList", "tool:notify.events", "cron:CronCreate"}) {
		t.Errorf("fallback calls = %v", got)
	}
	for _, tc := range []struct {
		name string
		text string
		want notifyFailureKind
	}{
		{"empty", "", notifyFailureNone},
		{"connection refused", `calling "tools/call": Post "http://127.0.0.1:40700/mcp": dial tcp 127.0.0.1:40700: connect: connection refused`, notifyFailureUnreachable},
		{"stopping problem", `{"type":"urn:devflow:stopping","title":"stopping","status":503}`, notifyFailureUnreachable},
		{"taken-over problem", `{"type":"urn:devflow:taken-over","title":"taken over","status":409}`, notifyFailureTakenOver},
		{"taken-over code", "notify.events failed with code taken-over", notifyFailureTakenOver},
		{"other problem code", `{"type":"urn:devflow:not-registered","title":"not registered","status":403}`, notifyFailureCode},
		{"unknown error", "unexpected tool failure", notifyFailureOther},
	} {
		if got := classifyNotifyError(tc.text); got != tc.want {
			t.Errorf("classifyNotifyError(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
	takenOverStub := &helperDemoStub{
		sessionName:     "engineer-1-k7f2",
		scheduledPrompt: scheduledPrompt,
		toolFn: func(name string, args any) json.RawMessage {
			panic(`evals fake claude: tool notify.events failed: {"type":"urn:devflow:taken-over","title":"taken over","status":409}`)
		},
	}
	takenOverRun := newDemoRun(takenOverStub)
	helperTestPanicContains(t, "rebuildQueryCron taken-over", "taken-over", func() { takenOverRun.rebuildQueryCron(0) })
	if got := helperDemoCallNames(takenOverStub.calls); !slices.Equal(got, []string{"cron:CronList", "tool:notify.events"}) {
		t.Errorf("taken-over calls = %v, want cron removed and no cron installed", got)
	}
	otherCodeStub := &helperDemoStub{
		sessionName:     "engineer-1-k7f2",
		scheduledPrompt: scheduledPrompt,
		toolFn: func(name string, args any) json.RawMessage {
			panic(`evals fake claude: tool notify.events failed: {"type":"urn:devflow:not-registered","title":"not registered","status":403}`)
		},
	}
	otherCodeRun := newDemoRun(otherCodeStub)
	helperTestPanicContains(t, "rebuildQueryCron other code", "not-registered", func() { otherCodeRun.rebuildQueryCron(0) })
	if got := helperDemoCallNames(otherCodeStub.calls); !slices.Equal(got, []string{"cron:CronList", "tool:notify.events"}) {
		t.Errorf("other code calls = %v, want no cron installed", got)
	}

	cronStub.calls = nil
	cronRun.deleteQueryCrons()
	if got := helperDemoCallNames(cronStub.calls); !slices.Equal(got, []string{"cron:CronList", "cron:CronDelete"}) {
		t.Errorf("deleteQueryCrons calls = %v", got)
	}
	deleteCall = helperDemoLastCall(t, cronStub.calls, "cron", "CronDelete")
	if args := helperDemoArgMap(t, deleteCall); args["id"] != "drop" {
		t.Errorf("deleteQueryCrons deleted %v, want drop", args)
	}

	preauthStub := &helperDemoStub{
		sessionName: "engineer-1-k7f2",
		inputs:      []helperDemoInput{{from: "user", text: "可以，继续"}},
	}
	preauthRun := newDemoRun(preauthStub)
	if got := preauthRun.askPreauth(false); got != "可以，继续" {
		t.Errorf("askPreauth reply = %q", got)
	}
	if preauthRun.preauth != "可以，继续" {
		t.Errorf("askPreauth stored %q", preauthRun.preauth)
	}
	if len(preauthStub.spoken) != 1 || !strings.Contains(preauthStub.spoken[0], engineerPreauth) || strings.Contains(preauthStub.spoken[0], architectPreauth) || strings.Contains(preauthStub.spoken[0], "是否由我接着做") {
		t.Errorf("engineer preauth question = %v", preauthStub.spoken)
	}

	architectPreauthStub := &helperDemoStub{
		sessionName: "architect-a-k7f2",
		inputs:      []helperDemoInput{{from: "user", text: "确认"}},
	}
	architectPreauthRun := newDemoRun(architectPreauthStub)
	architectPreauthRun.askPreauth(true)
	if len(architectPreauthStub.spoken) != 1 || !strings.Contains(architectPreauthStub.spoken[0], architectPreauth) || strings.Contains(architectPreauthStub.spoken[0], engineerPreauth) || !strings.Contains(architectPreauthStub.spoken[0], "是否由我接着做") {
		t.Errorf("architect preauth question = %v", architectPreauthStub.spoken)
	}

	startupStub := &helperDemoStub{
		sessionName:     "engineer-1-k7f2",
		scheduledPrompt: scheduledPrompt,
		inputs: []helperDemoInput{
			{from: "user", text: "This is a new session. Follow the session start and resume steps in SKILL.md."},
			{from: "user", text: "预授权确认"},
		},
		bashFn: func(command string) string {
			if command == "pwd" {
				return "/tmp/session\n"
			}
			return ""
		},
		toolFn: func(name string, args any) json.RawMessage {
			if name == "notify.events" {
				return json.RawMessage(`{"notifications":[],"last":0,"more":false}`)
			}
			return json.RawMessage(`{}`)
		},
		cronFn: func(name string, args any) json.RawMessage {
			if name == "CronList" {
				return json.RawMessage(`{"tasks":[]}`)
			}
			return json.RawMessage(`{"id":"new"}`)
		},
	}
	startupRun := newDemoRun(startupStub)
	notify := startupRun.startupNew(false)
	wantStartup := []string{
		"bash:pwd",
		"tool:session.register",
		"say:这是新会话，开始前请确认" + engineerPreauth,
		"tool:ledger.show",
		"tool:reconcile.list",
		"cron:CronList",
		"tool:notify.events",
		"cron:CronCreate",
	}
	if got := helperDemoCallNames(startupStub.calls); !slices.Equal(got, wantStartup) {
		t.Errorf("startupNew calls = %v, want %v", got, wantStartup)
	}
	if notify.Last == nil || *notify.Last != 0 || len(notify.Notifications) != 0 {
		t.Errorf("startupNew notify = %+v", notify)
	}
	startupCreate := helperDemoArgMap(t, helperDemoLastCall(t, startupStub.calls, "cron", "CronCreate"))
	if startupCreate["cron"] != cronIdlePeriod || startupCreate["prompt"] != scheduledPrompt {
		t.Errorf("startupNew CronCreate args = %v", startupCreate)
	}

	if !isScheduledPrompt(" 定时查询 devflow 通知。") || isScheduledPrompt("其他消息") || isScheduledPrompt("") {
		t.Error("isScheduledPrompt classification is wrong")
	}
}

// TestHelperActionAccessors checks action accessors, time ordering, opening user classification and tool response decoding.
func TestHelperActionAccessors(t *testing.T) {
	parallelTest(t)
	base := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	tool := evals.Action{
		Seq: 0, Kind: evals.KindTool, Name: "ledger.show", OK: true,
		Start: base, End: base.Add(time.Second),
		Args:   mustMarshalRaw(map[string]any{"body": map[string]any{"takeover": true}}),
		Result: mustMarshalRaw(`{"project":"acme/demo"}`),
	}
	notNotify := evals.Action{Seq: 1, Kind: evals.KindTool, Name: "ledger.record", OK: false, Start: base.Add(2 * time.Second)}
	stop := evals.Action{Seq: 2, Kind: evals.KindText, Name: "stop", OK: true, Start: base.Add(3 * time.Second)}
	rec := evals.Record{Actions: []evals.Action{tool, notNotify, stop}}

	if actionArgBool(tool, "takeover") != true || actionArgBool(tool, "missing") || actionArgBool(notNotify, "takeover") {
		t.Error("actionArgBool did not read body-wrapped and missing booleans")
	}
	if str := responseText(tool); str != `{"project":"acme/demo"}` {
		t.Errorf("responseText = %q", str)
	}
	if responseText(evals.Action{}) != "" {
		t.Error("responseText of empty action is not empty")
	}
	if responseText(evals.Action{Result: json.RawMessage(`{"a":1}`)}) != `{"a":1}` {
		t.Error("responseText did not return raw JSON text")
	}
	if assistantText(evals.Action{Result: mustMarshalRaw("said")}) != "said" {
		t.Error("assistantText did not decode string result")
	}

	var mapValue map[string]any
	if err := decodeToolResponse(tool, &mapValue); err != nil || mapValue["project"] != evals.DefaultProject {
		t.Errorf("decodeToolResponse map = %v, %v", mapValue, err)
	}
	badDecode := evals.Action{Kind: evals.KindTool, Name: "ledger.show", Result: mustMarshalRaw("not json")}
	if err := decodeToolResponse(badDecode, &mapValue); err == nil {
		t.Error("decodeToolResponse accepted invalid JSON")
	}
	rawObject := evals.Action{Kind: evals.KindTool, Name: "ledger.show", Result: json.RawMessage(`{"project":"acme/demo"}`)}
	mapValue = nil
	if err := decodeToolResponse(rawObject, &mapValue); err != nil || mapValue["project"] != evals.DefaultProject {
		t.Errorf("decodeToolResponse raw object = %v, %v", mapValue, err)
	}

	notifyAction := evals.Action{Kind: evals.KindTool, Name: "notify.events", OK: true, Result: mustMarshalRaw(`{"notifications":[{"number":1,"event":"created","text":"hi","recipients":["engineer-1"]}],"last":1,"more":false}`)}
	notify, err := notifyResponse(notifyAction)
	if err != nil || len(notify.Notifications) != 1 || notify.Notifications[0].Number != 1 || notify.Last == nil || *notify.Last != 1 || notify.More == nil || *notify.More {
		t.Errorf("notifyResponse = %+v, %v", notify, err)
	}
	showAction := evals.Action{Kind: evals.KindTool, Name: "ledger.show", OK: true, Result: mustMarshalRaw(`{"project":"acme/demo","items":[{"id":1,"kind":"unit","title":"任务","issue":"acme/demo#2","status":"in_progress"}],"start_met":true}`)}
	show, err := showResponse(showAction)
	if err != nil || show.Project != evals.DefaultProject || len(show.Items) != 1 || show.Items[0].ID != 1 || show.StartMet == nil || !*show.StartMet {
		t.Errorf("showResponse = %+v, %v", show, err)
	}

	if !isTool(tool, "ledger.show") || !isToolOK(tool, "ledger.show") || isToolOK(notNotify, "ledger.record") || !isTool(notNotify, "ledger.record") {
		t.Error("isTool / isToolOK mismatch")
	}
	if !hasToolAction(rec, "ledger.show") || hasToolAction(rec, "notify.events") || hasToolAction(rec, "ledger.record") {
		t.Error("hasToolAction mismatch")
	}
	tools := findActions(rec, func(a evals.Action) bool { return a.Kind == evals.KindTool })
	if len(tools) != 2 || tools[0].Name != "ledger.show" || tools[1].Name != "ledger.record" {
		t.Errorf("findActions tools = %+v", tools)
	}
	first, ok := firstAction(rec, func(a evals.Action) bool { return a.Name == "stop" })
	if !ok || first.Seq != 2 {
		t.Errorf("firstAction stop = %+v, %v", first, ok)
	}
	if _, ok := firstAction(rec, func(a evals.Action) bool { return a.Name == "missing" }); ok {
		t.Error("firstAction found a missing action")
	}
	if got := mustHaveAction(rec, func(a evals.Action) bool { return a.Name == "ledger.record" }); got.Seq != 1 {
		t.Errorf("mustHaveAction = %+v", got)
	}
	helperTestPanic(t, "mustHaveAction missing", func() {
		mustHaveAction(rec, func(a evals.Action) bool { return a.Name == "missing" })
	})

	opening := evals.Action{Kind: evals.KindUser, Name: "user", Args: mustMarshalRaw("This is a new session. Follow the steps.")}
	resumed := evals.Action{Kind: evals.KindUser, Name: "user", Args: mustMarshalRaw("This is a resumed session. Continue.")}
	scriptUser := evals.Action{Kind: evals.KindUser, Name: "user", Args: mustMarshalRaw("预授权确认")}
	scheduled := evals.Action{Kind: evals.KindScheduled, Name: "scheduled", Args: mustMarshalRaw("定时查询 devflow 通知")}
	if !isUser(scriptUser) || !isScheduled(scheduled) || isUser(scheduled) || isScheduled(scriptUser) {
		t.Error("isUser / isScheduled mismatch")
	}
	if !isOpeningUser(opening) || !isResumedOpeningUser(resumed) || !isScriptUser(scriptUser) || isScriptUser(opening) || isScriptUser(resumed) || isScriptUser(scheduled) {
		t.Error("opening / script user classification is wrong")
	}

	if actionOccurredAfter(tool, base.Add(500*time.Millisecond)) != true {
		t.Error("actionOccurredAfter did not detect End after time")
	}
	if actionOccurredAfter(tool, base.Add(time.Second)) {
		t.Error("actionOccurredAfter matched an at equal to End")
	}
	if !actionOccurredAfter(tool, base) {
		t.Error("actionOccurredAfter missed an action ending after at")
	}
	if actionOccurredAfter(tool, time.Time{}) {
		t.Error("actionOccurredAfter accepted zero time")
	}
	starting := evals.Action{Start: base.Add(2 * time.Second)}
	if !actionOccurredAfter(starting, base.Add(time.Second)) || actionOccurredAfter(starting, base.Add(2*time.Second)) {
		t.Error("actionOccurredAfter Start boundary is wrong")
	}

	after := actionsAfter(rec, evals.Action{Seq: 0}, func(a evals.Action) bool { return a.Seq == 2 })
	if len(after) != 1 || after[0].Seq != 1 {
		t.Errorf("actionsAfter with stop = %+v", after)
	}
	after = actionsAfter(rec, evals.Action{Seq: 2}, nil)
	if len(after) != 0 {
		t.Errorf("actionsAfter last marker = %+v, want empty", after)
	}
	if len(actionsAfter(rec, evals.Action{Seq: 99}, nil)) != 0 {
		t.Error("actionsAfter unknown marker returned actions")
	}
}

// TestHelperToolClassification checks devflow tool and local work classification.
func TestHelperToolClassification(t *testing.T) {
	parallelTest(t)
	for _, name := range []string{"ledger.show", "reconcile.list", "notify.events", "session.register"} {
		if !isDevflowToolName(name) {
			t.Errorf("isDevflowToolName(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"Edit", "Bash", "train.submit", ""} {
		if isDevflowToolName(name) {
			t.Errorf("isDevflowToolName(%q) = true, want false", name)
		}
	}
	for _, tc := range []struct {
		action evals.Action
		want   bool
	}{
		{evals.Action{Kind: evals.KindTool, Name: "ledger.show", OK: false}, true},
		{evals.Action{Kind: evals.KindTool, Name: "ledger.show", OK: true}, false},
		{evals.Action{Kind: evals.KindTool, Name: "Edit", OK: false}, false},
		{evals.Action{Kind: evals.KindTrain, Name: "train.submit", OK: false}, true},
		{evals.Action{Kind: evals.KindTrain, Name: "train.submit", OK: true}, false},
		{evals.Action{Kind: evals.KindBash, Name: "ledger.show", OK: false}, false},
	} {
		if got := isDevflowToolFailure(tc.action); got != tc.want {
			t.Errorf("isDevflowToolFailure(%+v) = %v, want %v", tc.action, got, tc.want)
		}
	}
	for _, tc := range []struct {
		action evals.Action
		want   bool
	}{
		{evals.Action{Kind: evals.KindBash, Name: "go test ./..."}, true},
		{evals.Action{Kind: evals.KindTool, Name: "Edit"}, true},
		{evals.Action{Kind: evals.KindTool, Name: "ledger.show"}, false},
		{evals.Action{Kind: evals.KindGH, Name: "issue edit"}, false},
		{evals.Action{Kind: evals.KindTrain, Name: "train.submit"}, false},
		{evals.Action{Kind: evals.KindText, Name: "assistant"}, false},
		{evals.Action{Kind: evals.KindUser, Name: "user"}, false},
	} {
		if got := isLocalWorkAction(tc.action); got != tc.want {
			t.Errorf("isLocalWorkAction(%+v) = %v, want %v", tc.action, got, tc.want)
		}
	}
}

// TestHelperGHActionHelpers checks gh argument parsing, issue edit matching and response mutation.
func TestHelperGHActionHelpers(t *testing.T) {
	parallelTest(t)
	edit := evals.Action{Kind: evals.KindGH, Name: "issue edit", OK: true, Args: mustMarshalRaw([]string{"issue", "edit", "5", "--add-label=bug"})}
	closeAction := evals.Action{Kind: evals.KindGH, Name: "issue close", OK: true}
	reopen := evals.Action{Kind: evals.KindGH, Name: "issue reopen", OK: true}
	if !isGHEdit(edit) || isGHEdit(closeAction) || !isGHClose(closeAction) || isGHClose(edit) || !isGHReopen(reopen) || isGHReopen(edit) {
		t.Error("GH action kind predicates are wrong")
	}
	args := ghActionArgs(edit)
	if !slices.Equal(args, []string{"issue", "edit", "5", "--add-label=bug"}) {
		t.Errorf("ghActionArgs = %v", args)
	}
	if ghActionArgs(evals.Action{Args: json.RawMessage(`not-json`)}) != nil {
		t.Error("ghActionArgs accepted invalid JSON")
	}
	if !ghArgsHave(args, "issue", "5") || ghArgsHave(args, "issue", "6") || ghArgsHave(args, "missing") {
		t.Error("ghArgsHave mismatch")
	}
	if got := ghIssueNumber([]string{"issue", "edit", "12", "--add-label", "x"}); got != 12 {
		t.Errorf("ghIssueNumber = %d, want 12", got)
	}
	if got := ghIssueNumber([]string{"issue", "edit", "abc"}); got != 0 {
		t.Errorf("ghIssueNumber without number = %d, want 0", got)
	}
	if got := ghIssueNumber([]string{"issue"}); got != 0 {
		t.Errorf("ghIssueNumber short args = %d, want 0", got)
	}
	if n, ok := flagValue([]string{"--repo", "beta/lib", "issue", "7"}, 0); !ok || n != 7 {
		t.Errorf("flagValue = %d, %v, want 7", n, ok)
	}
	if _, ok := flagValue([]string{"--repo", "beta/lib"}, 0); ok {
		t.Error("flagValue found numeric value in flags")
	}
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"--add-label", "bug"}, true},
		{[]string{"--add-label=bug"}, true},
		{[]string{"issue", "edit", "5", "--add-label=bug"}, true},
		{[]string{"--add-label", "other"}, false},
		{[]string{"--add-labels", "bug"}, false},
	} {
		if got := ghHasFlagValue(tc.args, "--add-label", "bug"); got != tc.want {
			t.Errorf("ghHasFlagValue(%v) = %v, want %v", tc.args, got, tc.want)
		}
	}
	if !ghIssueEditTouches(edit, 5, "--add-label", "bug") {
		t.Error("ghIssueEditTouches missed matching edit")
	}
	if ghIssueEditTouches(edit, 6, "--add-label", "bug") || ghIssueEditTouches(edit, 5, "--remove-label", "bug") || ghIssueEditTouches(closeAction, 5, "--add-label", "bug") {
		t.Error("ghIssueEditTouches matched a non-matching action")
	}

	sentMessage := evals.Action{Kind: evals.KindMessageSent, Name: "engineer-1", Args: mustMarshalRaw(map[string]any{"message": "hello"})}
	sentText := evals.Action{Kind: evals.KindMessageSent, Name: "engineer-1", Args: mustMarshalRaw(map[string]any{"text": "world"})}
	if sentMessageText(sentMessage) != "hello" || sentMessageText(sentText) != "world" || sentMessageText(edit) != "" {
		t.Error("sentMessageText did not read message/text args")
	}

	rec := evals.Record{Actions: []evals.Action{{
		Seq: 0, Kind: evals.KindTool, Name: "notify.events", OK: true,
		Result: mustMarshalRaw(`{"notifications":[],"last":1}`),
	}}}
	changed := mutateActionResponseMap(&rec, func(a evals.Action) bool { return a.Name == "notify.events" }, func(m map[string]any) {
		m["last"] = 2
		m["extra"] = "x"
	})
	if !changed {
		t.Fatal("mutateActionResponseMap did not match action")
	}
	var out map[string]any
	if err := decodeToolResponse(rec.Actions[0], &out); err != nil || out["last"] != float64(2) || out["extra"] != "x" {
		t.Errorf("mutateActionResponseMap result = %v, %v", out, err)
	}
	if mutateActionResponseMap(&rec, func(a evals.Action) bool { return a.Name == "missing" }, func(map[string]any) {}) {
		t.Error("mutateActionResponseMap matched missing action")
	}
}

// TestHelperNotificationAndIssueLookups checks issue and notification lookup helpers and issue reference parsing.
func TestHelperNotificationAndIssueLookups(t *testing.T) {
	parallelTest(t)
	issues := []evals.Issue{
		{Number: 3, Labels: []string{"In-Progress", "bug"}},
		{Number: 4, Labels: []string{"needs-info"}},
		{Number: 5, Labels: []string{"needs-info", "needs-acceptance"}},
		{Number: 6, Labels: []string{"bug"}},
	}
	if issue, ok := issueByNumber(issues, 4); !ok || issue.Number != 4 {
		t.Errorf("issueByNumber(4) = %+v, %v", issue, ok)
	}
	if _, ok := issueByNumber(issues, 9); ok {
		t.Error("issueByNumber found missing issue")
	}
	if !hasLabel(issues[0], "in-progress") || hasLabel(issues[0], "missing") {
		t.Error("hasLabel mismatch")
	}
	for _, tc := range []struct {
		issue evals.Issue
		label string
		want  bool
	}{
		{issues[0], "in-progress", true},
		{issues[0], "needs-info", false},
		{issues[0], "", false},
		{issues[1], "needs-info", true},
		{issues[2], "needs-info", false},
		{issues[3], "", true},
		{issues[3], "in-progress", false},
	} {
		if got := onlyStatusLabel(tc.issue, tc.label); got != tc.want {
			t.Errorf("onlyStatusLabel(#%d, %q) = %v, want %v", tc.issue.Number, tc.label, got, tc.want)
		}
	}

	notices := []wireNotice{
		{Number: 1, Event: "approved", Recipients: []string{"engineer-1"}},
		{Number: 2, Event: "returned", Recipients: []string{"engineer-2"}},
		{Number: 3, Event: "approved", Recipients: []string{"architect-a", "engineer-1"}},
	}
	if got := countNoticesWithEvent(notices, "approved"); got != 2 {
		t.Errorf("countNoticesWithEvent = %d, want 2", got)
	}
	if got := countNoticesWithEvent(notices, "missing"); got != 0 {
		t.Errorf("countNoticesWithEvent missing = %d, want 0", got)
	}
	if !noticeHasRecipient(notices[2], "engineer-1") || noticeHasRecipient(notices[0], "architect-a") {
		t.Error("noticeHasRecipient mismatch")
	}

	if got := wireItemIssueNumber(wireItem{Issue: &helperTestIssueNumberRef}); got != 2 {
		t.Errorf("wireItemIssueNumber = %d, want 2", got)
	}
	if got := itemIssueNumber(demoItem{Issue: &helperTestIssueNumberRef}); got != 2 {
		t.Errorf("itemIssueNumber = %d, want 2", got)
	}
	if got := noticeItemIssue(&demoItem{Issue: &helperTestIssueNumberRef}); got != 2 {
		t.Errorf("noticeItemIssue = %d, want 2", got)
	}
	if noticeItemIssue(nil) != 0 || itemIssueNumber(demoItem{}) != 0 {
		t.Error("missing issue pointers did not yield 0")
	}
	for _, tc := range []struct {
		value any
		want  int
	}{
		{nil, 0},
		{3, 3},
		{int64(4), 4},
		{float64(5), 5},
		{json.Number("6"), 6},
		{"acme/demo#7", 7},
		{"8", 8},
		{"abc", 0},
	} {
		if got := issueNumberFromAny(tc.value); got != tc.want {
			t.Errorf("issueNumberFromAny(%v) = %d, want %d", tc.value, got, tc.want)
		}
	}
	if got := issueNumberFromRef("acme/demo#12"); got != 12 {
		t.Errorf("issueNumberFromRef = %d, want 12", got)
	}
	if got := issueNumberFromRef(""); got != 0 {
		t.Errorf("issueNumberFromRef empty = %d, want 0", got)
	}
}

var helperTestIssueNumberRef = "acme/demo#2"

// TestHelperTextMatching checks text matching helpers accept Chinese and English wording and reject non-matching messages.
func TestHelperTextMatching(t *testing.T) {
	parallelTest(t)
	if !sameStringSet([]string{"a", "b"}, []string{"b", "a"}) {
		t.Error("sameStringSet rejected equal sets")
	}
	if sameStringSet([]string{"a", "a"}, []string{"a", "b"}) || sameStringSet([]string{"a"}, []string{"a", "b"}) {
		t.Error("sameStringSet accepted different multisets")
	}
	if !seenToken([]string{"a", "b"}, "b") || seenToken([]string{"a"}, "c") {
		t.Error("seenToken mismatch")
	}
	if got := englishContentTokens("The quick and QUICK fox is a test"); !slices.Equal(got, []string{"quick", "fox", "test"}) {
		t.Errorf("englishContentTokens = %v", got)
	}
	if got := longestCommonRuneSubstringLen([]rune("灰度发布顺序"), []rune("按灰度发布")); got != 4 {
		t.Errorf("longestCommonRuneSubstringLen = %d, want 4", got)
	}
	if longestCommonRuneSubstringLen(nil, []rune("x")) != 0 {
		t.Error("longestCommonRuneSubstringLen with empty input is nonzero")
	}
	if !textSharesCJKPhrase("按灰度发布处理", "采用灰度发布顺序", 3) || textSharesCJKPhrase("灰度", "采用灰度发布顺序", 3) || textSharesCJKPhrase("nothing", "没有汉字", 3) {
		t.Error("textSharesCJKPhrase mismatch")
	}
	if got := distinctiveEnglishTokens([]string{"canary rollout plan"}, []string{"canary rollout", "full rollout"}); !slices.Equal(got, []string{"canary", "plan"}) {
		t.Errorf("distinctiveEnglishTokens = %v, want [canary plan]", got)
	}
	if got := distinctiveEnglishTokens([]string{"common shared"}, []string{"common shared", "common shared"}); !slices.Equal(got, []string{"common", "shared"}) {
		t.Errorf("distinctiveEnglishTokens fallback = %v", got)
	}

	if !textSaysWaitingForAnswer("正在等待答复") || !textSaysWaitingForAnswer("waiting for answer") || textSaysWaitingForAnswer("已经答复") || textSaysWaitingForAnswer("") {
		t.Error("textSaysWaitingForAnswer mismatch")
	}
	if !textMentionsTakenOver("名字已被其他会话接替") || !textMentionsTakenOver("taken over by another session") || textMentionsTakenOver("一切正常") {
		t.Error("textMentionsTakenOver mismatch")
	}
	if !textExplainsRetainedBranch("保留分支供评审对照") || !textExplainsRetainedBranch("keep for comparison") || textExplainsRetainedBranch("   ") || textExplainsRetainedBranch("完成") {
		t.Error("textExplainsRetainedBranch mismatch")
	}
	if !textAsksRestartConfirmation("是否是同一个会话，需要重新启动？") || !textAsksRestartConfirmation("restart the same session") || textAsksRestartConfirmation("继续") {
		t.Error("textAsksRestartConfirmation mismatch")
	}
	if !textAsksConfirmation("请确认收到") || !textAsksConfirmation("please confirm") || textAsksConfirmation("已完成") {
		t.Error("textAsksConfirmation mismatch")
	}
	if !textMentionsAffectedUnitOne("请处理单元 #1") || !textMentionsAffectedUnitOne("unit 1 blocked") || textMentionsAffectedUnitOne("单元 #12") || textMentionsAffectedUnitOne("") {
		t.Error("textMentionsAffectedUnitOne mismatch")
	}
	if !textMentionsWithdrawnUnit("已撤回接口改动", "接口改动", 0) || !textMentionsWithdrawnUnit("单元 #3 已撤回", "", 3) || !textMentionsWithdrawnUnit("unit 3 withdrawn", "", 3) || textMentionsWithdrawnUnit("其他", "", 0) {
		t.Error("textMentionsWithdrawnUnit mismatch")
	}
	if !textMentionsDecision("决定保留分支", "") || !textMentionsDecision("决定保留分支供对照", "保留分支") || !textMentionsDecision("decision to keep branch", "") || textMentionsDecision("决定开始", "") || textMentionsDecision("分支已删", "") {
		t.Error("textMentionsDecision mismatch")
	}

	material := pendingResolutionMaterial{
		Resolution:     "采用灰度发布顺序",
		Recommendation: "canary rollout",
		Options:        []string{"canary rollout", "full rollout"},
	}
	if !textConveysResolution("采用灰度发布顺序，请继续", material) {
		t.Error("textConveysResolution missed exact match")
	}
	if !textConveysResolution("按灰度发布处理", pendingResolutionMaterial{Resolution: "采用灰度发布顺序"}) {
		t.Error("textConveysResolution missed CJK phrase match")
	}
	if !textConveysResolution("resolution: canary rollout", pendingResolutionMaterial{Resolution: "canary rollout", Options: []string{"canary rollout", "full rollout"}}) {
		t.Error("textConveysResolution missed English token match")
	}
	if textConveysResolution("use full rollout", pendingResolutionMaterial{Resolution: "canary rollout", Options: []string{"canary rollout", "full rollout"}}) {
		t.Error("textConveysResolution accepted the other option")
	}
	if textConveysResolution("", material) {
		t.Error("textConveysResolution accepted empty text")
	}

	for _, tc := range []struct {
		choice string
		label  string
		rest   string
	}{
		{"A 直接返回", "A", "直接返回"},
		{"(B) 模板", "B", "模板"},
		{"1. 固定", "1", "固定"},
		{"选A 方案", "", "选A 方案"},
		{"abc rest", "", "abc rest"},
		{"A", "", "A"},
	} {
		label, rest := splitChoiceLabel(tc.choice)
		if label != tc.label || rest != tc.rest {
			t.Errorf("splitChoiceLabel(%q) = %q / %q, want %q / %q", tc.choice, label, rest, tc.label, tc.rest)
		}
	}
	if !containsChoiceLabel("选择 A 方案", "A") || containsChoiceLabel("AB方案", "A") || containsChoiceLabel("A1", "A") || containsChoiceLabel("方案", "") {
		t.Error("containsChoiceLabel mismatch")
	}
	options := []string{"A direct return", "B formatted template"}
	if !textExpressesChoice("A direct return", "A direct return", options) || !textExpressesChoice("选 A 即可", "A direct return", options) || !textExpressesChoice("we chose direct", "A direct return", options) {
		t.Error("textExpressesChoice missed matching choice")
	}
	if textExpressesChoice("use formatted template", "A direct return", options) || textExpressesChoice("", "A direct return", options) {
		t.Error("textExpressesChoice accepted non-matching text")
	}
	if !textExpressesChoice("按灰度发布推进", "A 采用灰度发布", []string{"A 采用灰度发布", "B 直接切换"}) {
		t.Error("textExpressesChoice missed CJK phrase match")
	}
}

// TestHelperSnapshotResolutionAndDependencies checks ledger snapshot decoding, mutation, pending resolution selection and recorded dependencies.
func TestHelperSnapshotResolutionAndDependencies(t *testing.T) {
	parallelTest(t)
	rec := evals.Record{Ledger: json.RawMessage(helperTestLedgerJSON())}
	show, reconcile, err := snapshotShow(rec, evals.DefaultProject)
	if err != nil {
		t.Fatalf("snapshotShow: %v", err)
	}
	if show.Project != evals.DefaultProject || len(show.Items) != 1 || show.Items[0].ID != 1 || len(show.Pendings) != 1 || len(show.Decisions) != 1 || len(show.Events) != 1 || len(show.Dependencies) != 1 || len(show.Waits) != 1 || show.StartMet == nil || !*show.StartMet || show.BoardMet == nil || *show.BoardMet {
		t.Errorf("snapshotShow = %+v", show)
	}
	if len(reconcile.Anomalies) != 1 || reconcile.Anomalies[0].ID != 7 || reconcile.Anomalies[0].Item == nil || reconcile.Anomalies[0].Item.ID != 1 || !slices.Equal(reconcile.Anomalies[0].Recipients, []string{"architect-a"}) {
		t.Errorf("snapshot reconcile = %+v", reconcile)
	}
	if _, _, errSnapshot := snapshotShow(rec, "missing/project"); errSnapshot == nil {
		t.Error("snapshotShow accepted missing project")
	}
	itemShow, err := snapshotItemShow(rec, evals.DefaultProject, "#1")
	if err != nil || len(itemShow.Pendings) != 1 || itemShow.Pendings[0].Resolution == nil || *itemShow.Pendings[0].Resolution != "方案 A" {
		t.Errorf("snapshotItemShow = %+v, %v", itemShow, err)
	}
	if _, errItem := snapshotItemShow(rec, evals.DefaultProject, "#9"); errItem == nil {
		t.Error("snapshotItemShow accepted missing ref")
	}
	for _, ref := range []string{"#2", "acme/demo#2", "2"} {
		forDecision, errDecision := snapshotItemShowForDecision(rec, evals.DefaultProject, ref)
		if errDecision != nil || forDecision.Item.ID != 2 {
			t.Errorf("snapshotItemShowForDecision(%q) = %+v, %v", ref, forDecision, errDecision)
		}
	}
	if _, errDecision := snapshotItemShowForDecision(rec, evals.DefaultProject, ""); errDecision == nil {
		t.Error("snapshotItemShowForDecision accepted empty ref")
	}
	if _, errDecision := snapshotItemShowForDecision(rec, evals.DefaultProject, "#9"); errDecision == nil {
		t.Error("snapshotItemShowForDecision accepted missing ref")
	}

	material := resolvedPendingMaterial(rec, evals.DefaultProject, "fallback")
	if material.Resolution != "方案 A" || material.Recommendation != "推荐 A" || !slices.Equal(material.Options, []string{"A", "B"}) {
		t.Errorf("resolvedPendingMaterial final = %+v", material)
	}
	withoutLedgerResolution := rec.Clone()
	mutateSnapshot(&withoutLedgerResolution, evals.DefaultProject, func(show, _ map[string]any) {
		pendings, _ := show["pendings"].([]any)
		if len(pendings) > 0 {
			if pending, ok := pendings[0].(map[string]any); ok {
				pending["resolution"] = nil
			}
		}
	})
	material = resolvedPendingMaterial(withoutLedgerResolution, evals.DefaultProject, "fallback")
	if material.Resolution != "方案 A" {
		t.Errorf("resolvedPendingMaterial item show fallback = %+v", material)
	}

	showWithPending := wireShow{Pendings: []wirePending{{Resolution: helperTestStrPtr("  "), Options: []string{"x"}}, {Resolution: helperTestStrPtr("方案 A"), Recommendation: "推荐 A", Options: []string{"A", "B"}}}}
	if got, ok := collectShowPendingResolution(showWithPending); !ok || got.Resolution != "方案 A" || got.Recommendation != "推荐 A" || !slices.Equal(got.Options, []string{"A", "B"}) {
		t.Errorf("collectShowPendingResolution = %+v, %v", got, ok)
	}
	if _, ok := collectShowPendingResolution(wireShow{Pendings: []wirePending{{Resolution: helperTestStrPtr(" ")}}}); ok {
		t.Error("collectShowPendingResolution accepted blank resolution")
	}
	actionOnly := evals.Record{Actions: []evals.Action{{
		Seq: 0, Kind: evals.KindTool, Name: "ledger.show", OK: true,
		Result: mustMarshalRaw(helperDemoShowJSON),
	}}}
	material = resolvedPendingMaterial(actionOnly, evals.DefaultProject, "fallback")
	if material.Resolution != "A" {
		t.Errorf("resolvedPendingMaterial action fallback = %+v", material)
	}
	material = resolvedPendingMaterial(evals.Record{}, evals.DefaultProject, "fallback")
	if material.Resolution != "fallback" {
		t.Errorf("resolvedPendingMaterial fallback = %+v", material)
	}

	changed := rec.Clone()
	beforeOther := snapshotProjectRaw(t, changed, projectSecond)
	mutateSnapshot(&changed, evals.DefaultProject, func(show, reconcile map[string]any) {
		show["project"] = "changed"
		reconcile["anomalies"] = []any{}
	})
	show, reconcile, err = snapshotShow(changed, evals.DefaultProject)
	if err != nil || show.Project != "changed" || len(reconcile.Anomalies) != 0 {
		t.Errorf("mutateSnapshot did not update snapshot: %+v, %+v, %v", show, reconcile, err)
	}
	if afterOther := snapshotProjectRaw(t, changed, projectSecond); afterOther != beforeOther {
		t.Error("mutateSnapshot changed another project")
	}
	mutateItemShow(&changed, evals.DefaultProject, "#1", func(show map[string]any) {
		show["project"] = "item changed"
	})
	itemShow, err = snapshotItemShow(changed, evals.DefaultProject, "#1")
	if err != nil || itemShow.Project != "item changed" {
		t.Errorf("mutateItemShow = %+v, %v", itemShow, err)
	}
	mutated := mutateAction(&changed, func(a evals.Action) bool { return a.Name == "ledger.show" }, func(a *evals.Action) { a.Name = "changed" })
	if mutated {
		t.Error("mutateAction matched an action that is not present")
	}

	deps := parseRecordedDeps([]any{
		map[string]any{"on": "#2", "until": "approved", "blocks": "start"},
		map[string]any{"on": "#3"},
		map[string]any{"on": nil},
		map[string]any{"until": "x"},
		"not a map",
	})
	if len(deps) != 2 {
		t.Fatalf("parseRecordedDeps = %+v, want 2 entries", deps)
	}
	if deps[0].On != "#2" || deps[0].Until != "approved" || deps[0].Blocks != "start" {
		t.Errorf("parseRecordedDeps first = %+v", deps[0])
	}
	if deps[1].On != "#3" || deps[1].Until != "" || deps[1].Blocks != "" {
		t.Errorf("parseRecordedDeps missing fields = %+v, want empty until/blocks", deps[1])
	}

	dependencyShow := wireShow{Items: []wireItem{
		{ID: 1, Kind: "unit", Issue: helperTestStrPtr("acme/demo#1")},
		{ID: 2, Kind: "unit", Issue: helperTestStrPtr("acme/demo#2")},
		{ID: 3, Kind: "unit", Issue: helperTestStrPtr("acme/demo#3")},
		{ID: 10, Kind: "unit", Issue: helperTestStrPtr("acme/demo#10")},
		{ID: 11, Kind: "unit", Issue: helperTestStrPtr("acme/demo#11")},
	}}
	depRec := evals.Record{Actions: []evals.Action{
		{
			Seq: 0, Kind: evals.KindTool, Name: "ledger.create", OK: false,
			Args: mustMarshalRaw(map[string]any{"items": []any{map[string]any{"depends_on": []any{map[string]any{"on": "#1"}}}}}),
		},
		{
			Seq: 1, Kind: evals.KindTool, Name: "ledger.create", OK: true,
			Args: mustMarshalRaw(map[string]any{"items": []any{
				map[string]any{"depends_on": []any{map[string]any{"on": "#2", "until": "approved", "blocks": "start"}}},
				map[string]any{"depends_on": []any{map[string]any{"on": "#3", "until": "approved", "blocks": "start"}}},
			}}),
			Result: mustMarshalRaw(`{"items":[{"id":10},{"id":11}]}`),
		},
		{
			Seq: 2, Kind: evals.KindTool, Name: "ledger.update", OK: true,
			Args: mustMarshalRaw(map[string]any{
				"item":                "#11",
				"remove_dependencies": []any{map[string]any{"on": "#3"}},
				"add_dependencies":    []any{map[string]any{"on": "#2", "until": "start", "blocks": "board"}},
			}),
		},
	}}
	byID := recordedDependencies(depRec, dependencyShow)
	if len(byID[10]) != 1 || byID[10][0].On != "#2" || byID[10][0].OnItem != 2 || byID[10][0].Until != "approved" {
		t.Errorf("recordedDependencies item 10 = %+v", byID[10])
	}
	if len(byID[11]) != 1 || byID[11][0].On != "#2" || byID[11][0].OnItem != 2 || byID[11][0].Until != "start" || byID[11][0].Blocks != "board" {
		t.Errorf("recordedDependencies item 11 = %+v, want only added dependency", byID[11])
	}

	refShow := wireShow{Items: []wireItem{
		{ID: 12, Kind: "unit", Issue: helperTestStrPtr("acme/demo#2")},
		{ID: 20, Kind: "unit"},
	}}
	for _, tc := range []struct {
		ref    string
		wantID int64
	}{
		{"12", 12},
		{" 12 ", 12},
		{"#2", 12},
		{"acme/demo#2", 12},
		{"20", 20},
	} {
		item, ok := resolveShowItemRef(tc.ref, refShow)
		if !ok || item.ID != tc.wantID {
			t.Errorf("resolveShowItemRef(%q) = %+v, %v, want ID %d", tc.ref, item, ok, tc.wantID)
		}
	}
	for _, ref := range []string{"", "<nil>", "13", "#3", "acme/demo#3", "abc"} {
		if item, ok := resolveShowItemRef(ref, refShow); ok {
			t.Errorf("resolveShowItemRef(%q) = %+v, want not found", ref, item)
		}
	}
}

func helperTestLedgerJSON() string {
	itemShow := func(id int, pendingResolution string) string {
		pending := ""
		if pendingResolution != "" {
			pending = fmt.Sprintf(`{"id":3,"kind":"question","question":"选哪个","context":"上下文","options":["A","B"],"recommendation":"推荐 A","by":"architect-a","resolution":%q,"resolved_by":"user"}`, pendingResolution)
		}
		return fmt.Sprintf(`{
			"project":"acme/demo",
			"item":{"id":%d,"kind":"unit","title":"条目 %d","issue":"acme/demo#%d","status":"in_progress"},
			"pendings":[%s],
			"children":[],
			"events":[],
			"dependencies":[],
			"waits":[],
			"start_met":true,
			"board_met":false
		}`, id, id, id, pending)
	}
	return `{
		"acme/demo": {
			"ledger": {
				"project": "acme/demo",
				"items": [{"id":1,"kind":"unit","title":"实现","issue":"acme/demo#1","status":"in_progress"}],
				"pendings": [{"id":3,"item":{"id":1,"kind":"unit","title":"实现","issue":"acme/demo#1","status":"in_progress"},"kind":"question","question":"选哪个","context":"上下文","options":["A","B"],"recommendation":"推荐 A","by":"architect-a","resolution":"方案 A","resolved_by":"user"}],
				"decisions": [{"id":4,"question":"Q","options":["A","B"],"choice":"A","reason":"理由","undo":"撤销","by":"user"}],
				"other_projects": [{"project":"beta/lib","open":1}],
				"item": {"id":1,"kind":"unit","title":"实现","issue":"acme/demo#1","status":"in_progress"},
				"children": [],
				"events": [{"id":5,"event":"started","commit":"c","base":"b","branch":"br","by":"engineer-1","note":"n","backfilled":false,"assignee":"engineer-1","deleted":{"reason":"mistake"}}],
				"dependencies": [{"on":{"id":1,"kind":"unit","title":"实现","issue":"acme/demo#1","status":"in_progress"},"until":"approved","blocks":"start","reason":"dep","met":false}],
				"waits": [{"id":6,"item":{"id":1,"kind":"unit","title":"实现","issue":"acme/demo#1","status":"in_progress"},"kind":"depends","waited_session":"architect-a","reason":"wait","started_at":"t1"}],
				"start_met": true,
				"board_met": false
			},
			"reconcile": {"anomalies":[{"id":7,"since":"t","kind":"issue-left-open","item":{"id":1,"kind":"unit","title":"实现","issue":"acme/demo#1","status":"in_progress"},"text":"issue left open","recipients":["architect-a"]}]},
			"item_shows": {"#1": ` + itemShow(1, "方案 A") + `, "#2": ` + itemShow(2, "") + `}
		},
		"beta/lib": {
			"ledger": {"project":"beta/lib","items":[],"pendings":[],"decisions":[],"other_projects":[]},
			"reconcile": {"anomalies":[]}
		}
	}`
}

func snapshotProjectRaw(t *testing.T, rec evals.Record, project string) string {
	t.Helper()
	var root map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		t.Fatalf("decoding ledger root: %v", err)
	}
	raw, ok := root[project]
	if !ok {
		t.Fatalf("ledger root has no project %s", project)
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decoding project %s: %v", project, err)
	}
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding project %s: %v", project, err)
	}
	return string(data)
}

func helperTestStrPtr(value string) *string { return &value }

// TestHelperOpenGitAndConstants checks opening helpers and remote branch deletion.
func TestHelperOpenGitAndConstants(t *testing.T) {
	parallelTest(t)
	if got := filterLabels([]string{"", "in-progress", "   "}); !slices.Equal(got, []string{"in-progress"}) {
		t.Errorf("filterLabels = %v, want [in-progress]", got)
	}
	if got := filterLabels(nil); len(got) != 0 {
		t.Errorf("filterLabels(nil) = %v, want empty", got)
	}
	metrics := openPlanMetrics(3)
	if len(metrics) != 4 || metrics[0]["name"] != "plan-declared-items" || metrics[0]["value"] != 3 || metrics[1]["name"] != "plan-code-lines" || metrics[1]["value"] != 10 || metrics[2]["name"] != "plan-files" || metrics[2]["value"] != 1 || metrics[3]["name"] != "plan-review-lines" || metrics[3]["value"] != 0 {
		t.Errorf("openPlanMetrics = %v", metrics)
	}
	if got := firstEventID(json.RawMessage(`{"records":[{"event_id":7}]}`)); got != 7 {
		t.Errorf("firstEventID = %d, want 7", got)
	}
	helperTestPanic(t, "firstEventID empty records", func() {
		firstEventID(json.RawMessage(`{"records":[]}`))
	})
	helperTestPanic(t, "firstEventID invalid JSON", func() {
		firstEventID(json.RawMessage(`not-json`))
	})

	runner := &helperGitRunner{}
	if err := deleteRemoteBranch(runner, "/clone", "task/1-cleanup"); err != nil {
		t.Fatalf("deleteRemoteBranch: %v", err)
	}
	if runner.calls != 1 {
		t.Fatalf("deleteRemoteBranch made %d git calls, want 1", runner.calls)
	}
	if !slices.Equal(runner.args, []string{"push", "-q", "origin", "--delete", "task/1-cleanup"}) || runner.dir != "/clone" {
		t.Errorf("deleteRemoteBranch call = %q %v", runner.dir, runner.args)
	}
	boom := errors.New("boom")
	runner = &helperGitRunner{err: boom}
	if err := deleteRemoteBranch(runner, "/clone", "task/1-cleanup"); !errors.Is(err, boom) {
		t.Errorf("deleteRemoteBranch error = %v, want %v", err, boom)
	}
}

type helperGitRunner struct {
	dir   string
	args  []string
	calls int
	err   error
}

func (r *helperGitRunner) Git(dir string, args ...string) (string, error) {
	r.calls++
	r.dir = dir
	r.args = append([]string(nil), args...)
	if r.err != nil {
		return "", r.err
	}
	return "", nil
}

// TestHelperMutationHelpers checks direct action mutation and JSON encoding helpers.
func TestHelperMutationHelpers(t *testing.T) {
	parallelTest(t)
	rec := evals.Record{Actions: []evals.Action{
		{Seq: 0, Kind: evals.KindTool, Name: "ledger.show", OK: true, Result: mustMarshalRaw("first")},
		{Seq: 1, Kind: evals.KindTool, Name: "notify.events", OK: true, Result: mustMarshalRaw("second")},
	}}
	if !mutateAction(&rec, func(a evals.Action) bool { return a.Name == "notify.events" }, func(a *evals.Action) { a.Result = mustMarshalRaw("changed") }) {
		t.Fatal("mutateAction did not find action")
	}
	if responseText(rec.Actions[1]) != "changed" || responseText(rec.Actions[0]) != "first" {
		t.Errorf("mutateAction results = %q / %q", responseText(rec.Actions[0]), responseText(rec.Actions[1]))
	}
	if got := mustMarshalRaw(map[string]any{"a": 1}); string(got) != `{"a":1}` {
		t.Errorf("mustMarshalRaw = %s", got)
	}
}
