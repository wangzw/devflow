package telemetry

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func eventFieldSpecs() map[string][]string {
	return map[string][]string{
		"user_prompt": {
			"prompt_length",
			"delivery.mode",
			"command_source",
		},
		"assistant_response": {
			"response_length",
			"model",
			"request_id",
			"tool_use_id",
			"query_source",
		},
		"tool_result": {
			"tool_name",
			"tool_use_id",
			"request_id",
			"success",
			"duration_ms",
			"error_type",
			"decision_type",
			"decision_source",
			"tool_input_size_bytes",
			"tool_result_size_bytes",
			"mcp_server_scope",
		},
		"api_request": {
			"model",
			"duration_ms",
			"ttft_ms",
			"input_tokens",
			"output_tokens",
			"cache_read_tokens",
			"cache_creation_tokens",
			"cache_creation_5m_tokens",
			"cache_creation_1h_tokens",
			"request_id",
			"client_request_id",
			"request_status",
			"speed",
			"query_source",
			"effort",
			"agent.name",
			"mcp_server.name",
			"mcp_tool.name",
		},
		"api_error": {
			"model",
			"status_code",
			"duration_ms",
			"attempt",
			"request_id",
			"client_request_id",
			"speed",
			"query_source",
			"effort",
			"agent.name",
			"mcp_server.name",
			"mcp_tool.name",
		},
		"api_refusal": {
			"model",
			"request_id",
			"query_source",
			"speed",
			"attempt",
			"effort",
			"server_fallback_hop",
			"has_category",
			"category",
			"has_explanation",
			"agent.name",
			"mcp_server.name",
			"mcp_tool.name",
		},
		"api_retries_exhausted": {
			"model",
			"status_code",
			"total_attempts",
			"total_retry_duration_ms",
			"speed",
		},
		"tool_decision": {
			"tool_name",
			"tool_use_id",
			"request_id",
			"decision",
			"tool_source",
			"source",
			"classifier_verdict",
			"permission_mode",
		},
		"permission_mode_changed": {
			"from_mode",
			"to_mode",
			"trigger",
		},
		"compaction": {
			"trigger",
			"success",
			"duration_ms",
			"pre_tokens",
			"post_tokens",
			"precompute_reuse",
		},
		"subagent_completed": {
			"agent_type",
			"agent.source",
			"is_built_in",
			"is_async",
			"total_tokens",
			"total_tool_uses",
			"duration_ms",
			"model",
			"final_model",
			"model_swapped",
		},
		"mcp_server_connection": {
			"status",
			"transport_type",
			"server_scope",
			"duration_ms",
			"error_code",
			"is_plugin",
		},
		"internal_error": {
			"error_name",
			"error_code",
		},
		"hook_execution_start": {
			"hook_event",
			"num_hooks",
		},
		"hook_execution_complete": {
			"hook_event",
			"num_hooks",
			"num_success",
			"num_blocking",
			"num_non_blocking_error",
			"num_cancelled",
			"total_duration_ms",
		},
		"plugin_loaded": {
			"plugin.scope",
			"enabled_via",
			"has_hooks",
			"has_mcp",
		},
		"auth": {
			"action",
			"success",
		},
	}
}

func metricFieldSpecs() map[string][]string {
	return map[string][]string{
		"claude_code.session.count":           {"start_type"},
		"claude_code.lines_of_code.count":     {"type", "model"},
		"claude_code.pull_request.count":      {},
		"claude_code.commit.count":            {},
		"claude_code.token.usage":             {"type", "model", "query_source", "speed", "effort", "agent.name", "mcp_server.name", "mcp_tool.name"},
		"claude_code.code_edit_tool.decision": {"tool_name", "decision", "source", "language"},
		"claude_code.active_time.total":       {"type"},
	}
}

