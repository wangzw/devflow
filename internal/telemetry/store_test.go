package telemetry

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func rowCount(t testing.TB, handle *gorm.DB, table string) int64 {
	t.Helper()
	var count int64
	if err := handle.Table(table).Count(&count).Error; err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}

func readRuns(t testing.TB, handle *gorm.DB) []runRow {
	t.Helper()
	rows := make([]runRow, 0)
	if err := handle.Table("telemetry_runs").Order("id").Find(&rows).Error; err != nil {
		t.Fatalf("read runs: %v", err)
	}
	return rows
}

func readEvents(t testing.TB, handle *gorm.DB) []eventRow {
	t.Helper()
	rows := make([]eventRow, 0)
	if err := handle.Table("telemetry_events").Order("id").Find(&rows).Error; err != nil {
		t.Fatalf("read events: %v", err)
	}
	return rows
}

func readPoints(t testing.TB, handle *gorm.DB) []pointRow {
	t.Helper()
	rows := make([]pointRow, 0)
	if err := handle.Table("telemetry_points").Order("id").Find(&rows).Error; err != nil {
		t.Fatalf("read points: %v", err)
	}
	return rows
}

func readDaily(t testing.TB, handle *gorm.DB) []dailyRow {
	t.Helper()
	rows := make([]dailyRow, 0)
	if err := handle.Table("telemetry_daily").Order("session_id, day").Find(&rows).Error; err != nil {
		t.Fatalf("read daily: %v", err)
	}
	return rows
}

func readTokens(t testing.TB, handle *gorm.DB) []dailyTokenRow {
	t.Helper()
	rows := make([]dailyTokenRow, 0)
	if err := handle.Table("telemetry_daily_tokens").Order("session_id, day, model, \"type\"").Find(&rows).Error; err != nil {
		t.Fatalf("read daily tokens: %v", err)
	}
	return rows
}

func readTools(t testing.TB, handle *gorm.DB) []dailyToolRow {
	t.Helper()
	rows := make([]dailyToolRow, 0)
	if err := handle.Table("telemetry_daily_tools").Order("session_id, day, tool_name").Find(&rows).Error; err != nil {
		t.Fatalf("read daily tools: %v", err)
	}
	return rows
}

func readSessions(t testing.TB, handle *gorm.DB) []telemetrySessionRow {
	t.Helper()
	rows := make([]telemetrySessionRow, 0)
	if err := handle.Table("telemetry_sessions").Order("session_id").Find(&rows).Error; err != nil {
		t.Fatalf("read sessions: %v", err)
	}
	return rows
}

func readDrops(t testing.TB, handle *gorm.DB) []dropRow {
	t.Helper()
	rows := make([]dropRow, 0)
	if err := handle.Table("telemetry_drops").Order("day, reason").Find(&rows).Error; err != nil {
		t.Fatalf("read drops: %v", err)
	}
	return rows
}

func readMinutes(t testing.TB, handle *gorm.DB) []minuteRow {
	t.Helper()
	rows := make([]minuteRow, 0)
	if err := handle.Table("telemetry_minutes").Order("session_id, minute").Find(&rows).Error; err != nil {
		t.Fatalf("read minutes: %v", err)
	}
	return rows
}

func sortMinuteRows(rows []minuteRow) {
	slices.SortFunc(rows, func(a, b minuteRow) int {
		if c := cmp.Compare(a.SessionID, b.SessionID); c != 0 {
			return c
		}
		return cmp.Compare(a.Minute, b.Minute)
	})
}

// requireMinuteRows compares minute rows column by column, allowing
// active_seconds to differ by the rounding of a different summation order.
func requireMinuteRows(t testing.TB, label string, got, want []minuteRow) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s minute rows = %d %+v, want %d %+v", label, len(got), got, len(want), want)
	}
	for i := range want {
		g, w := got[i], want[i]
		activeClose := math.Abs(g.ActiveSeconds-w.ActiveSeconds) <= 1e-12*math.Max(1, math.Abs(w.ActiveSeconds))
		g.ActiveSeconds, w.ActiveSeconds = 0, 0
		if g != w || !activeClose {
			t.Errorf("%s minute row %d = %+v (active %v), want %+v (active %v)",
				label, i, g, got[i].ActiveSeconds, w, want[i].ActiveSeconds)
		}
	}
}

func requireEmptyTelemetry(t testing.TB, handle *gorm.DB) {
	t.Helper()
	for _, table := range []string{
		"telemetry_runs",
		"telemetry_events",
		"telemetry_points",
		"telemetry_daily",
		"telemetry_daily_tokens",
		"telemetry_daily_tools",
		"telemetry_sessions",
		"telemetry_drops",
		"telemetry_minutes",
	} {
		if count := rowCount(t, handle, table); count != 0 {
			t.Fatalf("%s has %d rows, want 0", table, count)
		}
	}
}

func TestStoreBatchSummaries(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local)
	day := base.Format("2006-01-02")
	at := func(minutes int) time.Time { return base.Add(time.Duration(minutes) * time.Minute) }
	received := func(seconds int) time.Time { return base.Add(time.Duration(seconds) * time.Second) }

	events := []BatchEvent{
		makeBatchEvent(t, "key-1", 1, received(300), "user_prompt", 1, at(1), map[string]AttributeValue{
			"prompt_length":  IntValue(12),
			"delivery.mode":  StringValue("typed"),
			"command_source": StringValue("user"),
			"prompt":         StringValue("SECRET prompt text"),
		}),
		makeBatchEvent(t, "key-1", 1, received(301), "assistant_response", 2, at(2), map[string]AttributeValue{
			"response_length": IntValue(34),
			"model":           StringValue("claude-x"),
			"prompt":          StringValue("SECRET response text"),
		}),
		makeBatchEvent(t, "key-1", 1, received(302), "tool_result", 3, at(3), map[string]AttributeValue{
			"tool_name":             StringValue("Read"),
			"success":               BoolValue(true),
			"duration_ms":           DoubleValue(100.5),
			"tool_input_size_bytes": IntValue(10),
		}),
		makeBatchEvent(t, "key-1", 1, received(303), "tool_result", 4, at(4), map[string]AttributeValue{
			"tool_name":   StringValue("Bash"),
			"success":     BoolValue(false),
			"duration_ms": DoubleValue(250),
			"error_type":  StringValue("permission"),
		}),
		makeBatchEvent(t, "key-1", 1, received(304), "tool_result", 5, at(5), map[string]AttributeValue{
			"tool_name":   StringValue("Read"),
			"success":     BoolValue(true),
			"duration_ms": DoubleValue(49.5),
		}),
		makeBatchEvent(t, "key-1", 1, received(305), "api_request", 6, at(6), map[string]AttributeValue{
			"model":          StringValue("claude-x"),
			"duration_ms":    DoubleValue(1200),
			"input_tokens":   IntValue(9000),
			"output_tokens":  IntValue(600),
			"request_status": StringValue("ok"),
		}),
		makeBatchEvent(t, "key-1", 1, received(306), "api_error", 7, at(7), map[string]AttributeValue{
			"model":       StringValue("claude-x"),
			"status_code": IntValue(500),
			"duration_ms": DoubleValue(300),
		}),
		makeBatchEvent(t, "key-1", 1, received(307), "api_refusal", 8, at(8), map[string]AttributeValue{
			"model":           StringValue("claude-x"),
			"request_id":      StringValue("req-1"),
			"has_category":    BoolValue(true),
			"category":        StringValue("policy"),
			"has_explanation": BoolValue(false),
		}),
		makeBatchEvent(t, "key-1", 1, received(308), "api_retries_exhausted", 9, at(9), map[string]AttributeValue{
			"model":                   StringValue("claude-x"),
			"status_code":             IntValue(529),
			"total_attempts":          IntValue(5),
			"total_retry_duration_ms": DoubleValue(4000),
		}),
		makeBatchEvent(t, "key-1", 1, received(309), "tool_decision", 10, at(10), map[string]AttributeValue{
			"tool_name": StringValue("Edit"),
			"decision":  StringValue("accept"),
			"source":    StringValue("user"),
		}),
		makeBatchEvent(t, "key-1", 1, received(310), "tool_decision", 11, at(11), map[string]AttributeValue{
			"tool_name": StringValue("Bash"),
			"decision":  StringValue("reject"),
			"source":    StringValue("user"),
		}),
		makeBatchEvent(t, "key-1", 1, received(311), "compaction", 12, at(12), map[string]AttributeValue{
			"trigger":     StringValue("auto"),
			"success":     BoolValue(true),
			"pre_tokens":  IntValue(1000),
			"post_tokens": IntValue(200),
			"duration_ms": DoubleValue(150),
		}),
		makeBatchEvent(t, "key-1", 1, received(312), "subagent_completed", 13, at(13), map[string]AttributeValue{
			"agent_type":      StringValue("Explore"),
			"duration_ms":     DoubleValue(5000),
			"total_tokens":    IntValue(700),
			"total_tool_uses": IntValue(4),
		}),
		makeBatchEvent(t, "key-1", 1, received(313), "permission_mode_changed", 14, at(14), map[string]AttributeValue{
			"from_mode": StringValue("plan"),
			"to_mode":   StringValue("acceptEdits"),
			"trigger":   StringValue("user"),
		}),
	}
	points := []BatchPoint{
		makeBatchPoint(t, "key-1", 1, received(400), "claude_code.session.count", at(15), at(20), 1, map[string]AttributeValue{
			"start_type": StringValue("startup"),
		}),
		makeBatchPoint(t, "key-1", 1, received(401), "claude_code.active_time.total", at(15), at(21), 30.5, map[string]AttributeValue{
			"type": StringValue("user"),
		}),
		makeBatchPoint(t, "key-1", 1, received(402), "claude_code.active_time.total", at(15), at(22), 12.25, map[string]AttributeValue{
			"type": StringValue("cli"),
		}),
		makeBatchPoint(t, "key-1", 1, received(403), "claude_code.lines_of_code.count", at(15), at(23), 8, map[string]AttributeValue{
			"type":  StringValue("added"),
			"model": StringValue("claude-x"),
		}),
		makeBatchPoint(t, "key-1", 1, received(404), "claude_code.lines_of_code.count", at(15), at(24), 3, map[string]AttributeValue{
			"type":  StringValue("removed"),
			"model": StringValue("claude-x"),
		}),
		makeBatchPoint(t, "key-1", 1, received(405), "claude_code.commit.count", at(15), at(25), 2, map[string]AttributeValue{
			"app.version": StringValue("1.2.3"),
		}),
		makeBatchPoint(t, "key-1", 1, received(406), "claude_code.pull_request.count", at(15), at(26), 1, map[string]AttributeValue{
			"terminal.type": StringValue("xterm"),
		}),
		makeBatchPoint(t, "key-1", 1, received(407), "claude_code.token.usage", at(15), at(27), 100, map[string]AttributeValue{
			"model": StringValue("claude-x"),
			"type":  StringValue("input"),
		}),
		makeBatchPoint(t, "key-1", 1, received(408), "claude_code.token.usage", at(15), at(28), 50, map[string]AttributeValue{
			"model": StringValue("claude-x"),
			"type":  StringValue("output"),
		}),
		makeBatchPoint(t, "key-1", 1, received(409), "claude_code.token.usage", at(15), at(29), 25, map[string]AttributeValue{
			"model": StringValue("claude-y"),
			"type":  StringValue("input"),
		}),
		makeBatchPoint(t, "key-1", 1, received(410), "claude_code.token.usage", at(35), at(40), 10, map[string]AttributeValue{
			"model": StringValue("claude-x"),
			"type":  StringValue("input"),
		}),
		makeBatchPoint(t, "key-1", 1, received(411), "claude_code.code_edit_tool.decision", at(15), at(30), 1, map[string]AttributeValue{
			"tool_name": StringValue("Edit"),
			"decision":  StringValue("accept"),
			"source":    StringValue("user"),
			"language":  StringValue("go"),
		}),
	}

	result := mustStoreBatch(t, handle, Batch{Events: events, Points: points}, nil)
	if result.InsertedEvents != len(events) || result.InsertedPoints != len(points) {
		t.Fatalf("inserted = (%d, %d), want (%d, %d)", result.InsertedEvents, result.InsertedPoints, len(events), len(points))
	}
	runID, ok := result.NewRuns["key-1"]
	if !ok || runID == 0 || len(result.NewRuns) != 1 {
		t.Fatalf("NewRuns = %v, want one nonzero binding for key-1", result.NewRuns)
	}

	runs := readRuns(t, handle)
	if len(runs) != 1 {
		t.Fatalf("runs = %+v, want 1 row", runs)
	}
	if runs[0].ID != runID || runs[0].SessionID != 1 ||
		!runs[0].FirstReceivedAt.Equal(received(300)) || !runs[0].LastReceivedAt.Equal(received(411)) {
		t.Fatalf("run = %+v, want ID=%d session=1 first=%v last=%v", runs[0], runID, received(300), received(411))
	}

	eventRows := readEvents(t, handle)
	if len(eventRows) != len(events) {
		t.Fatalf("event rows = %d, want %d", len(eventRows), len(events))
	}
	for i, row := range eventRows {
		ev := events[i]
		if row.RunID != runID || row.SessionID != 1 || row.Name != ev.Name || row.Sequence != ev.Sequence ||
			!row.At.Equal(ev.At) || !row.ReceivedAt.Equal(ev.ReceivedAt) || row.Attrs != ev.Attrs {
			t.Fatalf("event row %d = %+v, want run=%d event %+v", i, row, runID, ev)
		}
		if strings.Contains(row.Attrs, "SECRET") {
			t.Fatalf("event row %d stored forbidden content: %s", i, row.Attrs)
		}
	}

	pointRows := readPoints(t, handle)
	if len(pointRows) != len(points) {
		t.Fatalf("point rows = %d, want %d", len(pointRows), len(points))
	}
	for i, row := range pointRows {
		point := points[i]
		if row.RunID != runID || row.SessionID != 1 || row.Metric != point.Metric ||
			!row.StartAt.Equal(point.StartAt) || !row.At.Equal(point.At) || row.Value != point.Value ||
			row.Attrs != point.Attrs || row.AttrsHash != point.AttrsHash {
			t.Fatalf("point row %d = %+v, want run=%d point %+v", i, row, runID, point)
		}
	}

	daily := readDaily(t, handle)
	if len(daily) != 1 {
		t.Fatalf("daily rows = %+v, want 1 row", daily)
	}
	wantDaily := dailyRow{
		SessionID:            1,
		Day:                  day,
		FirstAt:              at(1),
		LastAt:               at(40),
		Starts:               1,
		ActiveUserSeconds:    30.5,
		ActiveCLISeconds:     12.25,
		APIRequests:          1,
		APIErrors:            1,
		APIRefusals:          1,
		APIRetriesExhausted:  1,
		ToolCalls:            3,
		ToolFailures:         1,
		PermissionAccepts:    1,
		PermissionRejects:    1,
		LinesAdded:           8,
		LinesRemoved:         3,
		Commits:              2,
		PullRequests:         1,
		Compactions:          1,
		CompactionPreTokens:  1000,
		CompactionPostTokens: 200,
		Subagents:            1,
		SubagentDurationMS:   5000,
		Prompts:              1,
		PromptLength:         12,
	}
	if !sameDaily(daily[0], wantDaily) {
		t.Fatalf("daily = %+v, want %+v", daily[0], wantDaily)
	}

	tokens := readTokens(t, handle)
	wantTokens := []dailyTokenRow{
		{SessionID: 1, Day: day, Model: "claude-x", Type: "input", Tokens: 110},
		{SessionID: 1, Day: day, Model: "claude-x", Type: "output", Tokens: 50},
		{SessionID: 1, Day: day, Model: "claude-y", Type: "input", Tokens: 25},
	}
	if !sameTokens(tokens, wantTokens) {
		t.Fatalf("daily tokens = %+v, want %+v", tokens, wantTokens)
	}

	tools := readTools(t, handle)
	wantTools := []dailyToolRow{
		{SessionID: 1, Day: day, ToolName: "Bash", Calls: 1, Failures: 1, DurationMS: 250},
		{SessionID: 1, Day: day, ToolName: "Read", Calls: 2, Failures: 0, DurationMS: 150},
	}
	if !sameTools(tools, wantTools) {
		t.Fatalf("daily tools = %+v, want %+v", tools, wantTools)
	}

	sessions := readSessions(t, handle)
	if len(sessions) != 1 || sessions[0].SessionID != 1 || !sessions[0].LastReceivedAt.Equal(received(411)) {
		t.Fatalf("sessions = %+v, want session 1 last received %v", sessions, received(411))
	}
	if drops := readDrops(t, handle); len(drops) != 0 {
		t.Fatalf("drops = %+v, want none", drops)
	}
}

