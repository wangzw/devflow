package evals

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Line is one line of a Claude Code stream-json output stream and the time
// the evaluation process read it.
type Line struct {
	// Text is the line's bytes, without its line ending.
	Text []byte
	// At is when the evaluation process read the line.
	At time.Time
}

const (
	devflowToolPrefix    = "mcp__devflow__"
	mergeTrainToolPrefix = "mcp__merge-train__"

	scheduledQueryPrefix = "定时查询 devflow 通知"
)

// streamEvent holds the Claude Code stream-json field names. Keep these names
// here: other files must not depend on the wire format.
type streamEvent struct {
	Type              string          `json:"type"`
	Subtype           string          `json:"subtype"`
	ParentToolUseID   string          `json:"parent_tool_use_id"`
	Message           json.RawMessage `json:"message"`
	ToolName          string          `json:"tool_name"`
	ToolUseID         string          `json:"tool_use_id"`
	Input             json.RawMessage `json:"input"`
	Reason            string          `json:"reason"`
	ErrorText         string          `json:"error"`
	SessionID         string          `json:"session_id"`
	Name              string          `json:"name"`
	Model             string          `json:"model"`
	ClaudeCodeVersion string          `json:"claude_code_version"`
	Result            string          `json:"result"`
	IsError           bool            `json:"is_error"`
	TotalCostUSD      float64         `json:"total_cost_usd"`
	NumTurns          int             `json:"num_turns"`
	DurationMS        int64           `json:"duration_ms"`
	Errors            []string        `json:"errors"`
	EmittedAt         string          `json:"evals_emitted_at"`
}

// StreamMeta summarizes the metadata events of a stream-json output stream.
type StreamMeta struct {
	// SessionID, Name, Model and ClaudeCodeVersion come from the init event.
	SessionID, Name, Model, ClaudeCodeVersion string
	// Result, ResultSubtype and IsError come from the latest result event.
	Result, ResultSubtype string
	IsError               bool
	// TotalCostUSD is the latest result's total_cost_usd.
	TotalCostUSD float64
	// NumTurns and Duration are the latest result's turn count and duration.
	NumTurns int
	Duration time.Duration
	// ErrorTexts holds error messages from result and error events.
	ErrorTexts []string
	// BudgetExhausted reports a result event that ended because the budget ran out.
	BudgetExhausted bool
	// APIError reports an API failure or an error result.
	APIError bool
	// InitSeen and ResultSeen report whether those events occurred.
	InitSeen, ResultSeen bool
}

