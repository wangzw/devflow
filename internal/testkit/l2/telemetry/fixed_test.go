package telemetry

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/session"
	telemetrysvc "github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func telemetryTableNames(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	rows, err := db.Raw(`SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE 'telemetry_%' ORDER BY name`).Rows()
	if err != nil {
		t.Fatalf("list telemetry tables: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan telemetry table name: %v", err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating telemetry table names: %v", err)
	}
	return names
}

func telemetryCellText(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case []byte:
		return string(v)
	case time.Time:
		return v.UTC().Format(time.RFC3339Nano)
	default:
		return fmt.Sprint(v)
	}
}

func forEachTelemetryCell(t *testing.T, db *gorm.DB, table string, visit func(column, value string)) {
	t.Helper()
	rows, err := db.Raw(`SELECT * FROM "` + table + `"`).Rows()
	if err != nil {
		t.Fatalf("read telemetry table %s: %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatalf("read columns of %s: %v", table, err)
	}
	values := make([]any, len(columns))
	dest := make([]any, len(columns))
	for i := range values {
		dest[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			t.Fatalf("scan row of %s: %v", table, err)
		}
		for i, column := range columns {
			visit(column, telemetryCellText(values[i]))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate rows of %s: %v", table, err)
	}
}

func telemetryTableSnapshot(t *testing.T, db *gorm.DB, table string) []string {
	t.Helper()
	rows, err := db.Raw(`SELECT * FROM "` + table + `"`).Rows()
	if err != nil {
		t.Fatalf("read telemetry table %s: %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatalf("read columns of %s: %v", table, err)
	}
	values := make([]any, len(columns))
	dest := make([]any, len(columns))
	for i := range values {
		dest[i] = &values[i]
	}
	var out []string
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			t.Fatalf("scan row of %s: %v", table, err)
		}
		parts := make([]string, len(columns))
		for i, column := range columns {
			parts[i] = column + "=" + telemetryCellText(values[i])
		}
		out = append(out, strings.Join(parts, "\x1f"))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate rows of %s: %v", table, err)
	}
	sort.Strings(out)
	return out
}

func telemetryRowCount(t *testing.T, db *gorm.DB, table string) int64 {
	t.Helper()
	var count int64
	if err := db.Table(table).Count(&count).Error; err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}

func telemetryLastReceived(t *testing.T, h *testkit.Harness, id int64) time.Time {
	t.Helper()
	var received map[session.SessionID]time.Time
	svc := testkit.Resolve[telemetrysvc.Service](h)
	err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
		var err error
		received, err = svc.LastReceived(tx, []session.SessionID{session.SessionID(id)})
		return err
	})
	if err != nil {
		t.Fatalf("LastReceived: %v", err)
	}
	got, ok := received[session.SessionID(id)]
	if !ok {
		t.Fatalf("LastReceived has no entry for session %d: %v", id, received)
	}
	return got
}

func mergeAttrs(parts ...map[string]*commonv1.AnyValue) map[string]*commonv1.AnyValue {
	out := make(map[string]*commonv1.AnyValue)
	for _, part := range parts {
		for key, value := range part {
			out[key] = value
		}
	}
	return out
}

