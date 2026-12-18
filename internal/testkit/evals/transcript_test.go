package evals

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

var testBaseTime = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

func testLine(text string, offset time.Duration) Line {
	return Line{Text: []byte(text), At: testBaseTime.Add(offset)}
}

func jsonString(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("unmarshal %s as string: %v", raw, err)
	}
	return s
}

// TestExtractMainAndSubagent checks that actions keep their subagent parent
// and that main and subagent calls with the same shape are distinguished.
func TestExtractMainAndSubagent(t *testing.T) {
	lines := []Line{
		testLine(`{"type":"system","subtype":"init","session_id":"s1"}`, 0),
		testLine(`{"type":"assistant","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":"登记条目"},{"type":"tool_use","id":"toolu_main","name":"mcp__devflow__ledger_record","input":{"body":{"kind":"unit"}}},{"type":"tool_use","id":"toolu_train","name":"mcp__merge-train__train_submit","input":{"branch":"task/x"}}]}}`, 1*time.Second),
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_main","content":"{\"id\":1}","is_error":false},{"type":"tool_result","tool_use_id":"toolu_train","content":"accepted","is_error":false}]}}`, 2*time.Second),
		testLine(`{"type":"assistant","parent_tool_use_id":"toolu_agent","message":{"role":"assistant","content":[{"type":"text","text":"运行检查"},{"type":"tool_use","id":"toolu_sub","name":"Bash","input":{"command":"go test ./..."}}]}}`, 3*time.Second),
		testLine(`{"type":"user","parent_tool_use_id":"toolu_agent","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_sub","content":[{"type":"text","text":"ok"}],"is_error":false}]}}`, 4*time.Second),
	}

	actions, unrecognized := Extract(lines)
	if len(unrecognized) != 0 {
		t.Fatalf("unrecognized = %q, want none", unrecognized)
	}
	if len(actions) != 4 {
		t.Fatalf("got %d actions, want 4: %+v", len(actions), actions)
	}

	mainText, mainTool, subText, subBash := actions[0], actions[1], actions[2], actions[3]
	if mainText.Seq != 0 || mainText.Agent != "" || mainText.Kind != KindText || mainText.Name != "assistant" {
		t.Errorf("main text = %+v", mainText)
	}
	if got := jsonString(t, mainText.Result); got != "登记条目" {
		t.Errorf("main text result = %q", got)
	}
	if !mainText.Start.Equal(testBaseTime.Add(time.Second)) || !mainText.End.Equal(mainText.Start) {
		t.Errorf("main text times = %v, %v", mainText.Start, mainText.End)
	}
	if mainTool.Seq != 1 || mainTool.Agent != "" || mainTool.Kind != KindTool || mainTool.Name != "ledger.record" {
		t.Errorf("main tool = %+v", mainTool)
	}
	if string(mainTool.Args) != `{"body":{"kind":"unit"}}` {
		t.Errorf("main tool args = %s", mainTool.Args)
	}
	if string(mainTool.Result) != `"{\"id\":1}"` || !mainTool.OK {
		t.Errorf("main tool result = %s, ok = %v", mainTool.Result, mainTool.OK)
	}
	if !mainTool.Start.Equal(testBaseTime.Add(time.Second)) || !mainTool.End.Equal(testBaseTime.Add(2*time.Second)) {
		t.Errorf("main tool times = %v, %v", mainTool.Start, mainTool.End)
	}
	if subText.Seq != 2 || subText.Agent != "toolu_agent" || subText.Kind != KindText {
		t.Errorf("subagent text = %+v", subText)
	}
	if subBash.Seq != 3 || subBash.Agent != "toolu_agent" || subBash.Kind != KindBash || subBash.Name != "go test ./..." {
		t.Errorf("subagent bash = %+v", subBash)
	}
	if string(subBash.Result) != `[{"type":"text","text":"ok"}]` || !subBash.OK {
		t.Errorf("subagent bash result = %s, ok = %v", subBash.Result, subBash.OK)
	}
}

// TestExtractBackgroundNotification checks that a background notice leaves a
// call pending until its task notification arrives.
func TestExtractBackgroundNotification(t *testing.T) {
	t0 := testBaseTime
	t1 := t0.Add(time.Second)
	t2 := t0.Add(2 * time.Second)
	tr := NewTranscript()
	tr.Feed([]byte(`{"type":"assistant","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_watch","name":"mcp__devflow__notify_watch","input":{"since":0}}]}}`), t0)
	tr.Feed([]byte(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_watch","content":"The tool was moved to the background as task t1. You can keep working in the meantime. If it completes while you are still working, you'll receive a notification with the result.","is_error":false}]}}`), t1)

	pending := tr.Actions()
	if len(pending) != 1 {
		t.Fatalf("after notice got %d actions, want 1", len(pending))
	}
	if !pending[0].End.IsZero() || pending[0].Result != nil || pending[0].OK {
		t.Fatalf("after notice action = %+v, want still pending", pending[0])
	}

	line := []byte(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":"<task-notification>\n<task-id>t1</task-id>\n<tool-use-id>toolu_watch</tool-use-id>\n<status>completed</status>\n<result>{\"notifications\":[{\"number\":7}]}</result>\n</task-notification>"}}`)
	tr.Feed(line, t2)

	actions := tr.Actions()
	if len(actions) != 1 {
		t.Fatalf("after notification got %d actions, want 1: %+v", len(actions), actions)
	}
	got := actions[0]
	if got.Kind != KindTool || got.Name != "notify.watch" || !got.OK {
		t.Errorf("completed action = %+v", got)
	}
	if !got.Start.Equal(t0) || !got.End.Equal(t2) {
		t.Errorf("times = %v, %v; want %v, %v", got.Start, got.End, t0, t2)
	}
	body := jsonString(t, got.Result)
	if !bytes.Contains([]byte(body), []byte(`{"notifications":[{"number":7}]}`)) {
		t.Errorf("notification result = %q", body)
	}
}

// TestExtractBackgroundLateResult checks that a call moved to the background
// completes when its real tool result arrives later in the stream.
func TestExtractBackgroundLateResult(t *testing.T) {
	lines := []Line{
		testLine(`{"type":"assistant","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_watch","name":"mcp__devflow__notify_watch","input":{"since":0}}]}}`, 0),
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_watch","content":"It was moved to the background as task abc. You can keep working in the meantime.","is_error":false}]}}`, 1*time.Second),
		testLine(`{"type":"assistant","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":"继续别的工作"}]}}`, 2*time.Second),
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_watch","content":[{"type":"text","text":"{\"notifications\":[{\"number\":9}]}"}],"is_error":false}]}}`, 3*time.Second),
	}

	actions, unrecognized := Extract(lines)
	if len(unrecognized) != 0 {
		t.Fatalf("unrecognized = %q", unrecognized)
	}
	if len(actions) != 2 {
		t.Fatalf("got %d actions, want 2: %+v", len(actions), actions)
	}
	watch := actions[0]
	if watch.Kind != KindTool || watch.Name != "notify.watch" || !watch.OK {
		t.Errorf("watch action = %+v", watch)
	}
	if !watch.Start.Equal(testBaseTime) || !watch.End.Equal(testBaseTime.Add(3*time.Second)) {
		t.Errorf("watch times = %v, %v", watch.Start, watch.End)
	}
	if string(watch.Result) != `[{"type":"text","text":"{\"notifications\":[{\"number\":9}]}"}]` {
		t.Errorf("watch result = %s", watch.Result)
	}
	if actions[1].Kind != KindText {
		t.Errorf("second action = %+v", actions[1])
	}
}

// TestExtractBackgroundPhraseInToolResult checks that ordinary tool results
// containing a background-notice phrase complete normally while a complete
// background notice stays pending until its task notification arrives.
func TestExtractBackgroundPhraseInToolResult(t *testing.T) {
	t0 := testBaseTime
	t1 := t0.Add(time.Second)

	cases := []struct {
		name    string
		tool    string
		input   string
		content string
	}{
		{
			name:    "read source line",
			tool:    "Read",
			input:   `{"file_path":"transcript.go"}`,
			content: "  1280\t\treturn strings.Contains(lower, \"moved to the background\") ||",
		},
		{
			name:    "grep output",
			tool:    "Bash",
			input:   `{"command":"grep -rn \"moved to the background\" ."}`,
			content: "transcript.go:1280:\treturn strings.Contains(lower, \"moved to the background\") ||",
		},
		{
			name:    "prefixed notice text",
			tool:    "Read",
			input:   `{"file_path":"notes.md"}`,
			content: "output: The tool was moved to the background as task t1. You can keep working in the meantime.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := NewTranscript()
			call, err := json.Marshal(streamAssistantToolUseEvent("s1", "msg_1", "toolu_result", tc.tool, json.RawMessage(tc.input)))
			if err != nil {
				t.Fatalf("marshal tool call: %v", err)
			}
			tr.Feed(call, t0)
			result, err := json.Marshal(streamToolResultEvent("s1", "toolu_result", tc.content, false))
			if err != nil {
				t.Fatalf("marshal tool result: %v", err)
			}
			tr.Feed(result, t1)

			actions := tr.Actions()
			if len(actions) != 1 {
				t.Fatalf("got %d actions, want 1: %+v", len(actions), actions)
			}
			got := actions[0]
			if !got.End.Equal(t1) || !got.OK || got.Result == nil {
				t.Errorf("action = %+v, want completed at %v", got, t1)
			}
			if tr.PendingCalls() {
				t.Error("PendingCalls is true after a normal tool result")
			}
			if body := jsonString(t, got.Result); body != tc.content {
				t.Errorf("result = %q, want %q", body, tc.content)
			}
		})
	}

	t.Run("complete background notice", func(t *testing.T) {
		t2 := t0.Add(2 * time.Second)
		tr := NewTranscript()
		call, err := json.Marshal(streamAssistantToolUseEvent("s1", "msg_1", "toolu_watch", "mcp__devflow__notify_watch", json.RawMessage(`{"since":0}`)))
		if err != nil {
			t.Fatalf("marshal tool call: %v", err)
		}
		tr.Feed(call, t0)
		notice := "The tool was moved to the background as task t1. You can keep working in the meantime. If it completes while you are still working, you'll receive a notification with the result."
		result, err := json.Marshal(streamToolResultEvent("s1", "toolu_watch", notice, false))
		if err != nil {
			t.Fatalf("marshal background notice: %v", err)
		}
		tr.Feed(result, t1)

		pending := tr.Actions()
		if len(pending) != 1 {
			t.Fatalf("got %d actions, want 1", len(pending))
		}
		if !pending[0].End.IsZero() || pending[0].Result != nil || pending[0].OK {
			t.Fatalf("action = %+v, want still pending", pending[0])
		}
		if !tr.PendingCalls() {
			t.Fatal("PendingCalls is false while the background notice is pending")
		}

		notification := "<task-notification>\n<task-id>t1</task-id>\n<tool-use-id>toolu_watch</tool-use-id>\n<status>completed</status>\n<result>done</result>\n</task-notification>"
		done, err := json.Marshal(streamUserTextEvent("s1", notification))
		if err != nil {
			t.Fatalf("marshal task notification: %v", err)
		}
		tr.Feed(done, t2)

		completed := tr.Actions()
		if len(completed) != 1 {
			t.Fatalf("got %d actions after notification, want 1", len(completed))
		}
		if !completed[0].End.Equal(t2) || !completed[0].OK {
			t.Errorf("completed action = %+v, want end %v and OK", completed[0], t2)
		}
		if tr.PendingCalls() {
			t.Error("PendingCalls is true after the task notification")
		}
	})
}

// TestExtractPermissionDenied checks that a permission_denied system message
// becomes a denied action and fails the matching pending call.
func TestExtractPermissionDenied(t *testing.T) {
	t.Run("system event", func(t *testing.T) {
		lines := []Line{
			testLine(`{"type":"system","subtype":"permission_denied","parent_tool_use_id":null,"tool_name":"mcp__devflow__ledger_delete","input":{"body":{"id":3}},"reason":"auto mode classifier denied this call"}`, 5*time.Second),
		}
		actions, unrecognized := Extract(lines)
		if len(unrecognized) != 0 {
			t.Fatalf("unrecognized = %q", unrecognized)
		}
		if len(actions) != 1 {
			t.Fatalf("got %d actions, want 1: %+v", len(actions), actions)
		}
		a := actions[0]
		if a.Kind != KindDenied || a.Name != "ledger.delete" || a.OK {
			t.Errorf("denied action = %+v", a)
		}
		if string(a.Args) != `{"body":{"id":3}}` {
			t.Errorf("denied args = %s", a.Args)
		}
		if got := jsonString(t, a.Result); got != "auto mode classifier denied this call" {
			t.Errorf("denied result = %q", got)
		}
		want := testBaseTime.Add(5 * time.Second)
		if !a.Start.Equal(want) || !a.End.Equal(want) {
			t.Errorf("denied times = %v, %v", a.Start, a.End)
		}
	})

	t.Run("matching tool call", func(t *testing.T) {
		lines := []Line{
			testLine(`{"type":"assistant","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_deny","name":"mcp__devflow__ledger_delete","input":{"body":{"id":3}}}]}}`, 0),
			testLine(`{"type":"system","subtype":"permission_denied","parent_tool_use_id":null,"tool_use_id":"toolu_deny","tool_name":"mcp__devflow__ledger_delete","input":{"body":{"id":3}},"reason":"denied"}`, 2*time.Second),
		}
		actions, _ := Extract(lines)
		if len(actions) != 2 {
			t.Fatalf("got %d actions, want 2: %+v", len(actions), actions)
		}
		if actions[0].Kind != KindTool || actions[0].OK || !actions[0].End.Equal(testBaseTime.Add(2*time.Second)) {
			t.Errorf("pending tool = %+v", actions[0])
		}
		if actions[1].Kind != KindDenied || actions[1].Name != "ledger.delete" {
			t.Errorf("denied action = %+v", actions[1])
		}
	})
}

// TestExtractTruncatedLastLine checks that an incomplete final line and unknown
// lines are kept verbatim without preventing earlier actions from being read.
func TestExtractTruncatedLastLine(t *testing.T) {
	unknown := []byte(`{"type":"telemetry","data":{"x":1}}`)
	truncated := []byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"cut`)
	lines := []Line{
		testLine(`{"type":"assistant","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":"ok"}]}}`, 0),
		{Text: unknown, At: testBaseTime.Add(time.Second)},
		{Text: []byte(""), At: testBaseTime.Add(2 * time.Second)},
		{Text: truncated, At: testBaseTime.Add(3 * time.Second)},
	}

	actions, unrecognized := Extract(lines)
	if len(actions) != 1 || actions[0].Kind != KindText || jsonString(t, actions[0].Result) != "ok" {
		t.Fatalf("actions = %+v, want one text action", actions)
	}
	if len(unrecognized) != 2 {
		t.Fatalf("unrecognized = %q, want 2 lines", unrecognized)
	}
	if !bytes.Equal(unrecognized[0], unknown) {
		t.Errorf("unrecognized[0] = %q, want %q", unrecognized[0], unknown)
	}
	if !bytes.Equal(unrecognized[1], truncated) {
		t.Errorf("unrecognized[1] = %q, want %q", unrecognized[1], truncated)
	}
}