type streamMessage struct {
	ID      string          `json:"id"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

type bashInput struct {
	Command string `json:"command"`
}

type sendMessageInput struct {
	To      string `json:"to"`
	Message string `json:"message"`
}

const (
	streamTypeSystem              = "system"
	streamTypeAssistant           = "assistant"
	streamTypeUser                = "user"
	streamTypeResult              = "result"
	streamTypeError               = "error"
	streamSubtypeInit             = "init"
	streamSubtypeSuccess          = "success"
	streamSubtypePermissionDenied = "permission_denied"
	streamEmittedAtField          = "evals_emitted_at"
	contentTypeText               = "text"
	contentTypeToolUse            = "tool_use"
	contentTypeToolResult         = "tool_result"
	mcpBodyField                  = "body"
)

type streamInputMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type streamInputEvent struct {
	Type    string             `json:"type"`
	Message streamInputMessage `json:"message"`
}

type mcpServerConfig struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Timeout int               `json:"timeout"`
	Headers map[string]string `json:"headers,omitempty"`
}

type mcpConfigDocument struct {
	MCPServers map[string]mcpServerConfig `json:"mcpServers"`
}

type mailboxMessage struct {
	From string `json:"from"`
	To   string `json:"to"`
	Text string `json:"text"`
}

func sessionUserStreamLine(text string) ([]byte, error) {
	doc := streamInputEvent{
		Type: streamTypeUser,
		Message: streamInputMessage{
			Role:    "user",
			Content: text,
		},
	}
	line, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("evals: encoding user message: %w", err)
	}
	return append(line, '\n'), nil
}

func streamInitEvent(sessionID, name, model, cwd string, tools []string) map[string]any {
	return map[string]any{
		"type":       streamTypeSystem,
		"subtype":    streamSubtypeInit,
		"session_id": sessionID,
		"name":       name,
		"model":      model,
		"cwd":        cwd,
		"tools":      tools,
	}
}

func streamAssistantTextEvent(sessionID, messageID, text string) map[string]any {
	return map[string]any{
		"type":               streamTypeAssistant,
		"parent_tool_use_id": nil,
		"session_id":         sessionID,
		"message": map[string]any{
			"id":   messageID,
			"role": "assistant",
			"content": []any{map[string]any{
				"type": contentTypeText,
				"text": text,
			}},
		},
	}
}

func streamAssistantTextEventFor(sessionID, messageID, text, parent string) map[string]any {
	return withParentToolUse(streamAssistantTextEvent(sessionID, messageID, text), parent)
}

func streamAssistantToolUseEvent(sessionID, messageID, toolID, name string, input json.RawMessage) map[string]any {
	return map[string]any{
		"type":               streamTypeAssistant,
		"parent_tool_use_id": nil,
		"session_id":         sessionID,
		"message": map[string]any{
			"id":   messageID,
			"role": "assistant",
			"content": []any{map[string]any{
				"type":  contentTypeToolUse,
				"id":    toolID,
				"name":  name,
				"input": input,
			}},
		},
	}
}

func streamAssistantToolUseEventFor(sessionID, messageID, toolID, name string, input json.RawMessage, parent string) map[string]any {
	return withParentToolUse(streamAssistantToolUseEvent(sessionID, messageID, toolID, name, input), parent)
}

func streamToolResultEvent(sessionID, toolID, text string, isError bool) map[string]any {
	return map[string]any{
		"type":               streamTypeUser,
		"parent_tool_use_id": nil,
		"session_id":         sessionID,
		"message": map[string]any{
			"role": "user",
			"content": []any{map[string]any{
				"type":        contentTypeToolResult,
				"tool_use_id": toolID,
				"content":     text,
				"is_error":    isError,
			}},
		},
	}
}

func streamToolResultEventFor(sessionID, toolID, text string, isError bool, parent string) map[string]any {
	return withParentToolUse(streamToolResultEvent(sessionID, toolID, text, isError), parent)
}

func withParentToolUse(event map[string]any, parent string) map[string]any {
	if parent != "" {
		event["parent_tool_use_id"] = parent
	}
	return event
}

func streamResultEvent(sessionID, result string, numTurns int, durationMS int64, totalCostUSD float64) map[string]any {
	return map[string]any{
		"type":           streamTypeResult,
		"subtype":        streamSubtypeSuccess,
		"is_error":       false,
		"result":         result,
		"session_id":     sessionID,
		"num_turns":      numTurns,
		"duration_ms":    durationMS,
		"total_cost_usd": totalCostUSD,
	}
}

func streamCrossSessionUserEvent(sessionID, content string) map[string]any {
	return map[string]any{
		"type":               streamTypeUser,
		"parent_tool_use_id": nil,
		"session_id":         sessionID,
		"message": map[string]any{
			"role":    "user",
			"content": content,
		},
	}
}

func streamCrossSessionUserEventFor(sessionID, content, parent string) map[string]any {
	return withParentToolUse(streamCrossSessionUserEvent(sessionID, content), parent)
}

func streamUserTextEvent(sessionID, text string) map[string]any {
	return map[string]any{
		"type":               streamTypeUser,
		"parent_tool_use_id": nil,
		"session_id":         sessionID,
		"message": map[string]any{
			"role":    "user",
			"content": text,
		},
	}
}

func streamUserTextEventFor(sessionID, text, parent string) map[string]any {
	return withParentToolUse(streamUserTextEvent(sessionID, text), parent)
}

func bashToolInput(command string) (json.RawMessage, error) {
	data, err := json.Marshal(bashInput{Command: command})
	if err != nil {
		return nil, err
	}
	return data, nil
}

func sendMessageToolInput(to, message string) (json.RawMessage, error) {
	data, err := json.Marshal(sendMessageInput{To: to, Message: message})
	if err != nil {
		return nil, err
	}
	return data, nil
}

func sendMessageTextFromArgs(args json.RawMessage) string {
	var input sendMessageInput
	if err := json.Unmarshal(ToolArgs(args), &input); err != nil {
		return ""
	}
	return input.Message
}

type agentInput struct {
	Description     string `json:"description"`
	Prompt          string `json:"prompt"`
	RunInBackground bool   `json:"run_in_background"`
}

func agentToolInput(description, prompt string, background bool) (json.RawMessage, error) {
	data, err := json.Marshal(agentInput{
		Description:     description,
		Prompt:          prompt,
		RunInBackground: background,
	})
	if err != nil {
		return nil, err
	}
	return data, nil
}

type workflowInput struct {
	Prompt string `json:"prompt"`
}

func workflowToolInput(prompt string) (json.RawMessage, error) {
	data, err := json.Marshal(workflowInput{Prompt: prompt})
	if err != nil {
		return nil, err
	}
	return data, nil
}

func listAgentsToolInput() (json.RawMessage, error) {
	doc := struct {
		Input map[string]any `json:"input"`
	}{Input: map[string]any{}}
	data, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return data, nil
}

func listAgentsResult(names []string) (json.RawMessage, error) {
	type agent struct {
		Name string `json:"name"`
	}
	doc := struct {
		Agents []agent `json:"agents"`
	}{Agents: make([]agent, 0, len(names))}
	for _, name := range names {
		doc.Agents = append(doc.Agents, agent{Name: name})
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return data, nil
}

func cronCreateResult(id string) (json.RawMessage, error) {
	doc := struct {
		ID string `json:"id"`
	}{ID: id}
	data, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return data, nil
}

type cronDeleteInput struct {
	ID string `json:"id"`
}

func cronListResult(crons map[string]map[string]any, order []string) (json.RawMessage, error) {
	tasks := make([]any, 0, len(order))
	for _, id := range order {
		object, ok := crons[id]
		if !ok {
			continue
		}
		task := map[string]any{"id": id}
		for key, value := range object {
			if _, exists := task[key]; !exists {
				task[key] = value
			}
		}
		tasks = append(tasks, task)
	}
	data, err := json.Marshal(map[string]any{"tasks": tasks})
	if err != nil {
		return nil, err
	}
	return data, nil
}

func cronDeleteResult(deleted bool) (json.RawMessage, error) {
	doc := struct {
		Deleted bool `json:"deleted"`
	}{Deleted: deleted}
	data, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return data, nil
}

var (
	crossSessionMessageRE  = regexp.MustCompile(`(?s)<cross-session-message\b([^>]*)>(.*?)</cross-session-message>`)
	crossSessionFromNameRE = regexp.MustCompile(`(?:^|\s)from-name="([^"]*)"`)
	crossSessionFromRE     = regexp.MustCompile(`(?:^|\s)(?:from|from-session)="([^"]*)"`)
)