// TestTelemetrySavedContentExcludesSensitiveValues sends one batch carrying
// every documented Claude Code attribute, including prompts, replies,
// commands, tool inputs and outputs, cost, skill names, account, email, host
// and working directory, then scans every text field of every telemetry table.
func TestTelemetrySavedContentExcludesSensitiveValues(t *testing.T) {
	h := newTelemetryHarness(t)
	defer stopHarnessWithClock(t, h)
	h.Register("example/sensitive")
	h.Settle()
	session := h.Session("example/sensitive", "engineer-sensitive-scan")
	unit := ledgerCreateItems(t, session, []map[string]any{
		{"kind": "unit", "title": "Sensitive scan unit"},
	})[0]
	ledgerLinkAgent(t, session, unit, "agent", "agent-safe")
	flushTelemetry(t, h)
	key := session.Key()
	base := h.Clock().Now()
	at := base.Add(-time.Minute)

	const (
		secretPrompt         = "SECRET-prompt-9b01"
		secretResponse       = "SECRET-response-9b02"
		secretCommand        = "SECRET-command-9b03"
		secretToolInput      = "SECRET-tool-input-9b04"
		secretToolOutput     = "SECRET-tool-output-9b05"
		secretCost           = "SECRET-cost-9b06"
		secretSkill          = "SECRET-skill-9b07"
		secretAccount        = "SECRET-account-9b08"
		secretEmail          = "SECRET-email-9b09"
		secretOrg            = "SECRET-org-9b0a"
		secretHost           = "SECRET-host-9b0b"
		secretWorkdir        = "SECRET-workdir-9b0c"
		secretSessionID      = "SECRET-session-id-9b0d"
		secretPlugin         = "SECRET-plugin-9b0e"
		secretMarketplace    = "SECRET-marketplace-9b0f"
		secretWorkflow       = "SECRET-workflow-9b10"
		secretRequestBody    = "SECRET-request-body-9b11"
		secretResponseBody   = "SECRET-response-body-9b12"
		secretManaged        = "SECRET-managed-9b13"
		secretToolParam      = "SECRET-tool-param-9b14"
		secretError          = "SECRET-error-9b15"
		secretService        = "SECRET-service-9b16"
		secretCommandName    = "SECRET-command-name-9b17"
		secretHookName       = "SECRET-hook-name-9b18"
		secretServerName     = "SECRET-server-name-9b19"
		secretClientPlatform = "SECRET-platform-9b1b"
	)
	secrets := []string{
		key, secretPrompt, secretResponse, secretCommand, secretToolInput, secretToolOutput,
		secretCost, secretSkill, secretAccount, secretEmail, secretOrg, secretHost, secretWorkdir,
		secretSessionID, secretPlugin, secretMarketplace, secretWorkflow, secretRequestBody,
		secretResponseBody, secretManaged, secretToolParam, secretError, secretService,
		secretCommandName, secretHookName, secretServerName, secretClientPlatform,
	}

	resourceAttrs := map[string]*commonv1.AnyValue{
		"devflow.session":      anyString(key),
		"service.name":         anyString(secretService),
		"user.id":              anyString(secretAccount),
		"user.email":           anyString(secretEmail),
		"user.account_uuid":    anyString(secretAccount),
		"organization.id":      anyString(secretOrg),
		"session.id":           anyString(secretSessionID),
		"host.name":            anyString(secretHost),
		"host.arch":            anyString("x86_64"),
		"workspace.host_paths": anyString(secretWorkdir),
		"client.platform":      anyString(secretClientPlatform),
		"vcs.repo":             anyString(secretWorkdir),
		"ccr.session_id":       anyString(secretSessionID),
		"os.type":              anyString("linux"),
	}
	safeAttrs := map[string]*commonv1.AnyValue{
		"prompt_length":            anyInt(42),
		"delivery.mode":            anyString("typed"),
		"command_source":           anyString("user"),
		"response_length":          anyInt(128),
		"model":                    anyString("claude-test-model"),
		"request_id":               anyString("req-safe-1"),
		"tool_use_id":              anyString("toolu-safe-1"),
		"query_source":             anyString("user"),
		"tool_name":                anyString("Read"),
		"success":                  anyBool(true),
		"duration_ms":              anyDouble(25),
		"error_type":               anyString("none"),
		"decision_type":            anyString("user"),
		"decision_source":          anyString("user"),
		"tool_input_size_bytes":    anyInt(12),
		"tool_result_size_bytes":   anyInt(34),
		"mcp_server_scope":         anyString("user"),
		"ttft_ms":                  anyDouble(10),
		"input_tokens":             anyInt(100),
		"output_tokens":            anyInt(50),
		"cache_read_tokens":        anyInt(20),
		"cache_creation_tokens":    anyInt(10),
		"cache_creation_5m_tokens": anyInt(5),
		"cache_creation_1h_tokens": anyInt(5),
		"client_request_id":        anyString("client-req-safe-1"),
		"request_status":           anyString("ok"),
		"speed":                    anyString("standard"),
		"effort":                   anyString("medium"),
		"agent.name":               anyString("main"),
		"mcp_server.name":          anyString("mcp-safe"),
		"mcp_tool.name":            anyString("mcp-tool-safe"),
		"status_code":              anyInt(200),
		"attempt":                  anyInt(1),
		"server_fallback_hop":      anyInt(0),
		"has_category":             anyBool(true),
		"category":                 anyString("none"),
		"has_explanation":          anyBool(false),
		"total_attempts":           anyInt(3),
		"total_retry_duration_ms":  anyInt(500),
		"decision":                 anyString("accept"),
		"tool_source":              anyString("builtin"),
		"source":                   anyString("user"),
		"classifier_verdict":       anyString("allow"),
		"permission_mode":          anyString("default"),
		"from_mode":                anyString("default"),
		"to_mode":                  anyString("plan"),
		"trigger":                  anyString("user"),
		"pre_tokens":               anyInt(1000),
		"post_tokens":              anyInt(200),
		"precompute_reuse":         anyBool(false),
		"agent_type":               anyString("Explore"),
		"agent.source":             anyString("user"),
		"is_built_in":              anyBool(true),
		"is_async":                 anyBool(false),
		"total_tokens":             anyInt(500),
		"total_tool_uses":          anyInt(4),
		"final_model":              anyString("claude-test-model"),
		"model_swapped":            anyBool(false),
		"status":                   anyString("connected"),
		"transport_type":           anyString("stdio"),
		"server_scope":             anyString("user"),
		"error_code":               anyString("none"),
		"is_plugin":                anyBool(false),
		"error_name":               anyString("none"),
		"hook_event":               anyString("PreToolUse"),
		"num_hooks":                anyInt(1),
		"num_success":              anyInt(1),
		"num_blocking":             anyInt(0),
		"num_non_blocking_error":   anyInt(0),
		"num_cancelled":            anyInt(0),
		"total_duration_ms":        anyInt(30),
		"plugin.scope":             anyString("user"),
		"enabled_via":              anyString("cli"),
		"has_hooks":                anyBool(false),
		"has_mcp":                  anyBool(false),
		"action":                   anyString("login"),
		"start_type":               anyString("startup"),
		"type":                     anyString("input"),
		"language":                 anyString("go"),
		"app.version":              anyString("1.2.3"),
		"terminal.type":            anyString("xterm"),
		"prompt.id":                anyString("prompt-safe-1"),
		"agent_id":                 anyString("agent-safe"),
		"parent_agent_id":          anyString("parent-safe"),
		"workflow.run_id":          anyString("wf-safe"),
	}
	sensitiveAttrs := map[string]*commonv1.AnyValue{
		"prompt":               anyString(secretPrompt),
		"response":             anyString(secretResponse),
		"command":              anyString(secretCommand),
		"tool_input":           anyString(secretToolInput),
		"tool_output":          anyString(secretToolOutput),
		"tool_parameters":      anyString(secretToolParam),
		"tool_result":          anyString(secretToolOutput),
		"request_body":         anyString(secretRequestBody),
		"response_body":        anyString(secretResponseBody),
		"body":                 anyString(secretManaged),
		"content":              anyString(secretPrompt),
		"error":                anyString(secretError),
		"error_text":           anyString(secretError),
		"cost_usd":             anyString(secretCost),
		"cost_usd_micros":      anyString(secretCost),
		"skill.name":           anyString(secretSkill),
		"user.id":              anyString(secretAccount),
		"user.email":           anyString(secretEmail),
		"user.account_uuid":    anyString(secretAccount),
		"organization.id":      anyString(secretOrg),
		"session.id":           anyString(secretSessionID),
		"ccr.session_id":       anyString(secretSessionID),
		"host.name":            anyString(secretHost),
		"workspace.host_paths": anyString(secretWorkdir),
		"client.platform":      anyString(secretClientPlatform),
		"vcs.repo":             anyString(secretWorkdir),
		"plugin.name":          anyString(secretPlugin),
		"marketplace.name":     anyString(secretMarketplace),
		"plugin_id_hash":       anyString(secretPlugin),
		"command_name":         anyString(secretCommandName),
		"hook_name":            anyString(secretHookName),
		"server_name":          anyString(secretServerName),
		"workflow.name":        anyString(secretWorkflow),
	}

	eventNames := []string{
		"user_prompt", "assistant_response", "tool_result", "api_request", "api_error",
		"api_refusal", "api_retries_exhausted", "tool_decision", "permission_mode_changed",
		"compaction", "subagent_completed", "mcp_server_connection", "internal_error",
		"hook_execution_start", "hook_execution_complete", "plugin_loaded", "auth",
		"api_request_body", "api_response_body", "managed_settings_resolved", "skill_activated",
		"safety_event",
	}
	var records []*logsv1.LogRecord
	sequence := int64(0)
	for _, name := range eventNames {
		sequence++
		records = append(records, logRecord(name, sequence, at, mergeAttrs(safeAttrs, sensitiveAttrs)))
	}
	logs := logsBody(t, resourceLogs(resourceAttrs, records...))

	metrics := []*metricSpec{
		{"claude_code.session.count", 1, "startup"},
		{"claude_code.lines_of_code.count", 8, "added"},
		{"claude_code.pull_request.count", 1, ""},
		{"claude_code.commit.count", 2, ""},
		{"claude_code.token.usage", 100, "input"},
		{"claude_code.code_edit_tool.decision", 1, "accept"},
		{"claude_code.active_time.total", 30, "user"},
		{"claude_code.cost.usage", 0.42, "cost"},
		{"claude_code.skill.usage", 1, "skill"},
	}
	metricAttrs := mergeAttrs(safeAttrs, sensitiveAttrs)
	builtMetrics := make([]*metricsv1.Metric, 0, len(metrics))
	for i, spec := range metrics {
		attrs := mergeAttrs(metricAttrs)
		if spec.kind != "" {
			attrs["type"] = anyString(spec.kind)
		}
		pointAt := at.Add(time.Duration(i) * time.Second)
		builtMetrics = append(builtMetrics, gaugeMetric(spec.name, numberDataPoint(pointAt, pointAt, spec.value, attrs)))
	}
	metricsPayload := metricsBody(t, resourceMetrics(resourceAttrs, builtMetrics...))

	if result := session.Export("logs", logs, false); result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
		t.Fatalf("logs export = %+v, want 200 without partial success", result)
	}
	if result := session.Export("metrics", metricsPayload, false); result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
		t.Fatalf("metrics export = %+v, want 200 without partial success", result)
	}
	flushTelemetryUntil(t, h, "sensitive-scan telemetry written", func() bool {
		return telemetryRowCount(t, h.DB(), "telemetry_events") > 0 &&
			telemetryRowCount(t, h.DB(), "telemetry_points") > 0 &&
			telemetryRowCount(t, h.DB(), "telemetry_daily") > 0 &&
			telemetryRowCount(t, h.DB(), "telemetry_daily_tokens") > 0 &&
			telemetryRowCount(t, h.DB(), "telemetry_daily_tools") > 0 &&
			telemetryRowCount(t, h.DB(), "telemetry_sessions") > 0 &&
			telemetryRowCount(t, h.DB(), "telemetry_drops") > 0 &&
			telemetryRowCount(t, h.DB(), "telemetry_agents") > 0 &&
			telemetryRowCount(t, h.DB(), "telemetry_link_tokens") > 0 &&
			telemetryRowCount(t, h.DB(), "telemetry_daily_split") > 0
	})

	tables := telemetryTableNames(t, h.DB())
	required := []string{
		"telemetry_events", "telemetry_points", "telemetry_daily", "telemetry_daily_tokens",
		"telemetry_daily_tools", "telemetry_sessions", "telemetry_drops", "telemetry_runs", "telemetry_state",
		"telemetry_agents", "telemetry_link_tokens", "telemetry_daily_split", "telemetry_minutes",
	}
	for _, table := range required {
		found := false
		for _, got := range tables {
			if got == table {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("telemetry tables %v do not include %s", tables, table)
		}
		if count := telemetryRowCount(t, h.DB(), table); count == 0 {
			t.Errorf("telemetry table %s is empty; scan would not cover its text fields", table)
		}
	}
	for _, table := range tables {
		forEachTelemetryCell(t, h.DB(), table, func(column, value string) {
			for _, secret := range secrets {
				if strings.Contains(value, secret) {
					t.Errorf("%s.%s contains sensitive value %q: %q", table, column, secret, value)
				}
			}
		})
	}
}

