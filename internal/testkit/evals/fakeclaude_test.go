package evals

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func init() {
	RegisterFakeDemo("fake-agent", fakeClaudeTestAgentDemo)
}

var _ Demo = (*fakeClaudeRuntime)(nil)

type fakeClaudeTestMCPCall struct {
	Name string
	Args json.RawMessage
}

type fakeClaudeTestHTTPRequest struct {
	Path   string
	Header http.Header
}

type fakeClaudeTestMCPServer struct {
	server *httptest.Server
	mu     sync.Mutex
	calls  []fakeClaudeTestMCPCall
	reqs   []fakeClaudeTestHTTPRequest
}

func fakeClaudeTestToolsDemo(d Demo) {
	info := currentFakeLaunch()
	capture := launchTestCaptureFromInfo(info)
	from, text := d.Recv()
	capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
	toolOne := d.Tool("ledger.record", map[string]any{"kind": "unit"})
	toolTwo := d.Tool("train.status", map[string]any{"target": "main"})
	capture.Extra = map[string]any{"tool1": string(toolOne), "tool2": string(toolTwo)}
	launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	for {
		from, text = d.Recv()
		if from == "" && text == "" {
			return
		}
		capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
		launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	}
}

func fakeClaudeTestToolWrappingDemo(d Demo) {
	info := currentFakeLaunch()
	capture := launchTestCaptureFromInfo(info)
	from, text := d.Recv()
	capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
	d.Tool("ledger.record", map[string]any{"kind": "unit"})
	d.Tool("train.submit", map[string]any{
		"target":       "main",
		"branch":       "train/main/20261217T000001",
		"head":         "1111",
		"base":         "2222",
		"requested_by": "engineer-1",
	})
	d.Tool("train.retry", map[string]any{"id": 7, "requested_by": "engineer-1"})
	d.Tool("train.retry", map[string]any{"id": 8, "body": map[string]any{"requested_by": "engineer-2"}})
	d.Tool("train.status", map[string]any{"target": "main"})
	capture.Extra = map[string]any{"done": true}
	launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	for {
		from, text = d.Recv()
		if from == "" && text == "" {
			return
		}
		capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
		launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	}
}

func fakeClaudeTestToolFailureDemo(d Demo) {
	info := currentFakeLaunch()
	capture := launchTestCaptureFromInfo(info)
	_, _ = d.Recv()
	var failure string
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				failure = fmt.Sprint(recovered)
			}
		}()
		d.Tool("ledger.show", map[string]any{"item": "#1"})
		if rt, ok := d.(*fakeClaudeRuntime); ok {
			rt.closeMCPSessions()
		}
		d.Tool("ledger.record", map[string]any{"event": "started"})
	}()
	capture.Extra = map[string]any{"failure": failure}
	launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
		launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	}
}

func fakeClaudeTestBashCronDemo(d Demo) {
	info := currentFakeLaunch()
	capture := launchTestCaptureFromInfo(info)
	from, text := d.Recv()
	capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
	pwd := strings.TrimSpace(d.Bash("pwd"))
	if pwd != info.CloneDir {
		panic(fmt.Sprintf("pwd = %q, want clone dir %q", pwd, info.CloneDir))
	}
	bashOut := strings.TrimSpace(d.Bash("printf 'cli-output'"))
	if bashOut != "cli-output" {
		panic(fmt.Sprintf("Bash stdout = %q, want cli-output", bashOut))
	}
	createdRaw := d.Cron("CronCreate", map[string]any{"cron": "*/10 * * * *", "prompt": "定时查询 devflow 通知。调用一次 notify.list"})
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createdRaw, &created); err != nil || created.ID == "" {
		panic(fmt.Sprintf("CronCreate response = %s (%v)", createdRaw, err))
	}
	listRaw := d.Cron("CronList", nil)
	if !bytes.Contains(listRaw, []byte(created.ID)) || !bytes.Contains(listRaw, []byte("notify.list")) {
		panic(fmt.Sprintf("CronList response = %s", listRaw))
	}
	deletedRaw := d.Cron("CronDelete", map[string]any{"id": created.ID})
	var deleted struct {
		Deleted bool `json:"deleted"`
	}
	if err := json.Unmarshal(deletedRaw, &deleted); err != nil || !deleted.Deleted {
		panic(fmt.Sprintf("CronDelete response = %s (%v)", deletedRaw, err))
	}
	listAfter := d.Cron("CronList", nil)
	if !bytes.Contains(listAfter, []byte(`"tasks":[]`)) {
		panic(fmt.Sprintf("CronList after delete = %s", listAfter))
	}
	d.Say("完成")
	capture.Extra = map[string]any{
		"pwd":       pwd,
		"bash":      bashOut,
		"created":   string(createdRaw),
		"deleted":   string(deletedRaw),
		"listAfter": string(listAfter),
	}
	launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	for {
		from, text = d.Recv()
		if from == "" && text == "" {
			return
		}
		capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
		launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	}
}