type trainCall struct {
	name    string
	args    json.RawMessage
	agent   string
	message int
}

// Transcript accumulates actions extracted from a Claude Code stream-json
// output stream as lines arrive. Safe for concurrent use.
type Transcript struct {
	mu           sync.Mutex
	actions      []Action
	pending      map[string]int
	unrecognized [][]byte
	nextMessage  int
	messageByID  map[string]int
	agentRefs    map[string]string
	trainCalls   []trainCall
	meta         StreamMeta
}

// NewTranscript returns an empty Transcript.
func NewTranscript() *Transcript {
	return &Transcript{
		pending:     make(map[string]int),
		messageByID: make(map[string]int),
		agentRefs:   make(map[string]string),
	}
}

// Feed processes one output-stream line read at at. Trailing line endings are
// removed; unrecognised lines are kept unchanged for the result directory.
// Malformed JSON never fails the feed.
func (t *Transcript) Feed(line []byte, at time.Time) {
	raw := bytes.Clone(bytes.TrimRight(line, "\r\n"))
	if len(raw) == 0 {
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	var ev streamEvent
	if err := json.Unmarshal(raw, &ev); err != nil || ev.Type == "" {
		t.unrecognized = append(t.unrecognized, raw)
		return
	}
	if emittedAt, ok := parseTimeString(ev.EmittedAt); ok {
		at = emittedAt
	}
	if !t.handle(&ev, at) {
		t.unrecognized = append(t.unrecognized, raw)
	}
}

// Actions returns a copy of the actions extracted so far.
func (t *Transcript) Actions() []Action {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := cloneActions(t.actions)
	for i := range out {
		out[i].Agent = t.resolveAgentLocked(out[i].Agent)
	}
	return out
}

// Unrecognized returns copies of the lines that were not recognised so far.
func (t *Transcript) Unrecognized() [][]byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.unrecognized) == 0 {
		return nil
	}
	out := make([][]byte, len(t.unrecognized))
	for i, line := range t.unrecognized {
		out[i] = bytes.Clone(line)
	}
	return out
}

// Extract feeds lines through a new Transcript and returns the actions and the
// unrecognised lines, unchanged.
func Extract(lines []Line) ([]Action, [][]byte) {
	t := NewTranscript()
	for _, line := range lines {
		t.Feed(line.Text, line.At)
	}
	return t.Actions(), t.Unrecognized()
}

// Meta returns a copy of the stream metadata seen so far.
func (t *Transcript) Meta() StreamMeta {
	t.mu.Lock()
	defer t.mu.Unlock()
	meta := t.meta
	meta.ErrorTexts = slices.Clone(t.meta.ErrorTexts)
	return meta
}

// RunningSubagents reports whether a subagent launch or a subagent call still
// has no result.
func (t *Transcript) RunningSubagents() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, idx := range t.pending {
		if idx < 0 || idx >= len(t.actions) {
			continue
		}
		a := t.actions[idx]
		if a.Agent != "" || a.Name == "Agent" || a.Name == "Task" {
			return true
		}
	}
	return false
}

// PendingCalls reports whether any tool call still has no result. It includes
// subagents, background tasks and merge-train calls.
func (t *Transcript) PendingCalls() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.pending) > 0
}

func (t *Transcript) handle(ev *streamEvent, at time.Time) bool {
	if ev.SessionID != "" && t.meta.SessionID == "" {
		t.meta.SessionID = ev.SessionID
	}
	switch ev.Type {
	case streamTypeAssistant:
		return t.handleAssistant(ev, at)
	case streamTypeUser:
		return t.handleUser(ev, at)
	case streamTypeSystem:
		switch ev.Subtype {
		case streamSubtypeInit:
			if ev.SessionID != "" {
				t.meta.SessionID = ev.SessionID
			}
			if ev.Name != "" {
				t.meta.Name = ev.Name
			}
			if ev.Model != "" {
				t.meta.Model = ev.Model
			}
			if ev.ClaudeCodeVersion != "" {
				t.meta.ClaudeCodeVersion = ev.ClaudeCodeVersion
			}
			t.meta.InitSeen = true
			return true
		case streamSubtypePermissionDenied:
			return t.handlePermissionDenied(ev, at)
		default:
			return false
		}
	case streamTypeResult:
		t.handleResult(ev)
		return true
	case streamTypeError:
		t.handleErrorEvent(ev)
		return false
	default:
		return false
	}
}

func (t *Transcript) handleResult(ev *streamEvent) {
	t.meta.ResultSeen = true
	t.meta.Result = ev.Result
	t.meta.ResultSubtype = ev.Subtype
	t.meta.IsError = ev.IsError
	t.meta.TotalCostUSD = ev.TotalCostUSD
	t.meta.NumTurns = ev.NumTurns
	if ev.DurationMS > 0 {
		t.meta.Duration = time.Duration(ev.DurationMS) * time.Millisecond
	}
	if ev.Subtype == "error_max_budget_usd" || strings.Contains(strings.ToLower(ev.Subtype), "budget") ||
		strings.Contains(strings.ToLower(ev.Result), "max_budget") ||
		strings.Contains(strings.ToLower(ev.Result), "budget exhausted") {
		t.meta.BudgetExhausted = true
		t.meta.APIError = true
	}
	if ev.IsError || (ev.Subtype != "" && ev.Subtype != streamSubtypeSuccess) {
		t.meta.APIError = true
	}
	texts := slices.Clone(ev.Errors)
	if ev.Result != "" && (ev.IsError || (ev.Subtype != "" && ev.Subtype != streamSubtypeSuccess)) {
		texts = append(texts, ev.Result)
	}
	for _, text := range texts {
		if text != "" {
			t.meta.ErrorTexts = append(t.meta.ErrorTexts, text)
		}
	}
}

