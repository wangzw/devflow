package evals

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// AgentRuntime launches Workflow runs and subagents from a fake claude session.
type AgentRuntime interface {
	// StartWorkflow emits a Workflow tool call and returns a run whose Ref is
	// the Workflow ID from the call's result.
	StartWorkflow(prompt string) WorkflowRun
	// StartSubagent emits an Agent tool call and returns a run whose Ref is
	// the Agent ID from the call's result.
	StartSubagent(prompt string) SubagentRun
}

// WorkflowRun is one Workflow run started by AgentRuntime.StartWorkflow. Its
// actions and any subagents it starts carry this run's launch call as their
// parent tool use.
type WorkflowRun interface {
	Demo
	// Ref returns the Workflow ID from the launch result.
	Ref() string
	// StartSubagent emits an Agent tool call from this run.
	StartSubagent(prompt string) SubagentRun
}

// SubagentRun is one subagent started by Agent or Workflow. Its actions and
// any subagents it starts carry this agent's launch call as their parent tool
// use.
type SubagentRun interface {
	Demo
	// Ref returns the Agent ID from the launch result.
	Ref() string
	// StartSubagent emits an Agent tool call from this subagent.
	StartSubagent(prompt string) SubagentRun
}

const (
	fakeAgentRefMaxLen    = 64
	fakeWorkflowRefPrefix = "wf_"
	fakeSubagentRefPrefix = "a_"
	fakeAgentRefFallback  = "session"
	fakeSubagentToolDesc  = "evals subagent"
)

func isAgentRefRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
		(r >= '0' && r <= '9') || r == '_' || r == '-'
}

func sanitizeAgentRefBase(base string) string {
	var out strings.Builder
	lastDash := false
	for _, r := range base {
		if isAgentRefRune(r) {
			out.WriteRune(r)
			lastDash = r == '-'
			continue
		}
		if !lastDash {
			out.WriteByte('-')
			lastDash = true
		}
	}
	sanitized := strings.Trim(out.String(), "-")
	if sanitized == "" {
		return fakeAgentRefFallback
	}
	return sanitized
}

func fakeAgentRef(prefix, base string, seq int) string {
	base = sanitizeAgentRefBase(base)
	tail := "-" + strconv.Itoa(seq)
	if room := fakeAgentRefMaxLen - len(prefix) - len(tail); len(base) > room {
		if room <= 0 {
			base = ""
		} else {
			base = strings.TrimRight(base[:room], "-")
		}
	}
	return prefix + base + tail
}

func (r *fakeClaudeRuntime) agentRefBaseName() string {
	name := r.fullName
	if r.suffix != "" {
		name = SessionBaseName(name, r.suffix)
	}
	return name
}

func (r *fakeClaudeRuntime) nextWorkflowRef() string {
	r.refMu.Lock()
	r.workflowSeq++
	seq := r.workflowSeq
	r.refMu.Unlock()
	return fakeAgentRef(fakeWorkflowRefPrefix, r.agentRefBaseName(), seq)
}

func (r *fakeClaudeRuntime) nextSubagentRef() string {
	r.refMu.Lock()
	r.subagentSeq++
	seq := r.subagentSeq
	r.refMu.Unlock()
	return fakeAgentRef(fakeSubagentRefPrefix, r.agentRefBaseName(), seq)
}

// StartWorkflow emits a Workflow tool call and returns the started run.
func (r *fakeClaudeRuntime) StartWorkflow(prompt string) WorkflowRun {
	ref := r.nextWorkflowRef()
	raw, err := workflowToolInput(prompt)
	if err != nil {
		panic(fmt.Sprintf("evals fake claude: encoding Workflow input: %v", err))
	}
	toolID := r.emitToolUseFor("", "Workflow", raw)
	r.emitToolResultFor("", toolID, "Workflow ID: "+ref, false)
	return &fakeAgentRun{runtime: r, parent: toolID, ref: ref}
}

// StartSubagent emits an Agent tool call and returns the started subagent.
func (r *fakeClaudeRuntime) StartSubagent(prompt string) SubagentRun {
	return r.startSubagentForParent("", prompt)
}

func (r *fakeClaudeRuntime) startSubagentForParent(parent, prompt string) *fakeAgentRun {
	ref := r.nextSubagentRef()
	raw, err := agentToolInput(fakeSubagentToolDesc, prompt, false)
	if err != nil {
		panic(fmt.Sprintf("evals fake claude: encoding Agent input: %v", err))
	}
	toolID := r.emitToolUseFor(parent, "Agent", raw)
	r.emitToolResultFor(parent, toolID, "Agent ID: "+ref, false)
	return &fakeAgentRun{runtime: r, parent: toolID, ref: ref}
}

type fakeAgentRun struct {
	runtime *fakeClaudeRuntime
	parent  string
	ref     string
}

func (r *fakeAgentRun) Ref() string { return r.ref }

func (r *fakeAgentRun) Tool(name string, args any) json.RawMessage {
	return r.runtime.toolForParent(r.parent, name, args)
}

func (r *fakeAgentRun) Bash(command string) string {
	return r.runtime.bashForParent(r.parent, command)
}

func (r *fakeAgentRun) Cron(name string, args any) json.RawMessage {
	return r.runtime.cronForParent(r.parent, name, args)
}

func (r *fakeAgentRun) Send(to, text string) {
	r.runtime.sendForParent(r.parent, to, text)
}

func (r *fakeAgentRun) Recv() (string, string) {
	return r.runtime.recvForParent(r.parent)
}

func (r *fakeAgentRun) Say(text string) {
	r.runtime.sayForParent(r.parent, text)
}

func (r *fakeAgentRun) StartSubagent(prompt string) SubagentRun {
	return r.runtime.startSubagentForParent(r.parent, prompt)
}
