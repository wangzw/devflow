package contract

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
)

func validToolArgs(tool string) map[string]any {
	switch tool {
	case "session.register":
		return map[string]any{"name": "header-probe"}
	case "session.rename":
		return map[string]any{"to": "header-probe"}
	case "session.handover":
		return map[string]any{"from": "header-probe-from", "to": "header-probe"}
	case "session.retire":
		return map[string]any{"name": "header-probe"}
	case "ledger.create":
		return map[string]any{"items": []map[string]any{{"kind": "unit", "title": "header probe"}}}
	case "ledger.update":
		return map[string]any{"item": "1"}
	case "ledger.record":
		return map[string]any{"items": []string{"1"}, "event": "started"}
	case "ledger.delete":
		return map[string]any{"event": 1, "reason": "header probe"}
	case "ledger.correct":
		return map[string]any{"event": 1, "why": "header probe", "reason": "header probe"}
	case "ledger.decide":
		return map[string]any{
			"question": "header probe question", "options": []string{"a"}, "choice": "a",
			"reason": "header probe reason", "undo": "header probe undo",
		}
	case "ledger.raise":
		return map[string]any{"kind": "decision", "question": "header probe question", "context": "header probe context"}
	case "ledger.resolve":
		return map[string]any{"pending": 1, "resolution": "header probe"}
	case "ledger.start_wait":
		return map[string]any{"item": "1", "kind": "external", "reason": "header probe"}
	case "ledger.end_wait":
		return map[string]any{"wait": 1}
	case "ledger.link_agent":
		return map[string]any{"item": "1", "kind": "workflow", "ref": "wf_header"}
	case "ledger.unlink_agent":
		return map[string]any{"link": 1, "reason": "header probe"}
	case "ledger.show", "notify.events", "reconcile.list":
		return nil
	case "reconcile.dismiss":
		return map[string]any{"ids": []int64{}, "reason": "header probe"}
	case "train.config":
		return map[string]any{}
	case "train.accept", "train.cancel":
		return map[string]any{
			"id":   1,
			"body": map[string]any{"reason": "header probe", "requested_by": "header-probe"},
		}
	case "train.retry":
		return map[string]any{
			"id":   1,
			"body": map[string]any{"requested_by": "header-probe"},
		}
	case "train.submit":
		return map[string]any{
			"body": map[string]any{
				"target":       "main",
				"branch":       "train/main/header-probe",
				"head":         "0000000000000000000000000000000000000001",
				"base":         "0000000000000000000000000000000000000002",
				"requested_by": "header-probe",
			},
		}
	case "train.segment":
		return map[string]any{"id": 1}
	case "train.report", "train.status", "train.sync":
		return map[string]any{"target": "main"}
	case "train.pause":
		return map[string]any{
			"target": "main",
			"body":   map[string]any{"reason": "header probe", "requested_by": "header-probe"},
		}
	case "train.resume":
		return map[string]any{
			"target": "main",
			"body":   map[string]any{"requested_by": "header-probe"},
		}
	case "train.claim":
		return map[string]any{
			"target": "main",
			"body":   map[string]any{"requested_by": "header-probe"},
		}
	case "train.release":
		return map[string]any{"target": "main"}
	default:
		return nil
	}
}

func rawToolArguments(tool string, args map[string]any) map[string]any {
	if isTrainTool(tool) {
		return args
	}
	expect, ok := expectedToolSchemas[tool]
	if ok && expect.Children["body"] != nil {
		if args == nil {
			args = map[string]any{}
		}
		return map[string]any{"body": args}
	}
	return args
}

func isTrainTool(tool string) bool {
	return strings.HasPrefix(tool, "train.")
}

func trainInvalidRequestContract() (wantType, wantTitle, wantCode string) {
	return apperr.ProblemType(apperr.InvalidArgument), "Bad Request", string(apperr.InvalidArgument)
}