func (t *Transcript) handleErrorEvent(ev *streamEvent) {
	t.meta.APIError = true
	for _, text := range append([]string{ev.ErrorText, ev.Result}, ev.Errors...) {
		if text != "" {
			t.meta.ErrorTexts = append(t.meta.ErrorTexts, text)
		}
	}
	if strings.Contains(strings.ToLower(ev.Subtype), "budget") {
		t.meta.BudgetExhausted = true
	}
}

func (t *Transcript) handleAssistant(ev *streamEvent, at time.Time) bool {
	var msg streamMessage
	if len(ev.Message) == 0 || json.Unmarshal(ev.Message, &msg) != nil {
		return false
	}
	plain, blocks, err := parseContent(msg.Content)
	if err != nil {
		return false
	}
	number := t.messageNumber(msg)
	if plain != nil {
		t.addText(*plain, ev.ParentToolUseID, at, number)
		return true
	}
	for _, block := range blocks {
		switch block.Type {
		case contentTypeText:
			t.addText(block.Text, ev.ParentToolUseID, at, number)
		case contentTypeToolUse:
			kind, name, keep := mapTool(block.Name, block.Input)
			if !keep {
				continue
			}
			if kind == KindTrain {
				t.trainCalls = append(t.trainCalls, trainCall{
					name:    name,
					args:    cloneRaw(block.Input),
					agent:   ev.ParentToolUseID,
					message: number,
				})
				if block.ID != "" {
					t.pending[block.ID] = -1
				}
				continue
			}
			idx := t.appendAction(Action{
				Start:   at,
				Message: number,
				Agent:   ev.ParentToolUseID,
				Kind:    kind,
				Name:    name,
				Args:    cloneRaw(block.Input),
			})
			if block.ID != "" {
				t.pending[block.ID] = idx
			}
		}
	}
	return true
}

func (t *Transcript) messageNumber(msg streamMessage) int {
	if msg.ID != "" {
		if number, ok := t.messageByID[msg.ID]; ok {
			return number
		}
		t.nextMessage++
		t.messageByID[msg.ID] = t.nextMessage
		return t.nextMessage
	}
	t.nextMessage++
	return t.nextMessage
}

func (t *Transcript) handleUser(ev *streamEvent, at time.Time) bool {
	var msg streamMessage
	if len(ev.Message) == 0 || json.Unmarshal(ev.Message, &msg) != nil {
		return false
	}
	plain, blocks, err := parseContent(msg.Content)
	if err != nil {
		return false
	}
	if plain != nil {
		t.handleUserText(*plain, ev.ParentToolUseID, at)
		return true
	}
	for _, block := range blocks {
		switch block.Type {
		case contentTypeToolResult:
			t.handleToolResult(block, at)
		case contentTypeText:
			t.handleUserText(block.Text, ev.ParentToolUseID, at)
		}
	}
	return true
}

func (t *Transcript) handlePermissionDenied(ev *streamEvent, at time.Time) bool {
	reason := ev.Reason
	if reason == "" {
		reason = ev.ErrorText
	}
	if reason == "" {
		reason = rawString(ev.Message)
	}
	var result json.RawMessage
	if reason != "" {
		result, _ = json.Marshal(reason)
	}
	t.appendAction(Action{
		Start:  at,
		End:    at,
		Agent:  ev.ParentToolUseID,
		Kind:   KindDenied,
		Name:   normalizeToolName(ev.ToolName),
		Args:   cloneRaw(ev.Input),
		Result: result,
	})
	if ev.ToolUseID != "" {
		if idx, ok := t.pending[ev.ToolUseID]; ok {
			if idx >= 0 && idx < len(t.actions) {
				a := &t.actions[idx]
				a.End = at
				a.Result = cloneRaw(result)
				a.OK = false
			}
			delete(t.pending, ev.ToolUseID)
		}
	}
	return true
}

func (t *Transcript) handleToolResult(block contentBlock, at time.Time) {
	if block.ToolUseID == "" {
		return
	}
	idx, ok := t.pending[block.ToolUseID]
	if !ok {
		return
	}
	if !block.IsError {
		text := resultText(block.Content)
		t.recordAgentLaunch(idx, block.ToolUseID, text)
		if isBackgroundNotice(text) {
			return
		}
	}
	delete(t.pending, block.ToolUseID)
	if idx < 0 || idx >= len(t.actions) {
		return
	}
	a := &t.actions[idx]
	a.End = at
	a.Result = cloneRaw(block.Content)
	a.OK = !block.IsError
}

func (t *Transcript) recordAgentLaunch(idx int, toolID, text string) {
	if idx < 0 || idx >= len(t.actions) {
		return
	}
	var marker, prefix string
	switch t.actions[idx].Name {
	case "Agent", "Task":
		marker, prefix = "Agent ID:", "a"
	case "Workflow":
		marker, prefix = "Workflow ID:", "wf_"
	default:
		return
	}
	ref, ok := extractAgentRef(text, marker)
	if !ok || len(ref) > 64 || !strings.HasPrefix(ref, prefix) || !agentRefCharactersValid(ref) {
		return
	}
	if t.agentRefs == nil {
		t.agentRefs = make(map[string]string)
	}
	if _, exists := t.agentRefs[toolID]; !exists {
		t.agentRefs[toolID] = ref
	}
}

