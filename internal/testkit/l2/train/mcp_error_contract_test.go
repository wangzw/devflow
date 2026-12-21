package train

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
	trainsvc "github.com/wangzw/devflow/internal/train"
)

func trainL2PlainMCPError(t *testing.T, result testkit.Result, tool, label string) string {
	t.Helper()
	if result.Err == nil {
		t.Fatalf("%s returned no error; status %d, code %q, body %s",
			label, result.Status, result.Code, strings.TrimSpace(string(result.Body)))
	}
	if result.Status != 0 || result.Code != "" || len(result.Body) != 0 {
		t.Fatalf("%s = status %d, code %q, body %s; want a plain tool error with no replayed response",
			label, result.Status, result.Code, result.Body)
	}
	prefix := "testkit: tool " + tool + ": "
	text := result.Err.Error()
	if !strings.HasPrefix(text, prefix) {
		t.Fatalf("%s error = %q, want the plain tool error text", label, text)
	}
	text = strings.TrimPrefix(text, prefix)
	if strings.Contains(text, apperr.ProblemTypePrefix) {
		t.Errorf("%s plain error carries problem URN %q: %q", label, apperr.ProblemTypePrefix, text)
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(text), &document); err == nil {
		t.Errorf("%s error text is a JSON document, want plain text: %q", label, text)
	}
	return text
}

func TestMCPErrorPreReplayRefusalsStayPlainText(t *testing.T) {
	f := startTrainFixture(t)

	cases := []struct {
		name    string
		tool    string
		args    map[string]any
		want    string
		noLeak  string
		forbids []string
	}{
		{
			name: "missing required path argument",
			tool: "train.status",
			args: map[string]any{},
			want: `the required path argument "target" is missing`,
		},
		{
			name: "omitted arguments",
			tool: "train.status",
			args: nil,
			want: `the required path argument "target" is missing`,
		},
		{
			name:    "slash in path segment",
			tool:    "train.status",
			args:    map[string]any{"target": "ghp_integration_secret/target"},
			want:    `the path argument "target" is empty, is a directory step, or contains a slash`,
			noLeak:  "ghp_integration_secret/target",
			forbids: []string{"devflow-sandbox-token"},
		},
		{
			name: "undeclared argument",
			tool: "train.status",
			args: map[string]any{"target": trainL2Target, "extra": "x"},
			want: `the argument "extra" is not declared by the tool`,
		},
		{
			name: "undeclared tenant argument",
			tool: "train.status",
			args: map[string]any{"target": trainL2Target, "tenant": "acme"},
			want: `the argument "tenant" is not declared by the tool`,
		},
		{
			name: "body on bodyless tool",
			tool: "train.status",
			args: map[string]any{"target": trainL2Target, "body": map[string]any{}},
			want: `the argument "body" is not declared by the tool`,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			result := f.Session.CallRaw(testCase.tool, testCase.args)
			text := trainL2PlainMCPError(t, result, testCase.tool, "MCP "+testCase.tool)
			if text != testCase.want {
				t.Errorf("MCP %s error text = %q, want %q", testCase.tool, text, testCase.want)
			}
			if testCase.noLeak != "" {
				if strings.Contains(result.Err.Error(), testCase.noLeak) {
					t.Errorf("MCP %s refusal echoes the target value: %q", testCase.tool, result.Err.Error())
				}
			}
			for _, forbidden := range testCase.forbids {
				if strings.Contains(result.Err.Error(), forbidden) {
					t.Errorf("MCP %s refusal leaks %q: %q", testCase.tool, forbidden, result.Err.Error())
				}
			}
		})
	}

	configResult := f.Session.CallRaw("train.config", map[string]any{})
	trainL2ResultOK(t, configResult, "MCP train.config after refusals")
	if document := trainL2DecodeMap(t, configResult.Body, "MCP train.config after refusals"); document["default_target"] != trainL2Target {
		t.Errorf("MCP train.config after refusals = %v, want default_target %q", document, trainL2Target)
	}
}