func requireTrainInvalidRequest(t *testing.T, tool string, r testkit.Result, wantDetail string) problemDocument {
	t.Helper()
	if r.Err != nil {
		t.Fatalf("tool %s failed: %v", tool, r.Err)
	}
	wantType, wantTitle, wantCode := trainInvalidRequestContract()
	if r.Status != 400 || r.Code != wantCode {
		t.Fatalf("tool %s = status %d, code %q, body %s; want status 400, code %q",
			tool, r.Status, r.Code, r.Body, wantCode)
	}
	var problem problemDocument
	decodeStrict(t, r.Body, &problem)
	if problem.Type != wantType {
		t.Fatalf("tool %s problem type = %q, want %q", tool, problem.Type, wantType)
	}
	if problem.Title != wantTitle {
		t.Fatalf("tool %s problem title = %q, want %q", tool, problem.Title, wantTitle)
	}
	if problem.Status != 400 {
		t.Fatalf("tool %s problem status = %d, want 400", tool, problem.Status)
	}
	requireDetailContains(t, problem, wantDetail)
	return problem
}

// checkSessionHeaderRejections checks REQ-session-003 for every tool returned by tools/list.
func checkSessionHeaderRejections(t *testing.T, h *testkit.Harness, tools []*mcp.Tool) {
	t.Helper()
	if len(tools) == 0 {
		t.Fatal("tools/list returned no tools")
	}

	type toolOutcome struct {
		tool string
		r    testkit.Result
	}
	type modeOutcome struct {
		name    string
		results []toolOutcome
	}
	modes := []struct {
		name string
		cfg  headerConfig
	}{
		{name: "missing-header", cfg: headerConfig{set: false}},
		{name: "empty-header", cfg: headerConfig{set: true, value: ""}},
		{name: "unset-environment-placeholder", cfg: headerConfig{set: true, value: "${DEVFLOW_SESSION}"}},
	}

	before := len(toolCalls(t, h))
	outcomes := make(chan modeOutcome, len(modes))
	for _, mode := range modes {
		cs := connectToolClient(t, h, mode.cfg)
		mode := mode
		go func() {
			results := make([]toolOutcome, len(tools))
			for i, tool := range tools {
				args := validToolArgs(tool.Name)
				results[i] = toolOutcome{
					tool: tool.Name,
					r:    callToolClient(cs, tool.Name, rawToolArguments(tool.Name, args)),
				}
			}
			outcomes <- modeOutcome{name: mode.name, results: results}
		}()
	}

	byMode := make(map[string][]toolOutcome, len(modes))
	for range modes {
		outcome := <-outcomes
		byMode[outcome.name] = outcome.results
	}
	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			for _, outcome := range byMode[mode.name] {
				outcome := outcome
				t.Run(outcome.tool, func(t *testing.T) {
					if isTrainTool(outcome.tool) {
						requireTrainInvalidRequest(t, outcome.tool, outcome.r, "session has no identifier")
						return
					}
					problem := requireProblem(t, outcome.tool, outcome.r, 401, "no-session-key")
					requireDetailContains(t, problem, "session has no identifier")
				})
			}
		})
	}

	lines := newToolCallLines(t, h, before)
	if len(lines) != len(modes)*len(tools) {
		t.Fatalf("header calls wrote %d tool call log lines, want %d", len(lines), len(modes)*len(tools))
	}
	order := make(map[string]int, len(tools))
	for i, tool := range tools {
		order[tool.Name] = i
	}
	emitted := make([]int, len(tools))
	for _, line := range lines {
		idx, ok := order[line.Tool]
		if !ok {
			t.Fatalf("header call logged tool %q, want an invoked MCP tool name", line.Tool)
		}
		if emitted[idx] >= len(modes) {
			t.Fatalf("header calls logged tool %q %d times, want %d", line.Tool, emitted[idx]+1, len(modes))
		}
		if idx > 0 && emitted[idx] >= emitted[idx-1] {
			t.Fatalf("header calls logged tool %q before tool %q completed its call on the same client, want each client's tool calls in tools/list order",
				line.Tool, tools[idx-1].Name)
		}
		emitted[idx]++
		if isTrainTool(line.Tool) {
			_, _, wantCode := trainInvalidRequestContract()
			requireToolLog(t, line, toolCallRecord{
				Session: "not registered", Project: "", Tool: line.Tool,
				Status: 400, Code: wantCode,
			})
			continue
		}
		requireToolLog(t, line, toolCallRecord{
			Session: "not registered", Project: "", Tool: line.Tool,
			Status: 401, Code: "no-session-key",
		})
	}
	for i, tool := range tools {
		if emitted[i] != len(modes) {
			t.Fatalf("header calls logged tool %q %d times, want %d", tool.Name, emitted[i], len(modes))
		}
	}
}