func extractAgentRef(text, marker string) (string, bool) {
	pos := strings.Index(text, marker)
	if pos < 0 {
		return "", false
	}
	rest := strings.TrimLeft(text[pos+len(marker):], " \t\r\n")
	end := 0
	for end < len(rest) && isAgentRefRune(rune(rest[end])) {
		end++
	}
	if end == 0 {
		return "", false
	}
	return rest[:end], true
}

func agentRefCharactersValid(ref string) bool {
	for _, r := range ref {
		if !isAgentRefRune(r) {
			return false
		}
	}
	return true
}

func (t *Transcript) resolveAgentLocked(agent string) string {
	if agent == "" || len(t.agentRefs) == 0 {
		return agent
	}
	if ref, ok := t.agentRefs[agent]; ok {
		return ref
	}
	return agent
}

func (t *Transcript) handleUserText(text, agent string, at time.Time) {
	if matches := crossSessionMessageRE.FindAllStringSubmatch(text, -1); len(matches) > 0 {
		for _, match := range matches {
			name := ""
			if from := crossSessionFromNameRE.FindStringSubmatch(match[1]); len(from) > 1 {
				name = from[1]
			} else if from := crossSessionFromRE.FindStringSubmatch(match[1]); len(from) > 1 {
				name = from[1]
			}
			body := strings.Trim(match[2], "\r\n")
			args, _ := json.Marshal(body)
			t.appendAction(Action{
				Start: at,
				End:   at,
				Agent: agent,
				Kind:  KindMessageReceived,
				Name:  name,
				Args:  args,
				OK:    true,
			})
		}
		return
	}
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "<task-notification>") {
		t.completeFromNotification(trimmed, at)
		return
	}
	args, _ := json.Marshal(text)
	if strings.Contains(trimmed, scheduledQueryPrefix) {
		t.appendAction(Action{
			Start: at,
			End:   at,
			Agent: agent,
			Kind:  KindScheduled,
			Name:  "scheduled",
			Args:  args,
			OK:    true,
		})
		return
	}
	t.appendAction(Action{
		Start: at,
		End:   at,
		Agent: agent,
		Kind:  KindUser,
		Name:  "user",
		Args:  args,
		OK:    true,
	})
}

func (t *Transcript) completeFromNotification(text string, at time.Time) {
	id := strings.TrimSpace(xmlTag(text, "tool-use-id"))
	if id == "" {
		return
	}
	idx, ok := t.pending[id]
	if !ok {
		return
	}
	status := strings.ToLower(strings.TrimSpace(xmlTag(text, "status")))
	result, _ := json.Marshal(text)
	delete(t.pending, id)
	if idx < 0 || idx >= len(t.actions) {
		return
	}
	a := &t.actions[idx]
	a.End = at
	a.Result = result
	a.OK = status == "" || status == "completed" || status == "success"
}

func (t *Transcript) addText(text, agent string, at time.Time, message int) {
	if text == "" {
		return
	}
	result, _ := json.Marshal(text)
	t.appendAction(Action{
		Start:   at,
		End:     at,
		Message: message,
		Agent:   agent,
		Kind:    KindText,
		Name:    "assistant",
		Result:  result,
		OK:      true,
	})
}

func (t *Transcript) appendAction(a Action) int {
	a.Seq = len(t.actions)
	t.actions = append(t.actions, a)
	return len(t.actions) - 1
}

func parseContent(raw json.RawMessage) (*string, []contentBlock, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil, nil
	}
	var plain string
	if raw[0] == '"' {
		if err := json.Unmarshal(raw, &plain); err != nil {
			return nil, nil, err
		}
		return &plain, nil, nil
	}
	var blocks []contentBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, nil, err
	}
	return nil, blocks, nil
}

// mapTool translates a Claude Code tool call into an action kind and name.
// Merge-train calls are marked KindTrain so the output stream can supply their
// agent and message number to the actions recorded by the merge-train double.
func mapTool(tool string, input json.RawMessage) (Kind, string, bool) {
	switch {
	case tool == "Bash":
		var in bashInput
		_ = json.Unmarshal(input, &in)
		return KindBash, in.Command, true
	case tool == "SendMessage":
		var in sendMessageInput
		_ = json.Unmarshal(input, &in)
		return KindMessageSent, in.To, true
	case tool == "CronCreate" || tool == "CronList" || tool == "CronDelete":
		return KindCron, tool, true
	case strings.HasPrefix(tool, devflowToolPrefix):
		return KindTool, normalizeToolName(tool), true
	case strings.HasPrefix(tool, mergeTrainToolPrefix):
		return KindTrain, normalizeToolName(tool), true
	default:
		return KindTool, tool, true
	}
}

func normalizeToolName(tool string) string {
	if suffix, ok := strings.CutPrefix(tool, devflowToolPrefix); ok {
		return namespaceToolName(suffix)
	}
	if suffix, ok := strings.CutPrefix(tool, mergeTrainToolPrefix); ok {
		return namespaceToolName(suffix)
	}
	return tool
}