func forbiddenTestAttrs() map[string]AttributeValue {
	return map[string]AttributeValue{
		"devflow.session":      StringValue("SECRET-session-key"),
		"event.name":           StringValue("SECRET-event-name"),
		"event.timestamp":      StringValue("SECRET-event-timestamp"),
		"event.sequence":       IntValue(999999),
		"cost_usd":             DoubleValue(12.34),
		"cost_usd_micros":      IntValue(12340000),
		"skill.name":           StringValue("SECRET-skill-name"),
		"user.id":              StringValue("SECRET-user-id"),
		"user.email":           StringValue("SECRET-user-email"),
		"user.account_uuid":    StringValue("SECRET-account-uuid"),
		"organization.id":      StringValue("SECRET-organization"),
		"session.id":           StringValue("SECRET-session-id"),
		"ccr.foo":              StringValue("SECRET-ccr"),
		"host.name":            StringValue("SECRET-host-name"),
		"host.arch":            StringValue("SECRET-host-arch"),
		"vcs.branch":           StringValue("SECRET-vcs-branch"),
		"workspace.host_paths": StringValue("SECRET-host-path"),
		"client.platform":      StringValue("SECRET-client-platform"),
		"plugin.name":          StringValue("SECRET-plugin-name"),
		"marketplace.name":     StringValue("SECRET-marketplace-name"),
		"plugin_id_hash":       StringValue("SECRET-plugin-hash"),
		"command_name":         StringValue("SECRET-command-name"),
		"hook_name":            StringValue("SECRET-hook-name"),
		"server_name":          StringValue("SECRET-server-name"),
		"workflow.name":        StringValue("SECRET-workflow-name"),
		"prompt":               StringValue("SECRET-prompt"),
		"response":             StringValue("SECRET-response"),
		"command":              StringValue("SECRET-command"),
		"tool_input":           StringValue("SECRET-tool-input"),
		"tool_output":          StringValue("SECRET-tool-output"),
		"request_body":         StringValue("SECRET-request-body"),
		"response_body":        StringValue("SECRET-response-body"),
		"error":                StringValue("SECRET-error"),
		"content":              StringValue("SECRET-content"),
		"os.type":              StringValue("SECRET-os-type"),
		"service.name":         StringValue("SECRET-service-name"),
		"unknown.attribute":    StringValue("SECRET-unknown"),
	}
}

func copyAttrs(base map[string]AttributeValue) map[string]AttributeValue {
	out := make(map[string]AttributeValue, len(base))
	for key, value := range base {
		out[key] = value
	}
	return out
}

func expectedEventAttrs(specific []string) map[string]any {
	out := make(map[string]any, len(specific)+6)
	for _, name := range specific {
		out[name] = "keep-" + name
	}
	for _, name := range []string{"app.version", "terminal.type", "prompt.id", "agent_id", "parent_agent_id", "workflow.run_id"} {
		out[name] = "keep-" + name
	}
	return out
}

func expectedPointAttrs(specific []string) map[string]any {
	out := make(map[string]any, len(specific)+2)
	for _, name := range specific {
		out[name] = "keep-" + name
	}
	for _, name := range []string{"app.version", "terminal.type"} {
		out[name] = "keep-" + name
	}
	return out
}

func decodeAttrObject(t *testing.T, raw string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("attrs %q: %v", raw, err)
	}
	return out
}

func TestWhitelistKeepsOnlyListedEventFields(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 2, 3, 4, 5, time.FixedZone("UTC+8", 8*60*60))
	for name, specific := range eventFieldSpecs() {
		attrs := copyAttrs(forbiddenTestAttrs())
		for _, field := range specific {
			attrs[field] = StringValue("keep-" + field)
		}
		for _, field := range []string{"app.version", "terminal.type", "prompt.id", "agent_id", "parent_agent_id", "workflow.run_id"} {
			attrs[field] = StringValue("keep-" + field)
		}
		event, kept := WhitelistEvent(LogRecord{Name: name, Sequence: 42, At: at, Attrs: attrs})
		if !kept {
			t.Fatalf("WhitelistEvent(%q) not kept", name)
		}
		if event.Name != name || event.Sequence != 42 || !event.At.Equal(at) || event.At.Location() != time.UTC {
			t.Fatalf("WhitelistEvent(%q) header = (%q, %d, %v), want (%q, 42, %v UTC)",
				name, event.Name, event.Sequence, event.At, name, at)
		}
		if strings.Contains(event.Attrs, "SECRET-") {
			t.Fatalf("WhitelistEvent(%q) kept forbidden content: %s", name, event.Attrs)
		}
		got := decodeAttrObject(t, event.Attrs)
		want := expectedEventAttrs(specific)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("WhitelistEvent(%q) attrs = %v, want %v", name, got, want)
		}
	}
}

