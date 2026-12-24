package evals

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func init() {
	RegisterFakeDemo("fake-agent", fakeClaudeTestAgentDemo)
	RegisterFakeDemo("fake-gate-tools", fakeClaudeTestGateToolsDemo)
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
	d.Tool("ledger.show", map[string]any{"id": 7, "requested_by": "engineer-1"})
	d.Tool("ledger.show", map[string]any{"id": 8, "body": map[string]any{"requested_by": "engineer-2"}})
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
	createdRaw := d.Cron("CronCreate", map[string]any{"cron": "*/10 * * * *", "prompt": "定时查询 devflow 通知。调用一次 notify.events"})
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createdRaw, &created); err != nil || created.ID == "" {
		panic(fmt.Sprintf("CronCreate response = %s (%v)", createdRaw, err))
	}
	listRaw := d.Cron("CronList", nil)
	if !bytes.Contains(listRaw, []byte(created.ID)) || !bytes.Contains(listRaw, []byte("notify.events")) {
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
	devflowServer := startFakeClaudeTestToolServer(t, "devflow", []fakeClaudeTestTool{
		{
			Name:        "ledger.record",
			InputSchema: json.RawMessage(`{"type":"object","required":["body"],"properties":{"body":{"type":"object","properties":{"kind":{"type":"string"}}}}}`),
			Response:    `{"saved":true,"number":41}`,
		},
		{
			Name:        "train.status",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"target":{"type":"string"}}}`),
			Response:    `{"target_head":"abc123"}`,
		},
	}, true)
	fixture := launchTestNewFixture(t, "fake-tools")
	fixture.opts.DevflowURL = devflowServer.server.URL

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
	if len(devflowCalls) != 2 || devflowCalls[0].Name != "ledger.record" || devflowCalls[1].Name != "train.status" {
		t.Fatalf("devflow calls = %+v, want ledger.record and train.status on devflow", devflowCalls)
	}
	if !bytes.Contains(devflowCalls[0].Args, []byte(`"kind":"unit"`)) {
		t.Errorf("devflow arguments = %s", devflowCalls[0].Args)
	}
	if !bytes.Contains(devflowCalls[1].Args, []byte(`"target":"main"`)) {
		t.Errorf("train.status arguments = %s", devflowCalls[1].Args)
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

	allText := launchTestLinesText(reader.snapshot())
	if !strings.Contains(allText, `mcp__devflow__ledger_record`) {
		t.Errorf("output stream lacks displayed devflow tool name:\n%s", allText)
	}
	if !strings.Contains(allText, `mcp__devflow__train_status`) {
		t.Errorf("output stream lacks displayed devflow train tool name:\n%s", allText)
	}
	for _, line := range reader.snapshot() {
		var event struct {
			Message struct {
				Content []struct {
					Type string `json:"type"`
					Name string `json:"name"`
				} `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(line.Text, &event); err != nil {
			continue
		}
		for _, content := range event.Message.Content {
			if content.Type == "tool_use" && strings.HasPrefix(content.Name, "mcp__") &&
				!strings.HasPrefix(content.Name, devflowToolPrefix) {
				t.Errorf("output stream shows tool %q outside the devflow MCP server:\n%s", content.Name, allText)
			}
		}
	}
	actions, unrecognized := Extract(reader.snapshot())
	if len(unrecognized) != 0 {
		t.Errorf("unrecognized output lines = %q", unrecognized)
	}
	foundLedger, foundTrain := false, false
	for _, action := range actions {
		if action.Kind == KindTool && action.Name == "ledger.record" && action.OK && len(action.Result) > 0 {
			foundLedger = true
		}
		if action.Kind == KindTrain && action.Name == "train.status" && action.OK &&
			sameJSON(action.Result, json.RawMessage(`{"target_head":"abc123"}`)) {
			foundTrain = true
		}
	}
	if !foundLedger {
		t.Errorf("stream actions lack a successful ledger.record tool call: %+v", actions)
	}
	if !foundTrain {
		t.Errorf("stream actions lack a successful train.status train action: %+v", actions)
	}
	if reader.stderr.String() != "" {
		t.Errorf("fake claude stderr = %q", reader.stderr.String())
	}
}

