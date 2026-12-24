package evals

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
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
		testLine(`{"type":"assistant","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":"登记条目"},{"type":"tool_use","id":"toolu_main","name":"mcp__devflow__ledger_record","input":{"body":{"kind":"unit"}}},{"type":"tool_use","id":"toolu_train","name":"mcp__devflow__train_submit","input":{"body":{"branch":"task/x"}}}]}}`, 1*time.Second),
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_main","content":"{\"id\":1}","is_error":false},{"type":"tool_result","tool_use_id":"toolu_train","content":"{\"segment_id\":7}","is_error":false}]}}`, 2*time.Second),
		testLine(`{"type":"assistant","parent_tool_use_id":"toolu_agent","message":{"role":"assistant","content":[{"type":"text","text":"运行检查"},{"type":"tool_use","id":"toolu_sub","name":"Bash","input":{"command":"go test ./..."}}]}}`, 3*time.Second),
		testLine(`{"type":"user","parent_tool_use_id":"toolu_agent","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_sub","content":[{"type":"text","text":"ok"}],"is_error":false}]}}`, 4*time.Second),
	}

	actions, unrecognized := Extract(lines)
	if len(unrecognized) != 0 {
		t.Fatalf("unrecognized = %q, want none", unrecognized)
	}
	if len(actions) != 5 {
		t.Fatalf("got %d actions, want 5: %+v", len(actions), actions)
	}

	mainText, mainTool, trainSubmit, subText, subBash := actions[0], actions[1], actions[2], actions[3], actions[4]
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
	if trainSubmit.Seq != 2 || trainSubmit.Agent != "" || trainSubmit.Kind != KindTrain || trainSubmit.Name != "train.submit" {
		t.Errorf("train submit = %+v", trainSubmit)
	}
	if string(trainSubmit.Args) != `{"body":{"branch":"task/x"}}` {
		t.Errorf("train submit args = %s", trainSubmit.Args)
	}
	if string(trainSubmit.Result) != `{"segment_id":7}` || !trainSubmit.OK {
		t.Errorf("train submit result = %s, ok = %v", trainSubmit.Result, trainSubmit.OK)
	}
	if !trainSubmit.Start.Equal(testBaseTime.Add(time.Second)) || !trainSubmit.End.Equal(testBaseTime.Add(2*time.Second)) {
		t.Errorf("train submit times = %v, %v", trainSubmit.Start, trainSubmit.End)
	}
	if subText.Seq != 3 || subText.Agent != "toolu_agent" || subText.Kind != KindText {
		t.Errorf("subagent text = %+v", subText)
	}
	if subBash.Seq != 4 || subBash.Agent != "toolu_agent" || subBash.Kind != KindBash || subBash.Name != "go test ./..." {
		t.Errorf("subagent bash = %+v", subBash)
	}
	if string(subBash.Result) != `[{"type":"text","text":"ok"}]` || !subBash.OK {
		t.Errorf("subagent bash result = %s, ok = %v", subBash.Result, subBash.OK)
	}
}

// TestTranscriptUsesEmittedTimestamps checks that action times come from the
// stream line's emission timestamp instead of when the line was read.
func TestTranscriptUsesEmittedTimestamps(t *testing.T) {
	emittedStart := testBaseTime.Add(2 * time.Second)
	emittedEnd := testBaseTime.Add(3 * time.Second)
	readAt := testBaseTime.Add(10 * time.Second)
	tr := NewTranscript()
	tr.Feed([]byte(`{"type":"assistant","parent_tool_use_id":null,"evals_emitted_at":"`+
		emittedStart.Format(time.RFC3339Nano)+`","message":{"id":"msg_emit","role":"assistant","content":[{"type":"tool_use","id":"toolu_emit","name":"mcp__devflow__ledger_record","input":{"body":{"kind":"unit"}}}]}}`), readAt)
	tr.Feed([]byte(`{"type":"user","parent_tool_use_id":null,"evals_emitted_at":"`+
		emittedEnd.Format(time.RFC3339Nano)+`","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_emit","content":"{}","is_error":false}]}}`), readAt.Add(time.Second))

	actions := tr.Actions()
	if len(actions) != 1 {
		t.Fatalf("got %d actions, want 1: %+v", len(actions), actions)
	}
	got := actions[0]
	if !got.Start.Equal(emittedStart) || !got.End.Equal(emittedEnd) {
		t.Errorf("times = %v, %v; want emitted times %v, %v", got.Start, got.End, emittedStart, emittedEnd)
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
		{Text: []byte(`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"msg_same","role":"assistant","content":[{"type":"tool_use","id":"toolu_b","name":"mcp__devflow__notify_events","input":{}}]}}`), At: t0.Add(2 * time.Second)},
		{Text: []byte(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_b","content":"{}","is_error":false}]}}`), At: t0.Add(3 * time.Second)},
		{Text: []byte(`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"msg_next","role":"assistant","content":[{"type":"tool_use","id":"toolu_c","name":"mcp__devflow__notify_events","input":{}}]}}`), At: t0.Add(4 * time.Second)},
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
		testLine(`{"type":"assistant","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_cron","name":"CronCreate","input":{"cron":"*/10 * * * *","prompt":"定时查询 devflow 通知。调用一次 notify.events"}}]}}`, 0),
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_cron","content":"scheduled task created","is_error":false}]}}`, 1*time.Second),
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":"定时查询 devflow 通知。调用一次 notify.events，`+"`after`"+` 只写最近一份查询应答的 `+"`last`"+`，那份应答没处理完的，写其中处理完的最后一个编号，拿不准就不写。有 `+"`reset: true`"+`、有新通知，或者返回别的错误，按 devflow-workflow 的“查询通知”处理。"}}`, 2*time.Second),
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

// TestTranscriptTrainToolActions checks that devflow train tool calls in the
// output stream become train actions with their agent and message context.
func TestTranscriptTrainToolActions(t *testing.T) {
	tr := NewTranscript()
	tr.Feed([]byte(`{"type":"assistant","parent_tool_use_id":"toolu_agent","message":{"id":"msg_retry","role":"assistant","content":[{"type":"tool_use","id":"toolu_retry","name":"mcp__devflow__train_retry","input":{"id":7,"body":{"requested_by":"engineer-2"}}}]}}`), testBaseTime)
	tr.Feed([]byte(`{"type":"user","parent_tool_use_id":"toolu_agent","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_retry","content":"{\"segment_id\":7,\"state\":\"retrying\"}","is_error":false}]}}`), testBaseTime.Add(time.Second))

	actions := tr.Actions()
	if len(actions) != 1 {
		t.Fatalf("output stream actions = %+v, want 1", actions)
	}
	got := actions[0]
	if got.Kind != KindTrain || got.Name != "train.retry" {
		t.Errorf("train action kind/name = %s/%s, want train/train.retry", got.Kind, got.Name)
	}
	if got.Agent != "toolu_agent" {
		t.Errorf("train action Agent = %q, want toolu_agent", got.Agent)
	}
	if got.Message != 1 {
		t.Errorf("train action Message = %d, want 1", got.Message)
	}
	if string(got.Args) != `{"id":7,"body":{"requested_by":"engineer-2"}}` {
		t.Errorf("train action Args = %s", got.Args)
	}
	if string(got.Result) != `{"segment_id":7,"state":"retrying"}` || !got.OK {
		t.Errorf("train action Result = %s, ok = %v", got.Result, got.OK)
	}
	if !got.Start.Equal(testBaseTime) || !got.End.Equal(testBaseTime.Add(time.Second)) {
		t.Errorf("train action times = %v, %v", got.Start, got.End)
	}
}

// TestTranscriptTrainErrorAction checks that a failed train tool call keeps
// its error document as a JSON result and reports OK false.
func TestTranscriptTrainErrorAction(t *testing.T) {
	tr := NewTranscript()
	problem := `{"type":"` + apperr.ProblemType(apperr.NotFound) + `","title":"segment not found","status":404}`
	tr.Feed([]byte(`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"msg_cancel","role":"assistant","content":[{"type":"tool_use","id":"toolu_cancel","name":"mcp__devflow__train_cancel","input":{"id":9,"requested_by":"engineer-1","reason":"failed checks"}}]}}`), testBaseTime)
	encoded, _ := json.Marshal(problem)
	tr.Feed([]byte(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_cancel","content":`+string(encoded)+`,"is_error":true}]}}`), testBaseTime.Add(time.Second))

	actions := tr.Actions()
	if len(actions) != 1 {
		t.Fatalf("output stream actions = %+v, want 1", actions)
	}
	got := actions[0]
	if got.Kind != KindTrain || got.Name != "train.cancel" || got.OK {
		t.Errorf("failed train action = %+v", got)
	}
	if !sameJSON(got.Result, json.RawMessage(problem)) {
		t.Errorf("failed train action Result = %s, want %s", got.Result, problem)
	}
}

// TestTranscriptToolMapping checks the display-name mapping of devflow MCP
// tool calls to action kinds and dotted names.
func TestTranscriptToolMapping(t *testing.T) {
	for _, tc := range []struct {
		tool string
		kind Kind
		name string
	}{
		{tool: "mcp__devflow__train_status", kind: KindTrain, name: "train.status"},
		{tool: "mcp__devflow__train_segment", kind: KindTrain, name: "train.segment"},
		{tool: "mcp__devflow__train_report", kind: KindTrain, name: "train.report"},
		{tool: "mcp__devflow__train_submit", kind: KindTrain, name: "train.submit"},
		{tool: "mcp__devflow__train_retry", kind: KindTrain, name: "train.retry"},
		{tool: "mcp__devflow__train_accept", kind: KindTrain, name: "train.accept"},
		{tool: "mcp__devflow__train_cancel", kind: KindTrain, name: "train.cancel"},
		{tool: "mcp__devflow__train_config", kind: KindTrain, name: "train.config"},
		{tool: "mcp__devflow__ledger_start_wait", kind: KindTool, name: "ledger.start_wait"},
		{tool: "mcp__devflow__notify_events", kind: KindTool, name: "notify.events"},
		{tool: "Task", kind: KindTool, name: "Task"},
	} {
		kind, name, keep := mapTool(tc.tool, nil)
		if !keep || kind != tc.kind || name != tc.name {
			t.Errorf("mapTool(%q) = %s, %q, %v; want %s, %q, true", tc.tool, kind, name, keep, tc.kind, tc.name)
		}
		if got := normalizeToolName(tc.tool); got != tc.name {
			t.Errorf("normalizeToolName(%q) = %q, want %q", tc.tool, got, tc.name)
		}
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
		testLine(`{"type":"assistant","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_start","name":"mcp__devflow__ledger_start_wait","input":{"body":{"item":"#2","kind":"load","reason":"busy"}}},{"type":"tool_use","id":"toolu_end","name":"mcp__devflow__ledger_end_wait","input":{"body":{"wait":1}}},{"type":"tool_use","id":"toolu_record","name":"mcp__devflow__ledger_record","input":{"body":{"event":"started"}}},{"type":"tool_use","id":"toolu_notify","name":"mcp__devflow__notify_events","input":{}}]}}`, 0),
		testLine(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_start","content":"ok","is_error":false},{"type":"tool_result","tool_use_id":"toolu_end","content":"ok","is_error":false},{"type":"tool_result","tool_use_id":"toolu_record","content":"ok","is_error":false},{"type":"tool_result","tool_use_id":"toolu_notify","content":"ok","is_error":false}]}}`, 1*time.Second),
	}
	actions, unrecognized := Extract(lines)
	if len(unrecognized) != 0 {
		t.Fatalf("unrecognized = %q", unrecognized)
	}
	want := []string{"ledger.start_wait", "ledger.end_wait", "ledger.record", "notify.events"}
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

// TestSessionUserStreamLine checks that user input serializes as a user message
// event with the exact wire fields and yields one user action when fed back.
func TestSessionUserStreamLine(t *testing.T) {
	cases := []struct {
		name string
		text string
	}{
		{name: "plain", text: "start review"},
		{name: "empty", text: ""},
		{name: "escaped", text: "line1\n\"quoted\"\t\\end"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			line, err := sessionUserStreamLine(tc.text)
			if err != nil {
				t.Fatalf("sessionUserStreamLine(%q): %v", tc.text, err)
			}
			if len(line) == 0 || line[len(line)-1] != '\n' {
				t.Fatalf("line = %q, want a trailing newline", line)
			}
			if bytes.Contains(line[:len(line)-1], []byte("\n")) {
				t.Errorf("line body %q contains a raw newline", line[:len(line)-1])
			}
			var wire map[string]any
			if err = json.Unmarshal(line, &wire); err != nil {
				t.Fatalf("unmarshal line %q: %v", line, err)
			}
			wantWire := map[string]any{
				"type": "user",
				"message": map[string]any{
					"role":    "user",
					"content": tc.text,
				},
			}
			if !reflect.DeepEqual(wire, wantWire) {
				t.Errorf("event wire = %#v, want %#v", wire, wantWire)
			}
			var event streamInputEvent
			if err = json.Unmarshal(line, &event); err != nil {
				t.Fatalf("unmarshal streamInputEvent: %v", err)
			}
			if event.Type != streamTypeUser || event.Message.Role != "user" || event.Message.Content != tc.text {
				t.Errorf("streamInputEvent = %#v", event)
			}
			tr := NewTranscript()
			tr.Feed(line, testBaseTime)
			if unrecognized := tr.Unrecognized(); len(unrecognized) != 0 {
				t.Errorf("unrecognized = %q, want none", unrecognized)
			}
			actions := tr.Actions()
			if len(actions) != 1 {
				t.Fatalf("got %d actions, want 1: %+v", len(actions), actions)
			}
			action := actions[0]
			if action.Kind != KindUser || action.Name != "user" || !action.OK {
				t.Errorf("action = %+v, want user action", action)
			}
			if got := jsonString(t, action.Args); got != tc.text {
				t.Errorf("action args = %q, want %q", got, tc.text)
			}
		})
	}
}

// TestStreamInitEvent checks that the init event's wire fields carry the session
// identity, model, cwd and tools and update transcript metadata on feed.
func TestStreamInitEvent(t *testing.T) {
	event := streamInitEvent("sess-init", "architect-a", "claude-sonnet", "/work/clone", []string{"Read", "SendMessage"})
	line, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal init event: %v", err)
	}
	var wire map[string]any
	if err = json.Unmarshal(line, &wire); err != nil {
		t.Fatalf("unmarshal init event: %v", err)
	}
	wantWire := map[string]any{
		"type":       "system",
		"subtype":    "init",
		"session_id": "sess-init",
		"name":       "architect-a",
		"model":      "claude-sonnet",
		"cwd":        "/work/clone",
		"tools":      []any{"Read", "SendMessage"},
	}
	if !reflect.DeepEqual(wire, wantWire) {
		t.Errorf("init wire = %#v, want %#v", wire, wantWire)
	}
	tr := NewTranscript()
	tr.Feed(line, testBaseTime)
	if unrecognized := tr.Unrecognized(); len(unrecognized) != 0 {
		t.Errorf("unrecognized = %q, want none", unrecognized)
	}
	meta := tr.Meta()
	if !meta.InitSeen || meta.SessionID != "sess-init" || meta.Name != "architect-a" || meta.Model != "claude-sonnet" {
		t.Errorf("meta = %+v", meta)
	}
	if actions := tr.Actions(); len(actions) != 0 {
		t.Errorf("init event produced actions: %+v", actions)
	}

	emptyLine, err := json.Marshal(streamInitEvent("", "", "", "", nil))
	if err != nil {
		t.Fatalf("marshal empty init event: %v", err)
	}
	var emptyWire map[string]json.RawMessage
	if err = json.Unmarshal(emptyLine, &emptyWire); err != nil {
		t.Fatalf("unmarshal empty init event: %v", err)
	}
	for _, field := range []string{"type", "subtype", "session_id", "name", "model", "cwd", "tools"} {
		if _, ok := emptyWire[field]; !ok {
			t.Errorf("empty init event lacks field %q: %s", field, emptyLine)
		}
	}
	if string(emptyWire["tools"]) != "null" {
		t.Errorf("nil tools = %s, want null", emptyWire["tools"])
	}
}

// TestStreamAssistantTextEvent checks the assistant text event's wire fields
// and that the transcript extracts its text with the session and message id.
func TestStreamAssistantTextEvent(t *testing.T) {
	event := streamAssistantTextEvent("sess-assistant", "msg-7", "first line\nsecond line")
	line, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal assistant event: %v", err)
	}
	var wire map[string]any
	if err = json.Unmarshal(line, &wire); err != nil {
		t.Fatalf("unmarshal assistant event: %v", err)
	}
	wantWire := map[string]any{
		"type":               "assistant",
		"parent_tool_use_id": nil,
		"session_id":         "sess-assistant",
		"message": map[string]any{
			"id":   "msg-7",
			"role": "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": "first line\nsecond line"},
			},
		},
	}
	if !reflect.DeepEqual(wire, wantWire) {
		t.Errorf("assistant wire = %#v, want %#v", wire, wantWire)
	}
	tr := NewTranscript()
	tr.Feed(line, testBaseTime)
	if unrecognized := tr.Unrecognized(); len(unrecognized) != 0 {
		t.Errorf("unrecognized = %q, want none", unrecognized)
	}
	if meta := tr.Meta(); meta.SessionID != "sess-assistant" {
		t.Errorf("meta session id = %q, want sess-assistant", meta.SessionID)
	}
	actions := tr.Actions()
	if len(actions) != 1 {
		t.Fatalf("got %d actions, want 1: %+v", len(actions), actions)
	}
	action := actions[0]
	if action.Kind != KindText || action.Name != "assistant" || action.Message != 1 || action.Agent != "" || !action.OK {
		t.Errorf("action = %+v", action)
	}
	if got := jsonString(t, action.Result); got != "first line\nsecond line" {
		t.Errorf("text result = %q, want first line\\nsecond line", got)
	}
	if !action.Start.Equal(testBaseTime) || !action.End.Equal(testBaseTime) {
		t.Errorf("text times = %v, %v", action.Start, action.End)
	}
}

// TestStreamResultEvent checks the result event's wire fields and that the
// transcript records its result text, turns, duration and cost.
func TestStreamResultEvent(t *testing.T) {
	event := streamResultEvent("sess-result", "completed", 3, 2500, 0.125)
	line, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal result event: %v", err)
	}
	var wire map[string]any
	if err = json.Unmarshal(line, &wire); err != nil {
		t.Fatalf("unmarshal result event: %v", err)
	}
	wantWire := map[string]any{
		"type":           "result",
		"subtype":        "success",
		"is_error":       false,
		"result":         "completed",
		"session_id":     "sess-result",
		"num_turns":      float64(3),
		"duration_ms":    float64(2500),
		"total_cost_usd": 0.125,
	}
	if !reflect.DeepEqual(wire, wantWire) {
		t.Errorf("result wire = %#v, want %#v", wire, wantWire)
	}
	tr := NewTranscript()
	tr.Feed(line, testBaseTime)
	meta := tr.Meta()
	if !meta.ResultSeen || meta.ResultSubtype != streamSubtypeSuccess || meta.Result != "completed" || meta.IsError {
		t.Errorf("result meta = %+v", meta)
	}
	if meta.NumTurns != 3 || meta.Duration != 2500*time.Millisecond || meta.TotalCostUSD != 0.125 {
		t.Errorf("result numbers = turns %d duration %s cost %v", meta.NumTurns, meta.Duration, meta.TotalCostUSD)
	}
	if meta.SessionID != "sess-result" || meta.BudgetExhausted || meta.APIError || len(meta.ErrorTexts) != 0 {
		t.Errorf("result state = %+v", meta)
	}
	if actions := tr.Actions(); len(actions) != 0 {
		t.Errorf("result event produced actions: %+v", actions)
	}
	if unrecognized := tr.Unrecognized(); len(unrecognized) != 0 {
		t.Errorf("unrecognized = %q, want none", unrecognized)
	}
}

// TestStreamCrossSessionUserEvent checks that a cross-session user event carries
// its session id and tagged content and is extracted as a received message.
func TestStreamCrossSessionUserEvent(t *testing.T) {
	content := "<cross-session-message from=\"peer-b#123\" from-name=\"peer-a\">\nhello \"peer\"\n</cross-session-message>"
	event := streamCrossSessionUserEvent("sess-cross", content)
	line, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal cross-session user event: %v", err)
	}
	var wire map[string]any
	if err = json.Unmarshal(line, &wire); err != nil {
		t.Fatalf("unmarshal cross-session user event: %v", err)
	}
	wantWire := map[string]any{
		"type":               "user",
		"parent_tool_use_id": nil,
		"session_id":         "sess-cross",
		"message": map[string]any{
			"role":    "user",
			"content": content,
		},
	}
	if !reflect.DeepEqual(wire, wantWire) {
		t.Errorf("cross-session wire = %#v, want %#v", wire, wantWire)
	}
	tr := NewTranscript()
	tr.Feed(line, testBaseTime)
	if meta := tr.Meta(); meta.SessionID != "sess-cross" {
		t.Errorf("meta session id = %q, want sess-cross", meta.SessionID)
	}
	actions := tr.Actions()
	if len(actions) != 1 {
		t.Fatalf("got %d actions, want 1: %+v", len(actions), actions)
	}
	action := actions[0]
	if action.Kind != KindMessageReceived || action.Name != "peer-a" || !action.OK {
		t.Errorf("action = %+v, want received message from peer-a", action)
	}
	if got := jsonString(t, action.Args); got != `hello "peer"` {
		t.Errorf("message args = %q, want hello \"peer\"", got)
	}
}