func sameDaily(got, want dailyRow) bool {
	if got.SessionID != want.SessionID || got.Day != want.Day ||
		!got.FirstAt.Equal(want.FirstAt) || !got.LastAt.Equal(want.LastAt) {
		return false
	}
	got.FirstAt, got.LastAt = want.FirstAt, want.LastAt
	return got == want
}

func sameTokens(got, want []dailyTokenRow) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func sameTools(got, want []dailyToolRow) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestStoreBatchDuplicates(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.Local)
	day := base.Format("2006-01-02")
	tm := func(seconds int) time.Time { return base.Add(time.Duration(seconds) * time.Second) }

	firstEvent := makeBatchEvent(t, "key-1", 1, tm(300), "user_prompt", 1, tm(-300), map[string]AttributeValue{
		"prompt_length": IntValue(5),
	})
	firstPoint := makeBatchPoint(t, "key-1", 1, tm(360), "claude_code.token.usage", tm(60), tm(360), 100, map[string]AttributeValue{
		"model": StringValue("claude-x"),
		"type":  StringValue("input"),
	})
	result := mustStoreBatch(t, handle, Batch{Events: []BatchEvent{firstEvent}, Points: []BatchPoint{firstPoint}}, nil)
	runID := result.NewRuns["key-1"]
	if runID == 0 {
		t.Fatalf("first batch NewRuns = %v", result.NewRuns)
	}

	duplicateEvent := makeBatchEvent(t, "key-1", 1, tm(1200), "user_prompt", 1, tm(-100), map[string]AttributeValue{
		"prompt_length": IntValue(99),
	})
	duplicatePoint := makeBatchPoint(t, "key-1", 1, tm(-500), "claude_code.token.usage", tm(60), tm(360), 999, map[string]AttributeValue{
		"model": StringValue("claude-x"),
		"type":  StringValue("input"),
	})
	newEvent := makeBatchEvent(t, "key-1", 1, tm(420), "tool_result", 2, tm(400), map[string]AttributeValue{
		"tool_name":   StringValue("Read"),
		"success":     BoolValue(true),
		"duration_ms": DoubleValue(10),
	})
	newPoint := makeBatchPoint(t, "key-1", 1, tm(430), "claude_code.token.usage", tm(60), tm(430), 25, map[string]AttributeValue{
		"model": StringValue("claude-x"),
		"type":  StringValue("output"),
	})
	result = mustStoreBatch(t, handle, Batch{
		Events: []BatchEvent{duplicateEvent, newEvent},
		Points: []BatchPoint{duplicatePoint, newPoint},
		Drops:  []DropCount{{At: tm(400), Reason: "queue-full", Records: 2}},
	}, map[string]RunID{"key-1": runID})
	if len(result.NewRuns) != 0 {
		t.Fatalf("NewRuns = %v, want none", result.NewRuns)
	}
	if result.InsertedEvents != 1 || result.InsertedPoints != 1 {
		t.Fatalf("inserted = (%d, %d), want (1, 1)", result.InsertedEvents, result.InsertedPoints)
	}

	runs := readRuns(t, handle)
	if len(runs) != 1 || !runs[0].FirstReceivedAt.Equal(tm(300)) || !runs[0].LastReceivedAt.Equal(tm(430)) {
		t.Fatalf("runs after duplicate batch = %+v, want first %v last %v", runs, tm(300), tm(430))
	}
	eventRows := readEvents(t, handle)
	if len(eventRows) != 2 {
		t.Fatalf("event rows = %d, want 2", len(eventRows))
	}
	if eventRows[0].Name != "user_prompt" || eventRows[0].Attrs != firstEvent.Attrs || !eventRows[1].At.Equal(tm(400)) {
		t.Fatalf("event rows = %+v", eventRows)
	}
	pointRows := readPoints(t, handle)
	if len(pointRows) != 2 {
		t.Fatalf("point rows = %d, want 2", len(pointRows))
	}
	if pointRows[0].Value != 100 || pointRows[1].Value != 25 {
		t.Fatalf("point values = %v, %v; want 100, 25", pointRows[0].Value, pointRows[1].Value)
	}

	daily := readDaily(t, handle)
	if len(daily) != 1 {
		t.Fatalf("daily rows = %+v, want 1", daily)
	}
	wantDaily := dailyRow{
		SessionID:    1,
		Day:          day,
		FirstAt:      tm(-300),
		LastAt:       tm(430),
		APIRequests:  0,
		ToolCalls:    1,
		Prompts:      1,
		PromptLength: 5,
	}
	if !sameDaily(daily[0], wantDaily) {
		t.Fatalf("daily = %+v, want %+v", daily[0], wantDaily)
	}
	tokens := readTokens(t, handle)
	wantTokens := []dailyTokenRow{
		{SessionID: 1, Day: day, Model: "claude-x", Type: "input", Tokens: 100},
		{SessionID: 1, Day: day, Model: "claude-x", Type: "output", Tokens: 25},
	}
	if !sameTokens(tokens, wantTokens) {
		t.Fatalf("tokens = %+v, want %+v", tokens, wantTokens)
	}
	tools := readTools(t, handle)
	wantTools := []dailyToolRow{{SessionID: 1, Day: day, ToolName: "Read", Calls: 1, Failures: 0, DurationMS: 10}}
	if !sameTools(tools, wantTools) {
		t.Fatalf("tools = %+v, want %+v", tools, wantTools)
	}
	sessions := readSessions(t, handle)
	if len(sessions) != 1 || !sessions[0].LastReceivedAt.Equal(tm(430)) {
		t.Fatalf("sessions = %+v, want last %v", sessions, tm(430))
	}
	drops := readDrops(t, handle)
	if len(drops) != 1 || drops[0] != (dropRow{Day: day, Reason: "queue-full", Records: 2}) {
		t.Fatalf("drops = %+v", drops)
	}
}