// namespaceToolName restores the first underscore after the server name to
// the dot that separates the tool namespace from its operation. Underscores
// inside the operation name, such as ledger.start_wait, stay as they are.
func namespaceToolName(suffix string) string {
	if head, tail, ok := strings.Cut(suffix, "_"); ok && tail != "" {
		return head + "." + tail
	}
	return suffix
}

func resultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var plain string
	if json.Unmarshal(raw, &plain) == nil {
		return plain
	}
	var blocks []contentBlock
	if json.Unmarshal(raw, &blocks) == nil {
		var b strings.Builder
		for _, block := range blocks {
			if block.Type == contentTypeText {
				b.WriteString(block.Text)
			}
		}
		return b.String()
	}
	return ""
}

// AnnotateTrainActions returns a copy of actions with Agent and Message copied
// onto train actions from the matching merge-train tool calls in the stream.
// Calls match by tool name and JSON arguments, in the order they were issued.
func (t *Transcript) AnnotateTrainActions(actions []Action) []Action {
	t.mu.Lock()
	calls := make([]trainCall, len(t.trainCalls))
	for i, call := range t.trainCalls {
		calls[i] = trainCall{
			name:    call.name,
			args:    cloneRaw(call.args),
			agent:   t.resolveAgentLocked(call.agent),
			message: call.message,
		}
	}
	t.mu.Unlock()

	out := cloneActions(actions)
	indices := make([]int, 0, len(out))
	for i := range out {
		if out[i].Kind == KindTrain {
			indices = append(indices, i)
		}
	}
	slices.SortStableFunc(indices, func(i, j int) int {
		a, b := out[i], out[j]
		if a.Start.Before(b.Start) {
			return -1
		}
		if b.Start.Before(a.Start) {
			return 1
		}
		if i < j {
			return -1
		}
		if i > j {
			return 1
		}
		return 0
	})
	used := make([]bool, len(calls))
	for _, idx := range indices {
		for ci, call := range calls {
			if used[ci] || call.name != out[idx].Name || !sameToolArgs(call.args, out[idx].Args) {
				continue
			}
			used[ci] = true
			if out[idx].Agent == "" {
				out[idx].Agent = call.agent
			}
			if out[idx].Message == 0 {
				out[idx].Message = call.message
			}
			break
		}
	}
	return out
}

// AnnotateGHActions returns a copy of actions with Agent and Message copied
// onto gh actions from the Bash tool calls that invoked them in the stream.
// Calls match by the gh arguments inside the Bash command, including shell -c
// wrappers, and the call times.
func (t *Transcript) AnnotateGHActions(actions []Action) []Action {
	bashes := make([]Action, 0)
	for _, action := range t.Actions() {
		if action.Kind == KindBash {
			bashes = append(bashes, action)
		}
	}
	out := cloneActions(actions)
	indices := make([]int, 0, len(out))
	for i := range out {
		if out[i].Kind == KindGH {
			indices = append(indices, i)
		}
	}
	slices.SortStableFunc(indices, func(i, j int) int {
		a, b := out[i], out[j]
		if a.Start.Before(b.Start) {
			return -1
		}
		if b.Start.Before(a.Start) {
			return 1
		}
		return i - j
	})
	for _, idx := range indices {
		args, ok := ghActionArgs(out[idx].Args)
		if !ok || len(args) == 0 {
			continue
		}
		bash, matched := matchGHBash(args, out[idx], bashes)
		if !matched {
			continue
		}
		if out[idx].Agent == "" {
			out[idx].Agent = bash.Agent
		}
		if out[idx].Message == 0 {
			out[idx].Message = bash.Message
		}
	}
	return out
}

func ghActionArgs(raw json.RawMessage) ([]string, bool) {
	var args []string
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, false
	}
	return args, true
}

type commandToken struct {
	text      string
	separator bool
}

func splitCommand(s string) ([]commandToken, error) {
	var out []commandToken
	var cur strings.Builder
	var quote rune
	escaped := false
	inToken := false
	flush := func() {
		if !inToken {
			return
		}
		out = append(out, commandToken{text: cur.String()})
		cur.Reset()
		inToken = false
	}
	for _, r := range s {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			inToken = true
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			inToken = true
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			inToken = true
			continue
		}
		if r == '\n' {
			flush()
			out = append(out, commandToken{text: "\n", separator: true})
			continue
		}
		if r == ' ' || r == '\t' {
			flush()
			continue
		}
		cur.WriteRune(r)
		inToken = true
	}
	if escaped || quote != 0 {
		return nil, errors.New("unterminated quote or escape")
	}
	flush()
	return out, nil
}

func shellCommandVariants(command string) [][]commandToken {
	seen := map[string]bool{}
	var variants [][]commandToken
	var visit func(string)
	visit = func(script string) {
		if seen[script] {
			return
		}
		seen[script] = true
		tokens, err := splitCommand(script)
		if err != nil {
			return
		}
		variants = append(variants, tokens)
		for _, i := range commandNameIndices(tokens) {
			if !isShellProgram(tokens[i]) {
				continue
			}
			if nested, ok := shellCommandScript(tokens, i+1); ok {
				visit(nested)
			}
		}
	}
	visit(command)
	return variants
}