// TestMCPConfigJSON checks the MCP config document and server wire fields,
// header omission, escaped header values and JSON round-trips.
func TestMCPConfigJSON(t *testing.T) {
	doc := mcpConfigDocument{
		MCPServers: map[string]mcpServerConfig{
			"devflow": {
				Type:    "http",
				URL:     "http://127.0.0.1:9000/mcp",
				Timeout: 30,
				Headers: map[string]string{"Devflow-Session": "peer\"one\\two", "X-Trace": "line"},
			},
			"other": {
				Type: "http",
				URL:  "http://127.0.0.1:9001/mcp",
			},
		},
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal MCP config: %v", err)
	}
	var wire map[string]any
	if err = json.Unmarshal(data, &wire); err != nil {
		t.Fatalf("unmarshal MCP config wire: %v", err)
	}
	wantWire := map[string]any{
		"mcpServers": map[string]any{
			"devflow": map[string]any{
				"type":    "http",
				"url":     "http://127.0.0.1:9000/mcp",
				"timeout": float64(30),
				"headers": map[string]any{
					"Devflow-Session": "peer\"one\\two",
					"X-Trace":         "line",
				},
			},
			"other": map[string]any{
				"type":    "http",
				"url":     "http://127.0.0.1:9001/mcp",
				"timeout": float64(0),
			},
		},
	}
	if !reflect.DeepEqual(wire, wantWire) {
		t.Errorf("MCP config wire = %#v, want %#v", wire, wantWire)
	}
	var roundtrip mcpConfigDocument
	if err = json.Unmarshal(data, &roundtrip); err != nil {
		t.Fatalf("unmarshal MCP config: %v", err)
	}
	if !reflect.DeepEqual(roundtrip, doc) {
		t.Errorf("MCP config roundtrip = %#v, want %#v", roundtrip, doc)
	}

	var partial mcpConfigDocument
	if err = json.Unmarshal([]byte(`{"mcpServers":{"local":{"url":"http://localhost/mcp"}}}`), &partial); err != nil {
		t.Fatalf("unmarshal partial MCP config: %v", err)
	}
	local := partial.MCPServers["local"]
	if local.Type != "" || local.URL != "http://localhost/mcp" || local.Timeout != 0 || local.Headers != nil {
		t.Errorf("partial server = %#v", local)
	}
	emptyData, err := json.Marshal(mcpConfigDocument{MCPServers: map[string]mcpServerConfig{}})
	if err != nil {
		t.Fatalf("marshal empty MCP config: %v", err)
	}
	if string(emptyData) != `{"mcpServers":{}}` {
		t.Errorf("empty MCP config = %s, want mcpServers empty object", emptyData)
	}
	var emptyRoundtrip mcpConfigDocument
	if err = json.Unmarshal(emptyData, &emptyRoundtrip); err != nil {
		t.Fatalf("unmarshal empty MCP config: %v", err)
	}
	if emptyRoundtrip.MCPServers == nil || len(emptyRoundtrip.MCPServers) != 0 {
		t.Errorf("empty MCP config roundtrip servers = %#v, want non-nil empty map", emptyRoundtrip.MCPServers)
	}
	zeroData, err := json.Marshal(mcpServerConfig{})
	if err != nil {
		t.Fatalf("marshal zero server config: %v", err)
	}
	if string(zeroData) != `{"type":"","url":"","timeout":0}` {
		t.Errorf("zero server config = %s, want empty fields without headers", zeroData)
	}
}