// TestArgumentErrorsAndToolCallLog checks argument validation errors and the tool call log.
func TestArgumentErrorsAndToolCallLog(t *testing.T) {
	h := startHarness(t, projectA)
	appDir := h.Repo(projectA).Path()

	t.Run("invalid-value-problem-document", func(t *testing.T) {
		s := h.Session(projectA, "engineer-invalid-value")
		args := map[string]any{"items": []map[string]any{{"kind": "not-a-kind", "title": "bad kind"}}}
		r, logLine := callWithOneLog(t, h, func() testkit.Result {
			return s.Call("ledger.create", args)
		})
		problem := requireProblem(t, "ledger.create", r, 400, "invalid-argument")
		requireDetailContains(t, problem, "kind")
		requireToolLog(t, logLine, toolCallRecord{
			Session: "engineer-invalid-value", Project: projectA, Tool: "ledger.create",
			Status: 400, Code: "invalid-argument",
		})
	})

	t.Run("text-over-limit", func(t *testing.T) {
		s := h.Session(projectA, "engineer-text-limit")
		args := map[string]any{
			"kind": "decision", "question": "which way", "context": "background\n\n" + strings.Repeat("a", 512),
		}
		r, logLine := callWithOneLog(t, h, func() testkit.Result {
			return s.Call("ledger.raise", args)
		})
		problem := requireProblem(t, "ledger.raise", r, 400, "invalid-argument")
		requireDetailContains(t, problem, "context: paragraph 2 (line 3) is 512 characters, at most 400")
		requireToolLog(t, logLine, toolCallRecord{
			Session: "engineer-text-limit", Project: projectA, Tool: "ledger.raise",
			Status: 400, Code: "invalid-argument",
		})
	})

	t.Run("missing-body-field", func(t *testing.T) {
		s := h.Session(projectA, "engineer-missing-field")
		r, logLine := callWithOneLog(t, h, func() testkit.Result {
			return s.Call("ledger.create", map[string]any{})
		})
		problem := requireProblem(t, "ledger.create", r, 400, "invalid-argument")
		requireDetailContains(t, problem, "items")
		requireToolLog(t, logLine, toolCallRecord{
			Session: "engineer-missing-field", Project: projectA, Tool: "ledger.create",
			Status: 400, Code: "invalid-argument",
		})
	})

	t.Run("session-handover-and-retire-arguments", func(t *testing.T) {
		const name = "engineer-handover-arguments"
		registered := h.Session(projectA, name)
		unregistered := h.Connect("handover-arguments-key")
		t.Cleanup(unregistered.Exit)
		for _, tc := range []struct {
			name      string
			tool      string
			args      map[string]any
			wrongType bool
			detail    string
		}{
			{name: "handover-missing-from", tool: "session.handover", args: map[string]any{"to": "architect-b"}, detail: "from cannot be empty"},
			{name: "handover-missing-to", tool: "session.handover", args: map[string]any{"from": "architect-a"}, detail: "to cannot be empty"},
			{name: "retire-missing-name", tool: "session.retire", args: map[string]any{}, detail: "name cannot be empty"},
			{name: "handover-wrong-type", tool: "session.handover", args: map[string]any{"from": 1, "to": "architect-b"}, wrongType: true},
			{name: "retire-wrong-type", tool: "session.retire", args: map[string]any{"name": true}, wrongType: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, want := registered, toolCallRecord{Session: name, Project: projectA}
				if tc.wrongType {
					s, want = unregistered, toolCallRecord{Session: "not registered"}
				}
				r, logLine := callWithOneLog(t, h, func() testkit.Result {
					return s.Call(tc.tool, tc.args)
				})
				problem := requireProblem(t, tc.tool, r, 400, "invalid-argument")
				if tc.detail != "" {
					requireDetailContains(t, problem, tc.detail)
				}
				want.Tool, want.Status, want.Code = tc.tool, 400, "invalid-argument"
				requireToolLog(t, logLine, want)
			})
		}
	})

	t.Run("wrong-body-type", func(t *testing.T) {
		s := h.Connect("wrong-body-type-key")
		t.Cleanup(s.Exit)
		r, logLine := callWithOneLog(t, h, func() testkit.Result {
			return s.Call("ledger.create", map[string]any{"items": "not-an-array"})
		})
		requireProblem(t, "ledger.create", r, 400, "invalid-argument")
		requireToolLog(t, logLine, toolCallRecord{
			Session: "not registered", Project: "", Tool: "ledger.create",
			Status: 400, Code: "invalid-argument",
		})
	})

	t.Run("extra-body-field", func(t *testing.T) {
		s := h.Connect("extra-body-field-key")
		t.Cleanup(s.Exit)
		args := map[string]any{
			"items":      []map[string]any{{"kind": "unit", "title": "extra field probe"}},
			"unexpected": true,
		}
		r, logLine := callWithOneLog(t, h, func() testkit.Result {
			return s.Call("ledger.create", args)
		})
		requireProblem(t, "ledger.create", r, 400, "invalid-argument")
		requireToolLog(t, logLine, toolCallRecord{
			Session: "not registered", Project: "", Tool: "ledger.create",
			Status: 400, Code: "invalid-argument",
		})
	})

	t.Run("undeclared-top-level-argument", func(t *testing.T) {
		s := h.Connect("undeclared-arg-key")
		args := map[string]any{
			"body": map[string]any{
				"items": []map[string]any{{"kind": "unit", "title": "undeclared top-level probe"}},
			},
			"not_a_declared_parameter": projectA,
		}
		before := len(toolCalls(t, h))
		r := s.CallRaw("ledger.create", args)
		if r.Err == nil {
			t.Fatalf("CallRaw with an undeclared top-level argument succeeded: status %d, code %q, body %s",
				r.Status, r.Code, r.Body)
		}
		if r.Status != 0 {
			t.Fatalf("CallRaw with an undeclared top-level argument returned status %d, want 0", r.Status)
		}
		if len(r.Body) != 0 && isProblemDocument(r.Body) {
			t.Fatalf("CallRaw with an undeclared top-level argument returned a problem document: %s", r.Body)
		}
		after := toolCalls(t, h)
		if len(after) != before {
			t.Fatalf("undeclared top-level argument wrote %d new tool call log lines, want none",
				len(after)-before)
		}
	})

	t.Run("tool-call-log-and-no-session-identifier", func(t *testing.T) {
		const sentinelKey = "SECRET-SESSION-IDENTIFIER-contract-7f3a9c21"
		const name = "engineer-log-sentinel"
		s := h.Connect(sentinelKey)
		r, registerLog := callWithOneLog(t, h, func() testkit.Result {
			return s.Call("session.register", registerArgs(name, projectA, appDir, false))
		})
		if r.Err != nil || r.Status != 200 {
			t.Fatalf("session.register = status %d, code %q, err %v, body %s",
				r.Status, r.Code, r.Err, r.Body)
		}
		var registered sessionResponse
		decodeStrict(t, r.Body, &registered)
		if registered.Name != name {
			t.Fatalf("session.register name = %q, want %q", registered.Name, name)
		}
		requireToolLog(t, registerLog, toolCallRecord{
			Session: name, Project: projectA, Tool: "session.register",
			Status: 200, Code: "",
		})

		createArgs := map[string]any{"items": []map[string]any{{"kind": "unit", "title": "logged unit"}}}
		createResult, createLog := callWithOneLog(t, h, func() testkit.Result {
			return s.Call("ledger.create", createArgs)
		})
		if createResult.Err != nil || createResult.Status != 200 {
			t.Fatalf("ledger.create = status %d, code %q, err %v, body %s",
				createResult.Status, createResult.Code, createResult.Err, createResult.Body)
		}
		var created createResponse
		decodeStrict(t, createResult.Body, &created)
		requireToolLog(t, createLog, toolCallRecord{
			Session: name, Project: projectA, Tool: "ledger.create",
			Status: 200, Code: "",
		})

		if text := readLogText(t, h); strings.Contains(text, sentinelKey) {
			t.Fatalf("service log contains the session identifier %q:\n%s", sentinelKey, text)
		}
	})
}

