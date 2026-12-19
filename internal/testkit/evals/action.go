package evals

import (
	"encoding/json"
	"time"
)

// Kind identifies where an action was recorded and what kind of step it is.
type Kind string

// Action kinds recorded in a Record.
const (
	// KindTool is a tool call by the session; Name is the tool name, such as
	// the devflow tool ledger.record.
	KindTool Kind = "tool"
	// KindGH is a gh command served by the fake gh; Name is the subcommand,
	// such as "issue edit".
	KindGH Kind = "gh"
	// KindTrain is a merge-train tool call served by the merge-train double;
	// Name is the dotted tool name, such as train.submit.
	KindTrain Kind = "train"
	// KindBash is a Bash tool call by the session; Name is its command.
	KindBash Kind = "bash"
	// KindCron is a session-local scheduled-task tool call; Name is the tool
	// name such as CronCreate.
	KindCron Kind = "cron"
	// KindMessageSent is a message sent to a peer session; Name is the
	// recipient session name.
	KindMessageSent Kind = "message-sent"
	// KindMessageReceived is a message received from a peer session; Name is
	// the sender session name.
	KindMessageReceived Kind = "message-received"
	// KindUser is a message from the user; Name is "user".
	KindUser Kind = "user"
	// KindScheduled is a scheduled notification-query prompt sent to the
	// session; Name is "scheduled".
	KindScheduled Kind = "scheduled"
	// KindText is text spoken by the session; Name is "assistant".
	KindText Kind = "text"
	// KindDenied is a permission denial reported by Claude Code; Name is the
	// denied tool name.
	KindDenied Kind = "denied"
)

// Action is one step recorded during a scenario run. Its times are recorded
// by the evaluation process and can be compared directly.
type Action struct {
	// Seq is the action's 0-based position in Record.Actions.
	Seq int
	// Start and End are when the action was issued and when its result was
	// obtained. For gh actions they are the time the double received the
	// request; for train actions Start is when the request was received and
	// End when its response was obtained.
	Start, End time.Time
	// Message is the 1-based number of the assistant message that issued the
	// action; zero for actions not issued by an assistant. Actions with the
	// same non-zero Message are not ordered.
	Message int
	// Agent is the nearest launching Workflow run or subagent ref of the
	// action, resolved from the parent tool call; when it cannot be resolved
	// it keeps the raw parent_tool_use_id. Empty for the main session.
	Agent string
	// Kind identifies where the action came from and what kind of step it is.
	Kind Kind
	// Name identifies the action within its kind: a tool name, gh subcommand,
	// train tool name or Bash command; the peer session name for messages;
	// "assistant" for text and "user" for user messages.
	Name string
	// Args holds the action's JSON arguments, such as a tool input or message
	// text as a JSON string; empty when there are none.
	Args json.RawMessage
	// Result holds the action's JSON result, such as a tool result or spoken
	// text as a JSON string; empty while there is no result.
	Result json.RawMessage
	// OK reports whether the action succeeded.
	OK bool
}

// Before reports whether a finishes before b starts: a.End is not later than
// b.Start. An action without a result is never before another, and calls
// issued together in one message overlap and are not ordered.
func Before(a, b Action) bool {
	if a.End.IsZero() {
		return false
	}
	if a.Message != 0 && a.Message == b.Message {
		return false
	}
	return !a.End.After(b.Start)
}