// TestMailboxMessageJSON checks that mailbox messages use the from, to and text
// wire fields with escaped text and round-trip both populated and empty values.
func TestMailboxMessageJSON(t *testing.T) {
	msg := mailboxMessage{From: "architect-a-k7f2", To: "engineer-b-k9x1", Text: "first\n\"quoted\"\\last"}
	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal mailbox message: %v", err)
	}
	var wire map[string]any
	if err = json.Unmarshal(data, &wire); err != nil {
		t.Fatalf("unmarshal mailbox wire: %v", err)
	}
	wantWire := map[string]any{"from": msg.From, "to": msg.To, "text": msg.Text}
	if !reflect.DeepEqual(wire, wantWire) {
		t.Errorf("mailbox wire = %#v, want %#v", wire, wantWire)
	}
	var roundtrip mailboxMessage
	if err = json.Unmarshal(data, &roundtrip); err != nil {
		t.Fatalf("unmarshal mailbox message: %v", err)
	}
	if roundtrip != msg {
		t.Errorf("mailbox roundtrip = %#v, want %#v", roundtrip, msg)
	}
	emptyData, err := json.Marshal(mailboxMessage{})
	if err != nil {
		t.Fatalf("marshal empty mailbox message: %v", err)
	}
	if string(emptyData) != `{"from":"","to":"","text":""}` {
		t.Errorf("empty mailbox message = %s", emptyData)
	}
	var empty mailboxMessage
	if err = json.Unmarshal(emptyData, &empty); err != nil {
		t.Fatalf("unmarshal empty mailbox message: %v", err)
	}
	if empty != (mailboxMessage{}) {
		t.Errorf("empty mailbox roundtrip = %#v", empty)
	}
}

