package telemetry

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

const maxAttributeStringLength = 200

type attrSet map[string]struct{}

func set(names ...string) attrSet {
	out := make(attrSet, len(names))
	for _, name := range names {
		out[name] = struct{}{}
	}
	return out
}

var (
	commonEventAttrs = set(
		"app.version",
		"terminal.type",
		"prompt.id",
		"agent_id",
		"parent_agent_id",
		"workflow.run_id",
	)
	commonPointAttrs = set(
		"app.version",
		"terminal.type",
	)

	eventAttrs = map[string]attrSet{
		"user_prompt": set(
			"prompt_length",
			"delivery.mode",
			"command_source",
		),
		"assistant_response": set(
			"response_length",
			"model",
			"request_id",
			"tool_use_id",
			"query_source",
		),
		"tool_result": set(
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
		),
		"api_request": set(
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
		),
		"api_error": set(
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
		),
		"api_refusal": set(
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
		),
		"api_retries_exhausted": set(
			"model",
			"status_code",
			"total_attempts",
			"total_retry_duration_ms",
			"speed",
		),
		"tool_decision": set(
			"tool_name",
			"tool_use_id",
			"request_id",
			"decision",
			"tool_source",
			"source",
			"classifier_verdict",
			"permission_mode",
		),
		"permission_mode_changed": set(
			"from_mode",
			"to_mode",
			"trigger",
		),
		"compaction": set(
			"trigger",
			"success",
			"duration_ms",
			"pre_tokens",
			"post_tokens",
			"precompute_reuse",
		),
		"subagent_completed": set(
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
		),
		"mcp_server_connection": set(
			"status",
			"transport_type",
			"server_scope",
			"duration_ms",
			"error_code",
			"is_plugin",
		),
		"internal_error": set(
			"error_name",
			"error_code",
		),
		"hook_execution_start": set(
			"hook_event",
			"num_hooks",
		),
		"hook_execution_complete": set(
			"hook_event",
			"num_hooks",
			"num_success",
			"num_blocking",
			"num_non_blocking_error",
			"num_cancelled",
			"total_duration_ms",
		),
		"plugin_loaded": set(
			"plugin.scope",
			"enabled_via",
			"has_hooks",
			"has_mcp",
		),
		"auth": set(
			"action",
			"success",
		),
	}

	metricAttrs = map[string]attrSet{
		"claude_code.session.count": set(
			"start_type",
		),
		"claude_code.lines_of_code.count": set(
			"type",
			"model",
		),
		"claude_code.pull_request.count": set(),
		"claude_code.commit.count":       set(),
		"claude_code.token.usage": set(
			"type",
			"model",
			"query_source",
			"speed",
			"effort",
			"agent.name",
			"mcp_server.name",
			"mcp_tool.name",
		),
		"claude_code.code_edit_tool.decision": set(
			"tool_name",
			"decision",
			"source",
			"language",
		),
		"claude_code.active_time.total": set(
			"type",
		),
	}

	deniedAttrs = set(
		"devflow.session",
		"event.name",
		"event.timestamp",
		"event.sequence",
		"cost_usd",
		"cost_usd_micros",
		"skill.name",
		"organization.id",
		"session.id",
		"workspace.host_paths",
		"client.platform",
		"plugin.name",
		"marketplace.name",
		"plugin_id_hash",
		"command_name",
		"hook_name",
		"server_name",
		"workflow.name",
		"prompt",
		"response",
		"tool_input",
		"tool_output",
		"tool_parameters",
		"tool_result",
		"request_body",
		"response_body",
		"body",
		"command",
		"content",
		"error",
		"error_text",
	)
	deniedAttrPrefixes = []string{
		"user.",
		"ccr.",
		"host.",
		"vcs.",
	}
)

// WhitelistEvent converts one parsed OTLP log record to an Event. It returns
// false when the event name is not kept. Unlisted attributes and non-finite
// floating-point attributes are dropped, and string values longer than 200
// characters become empty.
func WhitelistEvent(record LogRecord) (Event, bool) {
	allowed, ok := eventAttrs[record.Name]
	if !ok {
		return Event{}, false
	}
	attrs, err := whitelistAttrs(record.Attrs, allowed, commonEventAttrs)
	if err != nil {
		return Event{}, false
	}
	return Event{
		Name:     record.Name,
		Sequence: record.Sequence,
		At:       normalizeTime(record.At),
		Attrs:    attrs,
	}, true
}

// WhitelistPoint converts one parsed OTLP metric data point to a Point. It
// returns false when the metric name is not kept or the value is NaN or
// infinite. Unlisted attributes and non-finite floating-point attributes are
// dropped, and string values longer than 200 characters become empty.
func WhitelistPoint(record MetricPoint) (Point, bool) {
	allowed, ok := metricAttrs[record.Name]
	if !ok || !isFinite(record.Value) {
		return Point{}, false
	}
	attrs, err := whitelistAttrs(record.Attrs, allowed, commonPointAttrs)
	if err != nil {
		return Point{}, false
	}
	return Point{
		Metric:    record.Name,
		StartAt:   normalizeTime(record.StartAt),
		At:        normalizeTime(record.At),
		Value:     record.Value,
		Attrs:     attrs,
		AttrsHash: attrsHash(attrs),
	}, true
}

func whitelistAttrs(attrs map[string]AttributeValue, specific, common attrSet) (string, error) {
	kept := make(map[string]any)
	for name, value := range attrs {
		if isDeniedAttr(name) {
			continue
		}
		if _, ok := specific[name]; !ok {
			if _, ok = common[name]; !ok {
				continue
			}
		}
		if value.Kind == ValueString && utf8.RuneCountInString(value.Str) > maxAttributeStringLength {
			value.Str = ""
		}
		encoded, ok := attrJSONValue(value)
		if !ok {
			continue
		}
		kept[name] = encoded
	}
	raw, err := json.Marshal(kept)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func isDeniedAttr(name string) bool {
	if _, ok := deniedAttrs[name]; ok {
		return true
	}
	for _, prefix := range deniedAttrPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func attrJSONValue(value AttributeValue) (any, bool) {
	switch value.Kind {
	case ValueString:
		return value.Str, true
	case ValueBool:
		return value.Bool, true
	case ValueInt:
		return value.Int, true
	case ValueDouble:
		if !isFinite(value.Double) {
			return nil, false
		}
		return value.Double, true
	default:
		return nil, false
	}
}

func isFinite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func attrsHash(attrs string) string {
	sum := sha256.Sum256([]byte(attrs))
	return hex.EncodeToString(sum[:])
}

func normalizeTime(t time.Time) time.Time {
	return t.UTC().Round(0)
}