type metricSpec struct {
	name  string
	value float64
	kind  string
}

func cleanupStateRetention(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var retention int64
	if err := db.Raw(`SELECT last_retention FROM telemetry_state LIMIT 1`).Scan(&retention).Error; err != nil {
		t.Fatalf("read cleanup retention: %v", err)
	}
	return retention
}

func countExpiredEvents(t *testing.T, db *gorm.DB, cutoff time.Time) int64 {
	t.Helper()
	var count int64
	if err := db.Raw(`SELECT COUNT(*) FROM telemetry_events WHERE at < ?`, cutoff).Scan(&count).Error; err != nil {
		t.Fatalf("count expired events: %v", err)
	}
	return count
}

func countExpiredPoints(t *testing.T, db *gorm.DB, cutoff time.Time) int64 {
	t.Helper()
	var count int64
	if err := db.Raw(`SELECT COUNT(*) FROM telemetry_points WHERE at < ?`, cutoff).Scan(&count).Error; err != nil {
		t.Fatalf("count expired points: %v", err)
	}
	return count
}

// TestTelemetryRetentionChangeCleansOnRestart changes retention from the
// default to 30 days, restarts, and checks that startup cleanup runs
// immediately, deletes raw telemetry older than 30 days in batches of at most
// 1000 rows, and leaves summaries and LastReceived unchanged.
func TestTelemetryRetentionChangeCleansOnRestart(t *testing.T) {
	probe := &cleanupDeleteProbe{}
	h := newTelemetryHarness(t, testkit.WithPlugins(probe.Plugin()))
	defer stopHarnessWithClock(t, h)
	h.WaitFor("initial cleanup state", func() bool {
		return telemetryRowCount(t, h.DB(), "telemetry_state") == 1
	})
	if got := cleanupStateRetention(t, h.DB()); got != int64((2160*time.Hour)/time.Second) {
		t.Fatalf("initial cleanup retention = %d, want %d", got, int64((2160*time.Hour)/time.Second))
	}

	session := h.Session("", "engineer-retention-change")
	sessionID := sessionIDByName(t, h.DB(), "engineer-retention-change")
	base := h.Clock().Now()
	oldAt := base.AddDate(0, 0, -100)
	expiredAt := base.AddDate(0, 0, -31)
	keptAt := base.AddDate(0, 0, -29)
	recentAt := base

	const (
		oldEvents     = 10
		expiredEvents = 1050
		keptEvents    = 5
		recentEvents  = 2
		oldPoints     = 3
		expiredPoints = 5
		keptPoints    = 2
		recentPoints  = 2
	)
	totalEvents := oldEvents + expiredEvents + keptEvents + recentEvents
	totalPoints := oldPoints + expiredPoints + keptPoints + recentPoints

	var records []*logsv1.LogRecord
	sequence := int64(0)
	addEvents := func(count int, at time.Time, agentID string) {
		for i := 0; i < count; i++ {
			sequence++
			records = append(records, logRecord("user_prompt", sequence, at, map[string]*commonv1.AnyValue{
				"prompt_length": anyInt(10),
				"agent_id":      anyString(agentID),
			}))
		}
	}
	addEvents(oldEvents, oldAt, "agent-old")
	addEvents(expiredEvents, expiredAt, "agent-expired")
	addEvents(keptEvents, keptAt, "agent-kept")
	addEvents(recentEvents, recentAt, "agent-recent")

	var points []*metricsv1.NumberDataPoint
	pointAt := func(at time.Time, index int) *metricsv1.NumberDataPoint {
		ts := at.Add(time.Duration(index) * time.Minute)
		return numberDataPoint(ts, ts, 1, nil)
	}
	offset := 0
	for _, group := range []struct {
		count int
		at    time.Time
	}{
		{oldPoints, oldAt},
		{expiredPoints, expiredAt},
		{keptPoints, keptAt},
		{recentPoints, recentAt},
	} {
		for i := 0; i < group.count; i++ {
			points = append(points, pointAt(group.at, offset))
			offset++
		}
	}

	if result := session.Export("logs", logsBody(t, resourceLogs(nil, records...)), false); result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
		t.Fatalf("logs export = %+v, want 200 without partial success", result)
	}
	if result := session.Export("metrics", metricsBody(t, resourceMetrics(nil, gaugeMetric("claude_code.commit.count", points...))), false); result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
		t.Fatalf("metrics export = %+v, want 200 without partial success", result)
	}
	flushTelemetryUntil(t, h, "seeded telemetry written", func() bool {
		return telemetryRowCount(t, h.DB(), "telemetry_events") == int64(totalEvents) &&
			telemetryRowCount(t, h.DB(), "telemetry_points") == int64(totalPoints) &&
			telemetryRowCount(t, h.DB(), "telemetry_daily") > 0
	})

	summaryTables := []string{
		"telemetry_daily", "telemetry_daily_tokens", "telemetry_daily_tools",
		"telemetry_sessions", "telemetry_drops", "telemetry_agents",
		"telemetry_link_tokens", "telemetry_daily_split",
	}
	before := make(map[string][]string, len(summaryTables))
	for _, table := range summaryTables {
		before[table] = telemetryTableSnapshot(t, h.DB(), table)
	}
	lastBefore := telemetryLastReceived(t, h, sessionID)

	h.Restart(testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
		c.Telemetry.Retention = 30 * 24 * time.Hour
	}))

	h.Settle()
	remainingImmediate := telemetryRowCount(t, h.DB(), "telemetry_events")
	if remainingImmediate >= int64(totalEvents) {
		t.Fatalf("startup cleanup deleted no events before any clock advance: %d events remain", remainingImmediate)
	}
	cleanupDone := func() bool {
		return cleanupStateRetention(t, h.DB()) == int64((30*24*time.Hour)/time.Second) &&
			telemetryRowCount(t, h.DB(), "telemetry_events") == keptEvents+recentEvents &&
			telemetryRowCount(t, h.DB(), "telemetry_points") == keptPoints+recentPoints
	}
	deadline := time.Now().Add(30 * time.Second)
	for !cleanupDone() {
		if time.Now().After(deadline) {
			t.Fatalf("cleanup after restart did not finish; state retention %d events %d points %d",
				cleanupStateRetention(t, h.DB()),
				telemetryRowCount(t, h.DB(), "telemetry_events"),
				telemetryRowCount(t, h.DB(), "telemetry_points"))
		}
		h.Clock().Advance(100 * time.Millisecond)
		h.Settle()
		time.Sleep(10 * time.Millisecond)
	}
	if elapsed := h.Clock().Now().Sub(base); elapsed >= time.Hour {
		t.Fatalf("cleanup waited %s instead of running at startup", elapsed)
	}

	cutoff := h.Clock().Now().Add(-30 * 24 * time.Hour)
	if expired := countExpiredEvents(t, h.DB(), cutoff); expired != 0 {
		t.Errorf("expired events after cleanup = %d, want 0", expired)
	}
	if expired := countExpiredPoints(t, h.DB(), cutoff); expired != 0 {
		t.Errorf("expired points after cleanup = %d, want 0", expired)
	}
	events := telemetryEvents(t, h.DB(), 0)
	if len(events) != keptEvents+recentEvents {
		t.Fatalf("remaining events = %d, want %d", len(events), keptEvents+recentEvents)
	}
	for _, event := range events {
		if event.At.Before(cutoff) {
			t.Errorf("expired event survived: %+v (cutoff %v)", event, cutoff)
		}
	}

	for _, table := range summaryTables {
		after := telemetryTableSnapshot(t, h.DB(), table)
		if !reflect.DeepEqual(after, before[table]) {
			t.Errorf("%s changed by cleanup:\nbefore %v\nafter  %v", table, before[table], after)
		}
	}
	if lastAfter := telemetryLastReceived(t, h, sessionID); !lastAfter.Equal(lastBefore) {
		t.Errorf("LastReceived after cleanup = %v, want %v", lastAfter, lastBefore)
	}

	deletes := probe.Rows()
	if len(deletes) == 0 {
		t.Fatal("cleanup issued no telemetry DELETE statements")
	}
	sawThousand := false
	for _, rows := range deletes {
		if rows > 1000 {
			t.Errorf("one cleanup DELETE removed %d rows, want at most 1000", rows)
		}
		if rows == 1000 {
			sawThousand = true
		}
	}
	if !sawThousand {
		t.Errorf("cleanup deletes = %v, want a full batch of 1000 rows", deletes)
	}
}

