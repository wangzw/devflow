package contract

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wangzw/devflow/internal/testkit"
)

func validToolArgs(tool string) map[string]any {
	switch tool {
	case "session.register":
		return map[string]any{"name": "header-probe"}
	case "session.rename":
		return map[string]any{"to": "header-probe"}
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
	case "ledger.show", "notify.list", "reconcile.list":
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
	case "train.events", "train.report", "train.status", "train.sync":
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

// Session middleware logs the tool name derived from the HTTP route. Train
// routes carry a module prefix or path parameters, so their logged names differ
// from the MCP tool names.
var trainToolLogNames = map[string]string{
	"train.accept": "/api/v1/trains/segments/:id/accept",
	"train.cancel": "/api/v1/trains/segments/:id/cancel",
	"train.config": "trains.config",
	"train.events": "/api/v1/trains/:target/events",
	"train.pause":  "/api/v1/trains/:target/pause",
	"train.report": "/api/v1/trains/:target/report",
	"train.resume": "/api/v1/trains/:target/resume",
	"train.retry":  "/api/v1/trains/segments/:id/retry",
	"train.status": "/api/v1/trains/:target/status",
	"train.submit": "trains.submit",
	"train.sync":   "/api/v1/trains/:target/sync",
}

var trainToolByLogName = func() map[string]string {
	out := make(map[string]string, len(trainToolLogNames))
	for tool, logged := range trainToolLogNames {
		out[logged] = tool
	}
	return out
}()

func trainInvalidRequestContract(tool string) (wantType, wantTitle, wantCode string) {
	if tool == "train.pause" || tool == "train.resume" {
		return "urn:devflow:invalid-argument", "Bad Request", "invalid-argument"
	}
	return "urn:merge-train:invalid-request", "invalid request", ""
}

func requireTrainInvalidRequest(t *testing.T, tool string, r testkit.Result, wantDetail string) problemDocument {
	t.Helper()
	if r.Err != nil {
		t.Fatalf("tool %s failed: %v", tool, r.Err)
	}
	wantType, wantTitle, wantCode := trainInvalidRequestContract(tool)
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
	seen := make(map[string]int, len(lines))
	for _, line := range lines {
		if tool, ok := trainToolByLogName[line.Tool]; ok {
			seen[tool]++
			_, _, wantCode := trainInvalidRequestContract(tool)
			requireToolLog(t, line, toolCallRecord{
				Session: "not registered", Project: "", Tool: line.Tool,
				Status: 400, Code: wantCode,
			})
			continue
		}
		seen[line.Tool]++
		requireToolLog(t, line, toolCallRecord{
			Session: "not registered", Project: "", Tool: line.Tool,
			Status: 401, Code: "no-session-key",
		})
	}
	for _, tool := range tools {
		if seen[tool.Name] != len(modes) {
			t.Fatalf("header calls logged tool %q %d times, want %d", tool.Name, seen[tool.Name], len(modes))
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
	before := len(toolCalls(t, h))

	type toolOutcome struct {
		tool string
		r    testkit.Result
	}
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
	outcomes := make(chan toolOutcome, len(checkedTools))
	for _, name := range checkedTools {
		name := name
		go func() {
			var r testkit.Result
			if isTrainTool(name) {
				r = s.CallRaw(name, rawToolArguments(name, validToolArgs(name)))
			} else {
				r = s.Call(name, validToolArgs(name))
			}
			outcomes <- toolOutcome{tool: name, r: r}
		}()
	}
	byTool := make(map[string]testkit.Result, len(checkedTools))
	for range checkedTools {
		outcome := <-outcomes
		byTool[outcome.tool] = outcome.r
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

	lines := newToolCallLines(t, h, before)
	if len(lines) != len(checkedTools) {
		t.Fatalf("unregistered session wrote %d tool call log lines, want %d", len(lines), len(checkedTools))
	}
	seen := make(map[string]int, len(lines))
	for _, line := range lines {
		if tool, ok := trainToolByLogName[line.Tool]; ok {
			seen[tool]++
			_, _, wantCode := trainInvalidRequestContract(tool)
			requireToolLog(t, line, toolCallRecord{
				Session: "not registered", Project: "", Tool: line.Tool,
				Status: 400, Code: wantCode,
			})
			continue
		}
		if line.Tool == "session.register" || line.Tool == "session.rename" {
			t.Fatalf("unregistered session log contains excluded tool %q", line.Tool)
		}
		seen[line.Tool]++
		requireToolLog(t, line, toolCallRecord{
			Session: "not registered", Project: "", Tool: line.Tool,
			Status: 401, Code: "not-registered",
		})
	}
	for _, name := range checkedTools {
		if seen[name] != 1 {
			t.Fatalf("unregistered session logged tool %q %d times, want 1", name, seen[name])
		}
	}
}