func TestWhitelistKeepsOnlyListedMetricFields(t *testing.T) {
	t.Parallel()
	startAt := time.Date(2026, 12, 17, 2, 0, 0, 0, time.FixedZone("UTC+8", 8*60*60))
	at := startAt.Add(time.Minute)
	for name, specific := range metricFieldSpecs() {
		attrs := copyAttrs(forbiddenTestAttrs())
		for _, field := range specific {
			attrs[field] = StringValue("keep-" + field)
		}
		for _, field := range []string{"app.version", "terminal.type"} {
			attrs[field] = StringValue("keep-" + field)
		}
		for _, field := range []string{"prompt.id", "agent_id", "parent_agent_id", "workflow.run_id"} {
			attrs[field] = StringValue("keep-" + field)
		}
		point, kept := WhitelistPoint(MetricPoint{Name: name, StartAt: startAt, At: at, Value: 7.5, Attrs: attrs})
		if !kept {
			t.Fatalf("WhitelistPoint(%q) not kept", name)
		}
		if point.Metric != name || !point.StartAt.Equal(startAt) || !point.At.Equal(at) || point.Value != 7.5 {
			t.Fatalf("WhitelistPoint(%q) fields changed: %+v", name, point)
		}
		if point.StartAt.Location() != time.UTC || point.At.Location() != time.UTC {
			t.Fatalf("WhitelistPoint(%q) times not UTC: start=%v at=%v", name, point.StartAt, point.At)
		}
		if strings.Contains(point.Attrs, "SECRET-") {
			t.Fatalf("WhitelistPoint(%q) kept forbidden content: %s", name, point.Attrs)
		}
		got := decodeAttrObject(t, point.Attrs)
		want := expectedPointAttrs(specific)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("WhitelistPoint(%q) attrs = %v, want %v", name, got, want)
		}
		sum := sha256.Sum256([]byte(point.Attrs))
		if point.AttrsHash != hex.EncodeToString(sum[:]) {
			t.Fatalf("WhitelistPoint(%q) AttrsHash = %q, want %x", name, point.AttrsHash, sum)
		}
	}
}

func TestWhitelistDropsUnlistedKinds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	attrs := map[string]AttributeValue{"model": StringValue("claude-x"), "cost_usd": DoubleValue(1)}
	for _, name := range []string{
		"api_request_body",
		"api_response_body",
		"managed_settings_resolved",
		"skill_activated",
		"safety_event",
		"at_mention",
		"feedback_survey",
	} {
		event, kept := WhitelistEvent(LogRecord{Name: name, Sequence: 1, At: now, Attrs: attrs})
		if kept || event != (Event{}) {
			t.Fatalf("WhitelistEvent(%q) = (%+v, %v), want zero, false", name, event, kept)
		}
	}
	for _, name := range []string{
		"claude_code.cost.usage",
		"unknown.metric",
	} {
		point, kept := WhitelistPoint(MetricPoint{Name: name, StartAt: now, At: now, Value: 1, Attrs: attrs})
		if kept || point != (Point{}) {
			t.Fatalf("WhitelistPoint(%q) = (%+v, %v), want zero, false", name, point, kept)
		}
	}
}

