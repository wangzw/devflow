package evals

import "encoding/json"

// Roles a scenario session can have.
const (
	// RoleArchitect is an architect session.
	RoleArchitect = "architect"
	// RoleEngineer is an engineer session.
	RoleEngineer = "engineer"
)

// Demo is the set of actions the fake claude performs for a scenario.
type Demo interface {
	// Tool calls the named devflow tool, with train tools served by the same
	// devflow MCP server. name is a dotted tool name such as ledger.record or
	// train.submit; args holds the tool's own fields and not body. It returns
	// the response as JSON and fails the demo when the call fails.
	Tool(name string, args any) json.RawMessage
	// Bash runs command in the session clone and returns its standard output;
	// a non-zero exit fails the demo.
	Bash(command string) string
	// Cron creates, lists or deletes a session-local scheduled task; name is
	// CronCreate, CronList or CronDelete. The fake claude only remembers tasks
	// and does not fire them on schedule.
	Cron(name string, args any) json.RawMessage
	// Send sends text to the peer session named to through SendMessage.
	Send(to, text string)
	// Recv waits for the next input and returns its sender, either "user" or
	// a peer session name, and its text; from is empty when no more input
	// will arrive.
	Recv() (from, text string)
	// Say emits text as the session's assistant speech.
	Say(text string)
}