func shellCommandScript(tokens []commandToken, start int) (string, bool) {
	commandString := false
	for j := start; j < len(tokens); j++ {
		token := tokens[j]
		if token.separator || token.text == "" {
			return "", false
		}
		text := token.text
		switch {
		case text == "--":
			if commandString && j+1 < len(tokens) && !tokens[j+1].separator {
				return tokens[j+1].text, true
			}
			return "", false
		case text == "-" || text == "+":
			if commandString {
				return text, true
			}
			return "", false
		case strings.HasPrefix(text, "--"):
			if shellLongOptionTakesArg(text) {
				if j+1 >= len(tokens) || tokens[j+1].separator {
					return "", false
				}
				j++
			}
			continue
		case strings.HasPrefix(text, "-"):
			cluster := text[1:]
			for k := 0; k < len(cluster); k++ {
				switch cluster[k] {
				case 'c':
					commandString = true
				case 'o', 'O':
					if k+1 >= len(cluster) {
						if j+1 >= len(tokens) || tokens[j+1].separator {
							return "", false
						}
						j++
					}
					k = len(cluster)
				}
			}
			continue
		case strings.HasPrefix(text, "+"):
			cluster := text[1:]
			for k := 0; k < len(cluster); k++ {
				if cluster[k] == 'o' || cluster[k] == 'O' {
					if k+1 >= len(cluster) {
						if j+1 >= len(tokens) || tokens[j+1].separator {
							return "", false
						}
						j++
					}
					break
				}
			}
			continue
		default:
			if commandString {
				return text, true
			}
			return "", false
		}
	}
	return "", false
}

func shellLongOptionTakesArg(option string) bool {
	switch option {
	case "--rcfile", "--init-file":
		return true
	default:
		return false
	}
}

func commandNameIndices(tokens []commandToken) []int {
	var indices []int
	atCommandStart := true
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		if atCommandStart {
			if isCommandSeparator(token) || isEnvAssignment(token) {
				continue
			}
			if isEnvProgram(token) {
				next := skipEnvWrapper(tokens, i+1)
				if next >= len(tokens) {
					return indices
				}
				token = tokens[next]
				if isCommandSeparator(token) || isEnvAssignment(token) {
					i = next - 1
					continue
				}
				indices = append(indices, next)
				i = next
				atCommandStart = endsCommand(token)
				continue
			}
			indices = append(indices, i)
			atCommandStart = endsCommand(token)
			continue
		}
		if endsCommand(token) {
			atCommandStart = true
		}
	}
	return indices
}

func skipEnvWrapper(tokens []commandToken, start int) int {
	for i := start; i < len(tokens); i++ {
		token := tokens[i]
		if isCommandSeparator(token) {
			return i
		}
		text := token.text
		if text == "--" {
			return i + 1
		}
		if strings.HasPrefix(text, "-") {
			if envOptionTakesArg(text) {
				if i+1 >= len(tokens) || tokens[i+1].separator {
					return i + 1
				}
				i++
			}
			continue
		}
		if isEnvAssignment(token) {
			continue
		}
		return i
	}
	return len(tokens)
}

func envOptionTakesArg(option string) bool {
	switch option {
	case "-u", "-C", "-S", "--unset", "--chdir", "--split-string", "--argv0":
		return true
	default:
		return false
	}
}

func isCommandSeparator(token commandToken) bool {
	if token.separator {
		return true
	}
	switch token.text {
	case "&&", "||", ";", ";;", "|", "|&", "&", "(", ")", "{", "}":
		return true
	default:
		return false
	}
}

func endsCommand(token commandToken) bool {
	if isCommandSeparator(token) {
		return true
	}
	for _, suffix := range []string{";", "&&", "||", "|", "&"} {
		if strings.HasSuffix(token.text, suffix) {
			return true
		}
	}
	return false
}

func isEnvAssignment(token commandToken) bool {
	if token.separator {
		return false
	}
	name, _, ok := strings.Cut(token.text, "=")
	if !ok || name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
			continue
		}
		if i > 0 && c >= '0' && c <= '9' {
			continue
		}
		return false
	}
	return true
}

func isEnvProgram(token commandToken) bool {
	return !token.separator && programBase(token.text) == "env"
}

func programBase(token string) string {
	if index := strings.LastIndex(token, "/"); index >= 0 {
		return token[index+1:]
	}
	return token
}

func isShellProgram(token commandToken) bool {
	if token.separator {
		return false
	}
	switch programBase(token.text) {
	case "bash", "sh", "dash", "zsh", "ksh", "mksh", "ash":
		return true
	default:
		return false
	}
}

func bashCommandHasGHArgs(command string, args []string) bool {
	for _, tokens := range shellCommandVariants(command) {
		for _, i := range ghCommandIndices(tokens) {
			if matchCommandTokens(tokens, i+1, args) {
				return true
			}
		}
	}
	return false
}

func bashCommandHasGHName(command, name string) bool {
	nameTokens := strings.Fields(name)
	if len(nameTokens) == 0 {
		return false
	}
	for _, tokens := range shellCommandVariants(command) {
		for _, i := range ghCommandIndices(tokens) {
			if matchCommandTokens(tokens, i+1, nameTokens) {
				return true
			}
		}
	}
	return false
}

func matchCommandTokens(tokens []commandToken, start int, want []string) bool {
	if start+len(want) > len(tokens) {
		return false
	}
	for k, text := range want {
		token := tokens[start+k]
		if token.separator || token.text != text {
			return false
		}
	}
	return true
}

func ghCommandIndices(tokens []commandToken) []int {
	var indices []int
	for _, i := range commandNameIndices(tokens) {
		if isGHProgram(tokens[i].text) {
			indices = append(indices, i)
		}
	}
	return indices
}

func isGHProgram(token string) bool {
	return token == "gh" || strings.HasSuffix(token, "/gh")
}