// TestWhitelistNonFiniteValues checks that non-finite double attributes are dropped without dropping the record and that non-finite metric values are not kept.
func TestWhitelistNonFiniteValues(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	values := []float64{math.NaN(), math.Inf(1), math.Inf(-1)}

	for _, value := range values {
		event, kept := WhitelistEvent(LogRecord{
			Name:     "tool_result",
			Sequence: 1,
			At:       at,
			Attrs: map[string]AttributeValue{
				"tool_name":   StringValue("Bash"),
				"success":     BoolValue(false),
				"duration_ms": DoubleValue(value),
				"error_type":  StringValue("timeout"),
			},
		})
		if !kept {
			t.Fatalf("WhitelistEvent with duration_ms %v not kept", value)
		}
		if !json.Valid([]byte(event.Attrs)) {
			t.Fatalf("WhitelistEvent with duration_ms %v produced invalid JSON %q", value, event.Attrs)
		}
		got := decodeAttrObject(t, event.Attrs)
		want := map[string]any{"tool_name": "Bash", "success": false, "error_type": "timeout"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("WhitelistEvent with duration_ms %v attrs = %v, want %v", value, got, want)
		}

		point, kept := WhitelistPoint(MetricPoint{
			Name:    "claude_code.token.usage",
			StartAt: at,
			At:      at,
			Value:   5,
			Attrs: map[string]AttributeValue{
				"type":  StringValue("input"),
				"model": DoubleValue(value),
			},
		})
		if !kept {
			t.Fatalf("WhitelistPoint with model %v not kept", value)
		}
		if !json.Valid([]byte(point.Attrs)) {
			t.Fatalf("WhitelistPoint with model %v produced invalid JSON %q", value, point.Attrs)
		}
		gotPoint := decodeAttrObject(t, point.Attrs)
		wantPoint := map[string]any{"type": "input"}
		if !reflect.DeepEqual(gotPoint, wantPoint) {
			t.Fatalf("WhitelistPoint with model %v attrs = %v, want %v", value, gotPoint, wantPoint)
		}
		if point.AttrsHash != attrsHash(point.Attrs) {
			t.Fatalf("WhitelistPoint with model %v AttrsHash = %q, want hash of filtered attrs", value, point.AttrsHash)
		}

		dropped, kept := WhitelistPoint(MetricPoint{
			Name:    "claude_code.token.usage",
			StartAt: at,
			At:      at,
			Value:   value,
			Attrs:   map[string]AttributeValue{"type": StringValue("input")},
		})
		if kept || dropped != (Point{}) {
			t.Fatalf("WhitelistPoint with value %v = (%+v, %v), want zero, false", value, dropped, kept)
		}
	}
}

func TestWhitelistAttributeLengthLimit(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	event, kept := WhitelistEvent(LogRecord{
		Name:     "user_prompt",
		Sequence: 1,
		At:       at,
		Attrs: map[string]AttributeValue{
			"command_source":  StringValue(strings.Repeat("a", 200)),
			"delivery.mode":   StringValue(strings.Repeat("m", 199)),
			"app.version":     StringValue(strings.Repeat("汉", 200)),
			"prompt.id":       StringValue(strings.Repeat("b", 201)),
			"agent_id":        StringValue(strings.Repeat("汉", 201)),
			"workflow.run_id": StringValue(strings.Repeat("y", 200)),
			"prompt_length":   IntValue(1234567890123),
			"terminal.type":   StringValue(strings.Repeat("t", 201)),
		},
	})
	if !kept {
		t.Fatal("user_prompt not kept")
	}
	got := decodeAttrObject(t, event.Attrs)
	want := map[string]any{
		"command_source":  strings.Repeat("a", 200),
		"delivery.mode":   strings.Repeat("m", 199),
		"app.version":     strings.Repeat("汉", 200),
		"prompt.id":       "",
		"agent_id":        "",
		"workflow.run_id": strings.Repeat("y", 200),
		"prompt_length":   float64(1234567890123),
		"terminal.type":   "",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("long attribute handling = %v, want %v", got, want)
	}

	point, kept := WhitelistPoint(MetricPoint{
		Name:    "claude_code.token.usage",
		StartAt: at,
		At:      at.Add(time.Minute),
		Value:   1,
		Attrs: map[string]AttributeValue{
			"model": StringValue(strings.Repeat("x", 201)),
			"type":  StringValue(strings.Repeat("u", 200)),
		},
	})
	if !kept {
		t.Fatal("token usage not kept")
	}
	pointAttrs := decodeAttrObject(t, point.Attrs)
	wantPoint := map[string]any{"model": "", "type": strings.Repeat("u", 200)}
	if !reflect.DeepEqual(pointAttrs, wantPoint) {
		t.Fatalf("long point attribute handling = %v, want %v", pointAttrs, wantPoint)
	}
	if point.AttrsHash != attrsHash(point.Attrs) {
		t.Fatalf("point AttrsHash = %q, want hash of filtered attrs", point.AttrsHash)
	}
}