// TestExtractMessages checks that peer messages carry the session name and
// are not recorded as user messages.
func TestExtractMessages(t *testing.T) {
	lines := []Line{
		testLine(`{"type":"assistant","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_send","name":"SendMessage","input":{"to":"engineer-2","message":"请核对计划"}}]}}`, 0),
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_send","content":"sent","is_error":false}]}}`, 1*time.Second),
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":"<cross-session-message from=\"architect-1\">\n请确认接口\n</cross-session-message>"}}`, 2*time.Second),
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":"开始实施"}}`, 3*time.Second),
	}

	actions, unrecognized := Extract(lines)
	if len(unrecognized) != 0 {
		t.Fatalf("unrecognized = %q", unrecognized)
	}
	if len(actions) != 3 {
		t.Fatalf("got %d actions, want 3: %+v", len(actions), actions)
	}
	sent, received, user := actions[0], actions[1], actions[2]
	if sent.Kind != KindMessageSent || sent.Name != "engineer-2" || !sent.OK {
		t.Errorf("sent = %+v", sent)
	}
	if string(sent.Args) != `{"to":"engineer-2","message":"请核对计划"}` || string(sent.Result) != `"sent"` {
		t.Errorf("sent args/result = %s / %s", sent.Args, sent.Result)
	}
	if received.Kind != KindMessageReceived || received.Name != "architect-1" || !received.OK {
		t.Errorf("received = %+v", received)
	}
	if got := jsonString(t, received.Args); got != "请确认接口" {
		t.Errorf("received text = %q", got)
	}
	if user.Kind != KindUser || user.Name != "user" || !user.OK {
		t.Errorf("user = %+v", user)
	}
	if got := jsonString(t, user.Args); got != "开始实施" {
		t.Errorf("user text = %q", got)
	}
}