func isProblemDocument(raw []byte) bool {
	var problem struct {
		Type   string `json:"type"`
		Status int    `json:"status"`
	}
	if err := json.Unmarshal(raw, &problem); err != nil {
		return false
	}
	return strings.HasPrefix(problem.Type, "urn:devflow:") && problem.Status != 0
}

// checkUnregisteredSession checks that an unregistered identifier is rejected with not-registered by every tool except session.register and session.rename.
func checkUnregisteredSession(t *testing.T, h *testkit.Harness, tools []*mcp.Tool) {
	t.Helper()
	s := h.Connect("unregistered-session-key")
	t.Cleanup(s.Exit)

	checkedTools := make([]string, 0, len(tools))
	for _, tool := range tools {
		if tool.Name == "session.register" || tool.Name == "session.rename" {
			continue
		}
		checkedTools = append(checkedTools, tool.Name)
	}
	if len(checkedTools) == 0 {
		t.Fatal("no tools other than session.register and session.rename were found")
	}
	byTool := make(map[string]testkit.Result, len(checkedTools))
	logsByTool := make(map[string]toolCallRecord, len(checkedTools))
	for _, name := range checkedTools {
		before := len(toolCalls(t, h))
		var r testkit.Result
		if isTrainTool(name) {
			r = s.CallRaw(name, rawToolArguments(name, validToolArgs(name)))
		} else {
			r = s.Call(name, validToolArgs(name))
		}
		byTool[name] = r
		lines := newToolCallLines(t, h, before)
		if len(lines) != 1 {
			t.Fatalf("unregistered session call to tool %q wrote %d tool call log lines, want 1", name, len(lines))
		}
		logsByTool[name] = lines[0]
	}
	for _, name := range checkedTools {
		name := name
		t.Run(name, func(t *testing.T) {
			if isTrainTool(name) {
				requireTrainInvalidRequest(t, name, byTool[name], "register first")
				return
			}
			problem := requireProblem(t, name, byTool[name], 401, "not-registered")
			requireDetailContains(t, problem, "register first")
		})
	}

	for _, name := range checkedTools {
		line := logsByTool[name]
		if isTrainTool(name) {
			_, _, wantCode := trainInvalidRequestContract()
			requireToolLog(t, line, toolCallRecord{
				Session: "not registered", Project: "", Tool: name,
				Status: 400, Code: wantCode,
			})
			continue
		}
		requireToolLog(t, line, toolCallRecord{
			Session: "not registered", Project: "", Tool: name,
			Status: 401, Code: "not-registered",
		})
	}
}