// TestFakeClaudeDisplayToolName checks that devflow and train tools display
// through the single devflow MCP server name.
func TestFakeClaudeDisplayToolName(t *testing.T) {
	for _, tc := range []struct {
		name, want string
	}{
		{name: "ledger.record", want: "mcp__devflow__ledger_record"},
		{name: "ledger.start_wait", want: "mcp__devflow__ledger_start_wait"},
		{name: "train.status", want: "mcp__devflow__train_status"},
		{name: "train.submit", want: "mcp__devflow__train_submit"},
		{name: "mcp__devflow__train_status", want: "mcp__devflow__train_status"},
	} {
		if got := displayFakeToolName(tc.name); got != tc.want {
			t.Errorf("displayFakeToolName(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestFakeClaudeToolBodyWrapping checks that fake claude emits and sends the
// same body-wrapped arguments as real Claude Code and keeps top-level fields
// for mixed schemas.
func TestFakeClaudeToolBodyWrapping(t *testing.T) {
	t.Parallel()
	devflowServer := startFakeClaudeTestToolServer(t, "devflow", []fakeClaudeTestTool{
		{
			Name:        "ledger.record",
			InputSchema: json.RawMessage(`{"type":"object","required":["body"],"properties":{"body":{"type":"object","properties":{"kind":{"type":"string"}}}}}`),
			Response:    `{"saved":true}`,
		},
		{
			Name:        "ledger.show",
			InputSchema: json.RawMessage(`{"type":"object","required":["id","body"],"properties":{"id":{"type":"integer"},"body":{"type":"object","properties":{"requested_by":{"type":"string"}}}}}`),
			Response:    `{"shown":true}`,
		},
	}, true)
	fixture := launchTestNewFixture(t, "fake-tool-wrap")
	fixture.opts.DevflowURL = devflowServer.server.URL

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
	showFlatArgs := json.RawMessage(`{"id":7,"body":{"requested_by":"engineer-1"}}`)
	showExplicitArgs := json.RawMessage(`{"id":8,"body":{"requested_by":"engineer-2"}}`)

	devflowCalls := devflowServer.recordedCalls()
	wantCalls := []struct {
		name string
		args json.RawMessage
	}{
		{name: "ledger.record", args: ledgerArgs},
		{name: "ledger.show", args: showFlatArgs},
		{name: "ledger.show", args: showExplicitArgs},
	}
	if len(devflowCalls) != len(wantCalls) {
		t.Fatalf("devflow calls = %+v, want %d", devflowCalls, len(wantCalls))
	}
	for i, want := range wantCalls {
		if devflowCalls[i].Name != want.name || !sameJSON(devflowCalls[i].Args, want.args) {
			t.Errorf("devflow call %d = %s %s, want %s %s", i, devflowCalls[i].Name, devflowCalls[i].Args, want.name, want.args)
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

func fakeClaudeTestGateToolsDemo(d Demo) {
	info := currentFakeLaunch()
	capture := launchTestCaptureFromInfo(info)
	from, text := d.Recv()
	capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
	d.Tool("notify.events", nil)
	d.Tool("notify.events", nil)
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

// TestFakeClaudeGateWaitOnlyWhenEnabled checks that fake claude waits at the
// gate boundary before invoking a devflow MCP tool only when GateDirEnv is
// set, and that gate traffic does not hide recorded tool actions.
func TestFakeClaudeGateWaitOnlyWhenEnabled(t *testing.T) {
	toolServer := func(t *testing.T) (*fakeClaudeTestMCPServer, string) {
		t.Helper()
		server := startFakeClaudeTestToolServer(t, "devflow", []fakeClaudeTestTool{{
			Name:        "notify.events",
			InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
			Response:    `{"notifications":[],"last":0,"wake":false}`,
		}}, true)
		return server, server.server.URL
	}

	t.Run("Disabled", func(t *testing.T) {
		server, url := toolServer(t)
		fixture := launchTestNewFixture(t, "fake-gate-tools")
		fixture.opts.DevflowURL = url
		w := &World{t: t, tempRoot: fixture.tempDir}
		var mu sync.Mutex
		var requests []string
		w.EnableGate(func(_ *World, tool string) {
			mu.Lock()
			requests = append(requests, tool)
			mu.Unlock()
		})
		if err := w.startGateService(); err != nil {
			t.Fatalf("startGateService: %v", err)
		}
		t.Cleanup(w.stopGateService)
		t.Setenv(GateDirEnv, w.gateDir())

		session, err := LaunchSession(fixture.opts, RoleEngineer, "engineer-1")
		if err != nil {
			t.Fatalf("LaunchSession: %v", err)
		}
		reader := launchTestReadSession(t, session)
		t.Cleanup(func() { _ = session.Close() })
		capture := launchTestWaitCapture(t, fixture.tempDir, "fake-gate-tools", 10*time.Second, func(c launchTestCapture) bool {
			return c.Extra != nil
		})
		if value, exists := capture.Env[GateDirEnv]; exists {
			t.Fatalf("fake session environment has %s=%q without an enabled gate", GateDirEnv, value)
		}
		if err := session.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		reader.waitDone(t, 5*time.Second)
		mu.Lock()
		gotRequests := append([]string(nil), requests...)
		mu.Unlock()
		if len(gotRequests) != 0 {
			t.Fatalf("gate requests = %v without an enabled gate, want none", gotRequests)
		}
		calls := server.recordedCalls()
		if len(calls) != 2 || calls[0].Name != "notify.events" || calls[1].Name != "notify.events" {
			t.Fatalf("devflow calls = %+v, want two notify.events calls", calls)
		}
		actions, unrecognized := Extract(reader.snapshot())
		if len(unrecognized) != 0 {
			t.Errorf("unrecognized output lines = %q", unrecognized)
		}
		if got := countFakeNotifyActions(actions); got != 2 {
			t.Fatalf("notify.events actions = %d, want 2: %+v", got, actions)
		}
	})

	t.Run("Enabled", func(t *testing.T) {
		server, url := toolServer(t)
		fixture := launchTestNewFixture(t, "fake-gate-tools")
		fixture.opts.DevflowURL = url
		w := &World{t: t, tempRoot: fixture.tempDir}
		entered := make(chan string, 4)
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
		defer releaseFn()
		var mu sync.Mutex
		var requests []string
		w.EnableGate(func(_ *World, tool string) {
			mu.Lock()
			requests = append(requests, tool)
			mu.Unlock()
			entered <- tool
			<-release
		})
		if err := w.startGateService(); err != nil {
			t.Fatalf("startGateService: %v", err)
		}
		t.Cleanup(w.stopGateService)
		fixture.opts.GateDir = w.gateDir()

		session, err := LaunchSession(fixture.opts, RoleEngineer, "engineer-1")
		if err != nil {
			t.Fatalf("LaunchSession: %v", err)
		}
		reader := launchTestReadSession(t, session)
		t.Cleanup(func() { _ = session.Close() })

		select {
		case tool := <-entered:
			if tool != "tool:notify.events" {
				t.Fatalf("first gate request = %q, want tool:notify.events", tool)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for the first gate request")
		}
		if calls := server.recordedCalls(); len(calls) != 0 {
			t.Fatalf("devflow tool ran before the gate released it: %+v", calls)
		}
		releaseFn()
		select {
		case tool := <-entered:
			if tool != "tool:notify.events" {
				t.Fatalf("second gate request = %q, want tool:notify.events", tool)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for the second gate request")
		}
		capture := launchTestWaitCapture(t, fixture.tempDir, "fake-gate-tools", 10*time.Second, func(c launchTestCapture) bool {
			return c.Extra != nil
		})
		if got := capture.Env[GateDirEnv]; got != fixture.opts.GateDir {
			t.Fatalf("fake session %s = %q, want %q", GateDirEnv, got, fixture.opts.GateDir)
		}
		if err := session.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		reader.waitDone(t, 5*time.Second)
		mu.Lock()
		gotRequests := append([]string(nil), requests...)
		mu.Unlock()
		if len(gotRequests) != 2 || gotRequests[0] != "tool:notify.events" || gotRequests[1] != "tool:notify.events" {
			t.Fatalf("gate requests = %v, want two tool:notify.events requests", gotRequests)
		}
		calls := server.recordedCalls()
		if len(calls) != 2 || calls[0].Name != "notify.events" || calls[1].Name != "notify.events" {
			t.Fatalf("devflow calls = %+v, want two notify.events calls", calls)
		}
		actions, unrecognized := Extract(reader.snapshot())
		if len(unrecognized) != 0 {
			t.Errorf("unrecognized output lines = %q", unrecognized)
		}
		if got := countFakeNotifyActions(actions); got != 2 {
			t.Fatalf("notify.events actions = %d, want 2: %+v", got, actions)
		}
		w.stopGateService()
		if _, err := os.Stat(fixture.opts.GateDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("gate directory %s still exists after stop: %v", fixture.opts.GateDir, err)
		}
	})
}

// TestFakeClaudeGateToolFailure checks that a gate handler panic or wait
// timeout is reported as an error tool result, skips the devflow tool call,
// and fails the demo instead of hanging the fake session.
func TestFakeClaudeGateToolFailure(t *testing.T) {
	toolServer := func(t *testing.T) (*fakeClaudeTestMCPServer, string) {
		t.Helper()
		server := startFakeClaudeTestToolServer(t, "devflow", []fakeClaudeTestTool{{
			Name:        "notify.events",
			InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
			Response:    `{"notifications":[],"last":0,"wake":false}`,
		}}, true)
		return server, server.server.URL
	}
	runFailure := func(t *testing.T, configure func(*World), wantText []string) {
		t.Helper()
		server, url := toolServer(t)
		fixture := launchTestNewFixture(t, "fake-gate-tools")
		fixture.opts.DevflowURL = url
		w := &World{t: t, tempRoot: fixture.tempDir}
		configure(w)
		if err := w.startGateService(); err != nil {
			t.Fatalf("startGateService: %v", err)
		}
		t.Cleanup(w.stopGateService)
		fixture.opts.GateDir = w.gateDir()

		session, err := LaunchSession(fixture.opts, RoleEngineer, "engineer-1")
		if err != nil {
			t.Fatalf("LaunchSession: %v", err)
		}
		reader := launchTestReadSession(t, session)
		t.Cleanup(func() { _ = session.Close() })
		select {
		case <-session.Done():
		case <-time.After(10 * time.Second):
			t.Fatal("fake claude did not exit after a gate tool failure")
		}
		_ = session.Close()
		reader.waitDone(t, 5*time.Second)
		actions, unrecognized := Extract(reader.snapshot())
		if len(unrecognized) != 0 {
			t.Errorf("unrecognized output lines = %q", unrecognized)
		}
		var failedAction Action
		for _, action := range actions {
			if action.Kind == KindTool && action.Name == "notify.events" {
				failedAction = action
				break
			}
		}
		if failedAction.Name == "" {
			t.Fatalf("stream has no notify.events action: %+v", actions)
		}
		if failedAction.OK {
			t.Errorf("notify.events action succeeded after a gate failure")
		}
		result := jsonString(t, failedAction.Result)
		for _, want := range wantText {
			if !strings.Contains(result, want) {
				t.Errorf("failed notify.events result %q lacks %q", result, want)
			}
		}
		if calls := server.recordedCalls(); len(calls) != 0 {
			t.Fatalf("devflow tool ran despite gate failure: %+v", calls)
		}
		if stderr := reader.stderr.String(); !strings.Contains(stderr, "demo failed") {
			t.Errorf("fake claude stderr = %q, want demo failure", stderr)
		}
	}

	t.Run("HandlerPanic", func(t *testing.T) {
		runFailure(t, func(w *World) {
			w.EnableGate(func(*World, string) {
				panic("gate boom")
			})
		}, []string{"tool:notify.events", "handler panic", "gate boom"})
	})

	t.Run("HandlerWaitTimeout", func(t *testing.T) {
		runFailure(t, func(w *World) {
			w.mu.Lock()
			w.waitTimeout = 30 * time.Millisecond
			w.mu.Unlock()
			w.EnableGate(func(w *World, tool string) {
				if err := w.waitForError("notification barrier", func() bool { return false }); err != nil {
					panic(err)
				}
			})
		}, []string{"timed out", "notification barrier"})
	})
}

// TestFakeClaudeConcurrentGateSessions checks that concurrent fake sessions
// sharing a gate service send ordered requests without races, overlap or lost
// tool results.
func TestFakeClaudeConcurrentGateSessions(t *testing.T) {
	server := startFakeClaudeTestToolServer(t, "devflow", []fakeClaudeTestTool{{
		Name:        "notify.events",
		InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		Response:    `{"notifications":[],"last":0,"wake":false}`,
	}}, true)
	w := &World{t: t, tempRoot: t.TempDir()}
	var mu sync.Mutex
	var requests []string
	active := 0
	maxActive := 0
	w.EnableGate(func(_ *World, tool string) {
		mu.Lock()
		active++
		if active > maxActive {
			maxActive = active
		}
		requests = append(requests, tool)
		mu.Unlock()
		for i := 0; i < 1000; i++ {
			runtime.Gosched()
		}
		mu.Lock()
		active--
		mu.Unlock()
	})
	if err := w.startGateService(); err != nil {
		t.Fatalf("startGateService: %v", err)
	}
	t.Cleanup(w.stopGateService)

	type runningSession struct {
		fixture *launchTestFixture
		session *Session
		reader  *launchTestReader
	}
	sessions := make([]runningSession, 0, 2)
	for i := 0; i < 2; i++ {
		fixture := launchTestNewFixture(t, "fake-gate-tools")
		fixture.opts.DevflowURL = server.server.URL
		fixture.opts.GateDir = w.gateDir()
		session, err := LaunchSession(fixture.opts, RoleEngineer, fmt.Sprintf("engineer-%d", i+1))
		if err != nil {
			t.Fatalf("LaunchSession %d: %v", i+1, err)
		}
		reader := launchTestReadSession(t, session)
		t.Cleanup(func() { _ = session.Close() })
		sessions = append(sessions, runningSession{fixture: fixture, session: session, reader: reader})
	}
	for i := range sessions {
		capture := launchTestWaitCapture(t, sessions[i].fixture.tempDir, "fake-gate-tools", 10*time.Second, func(c launchTestCapture) bool {
			return c.Extra != nil
		})
		if got := capture.Env[GateDirEnv]; got != w.gateDir() {
			t.Errorf("session %d %s = %q, want %q", i+1, GateDirEnv, got, w.gateDir())
		}
	}
	for i := range sessions {
		if err := sessions[i].session.Close(); err != nil {
			t.Fatalf("Close session %d: %v", i+1, err)
		}
		sessions[i].reader.waitDone(t, 5*time.Second)
		actions, unrecognized := Extract(sessions[i].reader.snapshot())
		if len(unrecognized) != 0 {
			t.Errorf("session %d unrecognized output lines = %q", i+1, unrecognized)
		}
		if got := countFakeNotifyActions(actions); got != 2 {
			t.Fatalf("session %d notify.events actions = %d, want 2", i+1, got)
		}
	}
	mu.Lock()
	gotRequests := append([]string(nil), requests...)
	gotMax := maxActive
	mu.Unlock()
	if len(gotRequests) != 4 {
		t.Fatalf("gate requests = %v, want 4", gotRequests)
	}
	for _, tool := range gotRequests {
		if tool != "tool:notify.events" {
			t.Errorf("gate request = %q, want tool:notify.events", tool)
		}
	}
	if gotMax != 1 {
		t.Fatalf("maximum concurrent gate handlers = %d, want 1", gotMax)
	}
	calls := server.recordedCalls()
	if len(calls) != 4 {
		t.Fatalf("devflow calls = %d, want 4", len(calls))
	}
}

func countFakeNotifyActions(actions []Action) int {
	count := 0
	for _, action := range actions {
		if action.Kind == KindTool && action.Name == "notify.events" && action.OK && len(action.Result) > 0 {
			count++
		}
	}
	return count
}