func TestStoreBatchSameBatchDuplicates(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.Local)
	day := base.Format("2006-01-02")
	tm := func(seconds int) time.Time { return base.Add(time.Duration(seconds) * time.Second) }

	firstEvent := makeBatchEvent(t, "key-1", 1, tm(300), "user_prompt", 1, tm(60), map[string]AttributeValue{
		"prompt_length": IntValue(5),
	})
	secondEvent := makeBatchEvent(t, "key-1", 1, tm(600), "user_prompt", 1, tm(120), map[string]AttributeValue{
		"prompt_length": IntValue(99),
	})
	firstPoint := makeBatchPoint(t, "key-1", 1, tm(360), "claude_code.token.usage", tm(15), tm(120), 100, map[string]AttributeValue{
		"model": StringValue("claude-x"),
		"type":  StringValue("input"),
	})
	secondPoint := makeBatchPoint(t, "key-1", 1, tm(660), "claude_code.token.usage", tm(15), tm(120), 999, map[string]AttributeValue{
		"model": StringValue("claude-x"),
		"type":  StringValue("input"),
	})
	result := mustStoreBatch(t, handle, Batch{
		Events: []BatchEvent{firstEvent, secondEvent},
		Points: []BatchPoint{firstPoint, secondPoint},
	}, nil)
	if result.InsertedEvents != 1 || result.InsertedPoints != 1 || len(result.NewRuns) != 1 {
		t.Fatalf("result = %+v, want one event, one point and one run", result)
	}
	eventRows := readEvents(t, handle)
	if len(eventRows) != 1 || eventRows[0].Attrs != firstEvent.Attrs || !eventRows[0].ReceivedAt.Equal(tm(300)) {
		t.Fatalf("events = %+v, want first copy only", eventRows)
	}
	pointRows := readPoints(t, handle)
	if len(pointRows) != 1 || pointRows[0].Value != 100 {
		t.Fatalf("points = %+v, want first copy only", pointRows)
	}
	runs := readRuns(t, handle)
	if len(runs) != 1 || !runs[0].FirstReceivedAt.Equal(tm(300)) || !runs[0].LastReceivedAt.Equal(tm(360)) {
		t.Fatalf("runs = %+v, want first %v last %v", runs, tm(300), tm(360))
	}
	sessions := readSessions(t, handle)
	if len(sessions) != 1 || !sessions[0].LastReceivedAt.Equal(tm(360)) {
		t.Fatalf("sessions = %+v, want last %v", sessions, tm(360))
	}
	daily := readDaily(t, handle)
	if len(daily) != 1 {
		t.Fatalf("daily = %+v, want 1 row", daily)
	}
	wantDaily := dailyRow{
		SessionID:    1,
		Day:          day,
		FirstAt:      tm(60),
		LastAt:       tm(120),
		Prompts:      1,
		PromptLength: 5,
	}
	if !sameDaily(daily[0], wantDaily) {
		t.Fatalf("daily = %+v, want %+v", daily[0], wantDaily)
	}
	tokens := readTokens(t, handle)
	wantTokens := []dailyTokenRow{{SessionID: 1, Day: day, Model: "claude-x", Type: "input", Tokens: 100}}
	if !sameTokens(tokens, wantTokens) {
		t.Fatalf("tokens = %+v, want %+v", tokens, wantTokens)
	}
}

func TestStoreBatchCrossSessionDaysAndRunCache(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	day1Time := time.Date(2026, 12, 17, 23, 30, 0, 0, time.Local)
	day2Time := time.Date(2026, 12, 18, 0, 30, 0, 0, time.Local)
	day1 := day1Time.Format("2006-01-02")
	day2 := day2Time.Format("2006-01-02")

	events := []BatchEvent{
		makeBatchEvent(t, "key-k1", 1, day1Time.Add(5*time.Second), "user_prompt", 1, day1Time, map[string]AttributeValue{
			"prompt_length": IntValue(2),
		}),
		makeBatchEvent(t, "key-k2", 1, day1Time.Add(10*time.Second), "tool_result", 1, day1Time.Add(time.Minute), map[string]AttributeValue{
			"tool_name":   StringValue("Read"),
			"success":     BoolValue(true),
			"duration_ms": DoubleValue(10),
		}),
		makeBatchEvent(t, "key-k3", 2, day1Time.Add(7*time.Second), "user_prompt", 1, day1Time, map[string]AttributeValue{
			"prompt_length": IntValue(3),
		}),
	}
	points := []BatchPoint{
		makeBatchPoint(t, "key-k2", 1, day2Time.Add(5*time.Second), "claude_code.token.usage", day2Time, day2Time, 100, map[string]AttributeValue{
			"model": StringValue("claude-x"),
			"type":  StringValue("input"),
		}),
		makeBatchPoint(t, "key-k3", 2, day1Time.Add(8*time.Second), "claude_code.commit.count", day1Time, day1Time, 1, nil),
	}
	result := mustStoreBatch(t, handle, Batch{Events: events, Points: points}, nil)
	if len(result.NewRuns) != 3 {
		t.Fatalf("NewRuns = %v, want 3 bindings", result.NewRuns)
	}
	runs := readRuns(t, handle)
	if len(runs) != 3 {
		t.Fatalf("runs = %d, want 3", len(runs))
	}
	runByKey := result.NewRuns
	if runByKey["key-k1"] == runByKey["key-k2"] || runByKey["key-k1"] == runByKey["key-k3"] || runByKey["key-k2"] == runByKey["key-k3"] {
		t.Fatalf("run bindings are not distinct: %v", runByKey)
	}
	runsByID := make(map[RunID]runRow, len(runs))
	for _, row := range runs {
		runsByID[row.ID] = row
	}
	if runsByID[runByKey["key-k1"]].SessionID != 1 || runsByID[runByKey["key-k2"]].SessionID != 1 || runsByID[runByKey["key-k3"]].SessionID != 2 {
		t.Fatalf("run session IDs = %+v", runsByID)
	}

	daily := readDaily(t, handle)
	if len(daily) != 3 {
		t.Fatalf("daily rows = %+v, want 3", daily)
	}
	dailyByKey := make(map[dayKey]dailyRow, len(daily))
	for _, row := range daily {
		dailyByKey[dayKey{SessionID: row.SessionID, Day: row.Day}] = row
	}
	if row := dailyByKey[dayKey{SessionID: 1, Day: day1}]; row.Prompts != 1 || row.ToolCalls != 1 || row.Commits != 0 {
		t.Fatalf("session 1 day 1 daily = %+v", row)
	}
	if row := dailyByKey[dayKey{SessionID: 1, Day: day2}]; !row.FirstAt.Equal(day2Time) || !row.LastAt.Equal(day2Time) {
		t.Fatalf("session 1 day 2 daily = %+v", row)
	}
	if row := dailyByKey[dayKey{SessionID: 2, Day: day1}]; row.Prompts != 1 || row.ToolCalls != 0 || row.Commits != 1 {
		t.Fatalf("session 2 day 1 daily = %+v", row)
	}
	tokens := readTokens(t, handle)
	wantTokens := []dailyTokenRow{{SessionID: 1, Day: day2, Model: "claude-x", Type: "input", Tokens: 100}}
	if !sameTokens(tokens, wantTokens) {
		t.Fatalf("tokens = %+v, want %+v", tokens, wantTokens)
	}
	tools := readTools(t, handle)
	wantTools := []dailyToolRow{{SessionID: 1, Day: day1, ToolName: "Read", Calls: 1, Failures: 0, DurationMS: 10}}
	if !sameTools(tools, wantTools) {
		t.Fatalf("tools = %+v, want %+v", tools, wantTools)
	}
	sessions := readSessions(t, handle)
	if len(sessions) != 2 {
		t.Fatalf("sessions = %+v, want 2", sessions)
	}
	if sessions[0].SessionID != 1 || !sessions[0].LastReceivedAt.Equal(day2Time.Add(5*time.Second)) {
		t.Fatalf("session 1 last received = %+v, want %v", sessions[0], day2Time.Add(5*time.Second))
	}
	if sessions[1].SessionID != 2 || !sessions[1].LastReceivedAt.Equal(day1Time.Add(8*time.Second)) {
		t.Fatalf("session 2 last received = %+v, want %v", sessions[1], day1Time.Add(8*time.Second))
	}

	secondBatch := Batch{
		Events: []BatchEvent{
			makeBatchEvent(t, "key-k1", 1, day1Time.Add(20*time.Second), "user_prompt", 2, day1Time.Add(2*time.Minute), map[string]AttributeValue{
				"prompt_length": IntValue(4),
			}),
			makeBatchEvent(t, "key-k2", 1, day1Time.Add(25*time.Second), "tool_result", 1, day1Time.Add(time.Minute), map[string]AttributeValue{
				"tool_name":   StringValue("Read"),
				"success":     BoolValue(true),
				"duration_ms": DoubleValue(10),
			}),
			makeBatchEvent(t, "key-k4", 1, day1Time.Add(30*time.Second), "tool_result", 1, day1Time.Add(3*time.Minute), map[string]AttributeValue{
				"tool_name":   StringValue("Bash"),
				"success":     BoolValue(false),
				"duration_ms": DoubleValue(20),
			}),
		},
	}
	result = mustStoreBatch(t, handle, secondBatch, map[string]RunID{
		"key-k1": runByKey["key-k1"],
		"key-k3": runByKey["key-k3"],
	})
	if len(result.NewRuns) != 2 || result.NewRuns["key-k2"] == 0 || result.NewRuns["key-k4"] == 0 {
		t.Fatalf("second batch NewRuns = %v, want key-k2 and key-k4", result.NewRuns)
	}
	if result.NewRuns["key-k1"] != 0 {
		t.Fatalf("second batch recreated cached key-k1: %v", result.NewRuns)
	}
	runs = readRuns(t, handle)
	if len(runs) != 5 {
		t.Fatalf("runs after second batch = %d, want 5", len(runs))
	}
	daily = readDaily(t, handle)
	dailyByKey = make(map[dayKey]dailyRow, len(daily))
	for _, row := range daily {
		dailyByKey[dayKey{SessionID: row.SessionID, Day: row.Day}] = row
	}
	if row := dailyByKey[dayKey{SessionID: 1, Day: day1}]; row.Prompts != 2 || row.ToolCalls != 3 || row.ToolFailures != 1 || !row.LastAt.Equal(day1Time.Add(3*time.Minute)) {
		t.Fatalf("session 1 day 1 daily after second batch = %+v", row)
	}
	sessions = readSessions(t, handle)
	if len(sessions) != 2 || !sessions[0].LastReceivedAt.Equal(day2Time.Add(5*time.Second)) {
		t.Fatalf("sessions after second batch = %+v", sessions)
	}
}