// TestTelemetryFirstWriteFailureThenConcurrentRequestsCreateOneRun checks that
// a failed first write for a new key leaves no run, and that concurrent
// requests arriving afterwards still create exactly one run holding all of
// their telemetry.
func TestTelemetryFirstWriteFailureThenConcurrentRequestsCreateOneRun(t *testing.T) {
	fault := dbtest.NewWriteFault()
	h := newTelemetryHarness(t, testkit.WithPlugins(fault.Plugin()))
	defer stopHarnessWithClock(t, h)
	base := h.Clock().Now()
	at := base.Add(-time.Minute)

	ghost := h.Connect("first-write-failure-key")
	if result := ghost.Export("logs", userPromptLogs(t, 3, 1, at), false); result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
		t.Fatalf("first export = %+v, want 200 without partial success", result)
	}
	ghost.Do(t, "session.register", map[string]any{
		"name":     "engineer-first-write",
		"takeover": true,
	}, nil)
	fault.Arm(1)
	flushTelemetry(t, h)
	h.WaitFor("first write failure", fault.Fired)
	if runs := telemetryRunCount(t, h); runs != 0 {
		t.Fatalf("failed first write left %d runs, want 0", runs)
	}
	if events := telemetryEvents(t, h.DB(), 0); len(events) != 0 {
		t.Fatalf("failed first write left events: %+v", events)
	}

	const (
		requests   = 12
		perRequest = 20
	)
	results := make([]testkit.ExportResult, requests)
	var wg sync.WaitGroup
	for i := 0; i < requests; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = ghost.Export("logs", userPromptLogs(t, perRequest, int64(1000+i*perRequest), at), false)
		}(i)
	}
	wg.Wait()
	for i, result := range results {
		if result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
			t.Fatalf("concurrent export %d = %+v, want 200 without partial success", i, result)
		}
	}
	flushTelemetryUntil(t, h, "concurrent telemetry written", func() bool {
		return telemetryRowCount(t, h.DB(), "telemetry_events") == int64(requests*perRequest)
	})

	var runs []struct {
		ID        int64
		SessionID int64
	}
	if err := h.DB().Raw(`SELECT id, session_id FROM telemetry_runs`).Scan(&runs).Error; err != nil {
		t.Fatalf("read telemetry runs: %v", err)
	}
	sessionID := sessionIDByName(t, h.DB(), "engineer-first-write")
	if len(runs) != 1 || runs[0].SessionID != sessionID {
		t.Fatalf("runs = %+v, want one run for session %d", runs, sessionID)
	}
	events := telemetryEvents(t, h.DB(), sessionID)
	if len(events) != requests*perRequest {
		t.Fatalf("stored events = %d, want %d", len(events), requests*perRequest)
	}
	for _, event := range events {
		if event.RunID != runs[0].ID || event.SessionID != sessionID {
			t.Errorf("event = %+v, want run %d session %d", event, runs[0].ID, sessionID)
		}
	}
	if got := telemetryDropCounts(t, h.DB())["write-failed"]; got != 3 {
		t.Fatalf("write-failed drops = %d, want 3", got)
	}
}