func TestMCPErrorReplayAppErrorAndScalarLiterals(t *testing.T) {
	t.Run("replayed app error text matches HTTP", func(t *testing.T) {
		f := startTrainFixture(t)
		f.Sync()

		body := map[string]any{"reason": "hold", "requested_by": "ops"}
		httpResponse := f.HTTPFor(f.Project).Post(trainL2TargetPath("blocked", "/pause"), body)
		httpDocument := httpResponse.RequireAppError(t, http.StatusBadRequest, apperr.InvalidArgument)

		result := f.Session.CallRaw("train.pause", map[string]any{
			"target": "blocked",
			"body":   body,
		})
		document := trainL2ResultAppError(t, result, "MCP train.pause disallowed target", http.StatusBadRequest, apperr.InvalidArgument)

		if string(result.Body) != string(httpResponse.Body) {
			t.Errorf("MCP problem text differs from HTTP response bytes:\nMCP:  %s\nHTTP: %s", result.Body, httpResponse.Body)
		}
		for _, text := range []string{string(result.Body), string(httpResponse.Body)} {
			if count := strings.Count(text, apperr.ProblemTypePrefix); count != 1 {
				t.Errorf("error response contains %d %q prefixes, want 1: %s", count, apperr.ProblemTypePrefix, text)
			}
		}
		if document.Type != apperr.ProblemType(apperr.InvalidArgument) || document.Status != http.StatusBadRequest {
			t.Errorf("MCP problem = type %q status %d, want %q 400", document.Type, document.Status, apperr.ProblemType(apperr.InvalidArgument))
		}
		if document.Detail != "target is not allowed" {
			t.Errorf("MCP problem detail = %q, want target is not allowed", document.Detail)
		}
		if target, _ := document.Ext["target"].(string); target != "blocked" {
			t.Errorf("MCP problem target extension = %v, want blocked", document.Ext["target"])
		}
		allowed, ok := document.Ext["allowed_targets"].([]any)
		if !ok || len(allowed) != 1 || allowed[0] != trainL2Target {
			t.Errorf("MCP problem allowed_targets extension = %v, want [%s]", document.Ext["allowed_targets"], trainL2Target)
		}
		if httpDocument.Type != document.Type || httpDocument.Detail != document.Detail {
			t.Errorf("HTTP problem = %+v, want same type and detail as MCP %+v", httpDocument, document)
		}
	})

	t.Run("numeric path scalar reaches HTTP binding", func(t *testing.T) {
		f := startTrainFixture(t)
		result := f.Session.CallRaw("train.pause", map[string]any{
			"target": 123,
			"body":   map[string]any{"reason": "numeric-target", "requested_by": "ops"},
		})
		document := trainL2ResultAppError(t, result, "MCP numeric target", http.StatusBadRequest, apperr.InvalidArgument)
		if target, _ := document.Ext["target"].(string); target != "123" {
			t.Errorf("numeric target problem target = %v, want \"123\"", document.Ext["target"])
		}
	})

	t.Run("boolean path scalar reaches HTTP binding", func(t *testing.T) {
		f := startTrainFixture(t)
		result := f.Session.CallRaw("train.pause", map[string]any{
			"target": true,
			"body":   map[string]any{"reason": "boolean-target", "requested_by": "ops"},
		})
		document := trainL2ResultAppError(t, result, "MCP boolean target", http.StatusBadRequest, apperr.InvalidArgument)
		if target, _ := document.Ext["target"].(string); target != "true" {
			t.Errorf("boolean target problem target = %v, want \"true\"", document.Ext["target"])
		}
	})

	t.Run("allowed numeric target reaches normal handling", func(t *testing.T) {
		f := startTrainFixture(t, testkit.WithTrainConfig(func(c *trainsvc.Config) {
			c.PollInterval = trainL2PollInterval
			c.AllowedTargets = []string{trainL2Target, "123"}
		}))
		f.CreateBranch(f.Project, f.Target, "123", map[string]string{"numeric-target.txt": "numeric\n"})

		result := f.Session.Call("train.status", map[string]any{"target": 123})
		status := trainL2DecodeResult[trainsvc.StatusResponse](t, result, "MCP train.status allowed numeric target")
		if status.Target != "123" {
			t.Errorf("train.status allowed numeric target = %q, want \"123\"", status.Target)
		}
	})

	t.Run("numeric query scalars paginate seeded events", func(t *testing.T) {
		f := startTrainFixture(t)
		f.Sync()
		for _, action := range []struct {
			path string
			body map[string]any
		}{
			{trainL2TargetPath(f.Target, "/pause"), map[string]any{"requested_by": "ops", "reason": "numeric-limit"}},
			{trainL2TargetPath(f.Target, "/resume"), map[string]any{"requested_by": "ops"}},
			{trainL2TargetPath(f.Target, "/pause"), map[string]any{"requested_by": "ops", "reason": "numeric-since"}},
		} {
			f.HTTPFor(f.Project).Post(action.path, action.body).RequireOK(t)
		}

		allEvents := f.Events(f.Project, f.Target, url.Values{"since": {"0"}, "limit": {"1000"}})
		if len(allEvents.Events) < 3 {
			t.Fatalf("seeded train.events = %d events, want at least 3", len(allEvents.Events))
		}

		result := f.Session.Call("train.events", map[string]any{"target": f.Target, "since": 0, "limit": 2})
		page := trainL2DecodeResult[trainsvc.EventsResponse](t, result, "MCP train.events numeric limit")
		if len(page.Events) != 2 {
			t.Fatalf("MCP train.events limit=2 returned %d events, want 2", len(page.Events))
		}
		for i := range page.Events {
			if page.Events[i].ID != allEvents.Events[i].ID {
				t.Errorf("MCP train.events limit=2 event %d id = %d, want %d", i, page.Events[i].ID, allEvents.Events[i].ID)
			}
		}
		if !page.HasMore || page.NextCursor != allEvents.Events[1].ID {
			t.Errorf("MCP train.events limit=2 = has_more %v next_cursor %d, want true %d",
				page.HasMore, page.NextCursor, allEvents.Events[1].ID)
		}

		sinceEvent := allEvents.Events[0].ID
		result = f.Session.Call("train.events", map[string]any{"target": f.Target, "since": sinceEvent, "limit": 1})
		page = trainL2DecodeResult[trainsvc.EventsResponse](t, result, "MCP train.events numeric since")
		if len(page.Events) != 1 || page.Events[0].ID != allEvents.Events[1].ID {
			t.Fatalf("MCP train.events since=%d limit=1 = %+v, want event %d", sinceEvent, page.Events, allEvents.Events[1].ID)
		}
		if !page.HasMore || page.NextCursor != allEvents.Events[1].ID {
			t.Errorf("MCP train.events since=%d limit=1 = has_more %v next_cursor %d, want true %d",
				sinceEvent, page.HasMore, page.NextCursor, allEvents.Events[1].ID)
		}
	})

	t.Run("boolean query scalar reaches HTTP binding", func(t *testing.T) {
		f := startTrainFixture(t)
		f.Sync()
		result := f.Session.CallRaw("train.pause", map[string]any{
			"target":  f.Target,
			"project": true,
			"body":    map[string]any{"reason": "boolean-project", "requested_by": "ops"},
		})
		document := trainL2ResultAppError(t, result, "MCP boolean project", http.StatusNotFound, apperr.NotFound)
		if strings.TrimSpace(document.Detail) == "" {
			t.Errorf("MCP boolean project problem has no detail: %+v", document)
		}
	})
}