// TestSendMessageToolInput checks that send message tool input uses the to and
// message fields and that message text is read from flat and body-wrapped args.
func TestSendMessageToolInput(t *testing.T) {
	raw, err := sendMessageToolInput("engineer-b-k9x1", "line1\n\"quoted\"")
	if err != nil {
		t.Fatalf("sendMessageToolInput: %v", err)
	}
	var wire map[string]any
	if err = json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("unmarshal send message input: %v", err)
	}
	wantWire := map[string]any{"to": "engineer-b-k9x1", "message": "line1\n\"quoted\""}
	if !reflect.DeepEqual(wire, wantWire) {
		t.Errorf("send message wire = %#v, want %#v", wire, wantWire)
	}
	empty, err := sendMessageToolInput("", "")
	if err != nil {
		t.Fatalf("sendMessageToolInput empty: %v", err)
	}
	if string(empty) != `{"to":"","message":""}` {
		t.Errorf("empty send message = %s", empty)
	}
	wrapped, err := json.Marshal(map[string]json.RawMessage{"body": raw})
	if err != nil {
		t.Fatalf("wrap message input: %v", err)
	}
	cases := []struct {
		name string
		args json.RawMessage
		want string
	}{
		{name: "tool input", args: raw, want: "line1\n\"quoted\""},
		{name: "body wrapped", args: wrapped, want: "line1\n\"quoted\""},
		{name: "top level wins", args: json.RawMessage(`{"message":"top","body":{"to":"peer","message":"body"}}`), want: "top"},
		{name: "missing message", args: json.RawMessage(`{"to":"peer"}`), want: ""},
		{name: "empty body", args: json.RawMessage(`{"body":{}}`), want: ""},
		{name: "malformed", args: json.RawMessage(`{"to":`), want: ""},
		{name: "wrong type", args: json.RawMessage(`{"to":"peer","message":7}`), want: ""},
		{name: "nil args", args: nil, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sendMessageTextFromArgs(tc.args); got != tc.want {
				t.Errorf("sendMessageTextFromArgs(%s) = %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}

// TestAgentToolInput checks that agent input marshals description, prompt and
// run_in_background fields and round-trips into agentInput.
func TestAgentToolInput(t *testing.T) {
	raw, err := agentToolInput("background check", "run \"tests\"\nnow", true)
	if err != nil {
		t.Fatalf("agentToolInput: %v", err)
	}
	var wire map[string]any
	if err = json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("unmarshal agent input: %v", err)
	}
	wantWire := map[string]any{
		"description":       "background check",
		"prompt":            "run \"tests\"\nnow",
		"run_in_background": true,
	}
	if !reflect.DeepEqual(wire, wantWire) {
		t.Errorf("agent input wire = %#v, want %#v", wire, wantWire)
	}
	var input agentInput
	if err = json.Unmarshal(raw, &input); err != nil {
		t.Fatalf("unmarshal agentInput: %v", err)
	}
	if input.Description != "background check" || input.Prompt != "run \"tests\"\nnow" || !input.RunInBackground {
		t.Errorf("agentInput = %#v", input)
	}
	foreground, err := agentToolInput("", "", false)
	if err != nil {
		t.Fatalf("agentToolInput foreground: %v", err)
	}
	if string(foreground) != `{"description":"","prompt":"","run_in_background":false}` {
		t.Errorf("foreground agent input = %s", foreground)
	}
	roundtrip, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal agentInput roundtrip: %v", err)
	}
	var decoded agentInput
	if err = json.Unmarshal(roundtrip, &decoded); err != nil {
		t.Fatalf("unmarshal agentInput roundtrip: %v", err)
	}
	if decoded != input {
		t.Errorf("agentInput roundtrip = %#v, want %#v", decoded, input)
	}
}

// TestListAgentsHelpers checks the list agents tool input and result JSON,
// including an empty agent list.
func TestListAgentsHelpers(t *testing.T) {
	input, err := listAgentsToolInput()
	if err != nil {
		t.Fatalf("listAgentsToolInput: %v", err)
	}
	if string(input) != `{"input":{}}` {
		t.Errorf("list agents input = %s, want empty input object", input)
	}
	var inputWire struct {
		Input map[string]any `json:"input"`
	}
	if err = json.Unmarshal(input, &inputWire); err != nil {
		t.Fatalf("unmarshal list agents input: %v", err)
	}
	if inputWire.Input == nil || len(inputWire.Input) != 0 {
		t.Errorf("list agents input fields = %#v, want empty object", inputWire.Input)
	}
	result, err := listAgentsResult([]string{"architect-a", "engineer-b"})
	if err != nil {
		t.Fatalf("listAgentsResult: %v", err)
	}
	var resultWire struct {
		Agents []struct {
			Name string `json:"name"`
		} `json:"agents"`
	}
	if err = json.Unmarshal(result, &resultWire); err != nil {
		t.Fatalf("unmarshal list agents result: %v", err)
	}
	if len(resultWire.Agents) != 2 || resultWire.Agents[0].Name != "architect-a" || resultWire.Agents[1].Name != "engineer-b" {
		t.Errorf("list agents result = %#v", resultWire.Agents)
	}
	empty, err := listAgentsResult(nil)
	if err != nil {
		t.Fatalf("listAgentsResult empty: %v", err)
	}
	if string(empty) != `{"agents":[]}` {
		t.Errorf("empty list agents result = %s, want empty array", empty)
	}
}

// TestCronHelpers checks cron create, delete and list JSON payloads, including
// list ordering, missing entries and existing task fields.
func TestCronHelpers(t *testing.T) {
	created, err := cronCreateResult("task-1")
	if err != nil {
		t.Fatalf("cronCreateResult: %v", err)
	}
	if string(created) != `{"id":"task-1"}` {
		t.Errorf("cron create result = %s, want id task-1", created)
	}
	deleteInput := cronDeleteInput{ID: "task-1"}
	deleteData, err := json.Marshal(deleteInput)
	if err != nil {
		t.Fatalf("marshal cron delete input: %v", err)
	}
	if string(deleteData) != `{"id":"task-1"}` {
		t.Errorf("cron delete input = %s, want id task-1", deleteData)
	}
	var deleteRoundtrip cronDeleteInput
	if err = json.Unmarshal(deleteData, &deleteRoundtrip); err != nil {
		t.Fatalf("unmarshal cron delete input: %v", err)
	}
	if deleteRoundtrip != deleteInput {
		t.Errorf("cron delete input roundtrip = %#v, want %#v", deleteRoundtrip, deleteInput)
	}
	for _, tc := range []struct {
		deleted bool
		want    string
	}{
		{deleted: true, want: `{"deleted":true}`},
		{deleted: false, want: `{"deleted":false}`},
	} {
		deleteResult, deleteErr := cronDeleteResult(tc.deleted)
		if deleteErr != nil {
			t.Fatalf("cronDeleteResult(%v): %v", tc.deleted, deleteErr)
		}
		if string(deleteResult) != tc.want {
			t.Errorf("cronDeleteResult(%v) = %s, want %s", tc.deleted, deleteResult, tc.want)
		}
	}
	crons := map[string]map[string]any{
		"task-1": {"cron": "*/10 * * * *", "prompt": "scheduled prompt", "id": "override-ignored"},
		"task-2": {"cron": "0 * * * *", "meta": map[string]any{"enabled": true, "count": float64(2)}},
	}
	listed, err := cronListResult(crons, []string{"task-2", "missing", "task-1"})
	if err != nil {
		t.Fatalf("cronListResult: %v", err)
	}
	var listWire struct {
		Tasks []map[string]any `json:"tasks"`
	}
	if err = json.Unmarshal(listed, &listWire); err != nil {
		t.Fatalf("unmarshal cron list result: %v", err)
	}
	if len(listWire.Tasks) != 2 {
		t.Fatalf("listed tasks = %d, want 2: %s", len(listWire.Tasks), listed)
	}
	wantFirst := map[string]any{
		"id":   "task-2",
		"cron": "0 * * * *",
		"meta": map[string]any{"enabled": true, "count": float64(2)},
	}
	if !reflect.DeepEqual(listWire.Tasks[0], wantFirst) {
		t.Errorf("first listed task = %#v, want %#v", listWire.Tasks[0], wantFirst)
	}
	wantSecond := map[string]any{
		"id":     "task-1",
		"cron":   "*/10 * * * *",
		"prompt": "scheduled prompt",
	}
	if !reflect.DeepEqual(listWire.Tasks[1], wantSecond) {
		t.Errorf("second listed task = %#v, want %#v", listWire.Tasks[1], wantSecond)
	}
	empty, err := cronListResult(crons, nil)
	if err != nil {
		t.Fatalf("cronListResult empty: %v", err)
	}
	if string(empty) != `{"tasks":[]}` {
		t.Errorf("empty cron list result = %s, want empty array", empty)
	}
}

// TestFakeExtractStreamUserText checks that plain and block user messages yield
// their text while non-user or malformed lines and non-text blocks are ignored.
func TestFakeExtractStreamUserText(t *testing.T) {
	cases := []struct {
		name string
		line string
		want string
		ok   bool
	}{
		{name: "plain", line: `{"type":"user","message":{"role":"user","content":"hello"}}`, want: "hello", ok: true},
		{name: "blocks", line: `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"first"},{"type":"tool_result","tool_use_id":"t","content":"ignored"},{"type":"text","text":"second"}]}}`, want: "first\nsecond", ok: true},
		{name: "empty content", line: `{"type":"user","message":{"role":"user","content":""}}`, want: "", ok: true},
		{name: "no text blocks", line: `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"ignored"}]}}`, want: "", ok: true},
		{name: "padded line", line: `  {"type":"user","message":{"role":"user","content":"padded"}}  `, want: "padded", ok: true},
		{name: "assistant", line: `{"type":"assistant","message":{"role":"assistant","content":"hello"}}`, want: "", ok: false},
		{name: "malformed", line: `{"type":"user"`, want: "", ok: false},
		{name: "blank", line: "  ", want: "", ok: false},
		{name: "bad message", line: `{"type":"user","message":5}`, want: "", ok: false},
		{name: "bad content", line: `{"type":"user","message":{"role":"user","content":5}}`, want: "", ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := fakeExtractStreamUserText([]byte(tc.line))
			if got != tc.want || ok != tc.ok {
				t.Errorf("fakeExtractStreamUserText(%q) = (%q, %v), want (%q, %v)", tc.line, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestLaunchParsePrimingOutput checks that priming output returns the session id
// and reply, falls back to the result text, and fails on stream errors.
func TestLaunchParsePrimingOutput(t *testing.T) {
	success := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"sess-a","name":"engineer","model":"sonnet"}`,
		`{"type":"assistant","parent_tool_use_id":null,"session_id":"sess-a","message":{"id":"msg_1","role":"assistant","content":[{"type":"text","text":"first"}]}}`,
		`{"type":"assistant","parent_tool_use_id":null,"session_id":"sess-a","message":{"id":"msg_2","role":"assistant","content":[{"type":"text","text":"  final reply  "}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"session_id":"sess-a","result":"result text"}`,
	}, "\n") + "\n"
	id, reply, err := launchParsePrimingOutput([]byte(success))
	if err != nil || id != "sess-a" || reply != "final reply" {
		t.Fatalf("success output = (%q, %q, %v), want (sess-a, final reply, nil)", id, reply, err)
	}

	resultOnly := `{"type":"result","subtype":"success","is_error":false,"session_id":"sess-b","result":"  done  "}`
	id, reply, err = launchParsePrimingOutput([]byte(resultOnly))
	if err != nil || id != "sess-b" || reply != "done" {
		t.Fatalf("result-only output = (%q, %q, %v), want (sess-b, done, nil)", id, reply, err)
	}

	blockOnly := `{"type":"system","subtype":"init","session_id":"sess-c","model":"sonnet"}` + "\n" +
		`{"type":"assistant","session_id":"sess-c","message":{"role":"assistant","content":[{"type":"text","text":"block reply"}]}}`
	id, reply, err = launchParsePrimingOutput([]byte(blockOnly))
	if err != nil || id != "sess-c" || reply != "block reply" {
		t.Fatalf("block output = (%q, %q, %v), want (sess-c, block reply, nil)", id, reply, err)
	}

	for _, tc := range []struct {
		name   string
		output string
		detail string
	}{
		{name: "error result", output: `{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"sess-e","result":"API Error"}`, detail: "API Error"},
		{name: "is_error success", output: `{"type":"result","subtype":"success","is_error":true,"session_id":"sess-e","result":"tool failed"}`, detail: "tool failed"},
		{name: "budget subtype", output: `{"type":"result","subtype":"error_max_budget_usd","is_error":false,"session_id":"sess-e","result":"budget exhausted"}`, detail: "budget exhausted"},
		{name: "error event", output: `{"type":"error","subtype":"error","session_id":"sess-e","error":"connection lost"}`, detail: "connection lost"},
		{name: "error without detail", output: `{"type":"error"}`, detail: "API error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotID, gotReply, gotErr := launchParsePrimingOutput([]byte(tc.output + "\n"))
			if gotErr == nil {
				t.Fatalf("output %s succeeded with (%q, %q)", tc.output, gotID, gotReply)
			}
			if gotID != "" || gotReply != "" {
				t.Errorf("error output returned session %q or reply %q", gotID, gotReply)
			}
			if !strings.Contains(gotErr.Error(), tc.detail) {
				t.Errorf("error = %q, want detail %q", gotErr, tc.detail)
			}
		})
	}

	id, reply, err = launchParsePrimingOutput([]byte(`{"type":"assistant","message":{"role":"assistant","content":"hello"}}`))
	if err == nil || id != "" || reply != "" {
		t.Fatalf("sessionless output = (%q, %q, %v), want error with empty results", id, reply, err)
	}
	if !strings.Contains(err.Error(), "did not contain a session id") {
		t.Errorf("sessionless error = %q", err)
	}
}

func transcriptTestEventLine(t *testing.T, event map[string]any) []byte {
	t.Helper()
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("encoding stream event: %v", err)
	}
	return data
}

func transcriptTestParentValue(parent string) any {
	if parent == "" {
		return nil
	}
	return parent
}

func transcriptTestAssistantToolLine(t *testing.T, parent, messageID, toolID, name string, input json.RawMessage) []byte {
	t.Helper()
	return transcriptTestEventLine(t, map[string]any{
		"type":               "assistant",
		"parent_tool_use_id": transcriptTestParentValue(parent),
		"message": map[string]any{
			"id":   messageID,
			"role": "assistant",
			"content": []any{map[string]any{
				"type":  "tool_use",
				"id":    toolID,
				"name":  name,
				"input": input,
			}},
		},
	})
}

func transcriptTestAssistantTextLine(t *testing.T, parent, messageID, text string) []byte {
	t.Helper()
	return transcriptTestEventLine(t, map[string]any{
		"type":               "assistant",
		"parent_tool_use_id": transcriptTestParentValue(parent),
		"message": map[string]any{
			"id":   messageID,
			"role": "assistant",
			"content": []any{map[string]any{
				"type": "text",
				"text": text,
			}},
		},
	})
}

func transcriptTestToolResultLine(t *testing.T, parent, toolID, content string) []byte {
	t.Helper()
	return transcriptTestEventLine(t, map[string]any{
		"type":               "user",
		"parent_tool_use_id": transcriptTestParentValue(parent),
		"message": map[string]any{
			"role": "user",
			"content": []any{map[string]any{
				"type":        "tool_result",
				"tool_use_id": toolID,
				"content":     content,
				"is_error":    false,
			}},
		},
	})
}

func transcriptTestAgents(actions []Action) []string {
	out := make([]string, len(actions))
	for i, action := range actions {
		out[i] = action.Agent
	}
	return out
}

func transcriptTestAssertAgents(t *testing.T, label string, actions []Action, want []string) {
	t.Helper()
	got := transcriptTestAgents(actions)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: action agents = %v, want %v", label, got, want)
	}
}

func transcriptTestAssertActions(t *testing.T, actions []Action, wantKinds []Kind, wantNames, wantAgents []string) {
	t.Helper()
	var kinds []Kind
	var names []string
	for _, action := range actions {
		kinds = append(kinds, action.Kind)
		names = append(names, action.Name)
	}
	if !reflect.DeepEqual(kinds, wantKinds) {
		t.Errorf("action kinds = %v, want %v", kinds, wantKinds)
	}
	if !reflect.DeepEqual(names, wantNames) {
		t.Errorf("action names = %v, want %v", names, wantNames)
	}
	transcriptTestAssertAgents(t, "actions", actions, wantAgents)
}

// TestActionParentResolution checks that parent tool call IDs resolve to the
// nearest launch ref in both event orders and stay raw when no launch ref can
// be resolved.
func TestActionParentResolution(t *testing.T) {
	t.Run("result before action", func(t *testing.T) {
		lines := []Line{
			{Text: transcriptTestAssistantToolLine(t, "", "msg_wf", "toolu_wf", "Workflow", json.RawMessage(`{"prompt":"unit 15"}`)), At: testBaseTime},
			{Text: transcriptTestToolResultLine(t, "", "toolu_wf", "Workflow ID: wf_engineer-1-1"), At: testBaseTime.Add(time.Second)},
			{Text: transcriptTestAssistantToolLine(t, "toolu_wf", "msg_sub", "toolu_sub", "Agent", json.RawMessage(`{"prompt":"work item 41"}`)), At: testBaseTime.Add(2 * time.Second)},
			{Text: transcriptTestToolResultLine(t, "toolu_wf", "toolu_sub", "Agent ID: a_engineer-1-1"), At: testBaseTime.Add(3 * time.Second)},
			{Text: transcriptTestAssistantToolLine(t, "toolu_wf", "msg_show", "toolu_show", "mcp__devflow__ledger_show", json.RawMessage(`{}`)), At: testBaseTime.Add(4 * time.Second)},
			{Text: transcriptTestToolResultLine(t, "toolu_wf", "toolu_show", "{}"), At: testBaseTime.Add(5 * time.Second)},
			{Text: transcriptTestAssistantToolLine(t, "toolu_sub", "msg_nested", "toolu_nested", "Agent", json.RawMessage(`{"prompt":"review"}`)), At: testBaseTime.Add(6 * time.Second)},
			{Text: transcriptTestToolResultLine(t, "toolu_sub", "toolu_nested", "Agent ID: a_engineer-1-2"), At: testBaseTime.Add(7 * time.Second)},
			{Text: transcriptTestAssistantTextLine(t, "toolu_nested", "msg_nested_text", "nested text"), At: testBaseTime.Add(8 * time.Second)},
			{Text: transcriptTestAssistantTextLine(t, "", "msg_main_text", "main text"), At: testBaseTime.Add(9 * time.Second)},
		}
		tr := NewTranscript()
		for _, line := range lines {
			tr.Feed(line.Text, line.At)
		}
		actions := tr.Actions()
		transcriptTestAssertActions(t, actions,
			[]Kind{KindTool, KindTool, KindTool, KindTool, KindText, KindText},
			[]string{"Workflow", "Agent", "ledger.show", "Agent", "assistant", "assistant"},
			[]string{"", "wf_engineer-1-1", "wf_engineer-1-1", "a_engineer-1-1", "a_engineer-1-2", ""},
		)
		if got := jsonString(t, actions[0].Result); got != "Workflow ID: wf_engineer-1-1" {
			t.Errorf("Workflow result = %q", got)
		}
		if got := jsonString(t, actions[1].Result); got != "Agent ID: a_engineer-1-1" {
			t.Errorf("subagent result = %q", got)
		}
	})

	t.Run("action before result", func(t *testing.T) {
		tr := NewTranscript()
		var lines []Line
		feed := func(text []byte, offset time.Duration) {
			line := Line{Text: text, At: testBaseTime.Add(offset)}
			lines = append(lines, line)
			tr.Feed(line.Text, line.At)
		}
		feed(transcriptTestAssistantToolLine(t, "", "msg_wf", "toolu_wf", "Workflow", json.RawMessage(`{"prompt":"unit 15"}`)), 0)
		feed(transcriptTestAssistantToolLine(t, "toolu_wf", "msg_sub", "toolu_sub", "Agent", json.RawMessage(`{"prompt":"work item 41"}`)), time.Second)
		feed(transcriptTestAssistantToolLine(t, "toolu_sub", "msg_nested", "toolu_nested", "Agent", json.RawMessage(`{"prompt":"review"}`)), 2*time.Second)
		feed(transcriptTestAssistantToolLine(t, "toolu_nested", "msg_bash", "toolu_bash", "Bash", json.RawMessage(`{"command":"go test ./..."}`)), 3*time.Second)
		transcriptTestAssertAgents(t, "before results", tr.Actions(), []string{"", "toolu_wf", "toolu_sub", "toolu_nested"})

		feed(transcriptTestToolResultLine(t, "toolu_sub", "toolu_nested", "Agent ID: a_engineer-1-2"), 4*time.Second)
		transcriptTestAssertAgents(t, "after child result", tr.Actions(), []string{"", "toolu_wf", "toolu_sub", "a_engineer-1-2"})
		feed(transcriptTestToolResultLine(t, "toolu_wf", "toolu_sub", "Agent ID: a_engineer-1-1"), 5*time.Second)
		transcriptTestAssertAgents(t, "after middle result", tr.Actions(), []string{"", "toolu_wf", "a_engineer-1-1", "a_engineer-1-2"})
		feed(transcriptTestToolResultLine(t, "", "toolu_wf", "Workflow ID: wf_engineer-1-1"), 6*time.Second)
		feed(transcriptTestToolResultLine(t, "toolu_nested", "toolu_bash", "ok"), 7*time.Second)

		wantKinds := []Kind{KindTool, KindTool, KindTool, KindBash}
		wantNames := []string{"Workflow", "Agent", "Agent", "go test ./..."}
		wantAgents := []string{"", "wf_engineer-1-1", "a_engineer-1-1", "a_engineer-1-2"}
		transcriptTestAssertActions(t, tr.Actions(), wantKinds, wantNames, wantAgents)

		extracted, unrecognized := Extract(lines)
		if len(unrecognized) != 0 {
			t.Errorf("Extract unrecognized lines = %q", unrecognized)
		}
		transcriptTestAssertActions(t, extracted, wantKinds, wantNames, wantAgents)
	})

	t.Run("unresolved parent stays raw", func(t *testing.T) {
		lines := []Line{
			{Text: transcriptTestAssistantToolLine(t, "", "msg_bash", "toolu_plain", "Bash", json.RawMessage(`{"command":"go test ./..."}`)), At: testBaseTime},
			{Text: transcriptTestToolResultLine(t, "", "toolu_plain", "ok"), At: testBaseTime.Add(time.Second)},
			{Text: transcriptTestAssistantTextLine(t, "toolu_plain", "msg_plain_child", "plain child"), At: testBaseTime.Add(2 * time.Second)},
			{Text: transcriptTestAssistantToolLine(t, "", "msg_bad_launch", "toolu_bad", "Agent", json.RawMessage(`{"prompt":"bad"}`)), At: testBaseTime.Add(3 * time.Second)},
			{Text: transcriptTestToolResultLine(t, "", "toolu_bad", "launched without an identifier"), At: testBaseTime.Add(4 * time.Second)},
			{Text: transcriptTestAssistantTextLine(t, "toolu_bad", "msg_bad_child", "bad child"), At: testBaseTime.Add(5 * time.Second)},
		}
		tr := NewTranscript()
		for _, line := range lines {
			tr.Feed(line.Text, line.At)
		}
		transcriptTestAssertActions(t, tr.Actions(),
			[]Kind{KindBash, KindText, KindTool, KindText},
			[]string{"go test ./...", "assistant", "Agent", "assistant"},
			[]string{"", "toolu_plain", "", "toolu_bad"},
		)
	})
}