func TestWhitelistCanonicalAttrsAndHash(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	first := map[string]AttributeValue{
		"type":          StringValue("input"),
		"model":         StringValue("claude-x"),
		"query_source":  StringValue("main"),
		"app.version":   StringValue("1.2.3"),
		"terminal.type": StringValue("xterm"),
		"user.id":       StringValue("SECRET"),
		"prompt.id":     StringValue("SECRET-event-only"),
	}
	second := map[string]AttributeValue{
		"terminal.type": StringValue("xterm"),
		"app.version":   StringValue("1.2.3"),
		"model":         StringValue("claude-x"),
		"query_source":  StringValue("main"),
		"type":          StringValue("input"),
	}
	point1 := mustWhitelistPoint(t, MetricPoint{Name: "claude_code.token.usage", StartAt: at, At: at, Value: 5, Attrs: first})
	point2 := mustWhitelistPoint(t, MetricPoint{Name: "claude_code.token.usage", StartAt: at, At: at, Value: 5, Attrs: second})
	if point1.Attrs != point2.Attrs || point1.AttrsHash != point2.AttrsHash {
		t.Fatalf("canonical attrs differ: %q/%q vs %q/%q", point1.Attrs, point1.AttrsHash, point2.Attrs, point2.AttrsHash)
	}
	if strings.Contains(point1.Attrs, "SECRET") {
		t.Fatalf("canonical attrs kept forbidden values: %s", point1.Attrs)
	}
	if point1.AttrsHash != attrsHash(point1.Attrs) {
		t.Fatalf("hash = %q, want %q", point1.AttrsHash, attrsHash(point1.Attrs))
	}

	empty := mustWhitelistPoint(t, MetricPoint{
		Name:    "claude_code.commit.count",
		StartAt: at,
		At:      at,
		Value:   1,
		Attrs: map[string]AttributeValue{
			"prompt.id":       StringValue("drop"),
			"agent_id":        StringValue("drop"),
			"parent_agent_id": StringValue("drop"),
			"workflow.run_id": StringValue("drop"),
			"devflow.session": StringValue("drop"),
		},
	})
	if empty.Attrs != "{}" {
		t.Fatalf("empty point attrs = %q, want {}", empty.Attrs)
	}
	emptySum := sha256.Sum256([]byte("{}"))
	if empty.AttrsHash != hex.EncodeToString(emptySum[:]) {
		t.Fatalf("empty point hash = %q, want %x", empty.AttrsHash, emptySum)
	}

	cases := []struct {
		attrs  map[string]AttributeValue
		want   string
		target string
	}{
		{
			attrs: map[string]AttributeValue{
				"tool_name":              StringValue("Bash"),
				"success":                BoolValue(false),
				"duration_ms":            DoubleValue(12.5),
				"tool_input_size_bytes":  IntValue(42),
				"tool_result_size_bytes": DoubleValue(100),
				"app.version":            StringValue("1.2.3"),
				"unknown.attribute":      StringValue("drop"),
			},
			want:   `{"app.version":"1.2.3","duration_ms":12.5,"success":false,"tool_input_size_bytes":42,"tool_name":"Bash","tool_result_size_bytes":100}`,
			target: "tool_result",
		},
		{
			attrs: map[string]AttributeValue{
				"tool_name": {Kind: ValueKind(255), Str: "drop"},
				"success":   BoolValue(true),
			},
			want:   `{"success":true}`,
			target: "tool_result",
		},
	}
	for _, tc := range cases {
		event := mustWhitelistEvent(t, LogRecord{Name: tc.target, Sequence: 1, At: at, Attrs: tc.attrs})
		if event.Attrs != tc.want {
			t.Fatalf("attrs = %q, want %q", event.Attrs, tc.want)
		}
	}
}