func TestMCPErrorResultCapStaysPlainText(t *testing.T) {
	const (
		limit        = int64(1 << 20)
		labelPrefix  = "runner-"
		labelTail    = "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
		labelEntries = 16000
	)
	labels := make([]string, 0, labelEntries)
	for i := range labelEntries {
		labels = append(labels, fmt.Sprintf("%s%05d-%s", labelPrefix, i, labelTail))
	}
	f := startTrainFixture(t, testkit.WithTrainConfig(func(c *trainsvc.Config) {
		c.PollInterval = trainL2PollInterval
		c.SelfHostedLabels = labels
	}))

	httpResponse := f.HTTP.Get("/api/v1/trains/config")
	httpResponse.RequireOK(t)
	if bodyLen := int64(len(httpResponse.Body)); bodyLen <= limit {
		t.Fatalf("direct HTTP train.config body is %d bytes, want more than the %d-byte result cap", bodyLen, limit)
	}

	result := f.Session.CallRaw("train.config", map[string]any{})
	text := trainL2PlainMCPError(t, result, "train.config", "MCP train.config over cap")
	want := fmt.Sprintf("the response body exceeds the result limit of %d bytes", limit)
	if text != want {
		t.Errorf("MCP train.config over cap error text = %q, want %q", text, want)
	}
}

func TestMCPErrorUnknownToolIsProtocolError(t *testing.T) {
	f := startTrainFixture(t)

	for _, testCase := range []struct {
		name string
		args map[string]any
	}{
		{name: "train.nope", args: map[string]any{}},
		{name: "train.watch", args: map[string]any{"target": trainL2Target}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			result := f.Session.CallRaw(testCase.name, testCase.args)
			if result.Err == nil {
				t.Fatalf("MCP %s returned a tool result, want an SDK protocol error: %+v", testCase.name, result)
			}
			if result.Status != 0 || result.Code != "" || len(result.Body) != 0 {
				t.Errorf("MCP %s returned a result with an error: status %d code %q body %s, error %v",
					testCase.name, result.Status, result.Code, result.Body, result.Err)
			}
			want := fmt.Sprintf("unknown tool %q", testCase.name)
			if !strings.Contains(result.Err.Error(), want) {
				t.Errorf("MCP %s error = %v, want %q", testCase.name, result.Err, want)
			}
			if strings.Contains(result.Err.Error(), apperr.ProblemTypePrefix) {
				t.Errorf("MCP %s error carries problem URN %q: %v", testCase.name, apperr.ProblemTypePrefix, result.Err)
			}
			if errors.Is(result.Err, io.EOF) {
				t.Errorf("MCP %s error is EOF, want the SDK protocol error", testCase.name)
			}
		})
	}

	configResult := f.Session.CallRaw("train.config", map[string]any{})
	trainL2ResultOK(t, configResult, "MCP train.config after unknown tool")
	if document := trainL2DecodeMap(t, configResult.Body, "MCP train.config after unknown tool"); document["default_target"] != trainL2Target {
		t.Errorf("MCP train.config after unknown tool = %v, want default_target %q", document, trainL2Target)
	}
}