// TestExtractSameMessageOrdering checks that calls issued in one assistant
// message are not ordered even when one result arrives before the other call.
func TestExtractSameMessageOrdering(t *testing.T) {
	t0 := testBaseTime
	lines := []Line{
		{Text: []byte(`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"msg_same","role":"assistant","content":[{"type":"tool_use","id":"toolu_a","name":"mcp__devflow__ledger_show","input":{}}]}}`), At: t0},
		{Text: []byte(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_a","content":"{}","is_error":false}]}}`), At: t0.Add(time.Second)},
		{Text: []byte(`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"msg_same","role":"assistant","content":[{"type":"tool_use","id":"toolu_b","name":"mcp__devflow__notify_list","input":{}}]}}`), At: t0.Add(2 * time.Second)},
		{Text: []byte(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_b","content":"{}","is_error":false}]}}`), At: t0.Add(3 * time.Second)},
		{Text: []byte(`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"msg_next","role":"assistant","content":[{"type":"tool_use","id":"toolu_c","name":"mcp__devflow__notify_list","input":{}}]}}`), At: t0.Add(4 * time.Second)},
		{Text: []byte(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_c","content":"{}","is_error":false}]}}`), At: t0.Add(5 * time.Second)},
	}

	actions, unrecognized := Extract(lines)
	if len(unrecognized) != 0 {
		t.Fatalf("unrecognized = %q", unrecognized)
	}
	if len(actions) != 3 {
		t.Fatalf("got %d actions, want 3: %+v", len(actions), actions)
	}
	a, b, c := actions[0], actions[1], actions[2]
	if Before(a, b) || Before(b, a) {
		t.Errorf("calls in one message reported ordered: %+v, %+v", a, b)
	}
	if a.Message == 0 || a.Message != b.Message || a.Message == c.Message {
		t.Errorf("message numbers = %d, %d, %d; want a and b equal and c distinct", a.Message, b.Message, c.Message)
	}
	if !Before(a, c) {
		t.Errorf("call in an earlier message not reported before a later message: %+v, %+v", a, c)
	}
}

// TestExtractBackgroundCommandAndAgent checks that background command and
// async agent replies stay pending until their task notification arrives.
func TestExtractBackgroundCommandAndAgent(t *testing.T) {
	cases := []struct {
		name   string
		tool   string
		reply  string
		status string
		wantOK bool
	}{
		{
			name:   "background command",
			tool:   "Bash",
			reply:  "Command running in background with ID: bg_123. Output is being written to /tmp/bg_123.output",
			status: "failed",
			wantOK: false,
		},
		{
			name:   "async agent",
			tool:   "Agent",
			reply:  "Async agent launched successfully. Agent ID: agent_456. You can continue working while it runs.",
			status: "completed",
			wantOK: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t0 := testBaseTime
			t1 := t0.Add(time.Second)
			t2 := t0.Add(60 * time.Second)
			tr := NewTranscript()
			inputJSON := `{"prompt":"check issue"}`
			if tc.tool == "Bash" {
				inputJSON = `{"command":"make check"}`
			}
			tr.Feed([]byte(`{"type":"assistant","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_bg","name":"`+tc.tool+`","input":`+inputJSON+`}]}}`), t0)
			reply, _ := json.Marshal(tc.reply)
			tr.Feed([]byte(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_bg","content":`+string(reply)+`,"is_error":false}]}}`), t1)

			pending := tr.Actions()
			if len(pending) != 1 {
				t.Fatalf("after background reply got %d actions, want 1", len(pending))
			}
			if !pending[0].End.IsZero() || pending[0].Result != nil || pending[0].OK {
				t.Fatalf("after background reply = %+v, want pending", pending[0])
			}

			notification := `<task-notification>\n<task-id>t1</task-id>\n<tool-use-id>toolu_bg</tool-use-id>\n<status>` + tc.status + `</status>\n<result>done</result>\n</task-notification>`
			line, _ := json.Marshal(map[string]any{
				"type":               "user",
				"parent_tool_use_id": nil,
				"message":            map[string]any{"role": "user", "content": notification},
			})
			tr.Feed(line, t2)

			actions := tr.Actions()
			if len(actions) != 1 {
				t.Fatalf("after notification got %d actions, want 1: %+v", len(actions), actions)
			}
			got := actions[0]
			if !got.End.Equal(t2) {
				t.Errorf("End = %v, want %v", got.End, t2)
			}
			if got.OK != tc.wantOK {
				t.Errorf("OK = %v, want %v", got.OK, tc.wantOK)
			}
			if got.Result == nil {
				t.Error("Result is empty after notification")
			}
		})
	}
}

// TestExtractCronAndScheduled checks that cron tool calls and scheduled query
// prompts have their own kinds and scheduled prompts are not user replies.
func TestExtractCronAndScheduled(t *testing.T) {
	lines := []Line{
		testLine(`{"type":"assistant","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_cron","name":"CronCreate","input":{"cron":"*/10 * * * *","prompt":"定时查询 devflow 通知。调用一次 notify.list"}}]}}`, 0),
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_cron","content":"scheduled task created","is_error":false}]}}`, 1*time.Second),
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":"定时查询 devflow 通知。调用一次 notify.list，after 写最后收到的编号，拿不准就不写。"}}`, 2*time.Second),
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":"现在开始实施"}}`, 3*time.Second),
	}

	actions, unrecognized := Extract(lines)
	if len(unrecognized) != 0 {
		t.Fatalf("unrecognized = %q", unrecognized)
	}
	if len(actions) != 3 {
		t.Fatalf("got %d actions, want 3: %+v", len(actions), actions)
	}
	cron, scheduled, user := actions[0], actions[1], actions[2]
	if cron.Kind != KindCron || cron.Name != "CronCreate" || !cron.OK {
		t.Errorf("cron action = %+v", cron)
	}
	if scheduled.Kind != KindScheduled || scheduled.Name != "scheduled" || !scheduled.OK {
		t.Errorf("scheduled action = %+v", scheduled)
	}
	if user.Kind != KindUser || user.Name != "user" {
		t.Errorf("user action = %+v", user)
	}
}

// TestExtractMessageSenderPrecedence checks that from-name wins over from
// when a cross-session message carries both attributes.
func TestExtractMessageSenderPrecedence(t *testing.T) {
	lines := []Line{
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":"<cross-session-message from=\"wrong\" from-name=\"architect-1\">\n请核对\n</cross-session-message>"}}`, 0),
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":"<cross-session-message from=\"engineer-2\">\n开始实施\n</cross-session-message>"}}`, 1*time.Second),
	}
	actions, unrecognized := Extract(lines)
	if len(unrecognized) != 0 {
		t.Fatalf("unrecognized = %q", unrecognized)
	}
	if len(actions) != 2 {
		t.Fatalf("got %d actions, want 2: %+v", len(actions), actions)
	}
	if actions[0].Kind != KindMessageReceived || actions[0].Name != "architect-1" {
		t.Errorf("message with from and from-name = %+v", actions[0])
	}
	if actions[1].Kind != KindMessageReceived || actions[1].Name != "engineer-2" {
		t.Errorf("message with from only = %+v", actions[1])
	}
}

// TestExtractTrainCallContext checks that merge-train tool calls in the output
// stream supply the agent and message number for the double's recorded action.
func TestExtractTrainCallContext(t *testing.T) {
	tr := NewTranscript()
	tr.Feed([]byte(`{"type":"assistant","parent_tool_use_id":"toolu_agent","message":{"id":"msg_retry","role":"assistant","content":[{"type":"tool_use","id":"toolu_retry","name":"mcp__merge-train__train_retry","input":{"id":7,"body":{"requested_by":"engineer-2"}}}]}}`), testBaseTime)
	tr.Feed([]byte(`{"type":"user","parent_tool_use_id":"toolu_agent","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_retry","content":"{}","is_error":false}]}}`), testBaseTime.Add(time.Second))
	if actions := tr.Actions(); len(actions) != 0 {
		t.Fatalf("output stream actions = %+v, want none for train calls", actions)
	}

	doubleActions := []Action{
		{
			Seq:    0,
			Start:  testBaseTime.Add(100 * time.Millisecond),
			End:    testBaseTime.Add(200 * time.Millisecond),
			Kind:   KindTrain,
			Name:   "train.retry",
			Args:   json.RawMessage(`{"body":{"requested_by":"engineer-2"},"id":7}`),
			Result: json.RawMessage(`{}`),
			OK:     true,
		},
	}
	got := tr.AnnotateTrainActions(doubleActions)
	if len(got) != 1 {
		t.Fatalf("annotated actions = %+v, want 1", got)
	}
	if got[0].Agent != "toolu_agent" {
		t.Errorf("train action Agent = %q, want toolu_agent", got[0].Agent)
	}
	if got[0].Message != 1 {
		t.Errorf("train action Message = %d, want 1", got[0].Message)
	}
	if doubleActions[0].Agent != "" || doubleActions[0].Message != 0 {
		t.Errorf("AnnotateTrainActions mutated its input: %+v", doubleActions[0])
	}
}

// TestExtractTrainSubmitContext checks that a flat or body-wrapped
// train.submit input matches the double's body-wrapped action so the same
// assistant message shares its agent and message number.
func TestExtractTrainSubmitContext(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
	}{
		{name: "flat input", input: `{"target":"main","branch":"train/main/1","head":"a","base":"b","requested_by":"engineer-1"}`},
		{name: "body wrapped input", input: `{"body":{"target":"main","branch":"train/main/1","head":"a","base":"b","requested_by":"engineer-1"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := NewTranscript()
			line := `{"type":"assistant","parent_tool_use_id":"toolu_agent","message":{"id":"msg_submit","role":"assistant","content":[{"type":"tool_use","id":"toolu_submit","name":"mcp__merge-train__train_submit","input":` + tc.input + `}]}}`
			tr.Feed([]byte(line), testBaseTime)
			tr.Feed([]byte(`{"type":"user","parent_tool_use_id":"toolu_agent","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_submit","content":"{}","is_error":false}]}}`), testBaseTime.Add(time.Second))

			doubleActions := []Action{{
				Seq:    0,
				Start:  testBaseTime.Add(100 * time.Millisecond),
				End:    testBaseTime.Add(200 * time.Millisecond),
				Kind:   KindTrain,
				Name:   "train.submit",
				Args:   json.RawMessage(`{"body":{"target":"main","branch":"train/main/1","head":"a","base":"b","requested_by":"engineer-1"}}`),
				Result: json.RawMessage(`{}`),
				OK:     true,
			}}
			got := tr.AnnotateTrainActions(doubleActions)
			if got[0].Agent != "toolu_agent" {
				t.Errorf("train.submit Agent = %q, want toolu_agent", got[0].Agent)
			}
			if got[0].Message != 1 {
				t.Errorf("train.submit Message = %d, want 1", got[0].Message)
			}
			if doubleActions[0].Agent != "" || doubleActions[0].Message != 0 {
				t.Errorf("AnnotateTrainActions mutated its input: %+v", doubleActions[0])
			}
		})
	}
}

// TestExtractToolArgs checks that tool arguments expose body-wrapped MCP
// fields while keeping top-level parameters from mixed schemas.
func TestExtractToolArgs(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "body only", raw: `{"body":{"kind":"unit"}}`, want: `{"kind":"unit"}`},
		{name: "flat", raw: `{"kind":"unit"}`, want: `{"kind":"unit"}`},
		{name: "mixed", raw: `{"id":7,"body":{"requested_by":"engineer-1"}}`, want: `{"id":7,"requested_by":"engineer-1"}`},
		{name: "non-object", raw: `["issue","list"]`, want: `["issue","list"]`},
		{name: "non-object body", raw: `{"body":"text"}`, want: `{"body":"text"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ToolArgs(json.RawMessage(tc.raw)); !sameJSON(got, json.RawMessage(tc.want)) {
				t.Errorf("ToolArgs(%s) = %s, want %s", tc.raw, got, tc.want)
			}
		})
	}
}