// TestTelemetryContinuousWriteFailureKeepsSessionRegistration keeps telemetry
// writes failing while sessions register and query notifications, then checks
// that every registration succeeded and all telemetry was counted as
// write-failed.
func TestTelemetryContinuousWriteFailureKeepsSessionRegistration(t *testing.T) {
	fault := &telemetryWriteFault{}
	h := newTelemetryHarness(t, testkit.WithPlugins(fault.Plugin()))
	t.Cleanup(func() { fault.SetActive(false) })
	defer stopHarnessWithClock(t, h)
	fault.SetActive(true)

	base := h.Clock().Now()
	at := base.Add(-time.Minute)
	names := []string{"engineer-write-fail-sender"}
	sender := h.Session("", names[0])
	totalRecords := 0
	const rounds = 4
	for round := 0; round < rounds; round++ {
		result := sender.Export("logs", userPromptLogs(t, 5, int64(round*10+1), at), false)
		if result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
			t.Fatalf("round %d export = %+v, want 200 without partial success", round, result)
		}
		totalRecords += 5
		flushTelemetry(t, h)
		if runs := telemetryRunCount(t, h); runs != 0 {
			t.Fatalf("round %d left %d runs despite failing telemetry writes", round, runs)
		}
		if events := telemetryEvents(t, h.DB(), 0); len(events) != 0 {
			t.Fatalf("round %d left events despite failing telemetry writes: %+v", round, events)
		}

		name := fmt.Sprintf("engineer-write-fail-%d", round)
		names = append(names, name)
		sender = h.Session("", name)
		_ = sender.Notifications(0)
	}
	var registered int64
	if err := h.DB().Raw(`SELECT COUNT(*) FROM sessions WHERE name IN ?`, names).Scan(&registered).Error; err != nil {
		t.Fatalf("count registered sessions: %v", err)
	}
	if registered != int64(len(names)) {
		t.Fatalf("registered sessions = %d, want %d (%v)", registered, len(names), names)
	}

	fault.SetActive(false)
	flushTelemetryUntil(t, h, "write-failed drops persisted", func() bool {
		return telemetryDropCounts(t, h.DB())["write-failed"] == int64(totalRecords)
	})
	if runs := telemetryRunCount(t, h); runs != 0 {
		t.Errorf("runs after recovery = %d, want 0", runs)
	}
	if events := telemetryEvents(t, h.DB(), 0); len(events) != 0 {
		t.Errorf("events stored while writes failed: %+v", events)
	}
	if points := telemetryRowCount(t, h.DB(), "telemetry_points"); points != 0 {
		t.Errorf("points stored while writes failed: %d", points)
	}
}