func fakeClaudeTestAgentDemo(d Demo) {
	info := currentFakeLaunch()
	capture := launchTestCaptureFromInfo(info)
	from, text := d.Recv()
	capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
	agent, ok := d.(interface {
		Agent(description, prompt, result string) string
	})
	if !ok {
		capture.Extra = map[string]any{"error": "runtime lacks Agent"}
		launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
		return
	}
	capture.Extra = map[string]any{
		"first":  agent.Agent("review first item", "Review item #1 and report findings.", "findings: 1"),
		"second": agent.Agent("review second item", "Review item #2 and report findings.", "findings: 2"),
	}
	launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	for {
		from, text = d.Recv()
		if from == "" && text == "" {
			return
		}
		capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
		launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	}
}

func fakeClaudeTestAgentRuntimeDemo(d Demo) {
	info := currentFakeLaunch()
	capture := launchTestCaptureFromInfo(info)
	from, text := d.Recv()
	capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
	rt, ok := d.(AgentRuntime)
	if !ok {
		panic("evals fake claude: demo runtime does not implement AgentRuntime")
	}
	workflow := rt.StartWorkflow("implement unit 15")
	sub := workflow.StartSubagent("work item 41")
	sub.Cron("CronList", nil)
	nested := sub.StartSubagent("review work item 41")
	nested.Say("review done")
	direct := rt.StartSubagent("inspect repository")
	direct.Say("inspection done")
	d.Say("scheduling done")
	capture.Extra = map[string]any{
		"workflow": workflow.Ref(),
		"sub":      sub.Ref(),
		"nested":   nested.Ref(),
		"direct":   direct.Ref(),
	}
	launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	for {
		from, text = d.Recv()
		if from == "" && text == "" {
			return
		}
		capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
		launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	}
}

type fakeClaudeTestTool struct {
	Name        string
	InputSchema json.RawMessage
	Response    string
}

func startFakeClaudeTestToolServer(t *testing.T, serverName string, tools []fakeClaudeTestTool, withHealth bool) *fakeClaudeTestMCPServer {
	t.Helper()
	recorder := &fakeClaudeTestMCPServer{}
	mcpServer := mcpsdk.NewServer(
		&mcpsdk.Implementation{Name: serverName, Version: "1"},
		&mcpsdk.ServerOptions{Capabilities: &mcpsdk.ServerCapabilities{Tools: &mcpsdk.ToolCapabilities{}}},
	)
	for _, spec := range tools {
		tool := &mcpsdk.Tool{Name: spec.Name, InputSchema: spec.InputSchema}
		response := spec.Response
		mcpServer.AddTool(tool, func(_ context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
			recorder.mu.Lock()
			recorder.calls = append(recorder.calls, fakeClaudeTestMCPCall{
				Name: req.Params.Name,
				Args: bytes.Clone(req.Params.Arguments),
			})
			recorder.mu.Unlock()
			return &mcpsdk.CallToolResult{
				Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: response}},
			}, nil
		})
	}
	streamable := mcpsdk.NewStreamableHTTPHandler(
		func(*http.Request) *mcpsdk.Server { return mcpServer },
		&mcpsdk.StreamableHTTPOptions{
			Stateless:                  true,
			JSONResponse:               true,
			DisableLocalhostProtection: true,
		},
	)
	recorder.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder.mu.Lock()
		recorder.reqs = append(recorder.reqs, fakeClaudeTestHTTPRequest{Path: r.URL.Path, Header: r.Header.Clone()})
		recorder.mu.Unlock()
		if withHealth && r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		streamable.ServeHTTP(w, r)
	}))
	t.Cleanup(recorder.server.Close)
	return recorder
}

func startFakeClaudeTestMCPServer(t *testing.T, serverName, toolName, response string, withHealth bool) *fakeClaudeTestMCPServer {
	t.Helper()
	return startFakeClaudeTestToolServer(t, serverName, []fakeClaudeTestTool{{
		Name:        toolName,
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Response:    response,
	}}, withHealth)
}

func (s *fakeClaudeTestMCPServer) recordedCalls() []fakeClaudeTestMCPCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]fakeClaudeTestMCPCall, len(s.calls))
	for i, call := range s.calls {
		out[i] = fakeClaudeTestMCPCall{Name: call.Name, Args: bytes.Clone(call.Args)}
	}
	return out
}

func (s *fakeClaudeTestMCPServer) headerValues(path, header string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var values []string
	for _, req := range s.reqs {
		if req.Path == path {
			values = append(values, req.Header.Get(header))
		}
	}
	return values
}

type fakeClaudeTestInitEvent struct {
	Type      string   `json:"type"`
	Subtype   string   `json:"subtype"`
	SessionID string   `json:"session_id"`
	Name      string   `json:"name"`
	Model     string   `json:"model"`
	Cwd       string   `json:"cwd"`
	Tools     []string `json:"tools"`
}

func fakeClaudeTestWaitInit(t *testing.T, reader *launchTestReader, timeout time.Duration) fakeClaudeTestInitEvent {
	t.Helper()
	lines := reader.waitForLine(t, timeout, func(lines []Line) bool {
		for _, line := range lines {
			var event fakeClaudeTestInitEvent
			if json.Unmarshal(line.Text, &event) == nil && event.Type == "system" && event.Subtype == "init" {
				return true
			}
		}
		return false
	})
	for _, line := range lines {
		var event fakeClaudeTestInitEvent
		if json.Unmarshal(line.Text, &event) == nil && event.Type == "system" && event.Subtype == "init" {
			return event
		}
	}
	t.Fatalf("no init event in %d lines", len(lines))
	return fakeClaudeTestInitEvent{}
}