const (
	storeLocalDayChildEnv    = "TELEMETRY_STORE_LOCAL_DAY_CHILD"
	storeLocalDayChildPlus8  = "utc+8"
	storeLocalDayChildMinus5 = "utc-5"
)

// TestStoreBatchLocalDayAcrossTimezones checks that localDay and daily, drop and session summaries use the local day of each timestamp in non-UTC timezones.
func TestStoreBatchLocalDayAcrossTimezones(t *testing.T) {
	if child := os.Getenv(storeLocalDayChildEnv); child != "" {
		switch child {
		case storeLocalDayChildPlus8:
			assertStoreBatchLocalDayUTCPlus8(t)
		case storeLocalDayChildMinus5:
			assertStoreBatchLocalDayUTCMinus5(t)
		default:
			t.Fatalf("unknown %s value %q", storeLocalDayChildEnv, child)
		}
		return
	}
	runTimezoneChild(t, storeLocalDayChildEnv, storeLocalDayChildPlus8, testTimezoneUTCPlus8)
	runTimezoneChild(t, storeLocalDayChildEnv, storeLocalDayChildMinus5, testTimezoneUTCMinus5)
}

func assertStoreBatchLocalDayUTCPlus8(t *testing.T) {
	t.Helper()
	before := time.Date(2026, 12, 17, 15, 30, 0, 0, time.UTC)
	boundary := time.Date(2026, 12, 17, 16, 30, 0, 0, time.UTC)
	late := boundary.Add(20 * time.Minute)

	if day := localDay(boundary); day != "2026-12-18" {
		t.Fatalf("localDay(%v) in UTC+8 = %q, want 2026-12-18", boundary, day)
	}
	if day := localDay(before); day != "2026-12-17" {
		t.Fatalf("localDay(%v) in UTC+8 = %q, want 2026-12-17", before, day)
	}

	handle := openTelemetryTestDB(t)
	events := []BatchEvent{
		makeBatchEvent(t, "key-1", 1, boundary, "user_prompt", 1, before, map[string]AttributeValue{
			"prompt_length": IntValue(7),
		}),
		makeBatchEvent(t, "key-1", 1, boundary.Add(15*time.Minute), "tool_result", 2, boundary.Add(15*time.Minute), map[string]AttributeValue{
			"tool_name":   StringValue("Read"),
			"success":     BoolValue(true),
			"duration_ms": DoubleValue(10),
		}),
		makeBatchEvent(t, "key-1", 1, boundary.Add(10*time.Minute), "tool_result", 3, boundary.Add(10*time.Minute), map[string]AttributeValue{
			"tool_name":   StringValue("Read"),
			"success":     BoolValue(false),
			"duration_ms": DoubleValue(20),
		}),
	}
	points := []BatchPoint{
		makeBatchPoint(t, "key-1", 1, before.Add(2*time.Minute), "claude_code.token.usage", before, before.Add(2*time.Minute), 100, map[string]AttributeValue{
			"model": StringValue("claude-x"),
			"type":  StringValue("input"),
		}),
		makeBatchPoint(t, "key-1", 1, late, "claude_code.commit.count", late, late, 1, nil),
	}
	result := mustStoreBatch(t, handle, Batch{
		Events: events,
		Points: points,
		Drops: []DropCount{
			{At: boundary, Reason: "queue-full", Records: 3},
			{At: before, Reason: "not-kept", Records: 1},
		},
	}, nil)
	if result.InsertedEvents != 3 || result.InsertedPoints != 2 {
		t.Fatalf("StoreBatch inserted %d events and %d points, want 3 and 2", result.InsertedEvents, result.InsertedPoints)
	}

	daily := readDaily(t, handle)
	wantDaily := []dailyRow{
		{
			SessionID:    1,
			Day:          "2026-12-17",
			FirstAt:      before,
			LastAt:       before.Add(2 * time.Minute),
			Prompts:      1,
			PromptLength: 7,
		},
		{
			SessionID:    1,
			Day:          "2026-12-18",
			FirstAt:      boundary.Add(10 * time.Minute),
			LastAt:       late,
			ToolCalls:    2,
			ToolFailures: 1,
			Commits:      1,
		},
	}
	if len(daily) != len(wantDaily) {
		t.Fatalf("daily = %+v, want %+v", daily, wantDaily)
	}
	for i := range wantDaily {
		if !sameDaily(daily[i], wantDaily[i]) {
			t.Fatalf("daily[%d] = %+v, want %+v", i, daily[i], wantDaily[i])
		}
	}

	wantTokens := []dailyTokenRow{
		{SessionID: 1, Day: "2026-12-17", Model: "claude-x", Type: "input", Tokens: 100},
	}
	if tokens := readTokens(t, handle); !sameTokens(tokens, wantTokens) {
		t.Fatalf("daily tokens = %+v, want %+v", tokens, wantTokens)
	}
	wantTools := []dailyToolRow{
		{SessionID: 1, Day: "2026-12-18", ToolName: "Read", Calls: 2, Failures: 1, DurationMS: 30},
	}
	if tools := readTools(t, handle); !sameTools(tools, wantTools) {
		t.Fatalf("daily tools = %+v, want %+v", tools, wantTools)
	}
	wantDrops := []dropRow{
		{Day: "2026-12-17", Reason: "not-kept", Records: 1},
		{Day: "2026-12-18", Reason: "queue-full", Records: 3},
	}
	if drops := readDrops(t, handle); !sameDrops(drops, wantDrops) {
		t.Fatalf("drops = %+v, want %+v", drops, wantDrops)
	}
	sessions := readSessions(t, handle)
	if len(sessions) != 1 || sessions[0].SessionID != 1 || !sessions[0].LastReceivedAt.Equal(late) {
		t.Fatalf("sessions = %+v, want session 1 last received %v", sessions, late)
	}
}

func assertStoreBatchLocalDayUTCMinus5(t *testing.T) {
	t.Helper()
	boundary := time.Date(2026, 12, 17, 16, 30, 0, 0, time.UTC)
	if day := localDay(boundary); day != "2026-12-17" {
		t.Fatalf("localDay(%v) in UTC-5 = %q, want 2026-12-17", boundary, day)
	}

	otherHandle := openTelemetryTestDB(t)
	mustStoreBatch(t, otherHandle, Batch{
		Events: []BatchEvent{
			makeBatchEvent(t, "key-1", 1, boundary, "user_prompt", 1, boundary, map[string]AttributeValue{
				"prompt_length": IntValue(2),
			}),
		},
		Drops: []DropCount{{At: boundary, Reason: "queue-full", Records: 1}},
	}, nil)
	if daily := readDaily(t, otherHandle); len(daily) != 1 || daily[0].Day != "2026-12-17" {
		t.Fatalf("UTC-5 daily = %+v, want one row on 2026-12-17", daily)
	}
	if drops := readDrops(t, otherHandle); !sameDrops(drops, []dropRow{{Day: "2026-12-17", Reason: "queue-full", Records: 1}}) {
		t.Fatalf("UTC-5 drops = %+v, want one row on 2026-12-17", drops)
	}
}

func TestStoreBatchDrops(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.Local)
	day1 := base.Format("2006-01-02")
	day2 := base.AddDate(0, 0, 1).Format("2006-01-02")

	batch := Batch{Drops: []DropCount{
		{At: base, Reason: "queue-full", Records: 2},
		{At: base.Add(time.Hour), Reason: "queue-full", Records: 3},
		{At: base, Reason: "not-kept", Records: 1},
		{At: base.AddDate(0, 0, 1), Reason: "queue-full", Records: 4},
		{At: base, Reason: "zero", Records: 0},
	}}
	result := mustStoreBatch(t, handle, batch, nil)
	if len(result.NewRuns) != 0 || result.InsertedEvents != 0 || result.InsertedPoints != 0 {
		t.Fatalf("result = %+v, want no inserts", result)
	}
	wantDrops := []dropRow{
		{Day: day1, Reason: "not-kept", Records: 1},
		{Day: day1, Reason: "queue-full", Records: 5},
		{Day: day2, Reason: "queue-full", Records: 4},
	}
	if drops := readDrops(t, handle); !sameDrops(drops, wantDrops) {
		t.Fatalf("drops = %+v, want %+v", drops, wantDrops)
	}
	for _, table := range []string{"telemetry_runs", "telemetry_events", "telemetry_points", "telemetry_daily", "telemetry_daily_tokens", "telemetry_daily_tools", "telemetry_sessions"} {
		if count := rowCount(t, handle, table); count != 0 {
			t.Fatalf("%s has %d rows, want 0", table, count)
		}
	}

	result = mustStoreBatch(t, handle, Batch{Drops: []DropCount{
		{At: base.Add(2 * time.Hour), Reason: "queue-full", Records: 1},
	}}, nil)
	if len(result.NewRuns) != 0 {
		t.Fatalf("second drops result = %+v", result)
	}
	wantDrops[1].Records = 6
	if drops := readDrops(t, handle); !sameDrops(drops, wantDrops) {
		t.Fatalf("drops after second batch = %+v, want %+v", drops, wantDrops)
	}
}