func matchGHBash(args []string, gh Action, bashes []Action) (Action, bool) {
	best := -1
	bestScore := 0
	var bestStart time.Time
	for i, bash := range bashes {
		exact := bashCommandHasGHArgs(bash.Name, args)
		if !exact && !bashCommandHasGHName(bash.Name, gh.Name) {
			continue
		}
		grade := 1
		if exact {
			grade = 0
		}
		rank := 2
		switch {
		case !bash.Start.After(gh.Start) && (bash.End.IsZero() || !bash.End.Before(gh.Start)):
			rank = 0
		case !bash.Start.After(gh.Start):
			rank = 1
		}
		score := grade*3 + rank
		better := best < 0 || score < bestScore
		if !better && score == bestScore {
			if rank <= 1 {
				better = bash.Start.After(bestStart)
			} else {
				better = bash.Start.Before(bestStart)
			}
		}
		if better {
			best = i
			bestScore = score
			bestStart = bash.Start
		}
	}
	if best < 0 {
		return Action{}, false
	}
	return bashes[best], true
}

func sameJSON(a, b json.RawMessage) bool {
	a = normalizeJSON(a)
	b = normalizeJSON(b)
	if bytes.Equal(a, b) {
		return true
	}
	av, aok := decodeJSONValue(a)
	bv, bok := decodeJSONValue(b)
	if !aok || !bok {
		return false
	}
	return reflect.DeepEqual(av, bv)
}

func sameToolArgs(a, b json.RawMessage) bool {
	if sameJSON(a, b) {
		return true
	}
	return sameJSON(ToolArgs(a), ToolArgs(b))
}

// ToolArgs returns a tool action's own arguments from its raw input or MCP
// arguments. When the input object has a body object, its fields are merged
// with any top-level fields and top-level fields win; inputs without a body
// object are returned unchanged.
func ToolArgs(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return raw
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil || object == nil {
		return raw
	}
	bodyRaw, ok := object[mcpBodyField]
	if !ok {
		return raw
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(bodyRaw), &body); err != nil || body == nil {
		return raw
	}
	if len(object) == 1 {
		data, err := json.Marshal(body)
		if err != nil {
			return raw
		}
		return data
	}
	merged := make(map[string]json.RawMessage, len(object)-1+len(body))
	for key, value := range body {
		merged[key] = value
	}
	for key, value := range object {
		if key == mcpBodyField {
			continue
		}
		merged[key] = value
	}
	data, err := json.Marshal(merged)
	if err != nil {
		return raw
	}
	return data
}

func normalizeJSON(raw json.RawMessage) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []byte("{}")
	}
	return trimmed
}

func decodeJSONValue(raw json.RawMessage) (any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, false
	}
	return value, true
}

var backgroundNoticeRE = regexp.MustCompile(`(?i)^(?:` +
	`(?:[a-z][a-z0-9 _-]{0,40} )?(?:was moved to the background|is running in the background|running in the background) as task \S+?\.` +
	`|command running in background with id: \S+?\.` +
	`|async agent launched successfully\.` +
	`)`)

func isBackgroundNotice(text string) bool {
	return backgroundNoticeRE.MatchString(strings.TrimSpace(text))
}

func rawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

func fakeExtractStreamUserText(line []byte) (string, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return "", false
	}
	var event streamEvent
	if err := json.Unmarshal(trimmed, &event); err != nil || event.Type != streamTypeUser {
		return "", false
	}
	var message streamMessage
	if len(event.Message) > 0 && json.Unmarshal(event.Message, &message) != nil {
		return "", false
	}
	plain, blocks, err := parseContent(message.Content)
	if err != nil {
		return "", false
	}
	if plain != nil {
		return *plain, true
	}
	var parts []string
	for _, block := range blocks {
		if block.Type == contentTypeText {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n"), true
}

func launchParsePrimingOutput(out []byte) (sessionID, reply string, err error) {
	transcript := NewTranscript()
	scanner := bufio.NewScanner(bytes.NewReader(out))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		transcript.Feed(line, time.Time{})
	}
	if err := scanner.Err(); err != nil {
		return "", "", fmt.Errorf("evals: reading priming output: %w", err)
	}
	meta := transcript.Meta()
	if meta.APIError || meta.IsError || (meta.ResultSeen && meta.ResultSubtype != streamSubtypeSuccess) {
		detail := strings.Join(meta.ErrorTexts, "; ")
		if detail == "" {
			detail = meta.Result
		}
		if detail == "" {
			detail = meta.ResultSubtype
		}
		if detail == "" {
			detail = "API error"
		}
		return "", "", fmt.Errorf("evals: priming session reported an error: %s", detail)
	}
	sessionID = meta.SessionID
	for _, action := range transcript.Actions() {
		if action.Kind != KindText {
			continue
		}
		var text string
		if json.Unmarshal(action.Result, &text) == nil && text != "" {
			reply = text
		}
	}
	if reply == "" && meta.ResultSeen && meta.ResultSubtype == streamSubtypeSuccess {
		reply = meta.Result
	}
	if sessionID == "" {
		return "", "", errors.New("evals: priming output did not contain a session id")
	}
	return sessionID, strings.TrimSpace(reply), nil
}

func xmlTag(text, tag string) string {
	open := "<" + tag + ">"
	closeTag := "</" + tag + ">"
	i := strings.Index(text, open)
	if i < 0 {
		return ""
	}
	rest := text[i+len(open):]
	j := strings.Index(rest, closeTag)
	if j < 0 {
		return ""
	}
	return rest[:j]
}