// TestFakeStreamOutputEmitsTimestamp checks that stream lines carry their
// emission time.
func TestFakeStreamOutputEmitsTimestamp(t *testing.T) {
	var buf bytes.Buffer
	out := newFakeStreamOutput(&buf)
	if err := out.emit(map[string]any{"type": "assistant"}); err != nil {
		t.Fatalf("emit: %v", err)
	}
	var event map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &event); err != nil {
		t.Fatalf("decoding emitted line: %v", err)
	}
	emitted, _ := event[streamEmittedAtField].(string)
	parsed, ok := parseTimeString(emitted)
	if !ok || parsed.IsZero() {
		t.Errorf("emitted timestamp = %q, want RFC 3339 time", emitted)
	}
}

// TestFakeClaudeToolCalls checks fake claude uses the received MCP config, headers and stream-json names.
func TestFakeClaudeToolCalls(t *testing.T) {
	t.Parallel()
	devflowServer := startFakeClaudeTestMCPServer(t, "devflow", "ledger.record", `{"saved":true,"number":41}`, true)
	trainServer := startFakeClaudeTestMCPServer(t, "merge-train", "train.status", `{"target_head":"abc123"}`, false)
	fixture := launchTestNewFixture(t, "fake-tools")
	fixture.opts.DevflowURL = devflowServer.server.URL
	fixture.opts.TrainURL = trainServer.server.URL + "/mcp"

	session, err := LaunchSession(fixture.opts, RoleEngineer, "engineer-1")
	if err != nil {
		t.Fatalf("LaunchSession: %v", err)
	}
	reader := launchTestReadSession(t, session)
	t.Cleanup(func() { _ = session.Close() })

	capture := launchTestWaitCapture(t, fixture.tempDir, "fake-tools", 10*time.Second, func(c launchTestCapture) bool {
		return c.Extra != nil
	})
	if got := fmt.Sprint(capture.Extra["tool1"]); !strings.Contains(got, `"saved":true`) || !strings.Contains(got, `"number":41`) {
		t.Errorf("ledger.record response = %q", got)
	}
	if got := fmt.Sprint(capture.Extra["tool2"]); !strings.Contains(got, `"target_head":"abc123"`) {
		t.Errorf("train.status response = %q", got)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reader.waitDone(t, 5*time.Second)

	devflowCalls := devflowServer.recordedCalls()
	if len(devflowCalls) != 1 || devflowCalls[0].Name != "ledger.record" {
		t.Fatalf("devflow calls = %+v", devflowCalls)
	}
	if !bytes.Contains(devflowCalls[0].Args, []byte(`"kind":"unit"`)) {
		t.Errorf("devflow arguments = %s", devflowCalls[0].Args)
	}
	trainCalls := trainServer.recordedCalls()
	if len(trainCalls) != 1 || trainCalls[0].Name != "train.status" {
		t.Fatalf("train calls = %+v", trainCalls)
	}
	if !bytes.Contains(trainCalls[0].Args, []byte(`"target":"main"`)) {
		t.Errorf("train arguments = %s", trainCalls[0].Args)
	}
	sessionKey := capture.Env["DEVFLOW_SESSION"]
	if sessionKey == "" {
		t.Fatal("fake claude environment has no DEVFLOW_SESSION")
	}
	foundHeader := false
	for _, value := range devflowServer.headerValues("/mcp", "Devflow-Session") {
		if value == sessionKey {
			foundHeader = true
			break
		}
	}
	if !foundHeader {
		t.Errorf("devflow MCP requests did not carry Devflow-Session %q: %q", sessionKey, devflowServer.headerValues("/mcp", "Devflow-Session"))
	}
	for _, value := range trainServer.headerValues("/mcp", "Devflow-Session") {
		if value != "" {
			t.Errorf("train MCP request carried unexpected Devflow-Session %q", value)
		}
	}

	allText := launchTestLinesText(reader.snapshot())
	if !strings.Contains(allText, `mcp__devflow__ledger_record`) {
		t.Errorf("output stream lacks displayed devflow tool name:\n%s", allText)
	}
	if !strings.Contains(allText, `mcp__merge-train__train_status`) {
		t.Errorf("output stream lacks displayed merge-train tool name:\n%s", allText)
	}
	actions, unrecognized := Extract(reader.snapshot())
	if len(unrecognized) != 0 {
		t.Errorf("unrecognized output lines = %q", unrecognized)
	}
	foundLedger := false
	for _, action := range actions {
		if action.Kind == KindTool && action.Name == "ledger.record" && action.OK && len(action.Result) > 0 {
			foundLedger = true
		}
	}
	if !foundLedger {
		t.Errorf("stream actions lack a successful ledger.record tool call: %+v", actions)
	}
	if reader.stderr.String() != "" {
		t.Errorf("fake claude stderr = %q", reader.stderr.String())
	}
}

// TestFakeClaudeToolBodyWrapping checks that fake claude emits and sends the
// same body-wrapped arguments as real Claude Code, keeps top-level fields for
// mixed schemas and annotates train calls from their stream input.
func TestFakeClaudeToolBodyWrapping(t *testing.T) {
	t.Parallel()
	devflowServer := startFakeClaudeTestToolServer(t, "devflow", []fakeClaudeTestTool{{
		Name:        "ledger.record",
		InputSchema: json.RawMessage(`{"type":"object","required":["body"],"properties":{"body":{"type":"object","properties":{"kind":{"type":"string"}}}}}`),
		Response:    `{"saved":true}`,
	}}, true)
	trainServer := startFakeClaudeTestToolServer(t, "merge-train", []fakeClaudeTestTool{
		{
			Name:        "train.submit",
			InputSchema: json.RawMessage(`{"type":"object","required":["body"],"properties":{"body":{"type":"object","properties":{"target":{"type":"string"},"branch":{"type":"string"},"head":{"type":"string"},"base":{"type":"string"},"requested_by":{"type":"string"}}}}}`),
			Response:    `{}`,
		},
		{
			Name:        "train.retry",
			InputSchema: json.RawMessage(`{"type":"object","required":["id","body"],"properties":{"id":{"type":"integer"},"body":{"type":"object","properties":{"requested_by":{"type":"string"}}}}}`),
			Response:    `{}`,
		},
		{
			Name:        "train.status",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"target":{"type":"string"}}}`),
			Response:    `{"target_head":"abc"}`,
		},
	}, false)
	fixture := launchTestNewFixture(t, "fake-tool-wrap")
	fixture.opts.DevflowURL = devflowServer.server.URL
	fixture.opts.TrainURL = trainServer.server.URL + "/mcp"

	session, err := LaunchSession(fixture.opts, RoleEngineer, "engineer-1")
	if err != nil {
		t.Fatalf("LaunchSession: %v", err)
	}
	reader := launchTestReadSession(t, session)
	t.Cleanup(func() { _ = session.Close() })
	launchTestWaitCapture(t, fixture.tempDir, "fake-tool-wrap", 10*time.Second, func(c launchTestCapture) bool {
		return c.Extra != nil
	})
	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reader.waitDone(t, 5*time.Second)

	ledgerArgs := json.RawMessage(`{"body":{"kind":"unit"}}`)
	submitArgs := json.RawMessage(`{"body":{"target":"main","branch":"train/main/20261217T000001","head":"1111","base":"2222","requested_by":"engineer-1"}}`)
	retryFlatArgs := json.RawMessage(`{"id":7,"body":{"requested_by":"engineer-1"}}`)
	retryExplicitArgs := json.RawMessage(`{"id":8,"body":{"requested_by":"engineer-2"}}`)
	statusArgs := json.RawMessage(`{"target":"main"}`)

	devflowCalls := devflowServer.recordedCalls()
	if len(devflowCalls) != 1 || devflowCalls[0].Name != "ledger.record" {
		t.Fatalf("devflow calls = %+v", devflowCalls)
	}
	if !sameJSON(devflowCalls[0].Args, ledgerArgs) {
		t.Errorf("devflow arguments = %s, want %s", devflowCalls[0].Args, ledgerArgs)
	}
	trainCalls := trainServer.recordedCalls()
	wantTrain := []struct {
		name string
		args json.RawMessage
	}{
		{name: "train.submit", args: submitArgs},
		{name: "train.retry", args: retryFlatArgs},
		{name: "train.retry", args: retryExplicitArgs},
		{name: "train.status", args: statusArgs},
	}
	if len(trainCalls) != len(wantTrain) {
		t.Fatalf("train calls = %+v, want %d", trainCalls, len(wantTrain))
	}
	for i, want := range wantTrain {
		if trainCalls[i].Name != want.name || !sameJSON(trainCalls[i].Args, want.args) {
			t.Errorf("train call %d = %s %s, want %s %s", i, trainCalls[i].Name, trainCalls[i].Args, want.name, want.args)
		}
	}

	lines := reader.snapshot()
	actions, unrecognized := Extract(lines)
	if len(unrecognized) != 0 {
		t.Errorf("unrecognized output lines = %q", unrecognized)
	}
	var ledgerAction Action
	for _, action := range actions {
		if action.Kind == KindTool && action.Name == "ledger.record" && action.OK {
			ledgerAction = action
		}
	}
	if ledgerAction.Name == "" {
		t.Fatalf("stream lacks successful ledger.record action: %+v", actions)
	}
	if !sameJSON(ledgerAction.Args, ledgerArgs) {
		t.Errorf("ledger.record stream args = %s, want %s", ledgerAction.Args, ledgerArgs)
	}

	realShaped := []Line{
		{Text: []byte(`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"msg_real","role":"assistant","content":[{"type":"tool_use","id":"toolu_real","name":"mcp__devflow__ledger_record","input":{"body":{"kind":"unit"}}}]}}`), At: testBaseTime},
		{Text: []byte(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_real","content":"{\"saved\":true}","is_error":false}]}}`), At: testBaseTime.Add(time.Second)},
	}
	realActions, _ := Extract(realShaped)
	if len(realActions) != 1 || realActions[0].Kind != KindTool || realActions[0].Name != "ledger.record" {
		t.Fatalf("real-shaped actions = %+v", realActions)
	}
	if !sameJSON(realActions[0].Args, ledgerAction.Args) || !sameJSON(realActions[0].Args, devflowCalls[0].Args) {
		t.Errorf("real stream args = %s, fake stream args = %s, sent args = %s", realActions[0].Args, ledgerAction.Args, devflowCalls[0].Args)
	}

	tr := NewTranscript()
	for _, line := range lines {
		tr.Feed(line.Text, line.At)
	}
	doubleActions := make([]Action, 0, len(trainCalls))
	for i, call := range trainCalls {
		doubleActions = append(doubleActions, Action{
			Seq:    i,
			Start:  testBaseTime.Add(time.Duration(i) * time.Second),
			End:    testBaseTime.Add(time.Duration(i)*time.Second + 100*time.Millisecond),
			Kind:   KindTrain,
			Name:   call.Name,
			Args:   call.Args,
			Result: json.RawMessage(`{}`),
			OK:     true,
		})
	}
	annotated := tr.AnnotateTrainActions(doubleActions)
	for i, action := range annotated {
		if action.Message == 0 || action.Agent != "" {
			t.Errorf("annotated train action %d (%s) = agent %q message %d, want main session message", i, action.Name, action.Agent, action.Message)
		}
	}
}