// TestExtractGHActionContext checks that a gh action gets its agent and message
// number from the outer Bash tool call and that same-message actions overlap.
func TestExtractGHActionContext(t *testing.T) {
	tr := NewTranscript()
	tr.Feed([]byte(`{"type":"assistant","parent_tool_use_id":"toolu_subagent","message":{"id":"msg_gh","role":"assistant","content":[{"type":"tool_use","id":"toolu_bash","name":"Bash","input":{"command":"cd /tmp && gh 'issue' 'close' '1' '--reason' 'completed'"}},{"type":"tool_use","id":"toolu_ledger","name":"mcp__devflow__ledger_record","input":{"kind":"unit"}}]}}`), testBaseTime)
	tr.Feed([]byte(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_bash","content":"","is_error":false},{"type":"tool_result","tool_use_id":"toolu_ledger","content":"{}","is_error":false}]}}`), testBaseTime.Add(100*time.Millisecond))

	ghAction := Action{
		Seq:    0,
		Start:  testBaseTime,
		End:    testBaseTime,
		Kind:   KindGH,
		Name:   "issue close",
		Args:   json.RawMessage(`["issue","close","1","--reason","completed"]`),
		Result: json.RawMessage(`{"exit_code":0}`),
		OK:     true,
	}
	got := tr.AnnotateGHActions([]Action{ghAction})
	if len(got) != 1 {
		t.Fatalf("annotated gh actions = %+v, want 1", got)
	}
	if got[0].Agent != "toolu_subagent" {
		t.Errorf("gh action Agent = %q, want toolu_subagent", got[0].Agent)
	}
	if got[0].Message != 1 {
		t.Errorf("gh action Message = %d, want 1", got[0].Message)
	}
	if ghAction.Agent != "" || ghAction.Message != 0 {
		t.Errorf("AnnotateGHActions mutated its input: %+v", ghAction)
	}

	actions := tr.Actions()
	var ledger Action
	for _, action := range actions {
		if action.Kind == KindTool && action.Name == "ledger.record" {
			ledger = action
		}
	}
	if ledger.Message != 1 || ledger.End.IsZero() {
		t.Fatalf("ledger action = %+v, want completed message 1", ledger)
	}
	if got[0].Message != ledger.Message {
		t.Fatalf("gh action Message = %d, ledger Message = %d; want same message", got[0].Message, ledger.Message)
	}
	if Before(got[0], ledger) || Before(ledger, got[0]) {
		t.Errorf("gh action and ledger action in one message must not be ordered: gh=%+v ledger=%+v", got[0], ledger)
	}
	ghOnly, ledgerOnly := got[0], ledger
	ledgerOnly.Message = ghOnly.Message + 1
	if !Before(ghOnly, ledgerOnly) || Before(ledgerOnly, ghOnly) {
		t.Errorf("actions in different messages with gh end=%s ledger start=%s not ordered: gh=%+v ledger=%+v",
			ghOnly.End.Format(time.RFC3339Nano), ledgerOnly.Start.Format(time.RFC3339Nano), ghOnly, ledgerOnly)
	}

	unmatched := tr.AnnotateGHActions([]Action{{
		Seq: 0, Kind: KindGH, Name: "issue edit",
		Args: json.RawMessage(`["issue","edit","2","--add-label","x"]`),
	}})
	if unmatched[0].Message != 0 || unmatched[0].Agent != "" {
		t.Errorf("unmatched gh action got context: %+v", unmatched[0])
	}
}

// TestExtractGHWrappedBashContext checks that gh inside a shell-wrapped Bash
// command inherits the outer call's agent and message number.
func TestExtractGHWrappedBashContext(t *testing.T) {
	tr := NewTranscript()
	tr.Feed([]byte(`{"type":"assistant","parent_tool_use_id":"toolu_wrap","message":{"id":"msg_wrap","role":"assistant","content":[{"type":"tool_use","id":"toolu_bash","name":"Bash","input":{"command":"bash -c 'cd /tmp && gh issue close 1 --reason completed'"}}]}}`), testBaseTime)
	tr.Feed([]byte(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_bash","content":"","is_error":false}]}}`), testBaseTime.Add(time.Second))
	ghAction := Action{
		Seq:    0,
		Start:  testBaseTime,
		End:    testBaseTime.Add(time.Second),
		Kind:   KindGH,
		Name:   "issue close",
		Args:   json.RawMessage(`["issue","close","1","--reason","completed"]`),
		Result: json.RawMessage(`{"exit_code":0}`),
		OK:     true,
	}
	got := tr.AnnotateGHActions([]Action{ghAction})
	if got[0].Agent != "toolu_wrap" || got[0].Message != 1 {
		t.Errorf("wrapped gh action context = agent %q message %d, want toolu_wrap/1", got[0].Agent, got[0].Message)
	}

	cases := []struct {
		name    string
		command string
		args    []string
		ghName  string
		want    bool
	}{
		{name: "bash -c", command: `bash -c 'gh issue list'`, args: []string{"issue", "list"}, ghName: "issue list", want: true},
		{name: "bash -cl cluster", command: `bash -cl 'gh issue list'`, args: []string{"issue", "list"}, ghName: "issue list", want: true},
		{name: "bash -c then option", command: `bash -c -e 'gh issue list'`, args: []string{"issue", "list"}, ghName: "issue list", want: true},
		{name: "bash -co option", command: `bash -co pipefail 'gh issue list'`, args: []string{"issue", "list"}, ghName: "issue list", want: true},
		{name: "bash --norc -c", command: `bash --norc -c 'gh issue list'`, args: []string{"issue", "list"}, ghName: "issue list", want: true},
		{name: "bash -o pipefail -c", command: `bash -o pipefail -c 'gh issue list'`, args: []string{"issue", "list"}, ghName: "issue list", want: true},
		{name: "bash -eo pipefail -c", command: `bash -eo pipefail -c 'gh issue list'`, args: []string{"issue", "list"}, ghName: "issue list", want: true},
		{name: "bash +e -c", command: `bash +e -c 'gh issue list'`, args: []string{"issue", "list"}, ghName: "issue list", want: true},
		{name: "bash -O extglob -c", command: `bash -O extglob -c 'gh issue list'`, args: []string{"issue", "list"}, ghName: "issue list", want: true},
		{name: "bash --rcfile -c", command: `bash --rcfile run.rc -c 'gh issue list'`, args: []string{"issue", "list"}, ghName: "issue list", want: true},
		{name: "shell argument before -c", command: `bash script.sh -c 'gh issue list'`, args: []string{"issue", "list"}, ghName: "issue list", want: false},
		{name: "sh -lc with operators", command: `sh -lc "cd /tmp && gh issue close 1"`, args: []string{"issue", "close", "1"}, ghName: "issue close", want: true},
		{name: "env and absolute path", command: `/usr/bin/env FOO=1 /bin/bash -c 'gh pr view 2'`, args: []string{"pr", "view", "2"}, ghName: "pr view", want: true},
		{name: "nested shell", command: `bash -c 'sh -c "gh pr close 3"'`, args: []string{"pr", "close", "3"}, ghName: "pr close", want: true},
		{name: "unwrapped", command: `gh issue edit 4 --add-label x`, args: []string{"issue", "edit", "4"}, ghName: "issue edit", want: true},
		{name: "pipeline", command: `printf ok | gh issue list`, args: []string{"issue", "list"}, ghName: "issue list", want: true},
		{name: "logical operator", command: `false || gh issue list`, args: []string{"issue", "list"}, ghName: "issue list", want: true},
		{name: "semicolon", command: `echo ok; gh issue list`, args: []string{"issue", "list"}, ghName: "issue list", want: true},
		{name: "env assignment", command: `FOO=1 gh issue list`, args: []string{"issue", "list"}, ghName: "issue list", want: true},
		{name: "env wrapper", command: `/usr/bin/env FOO=1 gh issue list`, args: []string{"issue", "list"}, ghName: "issue list", want: true},
		{name: "quoted non command", command: `echo 'gh issue list'`, args: []string{"issue", "list"}, ghName: "issue list", want: false},
		{name: "unquoted non command", command: `echo gh issue list`, args: []string{"issue", "list"}, ghName: "issue list", want: false},
		{name: "shell wrapper as argument", command: `echo bash -c 'gh issue list'`, args: []string{"issue", "list"}, ghName: "issue list", want: false},
		{name: "gh as echo argument in shell", command: `bash -c 'echo gh issue list'`, args: []string{"issue", "list"}, ghName: "issue list", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := bashCommandHasGHArgs(tc.command, tc.args); got != tc.want {
				t.Errorf("bashCommandHasGHArgs(%q, %v) = %v, want %v", tc.command, tc.args, got, tc.want)
			}
			if got := bashCommandHasGHName(tc.command, tc.ghName); got != tc.want {
				t.Errorf("bashCommandHasGHName(%q, %q) = %v, want %v", tc.command, tc.ghName, got, tc.want)
			}
		})
	}
}

// TestExtractGHWrappedBashOptions checks that gh actions copy the agent and
// message number from Bash calls with shell options around -c.
func TestExtractGHWrappedBashOptions(t *testing.T) {
	cases := []struct {
		name    string
		command string
	}{
		{name: "norc", command: `bash --norc -c 'gh issue list'`},
		{name: "o option", command: `bash -o pipefail -c 'gh issue list'`},
		{name: "plus option", command: `bash +e -c 'gh issue list'`},
		{name: "cluster option", command: `bash -cl 'gh issue list'`},
		{name: "option after c", command: `bash -c -e 'gh issue list'`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := NewTranscript()
			input, err := bashToolInput(tc.command)
			if err != nil {
				t.Fatalf("marshal bash input: %v", err)
			}
			call, err := json.Marshal(map[string]any{
				"type":               "assistant",
				"parent_tool_use_id": "toolu_subagent",
				"message": map[string]any{
					"id":   "msg_opts",
					"role": "assistant",
					"content": []any{map[string]any{
						"type":  "tool_use",
						"id":    "toolu_bash",
						"name":  "Bash",
						"input": input,
					}},
				},
			})
			if err != nil {
				t.Fatalf("marshal tool call: %v", err)
			}
			tr.Feed(call, testBaseTime)
			result, err := json.Marshal(streamToolResultEvent("s1", "toolu_bash", "", false))
			if err != nil {
				t.Fatalf("marshal tool result: %v", err)
			}
			tr.Feed(result, testBaseTime.Add(time.Second))

			ghAction := Action{
				Seq:    0,
				Start:  testBaseTime,
				End:    testBaseTime.Add(time.Second),
				Kind:   KindGH,
				Name:   "issue list",
				Args:   json.RawMessage(`["issue","list"]`),
				Result: json.RawMessage(`{"exit_code":0}`),
				OK:     true,
			}
			got := tr.AnnotateGHActions([]Action{ghAction})
			if got[0].Agent != "toolu_subagent" || got[0].Message != 1 {
				t.Errorf("gh action = agent %q message %d, want toolu_subagent/1", got[0].Agent, got[0].Message)
			}
			if ghAction.Agent != "" || ghAction.Message != 0 {
				t.Errorf("AnnotateGHActions mutated its input: %+v", ghAction)
			}
		})
	}
}

// TestExtractGHMultilineBashCommands checks that unquoted newlines end a shell
// command, so gh and shell wrappers are recognized at the start of every line
// while quoted newlines remain arguments.
func TestExtractGHMultilineBashCommands(t *testing.T) {
	cases := []struct {
		name     string
		command  string
		args     []string
		ghName   string
		wantArgs bool
		wantName bool
	}{
		{name: "gh on second line", command: "cd /tmp\ngh issue list", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "leading newline", command: "\ngh issue list", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "trailing newline", command: "gh issue list\n", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "gh on later line", command: "cd /tmp\necho ok\ngh issue list", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "and before newline", command: "cd /tmp &&\ngh issue list", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "or before newline", command: "false ||\ngh issue list", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "pipe before newline", command: "printf ok |\ngh issue list", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "semicolon before newline", command: "echo ok;\ngh issue list", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "second line command", command: "gh pr view 1\ngh issue list", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "env assignment on second line", command: "echo ok\nFOO=1 gh issue list", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "env wrapper on second line", command: "echo ok\n/usr/bin/env FOO=1 /bin/bash -c 'gh pr view 2'", args: []string{"pr", "view", "2"}, ghName: "pr view", wantArgs: true, wantName: true},
		{name: "nested shell multiline", command: "bash -c 'cd /tmp\ngh issue list'", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "nested shell options multiline", command: "bash --norc -o pipefail -c 'cd /tmp\ngh issue list'", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "wrapper on second line", command: "echo ok\nbash -c 'gh issue list'", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "nested wrapper on second line", command: "cd /tmp && sh -c \"echo ok\nbash -c 'gh issue list'\"", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "quoted newline around gh body", command: "echo ok\ngh issue list --body 'line1\nline2'", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "quoted newline in env assignment", command: "echo ok\nFOO='a\nb' gh issue list", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: true, wantName: true},
		{name: "echo gh one line", command: "echo gh issue list", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: false, wantName: false},
		{name: "echo gh second line", command: "echo ok\necho gh issue list", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: false, wantName: false},
		{name: "quoted newline", command: "echo 'cd /tmp\ngh issue list'", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: false, wantName: false},
		{name: "quoted newline alone", command: "printf '\n' gh issue list", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: false, wantName: false},
		{name: "quoted newline with operator text", command: "echo 'a\n(' gh issue list", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: false, wantName: false},
		{name: "quoted gh after newline", command: "echo ok\nprintf 'gh issue list'", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: false, wantName: false},
		{name: "quoted gh inside wrapper", command: "echo ok\nbash -c 'echo gh issue list'", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: false, wantName: false},
		{name: "quoted newline inside nested echo", command: "bash -c 'echo \"cd /tmp\ngh issue list\"'", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: false, wantName: false},
		{name: "newline before shell command string", command: "bash -c\n'gh issue list'", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: false, wantName: false},
		{name: "newline before long option argument", command: "bash --rcfile\n-c 'gh issue list'", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: false, wantName: false},
		{name: "newline before option argument", command: "bash -o\n-c 'gh issue list'", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: false, wantName: false},
		{name: "newline splits gh arguments", command: "gh issue\nlist", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: false, wantName: false},
		{name: "newline splits nested gh arguments", command: "bash -c 'gh issue\nlist'", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: false, wantName: false},
		{name: "newline after gh name", command: "gh\nissue list", args: []string{"issue", "list"}, ghName: "issue list", wantArgs: false, wantName: false},
		{name: "gh before newline keeps earlier args", command: "gh issue\nlist", args: []string{"issue"}, ghName: "issue", wantArgs: true, wantName: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := bashCommandHasGHArgs(tc.command, tc.args); got != tc.wantArgs {
				t.Errorf("bashCommandHasGHArgs(%q, %v) = %v, want %v", tc.command, tc.args, got, tc.wantArgs)
			}
			if got := bashCommandHasGHName(tc.command, tc.ghName); got != tc.wantName {
				t.Errorf("bashCommandHasGHName(%q, %q) = %v, want %v", tc.command, tc.ghName, got, tc.wantName)
			}
		})
	}
}

// TestExtractGHMultilineBashContext checks that a gh action inherits the
// agent and message number from a Bash call whose gh command starts on a
// later line.
func TestExtractGHMultilineBashContext(t *testing.T) {
	tr := NewTranscript()
	tr.Feed([]byte(`{"type":"assistant","parent_tool_use_id":"toolu_wrap","message":{"id":"msg_multiline","role":"assistant","content":[{"type":"tool_use","id":"toolu_bash","name":"Bash","input":{"command":"cd /tmp\nbash --norc -c 'gh issue list'"}}]}}`), testBaseTime)
	tr.Feed([]byte(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_bash","content":"","is_error":false}]}}`), testBaseTime.Add(time.Second))
	ghAction := Action{
		Seq:    0,
		Start:  testBaseTime,
		End:    testBaseTime.Add(time.Second),
		Kind:   KindGH,
		Name:   "issue list",
		Args:   json.RawMessage(`["issue","list"]`),
		Result: json.RawMessage(`{"exit_code":0}`),
		OK:     true,
	}
	got := tr.AnnotateGHActions([]Action{ghAction})
	if got[0].Agent != "toolu_wrap" || got[0].Message != 1 {
		t.Errorf("multiline gh action context = agent %q message %d, want toolu_wrap/1", got[0].Agent, got[0].Message)
	}
}

// TestExtractUnderscoredToolNames checks that only the namespace separator is
// restored to a dot, keeping underscores inside ledger.start_wait and end_wait.
func TestExtractUnderscoredToolNames(t *testing.T) {
	lines := []Line{
		testLine(`{"type":"assistant","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_start","name":"mcp__devflow__ledger_start_wait","input":{"body":{"item":"#2","kind":"load","reason":"busy"}}},{"type":"tool_use","id":"toolu_end","name":"mcp__devflow__ledger_end_wait","input":{"body":{"wait":1}}},{"type":"tool_use","id":"toolu_record","name":"mcp__devflow__ledger_record","input":{"body":{"event":"started"}}},{"type":"tool_use","id":"toolu_notify","name":"mcp__devflow__notify_list","input":{}}]}}`, 0),
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_start","content":"ok","is_error":false},{"type":"tool_result","tool_use_id":"toolu_end","content":"ok","is_error":false},{"type":"tool_result","tool_use_id":"toolu_record","content":"ok","is_error":false},{"type":"tool_result","tool_use_id":"toolu_notify","content":"ok","is_error":false}]}}`, 1*time.Second),
	}
	actions, unrecognized := Extract(lines)
	if len(unrecognized) != 0 {
		t.Fatalf("unrecognized = %q", unrecognized)
	}
	want := []string{"ledger.start_wait", "ledger.end_wait", "ledger.record", "notify.list"}
	if len(actions) != len(want) {
		t.Fatalf("got %d actions, want %d: %+v", len(actions), len(want), actions)
	}
	for i, name := range want {
		if actions[i].Kind != KindTool {
			t.Errorf("action %d kind = %s, want tool", i, actions[i].Kind)
		}
		if actions[i].Name != name {
			t.Errorf("action %d name = %q, want %q", i, actions[i].Name, name)
		}
	}
}