func sameDrops(got, want []dropRow) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestStoreBatchValidationAndTransaction(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	validEvent := makeBatchEvent(t, "key-1", 1, base, "user_prompt", 1, base, map[string]AttributeValue{"prompt_length": IntValue(1)})
	validPoint := makeBatchPoint(t, "key-1", 1, base, "claude_code.commit.count", base, base, 1, nil)

	cases := []struct {
		name  string
		batch Batch
	}{
		{name: "empty key", batch: Batch{Events: []BatchEvent{{SessionID: 1, Event: validEvent.Event}}}},
		{name: "zero session", batch: Batch{Events: []BatchEvent{{Key: "key-1", SessionID: 0, Event: validEvent.Event}}}},
		{name: "key with two sessions", batch: Batch{
			Events: []BatchEvent{validEvent},
			Points: []BatchPoint{makeBatchPoint(t, "key-1", 2, base, "claude_code.commit.count", base, base, 1, nil)},
		}},
		{name: "invalid event attrs", batch: Batch{Events: []BatchEvent{{
			Key: "key-1", SessionID: 1, Event: Event{Name: "user_prompt", Sequence: 1, At: base, Attrs: "not-json"},
		}}}},
		{name: "invalid point attrs", batch: Batch{Points: []BatchPoint{{
			Key: "key-1", SessionID: 1, Point: Point{Metric: "claude_code.commit.count", StartAt: base, At: base, Attrs: "[]", AttrsHash: "h"},
		}}}},
		{name: "empty point hash", batch: Batch{Points: []BatchPoint{{
			Key: "key-1", SessionID: 1, Point: Point{Metric: "claude_code.commit.count", StartAt: base, At: base, Attrs: "{}"},
		}}}},
		{name: "negative drops", batch: Batch{Drops: []DropCount{{At: base, Reason: "queue-full", Records: -1}}}},
		{name: "empty drop reason", batch: Batch{Drops: []DropCount{{At: base, Reason: "", Records: 1}}}},
	}
	for _, tc := range cases {
		if _, err := storeBatch(t, handle, tc.batch, nil); err == nil {
			t.Fatalf("%s: StoreBatch succeeded, want error", tc.name)
		}
		requireEmptyTelemetry(t, handle)
	}

	if _, err := StoreBatch(handle, Batch{Events: []BatchEvent{validEvent}}, nil); !errors.Is(err, errNoTransaction) {
		t.Fatalf("StoreBatch outside transaction error = %v, want errNoTransaction", err)
	}
	requireEmptyTelemetry(t, handle)

	sentinel := errors.New("caller rollback")
	err := dbtx.Write(context.Background(), handle, func(tx *gorm.DB) error {
		if _, storeErr := StoreBatch(tx, Batch{Events: []BatchEvent{validEvent}, Points: []BatchPoint{validPoint}}, nil); storeErr != nil {
			return storeErr
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("write error = %v, want sentinel", err)
	}
	requireEmptyTelemetry(t, handle)
}

// TestStoreBatchNonFiniteValues checks that non-finite attributes and metric values are dropped without failing or rolling back valid records in the same batch.
func TestStoreBatchNonFiniteValues(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	at := func(seconds int) time.Time { return base.Add(time.Duration(seconds) * time.Second) }

	eventWithNaN := makeBatchEvent(t, "key-1", 1, at(10), "tool_result", 1, base, map[string]AttributeValue{
		"tool_name":   StringValue("Bash"),
		"success":     BoolValue(false),
		"duration_ms": DoubleValue(math.NaN()),
	})
	validEvent := makeBatchEvent(t, "key-1", 1, at(11), "user_prompt", 2, base.Add(time.Second), map[string]AttributeValue{
		"prompt_length": IntValue(7),
	})
	validPoint := makeBatchPoint(t, "key-1", 1, at(12), "claude_code.token.usage", base, base.Add(2*time.Second), 100, map[string]AttributeValue{
		"model": StringValue("claude-x"),
		"type":  StringValue("input"),
	})
	nanPoint := makeBatchPoint(t, "key-nan", 2, at(13), "claude_code.commit.count", base, base, 1, nil)
	nanPoint.Value = math.NaN()
	infPoint := makeBatchPoint(t, "key-inf", 3, at(14), "claude_code.commit.count", base, base, 1, nil)
	infPoint.Value = math.Inf(1)

	result := mustStoreBatch(t, handle, Batch{
		Events: []BatchEvent{eventWithNaN, validEvent},
		Points: []BatchPoint{nanPoint, validPoint, infPoint},
	}, nil)
	if result.InsertedEvents != 2 || result.InsertedPoints != 1 {
		t.Fatalf("StoreBatch inserted %d events and %d points, want 2 and 1", result.InsertedEvents, result.InsertedPoints)
	}
	if len(result.NewRuns) != 1 {
		t.Fatalf("NewRuns = %v, want only key-1", result.NewRuns)
	}
	if _, ok := result.NewRuns["key-1"]; !ok {
		t.Fatalf("NewRuns = %v, want only key-1", result.NewRuns)
	}

	if runs := readRuns(t, handle); len(runs) != 1 || runs[0].SessionID != 1 {
		t.Fatalf("runs = %+v, want one run for session 1", runs)
	}
	events := readEvents(t, handle)
	if len(events) != 2 {
		t.Fatalf("events = %+v, want 2", events)
	}
	wantToolAttrs := map[string]any{"tool_name": "Bash", "success": false}
	if got := decodeAttrObject(t, events[0].Attrs); !reflect.DeepEqual(got, wantToolAttrs) {
		t.Fatalf("tool_result attrs = %v, want %v", got, wantToolAttrs)
	}
	if events[1].Name != "user_prompt" || events[1].Sequence != 2 {
		t.Fatalf("second event = %+v, want user_prompt sequence 2", events[1])
	}
	points := readPoints(t, handle)
	if len(points) != 1 || points[0].Metric != "claude_code.token.usage" || points[0].Value != 100 {
		t.Fatalf("points = %+v, want one token usage point with value 100", points)
	}
	daily := readDaily(t, handle)
	if len(daily) != 1 {
		t.Fatalf("daily = %+v, want 1 row", daily)
	}
	if daily[0].ToolCalls != 1 || daily[0].ToolFailures != 1 || daily[0].Prompts != 1 || daily[0].PromptLength != 7 {
		t.Fatalf("daily row = %+v, want one tool call, one failure, one prompt of length 7", daily[0])
	}
	wantTools := []dailyToolRow{{SessionID: 1, Day: localDay(base), ToolName: "Bash", Calls: 1, Failures: 1}}
	if tools := readTools(t, handle); !sameTools(tools, wantTools) {
		t.Fatalf("tools = %+v, want %+v", tools, wantTools)
	}
	wantTokens := []dailyTokenRow{{SessionID: 1, Day: localDay(base), Model: "claude-x", Type: "input", Tokens: 100}}
	if tokens := readTokens(t, handle); !sameTokens(tokens, wantTokens) {
		t.Fatalf("tokens = %+v, want %+v", tokens, wantTokens)
	}
	sessions := readSessions(t, handle)
	if len(sessions) != 1 || sessions[0].SessionID != 1 || !sessions[0].LastReceivedAt.Equal(at(12)) {
		t.Fatalf("sessions = %+v, want session 1 last received %v", sessions, at(12))
	}
}

// TestStoreBatchAPIRequestAndAPIError checks that successful, failed and cancelled api_request events keep model, four token counts, duration and status, while api_error keeps no token attributes.
func TestStoreBatchAPIRequestAndAPIError(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	at := func(seconds int) time.Time { return base.Add(time.Duration(seconds) * time.Second) }
	requestAttrs := func(status, requestID string) map[string]AttributeValue {
		return map[string]AttributeValue{
			"model":                 StringValue("claude-x"),
			"duration_ms":           DoubleValue(1200),
			"input_tokens":          IntValue(100),
			"output_tokens":         IntValue(20),
			"cache_read_tokens":     IntValue(30),
			"cache_creation_tokens": IntValue(40),
			"request_id":            StringValue(requestID),
			"request_status":        StringValue(status),
		}
	}

	events := []BatchEvent{
		makeBatchEvent(t, "key-1", 1, at(10), "api_request", 1, at(0), requestAttrs("ok", "req-1")),
		makeBatchEvent(t, "key-1", 1, at(11), "api_request", 2, at(1), requestAttrs("failed", "req-2")),
		makeBatchEvent(t, "key-1", 1, at(12), "api_request", 3, at(2), requestAttrs("cancelled", "req-3")),
		makeBatchEvent(t, "key-1", 1, at(13), "api_error", 4, at(1), map[string]AttributeValue{
			"model":                 StringValue("claude-x"),
			"status_code":           IntValue(500),
			"duration_ms":           DoubleValue(1200),
			"attempt":               IntValue(1),
			"request_id":            StringValue("req-2"),
			"input_tokens":          IntValue(100),
			"output_tokens":         IntValue(20),
			"cache_read_tokens":     IntValue(30),
			"cache_creation_tokens": IntValue(40),
		}),
	}
	result := mustStoreBatch(t, handle, Batch{Events: events}, nil)
	if result.InsertedEvents != len(events) {
		t.Fatalf("InsertedEvents = %d, want %d", result.InsertedEvents, len(events))
	}

	rows := readEvents(t, handle)
	if len(rows) != len(events) {
		t.Fatalf("event rows = %d, want %d", len(rows), len(events))
	}
	for i, wantStatus := range []string{"ok", "failed", "cancelled"} {
		row := rows[i]
		if row.Name != "api_request" || row.Sequence != int64(i+1) {
			t.Fatalf("event row %d = %+v, want api_request sequence %d", i, row, i+1)
		}
		want := map[string]any{
			"model":                 "claude-x",
			"duration_ms":           float64(1200),
			"input_tokens":          float64(100),
			"output_tokens":         float64(20),
			"cache_read_tokens":     float64(30),
			"cache_creation_tokens": float64(40),
			"request_id":            "req-" + []string{"1", "2", "3"}[i],
			"request_status":        wantStatus,
		}
		if got := decodeAttrObject(t, row.Attrs); !reflect.DeepEqual(got, want) {
			t.Fatalf("api_request %q attrs = %v, want %v", wantStatus, got, want)
		}
	}
	wantError := map[string]any{
		"model":       "claude-x",
		"status_code": float64(500),
		"duration_ms": float64(1200),
		"attempt":     float64(1),
		"request_id":  "req-2",
	}
	if row := rows[3]; row.Name != "api_error" || row.Sequence != 4 {
		t.Fatalf("event row 3 = %+v, want api_error sequence 4", row)
	} else if got := decodeAttrObject(t, row.Attrs); !reflect.DeepEqual(got, wantError) {
		t.Fatalf("api_error attrs = %v, want %v", got, wantError)
	}

	daily := readDaily(t, handle)
	if len(daily) != 1 || daily[0].APIRequests != 3 || daily[0].APIErrors != 1 {
		t.Fatalf("daily = %+v, want 3 api requests and 1 api error", daily)
	}
}

func TestStoreBatchRollsBackOnEveryWriteFailure(t *testing.T) {
	t.Parallel()
	handle, fault := openTelemetryTestDBWithFault(t)
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	batch := Batch{
		Events: []BatchEvent{
			makeBatchEvent(t, "key-1", 1, base, "user_prompt", 1, base, map[string]AttributeValue{"prompt_length": IntValue(3)}),
			makeBatchEvent(t, "key-1", 1, base.Add(time.Second), "tool_result", 2, base.Add(time.Second), map[string]AttributeValue{
				"tool_name":   StringValue("Read"),
				"success":     BoolValue(true),
				"duration_ms": DoubleValue(5),
			}),
		},
		Points: []BatchPoint{
			makeBatchPoint(t, "key-1", 1, base.Add(2*time.Second), "claude_code.token.usage", base, base.Add(2*time.Second), 10, map[string]AttributeValue{
				"model": StringValue("claude-x"),
				"type":  StringValue("input"),
			}),
		},
		Drops: []DropCount{{At: base, Reason: "queue-full", Records: 1}},
	}
	do := func() error {
		return dbtx.Write(context.Background(), handle, func(tx *gorm.DB) error {
			_, err := StoreBatch(tx, batch, nil)
			return err
		})
	}
	dbtest.FailEachWrite(t, handle, fault, do)

	if runs := readRuns(t, handle); len(runs) != 1 {
		t.Fatalf("runs = %+v, want 1", runs)
	}
	if events := readEvents(t, handle); len(events) != 2 {
		t.Fatalf("events = %+v, want 2", events)
	}
	if points := readPoints(t, handle); len(points) != 1 {
		t.Fatalf("points = %+v, want 1", points)
	}
	if daily := readDaily(t, handle); len(daily) != 1 {
		t.Fatalf("daily = %+v, want 1", daily)
	}
	if tokens := readTokens(t, handle); len(tokens) != 1 {
		t.Fatalf("tokens = %+v, want 1", tokens)
	}
	if tools := readTools(t, handle); len(tools) != 1 {
		t.Fatalf("tools = %+v, want 1", tools)
	}
	if sessions := readSessions(t, handle); len(sessions) != 1 {
		t.Fatalf("sessions = %+v, want 1", sessions)
	}
	if drops := readDrops(t, handle); len(drops) != 1 {
		t.Fatalf("drops = %+v, want 1", drops)
	}
	if minutes := readMinutes(t, handle); len(minutes) != 1 || minutes[0].Records != 3 {
		t.Fatalf("minutes = %+v, want one minute with 3 records", minutes)
	}
}

// TestAttrNumericValueParsing checks numeric attribute parsing accepts JSON
// numbers and numeric strings, rounds integer attributes, and treats missing,
// invalid, boolean and non-finite values as absent.
func TestAttrNumericValueParsing(t *testing.T) {
	t.Parallel()
	decode := func(raw string) map[string]any {
		t.Helper()
		attrs, err := decodeAttrs(raw)
		if err != nil {
			t.Fatalf("decodeAttrs(%s): %v", raw, err)
		}
		return attrs
	}
	cases := []struct {
		name      string
		attrs     map[string]any
		wantFloat float64
		wantOK    bool
		wantInt   int64
	}{
		{name: "json integer number", attrs: decode(`{"value":123}`), wantFloat: 123, wantOK: true, wantInt: 123},
		{name: "json fractional number", attrs: decode(`{"value":12.5}`), wantFloat: 12.5, wantOK: true, wantInt: 13},
		{name: "json zero number", attrs: decode(`{"value":0}`), wantFloat: 0, wantOK: true, wantInt: 0},
		{name: "int64 value", attrs: map[string]any{"value": int64(7)}, wantFloat: 7, wantOK: true, wantInt: 7},
		{name: "int value", attrs: map[string]any{"value": 8}, wantFloat: 8, wantOK: true, wantInt: 8},
		{name: "numeric integer string", attrs: decode(`{"value":"123"}`), wantFloat: 123, wantOK: true, wantInt: 123},
		{name: "numeric fractional string", attrs: decode(`{"value":"12.5"}`), wantFloat: 12.5, wantOK: true, wantInt: 13},
		{name: "numeric negative fractional string", attrs: map[string]any{"value": "-12.5"}, wantFloat: -12.5, wantOK: true, wantInt: -13},
		{name: "numeric zero string", attrs: map[string]any{"value": "0"}, wantFloat: 0, wantOK: true, wantInt: 0},
		{name: "numeric scientific string", attrs: map[string]any{"value": "1.25e2"}, wantFloat: 125, wantOK: true, wantInt: 125},
		{name: "signed positive exponent string", attrs: map[string]any{"value": "1e+2"}, wantFloat: 100, wantOK: true, wantInt: 100},
		{name: "19 significant digits string", attrs: map[string]any{"value": "0.4999999999999999723"}, wantFloat: 0.5, wantOK: true, wantInt: 1},
		{name: "20 significant digits string", attrs: map[string]any{"value": "0.49999999999999997225"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "20 significant digits trailing zero string", attrs: map[string]any{"value": "1.0000000000000000000"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "20 digit integer string", attrs: map[string]any{"value": "12345678901234567890"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "leading zeros are not significant", attrs: map[string]any{"value": "00000000000000000001"}, wantFloat: 1, wantOK: true, wantInt: 1},
		{name: "signed negative exponent string", attrs: map[string]any{"value": "1e-2"}, wantFloat: 0.01, wantOK: true, wantInt: 0},
		{name: "leading dot string", attrs: map[string]any{"value": "+.5"}, wantFloat: 0.5, wantOK: true, wantInt: 1},
		{name: "trailing dot exponent string", attrs: map[string]any{"value": "1.e2"}, wantFloat: 100, wantOK: true, wantInt: 100},
		{name: "leading zero string", attrs: map[string]any{"value": "01"}, wantFloat: 1, wantOK: true, wantInt: 1},
		{name: "half boundary positive below", attrs: map[string]any{"value": 0.49999999999999994}, wantFloat: 0.49999999999999994, wantOK: true, wantInt: 0},
		{name: "half boundary negative below", attrs: map[string]any{"value": -0.49999999999999994}, wantFloat: -0.49999999999999994, wantOK: true, wantInt: 0},
		{name: "half boundary positive", attrs: map[string]any{"value": 0.5}, wantFloat: 0.5, wantOK: true, wantInt: 1},
		{name: "half boundary negative", attrs: map[string]any{"value": -0.5}, wantFloat: -0.5, wantOK: true, wantInt: -1},
		{name: "round boundary positive below", attrs: map[string]any{"value": 1.4999999999999998}, wantFloat: 1.4999999999999998, wantOK: true, wantInt: 1},
		{name: "round boundary negative below", attrs: map[string]any{"value": -1.4999999999999998}, wantFloat: -1.4999999999999998, wantOK: true, wantInt: -1},
		{name: "out of int64 string", attrs: map[string]any{"value": "1e19"}, wantFloat: 1e19, wantOK: true, wantInt: 0},
		{name: "out of int64 negative string", attrs: map[string]any{"value": "-1e19"}, wantFloat: -1e19, wantOK: true, wantInt: 0},
		{name: "out of int64 JSON integer", attrs: decode(`{"value":9223372036854775807}`), wantFloat: 9223372036854775808.0, wantOK: true, wantInt: 0},
		{name: "min int64 JSON integer", attrs: decode(`{"value":-9223372036854775808}`), wantFloat: -9223372036854775808.0, wantOK: true, wantInt: math.MinInt64},
		{name: "max representing int64 string", attrs: map[string]any{"value": "9223372036854774784"}, wantFloat: 9223372036854774784, wantOK: true, wantInt: 9223372036854774784},
		{name: "int64 upper boundary string", attrs: map[string]any{"value": "9223372036854775808"}, wantFloat: 9223372036854775808.0, wantOK: true, wantInt: 0},
		{name: "underscore string", attrs: map[string]any{"value": "1_000"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "underscore exponent string", attrs: map[string]any{"value": "1e1_0"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "hex float string", attrs: map[string]any{"value": "0x1p4"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "hex fractional float string", attrs: map[string]any{"value": "0x1.8p1"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "hex integer string", attrs: map[string]any{"value": "0x10"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "empty exponent string", attrs: map[string]any{"value": "1e"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "signed empty exponent string", attrs: map[string]any{"value": "1e+"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "multiple dots string", attrs: map[string]any{"value": "1.2.3"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "multiple signs string", attrs: map[string]any{"value": "++1"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "dot only string", attrs: map[string]any{"value": "."}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "sign only string", attrs: map[string]any{"value": "+"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "missing attribute", attrs: map[string]any{}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "nil attributes", attrs: nil, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "nil value", attrs: map[string]any{"value": nil}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "empty string", attrs: map[string]any{"value": ""}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "invalid string", attrs: map[string]any{"value": "abc"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "string with suffix", attrs: map[string]any{"value": "12abc"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "string with spaces", attrs: map[string]any{"value": " 123 "}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "boolean string", attrs: map[string]any{"value": "true"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "boolean true", attrs: map[string]any{"value": true}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "boolean false", attrs: map[string]any{"value": false}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "NaN string", attrs: map[string]any{"value": "NaN"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "Infinity string", attrs: map[string]any{"value": "Infinity"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "negative inf string", attrs: map[string]any{"value": "-Inf"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "overflow string", attrs: map[string]any{"value": "1e400"}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "NaN number", attrs: map[string]any{"value": math.NaN()}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "positive infinity number", attrs: map[string]any{"value": math.Inf(1)}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "negative infinity number", attrs: map[string]any{"value": math.Inf(-1)}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "object value", attrs: map[string]any{"value": map[string]any{"n": 1}}, wantFloat: 0, wantOK: false, wantInt: 0},
		{name: "array value", attrs: map[string]any{"value": []any{1}}, wantFloat: 0, wantOK: false, wantInt: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotFloat, gotOK := attrFloatValue(tc.attrs, "value")
			if gotFloat != tc.wantFloat || gotOK != tc.wantOK {
				t.Errorf("attrFloatValue(%v) = (%v, %v), want (%v, %v)", tc.attrs, gotFloat, gotOK, tc.wantFloat, tc.wantOK)
			}
			if got := attrFloat(tc.attrs, "value"); got != tc.wantFloat {
				t.Errorf("attrFloat(%v) = %v, want %v", tc.attrs, got, tc.wantFloat)
			}
			if got := attrInt(tc.attrs, "value"); got != tc.wantInt {
				t.Errorf("attrInt(%v) = %v, want %v", tc.attrs, got, tc.wantInt)
			}
		})
	}
}

// TestStoreBatchNumericAttributeStrings checks that summaries read JSON
// numbers and decimal numeric strings while missing, invalid, boolean and
// non-finite values contribute zero, and request token attribution reads only
// JSON numbers.
func TestStoreBatchNumericAttributeStrings(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local)
	day := localDay(base)
	at := func(sequence int) time.Time {
		return base.Add(time.Duration(sequence) * time.Minute)
	}
	event := func(sequence int64, name string, attrs map[string]AttributeValue) BatchEvent {
		return makeBatchEvent(t, "key-1", 1, at(int(sequence)).Add(time.Second), name, sequence, at(int(sequence)), attrs)
	}

	events := []BatchEvent{
		event(1, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("123")}),
		event(2, "user_prompt", map[string]AttributeValue{"prompt_length": IntValue(100)}),
		event(3, "user_prompt", map[string]AttributeValue{}),
		event(4, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("abc")}),
		event(5, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("")}),
		event(6, "user_prompt", map[string]AttributeValue{"prompt_length": BoolValue(true)}),
		event(7, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("NaN")}),
		event(8, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("Infinity")}),
		event(9, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("12.5")}),

		event(10, "tool_result", map[string]AttributeValue{"tool_name": StringValue("Read"), "success": BoolValue(true), "duration_ms": StringValue("12.5")}),
		event(11, "tool_result", map[string]AttributeValue{"tool_name": StringValue("Read"), "success": BoolValue(true), "duration_ms": DoubleValue(7.5)}),
		event(12, "tool_result", map[string]AttributeValue{"tool_name": StringValue("Read"), "success": BoolValue(true)}),
		event(13, "tool_result", map[string]AttributeValue{"tool_name": StringValue("Read"), "success": BoolValue(true), "duration_ms": StringValue("abc")}),
		event(14, "tool_result", map[string]AttributeValue{"tool_name": StringValue("Read"), "success": BoolValue(true), "duration_ms": StringValue("")}),
		event(15, "tool_result", map[string]AttributeValue{"tool_name": StringValue("Read"), "success": BoolValue(true), "duration_ms": BoolValue(false)}),
		event(16, "tool_result", map[string]AttributeValue{"tool_name": StringValue("Read"), "success": BoolValue(true), "duration_ms": StringValue("NaN")}),
		event(17, "tool_result", map[string]AttributeValue{"tool_name": StringValue("Read"), "success": BoolValue(true), "duration_ms": StringValue("Inf")}),
		event(18, "tool_result", map[string]AttributeValue{"tool_name": StringValue("Read"), "success": BoolValue(true), "duration_ms": StringValue("1e400")}),
		event(19, "tool_result", map[string]AttributeValue{"tool_name": StringValue("Bash"), "success": BoolValue(true), "duration_ms": StringValue("123")}),
		event(20, "tool_result", map[string]AttributeValue{"tool_name": StringValue("Bash"), "success": BoolValue(false), "duration_ms": StringValue("0.5")}),

		event(21, "compaction", map[string]AttributeValue{"pre_tokens": StringValue("1000"), "post_tokens": StringValue("200"), "duration_ms": StringValue("150.5")}),
		event(22, "compaction", map[string]AttributeValue{"pre_tokens": IntValue(300), "post_tokens": IntValue(50), "duration_ms": DoubleValue(10)}),
		event(23, "compaction", map[string]AttributeValue{"pre_tokens": StringValue("bad"), "post_tokens": StringValue(""), "duration_ms": StringValue("bad")}),
		event(24, "compaction", map[string]AttributeValue{"pre_tokens": BoolValue(true), "post_tokens": StringValue("NaN"), "duration_ms": BoolValue(true)}),

		event(25, "subagent_completed", map[string]AttributeValue{"duration_ms": StringValue("5000.5")}),
		event(26, "subagent_completed", map[string]AttributeValue{"duration_ms": DoubleValue(100)}),
		event(27, "subagent_completed", map[string]AttributeValue{"duration_ms": StringValue("Infinity")}),

		event(28, "api_request", map[string]AttributeValue{
			"model":                 StringValue("claude-x"),
			"request_status":        StringValue("ok"),
			"agent_id":              StringValue("agent-1"),
			"input_tokens":          StringValue("100"),
			"output_tokens":         StringValue("20"),
			"cache_read_tokens":     StringValue("30"),
			"cache_creation_tokens": StringValue("40"),
		}),
		event(29, "api_request", map[string]AttributeValue{
			"model":                 StringValue("claude-x"),
			"request_status":        StringValue("ok"),
			"input_tokens":          IntValue(1),
			"output_tokens":         BoolValue(true),
			"cache_read_tokens":     StringValue(""),
			"cache_creation_tokens": StringValue("NaN"),
		}),
		event(30, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("0.49999999999999997225")}),
		event(31, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("0.4999999999999999723")}),
		event(32, "subagent_completed", map[string]AttributeValue{"duration_ms": StringValue("0.49999999999999997225")}),
	}
	mustStoreBatch(t, handle, Batch{Events: events}, nil)

	daily := readDaily(t, handle)
	wantDaily := dailyRow{
		SessionID:            1,
		Day:                  day,
		FirstAt:              at(1),
		LastAt:               at(32),
		APIRequests:          2,
		ToolCalls:            11,
		ToolFailures:         1,
		Compactions:          4,
		CompactionPreTokens:  1300,
		CompactionPostTokens: 250,
		Subagents:            4,
		SubagentDurationMS:   5100.5,
		Prompts:              11,
		PromptLength:         237,
	}
	if len(daily) != 1 || !sameDaily(daily[0], wantDaily) {
		t.Fatalf("daily = %+v, want %+v", daily, wantDaily)
	}

	wantTools := []dailyToolRow{
		{SessionID: 1, Day: day, ToolName: "Bash", Calls: 2, Failures: 1, DurationMS: 123.5},
		{SessionID: 1, Day: day, ToolName: "Read", Calls: 9, Failures: 0, DurationMS: 20},
	}
	if tools := readTools(t, handle); !sameTools(tools, wantTools) {
		t.Fatalf("tools = %+v, want %+v", tools, wantTools)
	}

	wantSplit := append(
		dailySplitRowsFor(1, day, overhead, 1, Tokens{Input: 1}),
		dailySplitRowsFor(1, day, unattributed, 1, Tokens{})...,
	)
	requireDailySplitRows(t, handle, wantSplit)
}

// TestStoreBatchNumericInt64RangeAndSaturation checks integer summaries ignore
// values outside int64, round half boundaries like math.Round with positive and
// negative boundaries in separate columns so they cannot cancel, and saturate
// sums at the int64 limits.
func TestStoreBatchNumericInt64RangeAndSaturation(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.Local)
	at := func(sequence int) time.Time {
		return base.Add(time.Duration(sequence) * time.Minute)
	}
	event := func(sequence int64, name string, attrs map[string]AttributeValue) BatchEvent {
		return makeBatchEvent(t, "key-1", 1, at(int(sequence)).Add(time.Second), name, sequence, at(int(sequence)), attrs)
	}

	events := []BatchEvent{
		event(1, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("1e19")}),
		event(2, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("-1e19")}),
		event(3, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("9223372036854774784")}),
		event(4, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("-9223372036854775808")}),
		event(5, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("0.49999999999999994")}),
		event(6, "compaction", map[string]AttributeValue{"pre_tokens": StringValue("-0.49999999999999994"), "post_tokens": StringValue("0")}),
	}
	mustStoreBatch(t, handle, Batch{Events: events}, nil)
	daily := readDaily(t, handle)
	if len(daily) != 1 || daily[0].Prompts != 5 || daily[0].PromptLength != -1024 ||
		daily[0].Compactions != 1 || daily[0].CompactionPreTokens != 0 {
		t.Fatalf("daily summary = %+v, want 5 prompts, prompt_length -1024, 1 compaction and pre_tokens 0", daily)
	}

	saturated := openTelemetryTestDB(t)
	overflowEvents := []BatchEvent{
		makeBatchEvent(t, "key-1", 1, at(1).Add(time.Second), "user_prompt", 1, at(1), map[string]AttributeValue{
			"prompt_length": StringValue("9223372036854774784"),
		}),
		makeBatchEvent(t, "key-1", 1, at(2).Add(time.Second), "user_prompt", 2, at(2), map[string]AttributeValue{
			"prompt_length": StringValue("9223372036854774784"),
		}),
		makeBatchEvent(t, "key-1", 1, at(3).Add(time.Second), "compaction", 3, at(3), map[string]AttributeValue{
			"pre_tokens": StringValue("-9223372036854775808"), "post_tokens": StringValue("9223372036854774784"),
		}),
		makeBatchEvent(t, "key-1", 1, at(4).Add(time.Second), "compaction", 4, at(4), map[string]AttributeValue{
			"pre_tokens": StringValue("-9223372036854775808"), "post_tokens": StringValue("9223372036854774784"),
		}),
	}
	mustStoreBatch(t, saturated, Batch{Events: overflowEvents}, nil)
	daily = readDaily(t, saturated)
	if len(daily) != 1 || daily[0].PromptLength != math.MaxInt64 ||
		daily[0].CompactionPreTokens != math.MinInt64 || daily[0].CompactionPostTokens != math.MaxInt64 {
		t.Fatalf("saturated daily summary = %+v, want prompt_length max, pre_tokens min, post_tokens max", daily)
	}
}

// TestStoreBatchFloatSummationSequential confirms the store still sums float
// duration attributes sequentially within a batch and then adds the batch
// delta to the stored row, unlike the compensated SQLite SUM used by the
// numeric summary backfill.
func TestStoreBatchFloatSummationSequential(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 11, 0, 0, 0, time.Local)
	events := make([]BatchEvent, 0, 3)
	for i, value := range []float64{0.1, 0.2, 0.3} {
		at := base.Add(time.Duration(i+1) * time.Minute)
		events = append(events, makeBatchEvent(t, "key-1", 1, at, "subagent_completed", int64(i+1), at,
			map[string]AttributeValue{"duration_ms": DoubleValue(value)}))
	}
	mustStoreBatch(t, handle, Batch{Events: events}, nil)
	daily := readDaily(t, handle)
	if len(daily) != 1 || daily[0].SubagentDurationMS != 0.6000000000000001 {
		t.Fatalf("sequential float sum = %+v, want 0.6000000000000001", daily)
	}
}

// TestStoreBatchToolSuccessParsing checks that tool_result success accepts
// boolean and exact "true"/"false" strings while missing or invalid values are
// not counted as failures, and that daily and session tool totals match.
func TestStoreBatchToolSuccessParsing(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local)
	day := localDay(base)
	read := func(success AttributeValue, include bool) map[string]AttributeValue {
		attrs := map[string]AttributeValue{"tool_name": StringValue("Read"), "duration_ms": DoubleValue(5)}
		if include {
			attrs["success"] = success
		}
		return attrs
	}
	bash := func(success AttributeValue, include bool) map[string]AttributeValue {
		attrs := map[string]AttributeValue{"tool_name": StringValue("Bash"), "duration_ms": DoubleValue(7)}
		if include {
			attrs["success"] = success
		}
		return attrs
	}
	cases := []map[string]AttributeValue{
		read(StringValue("true"), true),
		read(StringValue("false"), true),
		read(AttributeValue{}, false),
		read(StringValue("TRUE"), true),
		read(StringValue(" true "), true),
		read(StringValue("yes"), true),
		read(StringValue("1"), true),
		read(StringValue(""), true),
		bash(BoolValue(true), true),
		bash(BoolValue(false), true),
		bash(IntValue(0), true),
	}
	events := make([]BatchEvent, 0, len(cases))
	for i, attrs := range cases {
		at := base.Add(time.Duration(i+1) * time.Minute)
		events = append(events, makeBatchEvent(t, "key-1", 1, at.Add(time.Second), "tool_result", int64(i+1), at, attrs))
	}
	mustStoreBatch(t, handle, Batch{Events: events}, nil)

	daily := readDaily(t, handle)
	if len(daily) != 1 {
		t.Fatalf("daily = %+v, want 1 row", daily)
	}
	if daily[0].ToolCalls != 11 || daily[0].ToolFailures != 2 {
		t.Fatalf("daily tool calls/failures = (%d, %d), want (11, 2)", daily[0].ToolCalls, daily[0].ToolFailures)
	}
	wantTools := []dailyToolRow{
		{SessionID: 1, Day: day, ToolName: "Bash", Calls: 3, Failures: 1, DurationMS: 21},
		{SessionID: 1, Day: day, ToolName: "Read", Calls: 8, Failures: 1, DurationMS: 40},
	}
	if tools := readTools(t, handle); !sameTools(tools, wantTools) {
		t.Fatalf("tools = %+v, want %+v", tools, wantTools)
	}

	usage := querySessionUsage(t, handle, []session.SessionID{1}, Day(day), Day(day))
	wantUsage := []ToolUse{
		{Name: "Bash", Calls: 3, Failures: 1},
		{Name: "Read", Calls: 8, Failures: 1},
	}
	if got := usage[1].Tools; !reflect.DeepEqual(got, wantUsage) {
		t.Fatalf("SessionUsage tools = %+v, want %+v", got, wantUsage)
	}
}

// TestStoreBatchReplayMinutes checks that StoreBatch adds each inserted event
// and finite point to its session's minute in telemetry_minutes, leaves out
// duplicates and non-finite points, and adds a later batch to the same minute
// with token sums saturating at the int64 limits.
func TestStoreBatchReplayMinutes(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	minute := base.Unix() / 60
	at := func(seconds int) time.Time { return base.Add(time.Duration(seconds) * time.Second) }
	event := func(sequence int64, seconds int, name string, attrs map[string]AttributeValue) BatchEvent {
		return makeBatchEvent(t, "key-1", 1, at(seconds), name, sequence, at(seconds), attrs)
	}
	request := func(sequence int64, seconds int, input, output, cacheRead, cacheCreation int64) BatchEvent {
		return event(sequence, seconds, "api_request", map[string]AttributeValue{
			"input_tokens":          IntValue(input),
			"output_tokens":         IntValue(output),
			"cache_read_tokens":     IntValue(cacheRead),
			"cache_creation_tokens": IntValue(cacheCreation),
		})
	}
	active := func(seconds int, value float64) BatchPoint {
		return makeBatchPoint(t, "key-1", 1, at(seconds), "claude_code.active_time.total", base, at(seconds), value, map[string]AttributeValue{
			"type": StringValue("user"),
		})
	}
	nanActive := active(11, 1)
	nanActive.Value = math.NaN()

	first := mustStoreBatch(t, handle, Batch{
		Events: []BatchEvent{
			request(1, 1, 10, 20, 30, 40),
			request(1, 1, 10, 20, 30, 40),
			event(2, 2, "api_error", map[string]AttributeValue{"status_code": StringValue("500")}),
			event(3, 3, "tool_result", map[string]AttributeValue{"tool_name": StringValue("Bash"), "success": BoolValue(false)}),
			event(4, 4, "tool_result", map[string]AttributeValue{"tool_name": StringValue("Bash"), "success": StringValue("true")}),
			event(5, 5, "compaction", nil),
			event(6, 6, "subagent_completed", nil),
			event(7, 7, "user_prompt", map[string]AttributeValue{"prompt_length": IntValue(3)}),
			request(8, 61, 1, 1, 1, 1),
			makeBatchEvent(t, "key-2", 2, at(5), "user_prompt", 1, at(5), nil),
		},
		Points: []BatchPoint{
			active(10, 1.5),
			active(10, 1.5),
			nanActive,
			makeBatchPoint(t, "key-1", 1, at(12), "claude_code.token.usage", base, at(12), 100, map[string]AttributeValue{
				"model": StringValue("claude-x"),
				"type":  StringValue("input"),
			}),
			makeBatchPoint(t, "key-1", 1, at(125), "claude_code.commit.count", base, at(125), 1, nil),
		},
	}, nil)
	if first.InsertedEvents != 9 || first.InsertedPoints != 3 {
		t.Fatalf("first batch inserted %d events and %d points, want 9 and 3", first.InsertedEvents, first.InsertedPoints)
	}
	requireMinuteRows(t, "first batch", readMinutes(t, handle), []minuteRow{
		{
			SessionID: 1, Minute: minute, Records: 9, Requests: 1, Errors: 1, ToolCalls: 2, ToolFailures: 1,
			Compactions: 1, Subagents: 1, InputTokens: 10, OutputTokens: 20, CacheReadTokens: 30, CacheCreationTokens: 40,
			ActiveSeconds: 1.5,
		},
		{SessionID: 1, Minute: minute + 1, Records: 1, Requests: 1, InputTokens: 1, OutputTokens: 1, CacheReadTokens: 1, CacheCreationTokens: 1},
		{SessionID: 1, Minute: minute + 2, Records: 1},
		{SessionID: 2, Minute: minute, Records: 1},
	})

	second := mustStoreBatch(t, handle, Batch{
		Events: []BatchEvent{request(1, 1, 10, 20, 30, 40), request(9, 30, 1, 2, 3, 4)},
		Points: []BatchPoint{active(10, 1.5), active(40, 2)},
	}, first.NewRuns)
	if second.InsertedEvents != 1 || second.InsertedPoints != 1 {
		t.Fatalf("second batch inserted %d events and %d points, want 1 and 1", second.InsertedEvents, second.InsertedPoints)
	}
	requireMinuteRows(t, "second batch", readMinutes(t, handle), []minuteRow{
		{
			SessionID: 1, Minute: minute, Records: 11, Requests: 2, Errors: 1, ToolCalls: 2, ToolFailures: 1,
			Compactions: 1, Subagents: 1, InputTokens: 11, OutputTokens: 22, CacheReadTokens: 33, CacheCreationTokens: 44,
			ActiveSeconds: 3.5,
		},
		{SessionID: 1, Minute: minute + 1, Records: 1, Requests: 1, InputTokens: 1, OutputTokens: 1, CacheReadTokens: 1, CacheCreationTokens: 1},
		{SessionID: 1, Minute: minute + 2, Records: 1},
		{SessionID: 2, Minute: minute, Records: 1},
	})

	cached := make(map[string]RunID)
	for sequence := int64(1); sequence <= 2; sequence++ {
		result := mustStoreBatch(t, handle, Batch{Events: []BatchEvent{
			makeBatchEvent(t, "key-3", 3, at(600), "api_request", sequence, at(600), map[string]AttributeValue{
				"input_tokens":  IntValue(9223372036854774784),
				"output_tokens": IntValue(math.MinInt64),
			}),
		}}, cached)
		maps.Copy(cached, result.NewRuns)
	}
	minutes := readMinutes(t, handle)
	if last := minutes[len(minutes)-1]; last.SessionID != 3 || last.Records != 2 ||
		last.InputTokens != math.MaxInt64 || last.OutputTokens != math.MinInt64 {
		t.Fatalf("minute after two large batches = %+v, want 2 records with saturated input and output tokens", last)
	}
}

// TestReplayMinutesWriterMatchesBackfill checks that the minute rows StoreBatch
// writes for seeded random telemetry, duplicates included, equal the rows
// RebuildReplayMinutes rebuilds from the same raw rows, with active seconds
// equal up to rounding.
func TestReplayMinutesWriterMatchesBackfill(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	rng := rand.New(rand.NewPCG(1255, 2013))
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	names := []string{"api_request", "api_error", "tool_result", "compaction", "subagent_completed", "user_prompt", "tool_decision"}
	tokenAttrs := []string{"input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens"}
	tokenValue := func() AttributeValue {
		switch rng.IntN(7) {
		case 0:
			return IntValue(rng.Int64N(200_000))
		case 1:
			return DoubleValue(float64(rng.IntN(20_000)) / 4)
		case 2:
			return DoubleValue(float64(rng.IntN(1_000)) + 0.5)
		case 3:
			return IntValue(-rng.Int64N(1_000))
		case 4:
			return StringValue("123")
		case 5:
			return DoubleValue(1e19)
		default:
			return DoubleValue(0.49999999999999994)
		}
	}
	successValue := func() (AttributeValue, bool) {
		switch rng.IntN(6) {
		case 0:
			return BoolValue(false), true
		case 1:
			return BoolValue(true), true
		case 2:
			return StringValue("false"), true
		case 3:
			return StringValue("False"), true
		case 4:
			return IntValue(0), true
		default:
			return AttributeValue{}, false
		}
	}
	randomAt := func() time.Time { return base.Add(time.Duration(rng.Int64N(int64(30 * time.Minute)))) }

	cached := make(map[string]RunID)
	sequences := make(map[string]int64)
	sent := make([]BatchEvent, 0)
	for range 20 {
		var batch Batch
		for range 40 {
			sid := session.SessionID(1 + rng.IntN(3))
			key := fmt.Sprintf("key-%d", sid)
			sequences[key]++
			name := names[rng.IntN(len(names))]
			attrs := make(map[string]AttributeValue)
			switch name {
			case "api_request":
				for _, attr := range tokenAttrs {
					if rng.IntN(5) != 0 {
						attrs[attr] = tokenValue()
					}
				}
			case "tool_result":
				attrs["tool_name"] = StringValue("Bash")
				if value, ok := successValue(); ok {
					attrs["success"] = value
				}
			}
			when := randomAt()
			event := makeBatchEvent(t, key, sid, when, name, sequences[key], when, attrs)
			batch.Events = append(batch.Events, event)
			sent = append(sent, event)
		}
		for range 5 {
			batch.Events = append(batch.Events, sent[rng.IntN(len(sent))])
		}
		for range 15 {
			sid := session.SessionID(1 + rng.IntN(3))
			key := fmt.Sprintf("key-%d", sid)
			when := randomAt()
			point := makeBatchPoint(t, key, sid, when, "claude_code.active_time.total", when.Add(-time.Minute), when, rng.Float64()*30,
				map[string]AttributeValue{"type": StringValue("user")})
			if rng.IntN(4) == 0 {
				point = makeBatchPoint(t, key, sid, when, "claude_code.token.usage", when.Add(-time.Minute), when, float64(rng.IntN(1_000)),
					map[string]AttributeValue{"model": StringValue("claude-x"), "type": StringValue("input")})
			}
			batch.Points = append(batch.Points, point)
		}
		result := mustStoreBatch(t, handle, batch, cached)
		for key, id := range result.NewRuns {
			cached[key] = id
		}
	}

	// A timestamp 400 microseconds before a minute boundary belongs to the
	// earlier minute; the backfill relies on SQLite truncating the fractional
	// second to get the same minute as the writer.
	edge := base.Add(44*time.Minute + 59*time.Second + 999_600*time.Microsecond)
	sequences["key-1"]++
	edgeEvent := makeBatchEvent(t, "key-1", 1, edge, "user_prompt", sequences["key-1"], edge, nil)
	edgePoint := makeBatchPoint(t, "key-1", 1, edge, "claude_code.active_time.total", edge.Add(-time.Minute), edge, 7,
		map[string]AttributeValue{"type": StringValue("user")})
	mustStoreBatch(t, handle, Batch{Events: []BatchEvent{edgeEvent}, Points: []BatchPoint{edgePoint}}, cached)

	written := readMinutes(t, handle)
	edgeMinute := base.Add(44*time.Minute).Unix() / 60
	var edgeRecords int64
	for _, row := range written {
		if row.Minute == edgeMinute && row.SessionID == 1 {
			edgeRecords = row.Records
		}
		if row.Minute == edgeMinute+1 && row.SessionID == 1 {
			t.Fatalf("writer put the :59.9996 telemetry in minute %d, want %d", row.Minute, edgeMinute)
		}
	}
	if edgeRecords != 2 {
		t.Fatalf("writer minute %d of session 1 has %d records, want the :59.9996 event and point", edgeMinute, edgeRecords)
	}
	var records int64
	for _, row := range written {
		records += row.Records
	}
	if raw := rowCount(t, handle, "telemetry_events") + rowCount(t, handle, "telemetry_points"); len(written) == 0 || records != raw {
		t.Fatalf("written minute rows = %d with %d records, want records equal to %d raw rows", len(written), records, raw)
	}
	if err := dbtx.Write(context.Background(), handle, RebuildReplayMinutes); err != nil {
		t.Fatalf("RebuildReplayMinutes: %v", err)
	}
	requireMinuteRows(t, "rebuilt", readMinutes(t, handle), written)
}