// TestFakeClaudeToolFailureBodyShape checks that a tool call whose MCP
// connection fails before preparation still emits the body-wrapped arguments
// cached from the earlier tool listing.
func TestFakeClaudeToolFailureBodyShape(t *testing.T) {
	t.Parallel()
	var failed atomic.Bool
	mcpServer := mcpsdk.NewServer(
		&mcpsdk.Implementation{Name: "devflow", Version: "1"},
		&mcpsdk.ServerOptions{Capabilities: &mcpsdk.ServerCapabilities{Tools: &mcpsdk.ToolCapabilities{}}},
	)
	addBodyTool := func(name string, fields string, onCall func()) {
		tool := &mcpsdk.Tool{
			Name:        name,
			InputSchema: json.RawMessage(`{"type":"object","properties":{"body":{"type":"object","properties":{` + fields + `}}}}`),
		}
		mcpServer.AddTool(tool, func(_ context.Context, _ *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
			if onCall != nil {
				onCall()
			}
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: `{}`}}}, nil
		})
	}
	addBodyTool("ledger.show", `"item":{"type":"string"}`, func() { failed.Store(true) })
	addBodyTool("ledger.record", `"event":{"type":"string"}`, nil)
	streamable := mcpsdk.NewStreamableHTTPHandler(
		func(*http.Request) *mcpsdk.Server { return mcpServer },
		&mcpsdk.StreamableHTTPOptions{
			Stateless:                  true,
			JSONResponse:               true,
			DisableLocalhostProtection: true,
		},
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		if failed.Load() {
			http.Error(w, "service stopped", http.StatusServiceUnavailable)
			return
		}
		streamable.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	fixture := launchTestNewFixture(t, "fake-tool-failure")
	fixture.opts.DevflowURL = server.URL
	session, err := LaunchSession(fixture.opts, RoleEngineer, "engineer-1")
	if err != nil {
		t.Fatalf("LaunchSession: %v", err)
	}
	reader := launchTestReadSession(t, session)
	t.Cleanup(func() { _ = session.Close() })
	capture := launchTestWaitCapture(t, fixture.tempDir, "fake-tool-failure", 10*time.Second, func(c launchTestCapture) bool {
		return c.Extra != nil
	})
	if failure := fmt.Sprint(capture.Extra["failure"]); !strings.Contains(failure, "ledger.record") || !strings.Contains(failure, "connecting to MCP server devflow") {
		t.Errorf("demo failure = %q, want ledger.record failing to connect to MCP server devflow", failure)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reader.waitDone(t, 5*time.Second)

	actions, _ := Extract(reader.snapshot())
	var failedRecord Action
	for _, action := range actions {
		if action.Kind == KindTool && action.Name == "ledger.record" {
			failedRecord = action
		}
	}
	if failedRecord.Name == "" {
		t.Fatalf("stream has no ledger.record action: %+v", actions)
	}
	if failedRecord.OK {
		t.Errorf("ledger.record action succeeded, want failure")
	}
	if !sameJSON(failedRecord.Args, json.RawMessage(`{"body":{"event":"started"}}`)) {
		t.Errorf("failed ledger.record args = %s, want body-wrapped arguments", failedRecord.Args)
	}
}

// TestFakeClaudeBashCronAndStream checks Bash runs in the clone and Cron only remembers tasks.
func TestFakeClaudeBashCronAndStream(t *testing.T) {
	t.Parallel()
	fixture := launchTestNewFixture(t, "fake-bash-cron")
	session, err := LaunchSession(fixture.opts, RoleEngineer, "engineer-1")
	if err != nil {
		t.Fatalf("LaunchSession: %v", err)
	}
	reader := launchTestReadSession(t, session)
	t.Cleanup(func() { _ = session.Close() })

	capture := launchTestWaitCapture(t, fixture.tempDir, "fake-bash-cron", 10*time.Second, func(c launchTestCapture) bool {
		return c.Extra != nil
	})
	if got := fmt.Sprint(capture.Extra["pwd"]); got != fixture.cloneDir {
		t.Errorf("Bash pwd = %q, want %q", got, fixture.cloneDir)
	}
	if got := fmt.Sprint(capture.Extra["bash"]); got != "cli-output" {
		t.Errorf("Bash stdout = %q", got)
	}
	if got := fmt.Sprint(capture.Extra["listAfter"]); got != `{"tasks":[]}` {
		t.Errorf("CronList after delete = %q", got)
	}
	const expectedLines = 14
	lines := reader.waitForLine(t, 5*time.Second, func(lines []Line) bool {
		return strings.Contains(launchTestLinesText(lines), "完成")
	})
	if len(lines) != expectedLines {
		t.Fatalf("fake claude emitted %d lines before waiting, want %d", len(lines), expectedLines)
	}

	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reader.waitDone(t, 5*time.Second)
	lines = reader.snapshot()
	if len(lines) != expectedLines+1 {
		t.Fatalf("fake claude emitted %d lines across the wait, want %d", len(lines), expectedLines+1)
	}
	var final struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(lines[len(lines)-1].Text, &final); err != nil || final.Type != "result" {
		t.Fatalf("last output line = %q (%v), want result event", lines[len(lines)-1].Text, err)
	}
	actions, unrecognized := Extract(lines)
	if len(unrecognized) != 0 {
		t.Errorf("unrecognized output lines = %q", unrecognized)
	}
	var wantKinds []string
	var wantNames []string
	for _, action := range actions {
		wantKinds = append(wantKinds, string(action.Kind))
		wantNames = append(wantNames, action.Name)
		if !action.OK {
			t.Errorf("action not OK: %+v", action)
		}
	}
	wantKindOrder := []string{"bash", "bash", "cron", "cron", "cron", "cron", "text"}
	if strings.Join(wantKinds, ",") != strings.Join(wantKindOrder, ",") {
		t.Errorf("action kinds = %v, want %v (actions %+v)", wantKinds, wantKindOrder, actions)
	}
	wantNameOrder := []string{"pwd", "printf 'cli-output'", "CronCreate", "CronList", "CronDelete", "CronList", "assistant"}
	if strings.Join(wantNames, ",") != strings.Join(wantNameOrder, ",") {
		t.Errorf("action names = %v, want %v", wantNames, wantNameOrder)
	}
	if !strings.Contains(launchTestLinesText(lines), "完成") {
		t.Errorf("output stream lacks Say text:\n%s", launchTestLinesText(lines))
	}
	if reader.stderr.String() != "" {
		t.Errorf("fake claude stderr = %q", reader.stderr.String())
	}
}

// TestFakeClaudeAgent checks Agent emits two ordered Agent tool calls whose inputs and results match.
func TestFakeClaudeAgent(t *testing.T) {
	t.Parallel()
	if _, hasAgent := reflect.TypeOf((*Demo)(nil)).Elem().MethodByName("Agent"); hasAgent {
		t.Error("Demo interface defines Agent; existing demos must not implement it")
	}
	fixture := launchTestNewFixture(t, "fake-agent")
	session, err := LaunchSession(fixture.opts, RoleArchitect, "architect-a")
	if err != nil {
		t.Fatalf("LaunchSession: %v", err)
	}
	reader := launchTestReadSession(t, session)
	t.Cleanup(func() { _ = session.Close() })

	capture := launchTestWaitCapture(t, fixture.tempDir, "fake-agent", 10*time.Second, func(c launchTestCapture) bool {
		return c.Extra != nil
	})
	if msg, failed := capture.Extra["error"]; failed {
		t.Fatalf("Agent demo failed: %v", msg)
	}
	if got := fmt.Sprint(capture.Extra["first"]); got != "findings: 1" {
		t.Errorf("first Agent return = %q, want findings: 1", got)
	}
	if got := fmt.Sprint(capture.Extra["second"]); got != "findings: 2" {
		t.Errorf("second Agent return = %q, want findings: 2", got)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reader.waitDone(t, 5*time.Second)

	tr := NewTranscript()
	for _, line := range reader.snapshot() {
		tr.Feed(line.Text, line.At)
	}
	if unrecognized := tr.Unrecognized(); len(unrecognized) != 0 {
		t.Errorf("unrecognized output lines = %q", unrecognized)
	}
	type wantAgent struct {
		description string
		prompt      string
		result      string
	}
	wants := []wantAgent{
		{description: "review first item", prompt: "Review item #1 and report findings.", result: "findings: 1"},
		{description: "review second item", prompt: "Review item #2 and report findings.", result: "findings: 2"},
	}
	var calls []Action
	for _, action := range tr.Actions() {
		if action.Kind == KindTool && action.Name == "Agent" {
			calls = append(calls, action)
		}
	}
	if len(calls) != len(wants) {
		t.Fatalf("Agent actions = %d, want %d: %+v", len(calls), len(wants), tr.Actions())
	}
	for i, want := range wants {
		call := calls[i]
		if !call.OK {
			t.Errorf("Agent call %d OK = false, want true: %+v", i, call)
		}
		if call.Agent != "" {
			t.Errorf("Agent call %d parent = %q, want main session", i, call.Agent)
		}
		var args struct {
			Description  string `json:"description"`
			Prompt       string `json:"prompt"`
			SubagentType string `json:"subagent_type"`
		}
		if err := json.Unmarshal(call.Args, &args); err != nil {
			t.Fatalf("decoding Agent call %d args %s: %v", i, call.Args, err)
		}
		if args.Description != want.description || args.Prompt != want.prompt {
			t.Errorf("Agent call %d args = %+v, want description %q prompt %q", i, args, want.description, want.prompt)
		}
		if args.SubagentType != "general-purpose" {
			t.Errorf("Agent call %d subagent_type = %q, want general-purpose", i, args.SubagentType)
		}
		if got := jsonString(t, call.Result); got != want.result {
			t.Errorf("Agent call %d result = %q, want %q", i, got, want.result)
		}
		if call.End.IsZero() || call.End.Before(call.Start) {
			t.Errorf("Agent call %d times = %v..%v", i, call.Start, call.End)
		}
	}
	if !Before(calls[0], calls[1]) {
		t.Errorf("Agent call 0 (%v..%v) is not before call 1 (%v..%v)", calls[0].Start, calls[0].End, calls[1].Start, calls[1].End)
	}
	if reader.stderr.String() != "" {
		t.Errorf("fake claude stderr = %q", reader.stderr.String())
	}
}

// TestWorkflowDouble checks the fake claude Workflow and subagent doubles
// emit numbered results and attribute nested actions to their nearest launch.
func TestWorkflowDouble(t *testing.T) {
	t.Parallel()
	fixture := launchTestNewFixture(t, "fake-agent-runtime")
	session, err := LaunchSession(fixture.opts, RoleEngineer, "engineer-1")
	if err != nil {
		t.Fatalf("LaunchSession: %v", err)
	}
	reader := launchTestReadSession(t, session)
	t.Cleanup(func() { _ = session.Close() })

	capture := launchTestWaitCapture(t, fixture.tempDir, "fake-agent-runtime", 10*time.Second, func(c launchTestCapture) bool {
		return c.Extra != nil
	})
	wfRef := fmt.Sprint(capture.Extra["workflow"])
	subRef := fmt.Sprint(capture.Extra["sub"])
	nestedRef := fmt.Sprint(capture.Extra["nested"])
	directRef := fmt.Sprint(capture.Extra["direct"])
	for _, item := range []struct {
		label, ref, prefix string
	}{
		{"workflow", wfRef, "wf_"},
		{"subagent", subRef, "a"},
		{"nested subagent", nestedRef, "a"},
		{"direct subagent", directRef, "a"},
	} {
		checkAgentRefFormat(t, item.label, item.ref, item.prefix)
		if !strings.Contains(item.ref, "engineer-1") {
			t.Errorf("%s ref = %q, want the session base name engineer-1", item.label, item.ref)
		}
		if strings.Contains(item.ref, "k7f2") {
			t.Errorf("%s ref = %q contains the run suffix", item.label, item.ref)
		}
	}

	reader.waitForLine(t, 5*time.Second, func(lines []Line) bool {
		return strings.Contains(launchTestLinesText(lines), "scheduling done")
	})
	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reader.waitDone(t, 5*time.Second)
	lines := reader.snapshot()
	actions, unrecognized := Extract(lines)
	if len(unrecognized) != 0 {
		t.Errorf("unrecognized output lines = %q", unrecognized)
	}
	type wantAction struct {
		kind       Kind
		name       string
		agent      string
		result     string
		argsPrompt string
	}
	wants := []wantAction{
		{kind: KindTool, name: "Workflow", agent: "", result: "Workflow ID: " + wfRef, argsPrompt: "implement unit 15"},
		{kind: KindTool, name: "Agent", agent: wfRef, result: "Agent ID: " + subRef, argsPrompt: "work item 41"},
		{kind: KindCron, name: "CronList", agent: subRef, result: `{"tasks":[]}`},
		{kind: KindTool, name: "Agent", agent: subRef, result: "Agent ID: " + nestedRef, argsPrompt: "review work item 41"},
		{kind: KindText, name: "assistant", agent: nestedRef, result: "review done"},
		{kind: KindTool, name: "Agent", agent: "", result: "Agent ID: " + directRef, argsPrompt: "inspect repository"},
		{kind: KindText, name: "assistant", agent: directRef, result: "inspection done"},
		{kind: KindText, name: "assistant", agent: "", result: "scheduling done"},
	}
	if len(actions) != len(wants) {
		t.Fatalf("got %d actions, want %d: %+v", len(actions), len(wants), actions)
	}
	for i, want := range wants {
		got := actions[i]
		if got.Kind != want.kind || got.Name != want.name || got.Agent != want.agent {
			t.Errorf("action %d = kind %q name %q agent %q, want kind %q name %q agent %q",
				i, got.Kind, got.Name, got.Agent, want.kind, want.name, want.agent)
		}
		if !got.OK || got.Start.IsZero() || got.End.IsZero() {
			t.Errorf("action %d = %+v, want a completed action", i, got)
		}
		if gotResult := jsonString(t, got.Result); gotResult != want.result {
			t.Errorf("action %d result = %q, want %q", i, gotResult, want.result)
		}
		if want.argsPrompt != "" {
			var input struct {
				Prompt string `json:"prompt"`
			}
			if err := json.Unmarshal(got.Args, &input); err != nil {
				t.Errorf("action %d args = %s: %v", i, got.Args, err)
			} else if input.Prompt != want.argsPrompt {
				t.Errorf("action %d prompt = %q, want %q", i, input.Prompt, want.argsPrompt)
			}
		}
	}
	if reader.stderr.String() != "" {
		t.Errorf("fake claude stderr = %q", reader.stderr.String())
	}
}

// TestFakeClaudePeerMessage checks a peer session forwards the exact scripted message to the tested session.
func TestFakeClaudePeerMessage(t *testing.T) {
	t.Parallel()
	fixture := launchTestNewFixture(t, "launch-capture")
	tested, err := LaunchSession(fixture.opts, RoleEngineer, "engineer-1")
	if err != nil {
		t.Fatalf("LaunchSession: %v", err)
	}
	testedReader := launchTestReadSession(t, tested)
	t.Cleanup(func() { _ = tested.Close() })

	peer, err := LaunchPeerSession(fixture.opts, "architect-a")
	if err != nil {
		_ = tested.Close()
		t.Fatalf("LaunchPeerSession: %v", err)
	}
	peerReader := launchTestReadSession(t, peer.Session)
	t.Cleanup(func() { _ = peer.Close() })

	peerInit := fakeClaudeTestWaitInit(t, peerReader, 10*time.Second)
	if peerInit.Name != "architect-a-k7f2" || peerInit.Model != "haiku" {
		t.Errorf("peer init = %+v", peerInit)
	}
	if len(peerInit.Tools) != 1 || peerInit.Tools[0] != "SendMessage" {
		t.Errorf("peer tools = %q, want SendMessage only", peerInit.Tools)
	}
	peerSettingsPath := filepath.Join(fixture.tempDir, "claude-config", sessionPeerSettingsPrefix+sessionEncodeKey("architect-a-k7f2")+".json")
	peerSettingsData, err := os.ReadFile(peerSettingsPath)
	if err != nil {
		t.Fatalf("reading peer settings: %v", err)
	}
	var peerSettings struct {
		Permissions struct {
			Allow []string `json:"allow"`
		} `json:"permissions"`
		CrossSessionInbound string `json:"crossSessionInbound"`
	}
	if err := json.Unmarshal(peerSettingsData, &peerSettings); err != nil {
		t.Fatalf("decoding peer settings: %v\n%s", err, peerSettingsData)
	}
	if peerSettings.CrossSessionInbound != "hold" {
		t.Errorf("peer crossSessionInbound = %q, want hold", peerSettings.CrossSessionInbound)
	}
	if len(peerSettings.Permissions.Allow) != 1 || peerSettings.Permissions.Allow[0] != "SendMessage" {
		t.Errorf("peer allow list = %q", peerSettings.Permissions.Allow)
	}

	opening := launchTestWaitCapture(t, fixture.tempDir, "launch-capture", 10*time.Second, func(c launchTestCapture) bool {
		return len(c.Inputs) >= 1
	})
	if !strings.Contains(opening.Inputs[0].Text, "This is a new session") {
		t.Errorf("tested opening = %+v", opening.Inputs[0])
	}
	const message = "请核对 #41 和计划的路径"
	if err := peer.Forward("engineer-1", message); err != nil {
		t.Fatalf("Peer.Forward: %v", err)
	}
	capture := launchTestWaitCapture(t, fixture.tempDir, "launch-capture", 10*time.Second, func(c launchTestCapture) bool {
		return len(c.Inputs) >= 2
	})
	if got := capture.Inputs[1]; got.From != "architect-a" || got.Text != message {
		t.Errorf("peer message received by tested session = %+v", got)
	}

	if err := tested.Close(); err != nil {
		t.Fatalf("closing tested session: %v", err)
	}
	if err := peer.Close(); err != nil {
		t.Fatalf("closing peer session: %v", err)
	}
	testedReader.waitDone(t, 5*time.Second)
	peerReader.waitDone(t, 5*time.Second)

	testedActions, unrecognized := Extract(testedReader.snapshot())
	if len(unrecognized) != 0 {
		t.Errorf("tested unrecognized lines = %q", unrecognized)
	}
	foundReceived := false
	for _, action := range testedActions {
		if action.Kind == KindMessageReceived && action.Name == "architect-a-k7f2" {
			var body string
			if err := json.Unmarshal(action.Args, &body); err == nil && body == message {
				foundReceived = true
			}
		}
	}
	if !foundReceived {
		t.Errorf("tested stream lacks cross-session message from architect-a-k7f2: %+v", testedActions)
	}

	peerActions, unrecognized := Extract(peerReader.snapshot())
	if len(unrecognized) != 0 {
		t.Errorf("peer unrecognized lines = %q", unrecognized)
	}
	foundSent := false
	for _, action := range peerActions {
		if action.Kind == KindMessageSent && action.Name == "engineer-1-k7f2" {
			var sent struct {
				To      string `json:"to"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(action.Args, &sent); err == nil && sent.To == "engineer-1-k7f2" && sent.Message == message {
				foundSent = true
			}
		}
	}
	if !foundSent {
		t.Errorf("peer stream lacks SendMessage with the exact scripted text: %+v", peerActions)
	}
	if testedReader.stderr.String() != "" || peerReader.stderr.String() != "" {
		t.Errorf("stderr: tested %q peer %q", testedReader.stderr.String(), peerReader.stderr.String())
	}
}
