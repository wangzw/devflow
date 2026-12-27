package telemetry

import (
	"context"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func readAgentRows(t testing.TB, handle *gorm.DB) []agentRow {
	t.Helper()
	rows := make([]agentRow, 0)
	if err := handle.Table("telemetry_agents").Order("run_id, agent_id").Find(&rows).Error; err != nil {
		t.Fatalf("read agents: %v", err)
	}
	return rows
}

func readLinkTokenRows(t testing.TB, handle *gorm.DB) []linkTokenRow {
	t.Helper()
	rows := make([]linkTokenRow, 0)
	if err := handle.Table("telemetry_link_tokens").Order("link_id, session_id, day, \"type\"").Find(&rows).Error; err != nil {
		t.Fatalf("read link tokens: %v", err)
	}
	return rows
}

func readDailySplitRows(t testing.TB, handle *gorm.DB) []dailySplitRow {
	t.Helper()
	rows := make([]dailySplitRow, 0)
	if err := handle.Table("telemetry_daily_split").Order("session_id, day, attributed, \"type\"").Find(&rows).Error; err != nil {
		t.Fatalf("read daily split: %v", err)
	}
	return rows
}

func sortedAgentRows(rows []agentRow) []agentRow {
	out := make([]agentRow, len(rows))
	copy(out, rows)
	sort.Slice(out, func(i, j int) bool {
		if out[i].RunID != out[j].RunID {
			return out[i].RunID < out[j].RunID
		}
		return out[i].AgentID < out[j].AgentID
	})
	return out
}

func sortedLinkTokenRows(rows []linkTokenRow) []linkTokenRow {
	out := make([]linkTokenRow, len(rows))
	copy(out, rows)
	sort.Slice(out, func(i, j int) bool {
		if out[i].LinkID != out[j].LinkID {
			return out[i].LinkID < out[j].LinkID
		}
		if out[i].SessionID != out[j].SessionID {
			return out[i].SessionID < out[j].SessionID
		}
		if out[i].Day != out[j].Day {
			return out[i].Day < out[j].Day
		}
		return out[i].Type < out[j].Type
	})
	return out
}

func sortedDailySplitRows(rows []dailySplitRow) []dailySplitRow {
	out := make([]dailySplitRow, len(rows))
	copy(out, rows)
	sort.Slice(out, func(i, j int) bool {
		if out[i].SessionID != out[j].SessionID {
			return out[i].SessionID < out[j].SessionID
		}
		if out[i].Day != out[j].Day {
			return out[i].Day < out[j].Day
		}
		if out[i].Attributed != out[j].Attributed {
			return out[i].Attributed < out[j].Attributed
		}
		return out[i].Type < out[j].Type
	})
	return out
}

func requireAgentRows(t testing.TB, handle *gorm.DB, want []agentRow) {
	t.Helper()
	got := sortedAgentRows(readAgentRows(t, handle))
	want = sortedAgentRows(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("telemetry_agents = %+v, want %+v", got, want)
	}
}

func requireLinkTokenRows(t testing.TB, handle *gorm.DB, want []linkTokenRow) {
	t.Helper()
	got := sortedLinkTokenRows(readLinkTokenRows(t, handle))
	want = sortedLinkTokenRows(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("telemetry_link_tokens = %+v, want %+v", got, want)
	}
}

func requireDailySplitRows(t testing.TB, handle *gorm.DB, want []dailySplitRow) {
	t.Helper()
	got := sortedDailySplitRows(readDailySplitRows(t, handle))
	want = sortedDailySplitRows(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("telemetry_daily_split = %+v, want %+v", got, want)
	}
}

func linkTokenRowsFor(linkID ledger.LinkID, sid session.SessionID, day string, requests int64, tokens Tokens) []linkTokenRow {
	rows := make([]linkTokenRow, 0, 4)
	if requests != 0 || tokens.Input != 0 {
		rows = append(rows, linkTokenRow{LinkID: linkID, SessionID: sid, Day: day, Type: tokenTypeInput, Tokens: tokens.Input, Requests: requests})
	}
	if tokens.Output != 0 {
		rows = append(rows, linkTokenRow{LinkID: linkID, SessionID: sid, Day: day, Type: tokenTypeOutput, Tokens: tokens.Output})
	}
	if tokens.CacheRead != 0 {
		rows = append(rows, linkTokenRow{LinkID: linkID, SessionID: sid, Day: day, Type: tokenTypeCacheRead, Tokens: tokens.CacheRead})
	}
	if tokens.CacheCreation != 0 {
		rows = append(rows, linkTokenRow{LinkID: linkID, SessionID: sid, Day: day, Type: tokenTypeCacheCreation, Tokens: tokens.CacheCreation})
	}
	return rows
}

func dailySplitRowsFor(sid session.SessionID, day, attributed string, requests int64, tokens Tokens) []dailySplitRow {
	rows := make([]dailySplitRow, 0, 4)
	if requests != 0 || tokens.Input != 0 {
		rows = append(rows, dailySplitRow{SessionID: sid, Day: day, Attributed: attributed, Type: tokenTypeInput, Tokens: tokens.Input, Requests: requests})
	}
	if tokens.Output != 0 {
		rows = append(rows, dailySplitRow{SessionID: sid, Day: day, Attributed: attributed, Type: tokenTypeOutput, Tokens: tokens.Output})
	}
	if tokens.CacheRead != 0 {
		rows = append(rows, dailySplitRow{SessionID: sid, Day: day, Attributed: attributed, Type: tokenTypeCacheRead, Tokens: tokens.CacheRead})
	}
	if tokens.CacheCreation != 0 {
		rows = append(rows, dailySplitRow{SessionID: sid, Day: day, Attributed: attributed, Type: tokenTypeCacheCreation, Tokens: tokens.CacheCreation})
	}
	return rows
}

func requireLinkTokenRequestSum(t testing.TB, handle *gorm.DB, linkID ledger.LinkID, sid session.SessionID, day string, want int64) {
	t.Helper()
	var got int64
	if err := handle.Raw(
		`SELECT COALESCE(SUM(requests), 0) FROM telemetry_link_tokens WHERE link_id = ? AND session_id = ? AND day = ?`,
		int64(linkID), int64(sid), day,
	).Scan(&got).Error; err != nil {
		t.Fatalf("sum link token requests: %v", err)
	}
	if got != want {
		t.Fatalf("telemetry_link_tokens requests for link %d session %d day %s = %d, want %d", linkID, sid, day, got, want)
	}
}

func requireDailySplitRequestSum(t testing.TB, handle *gorm.DB, sid session.SessionID, day, attributed string, want int64) {
	t.Helper()
	var got int64
	if err := handle.Raw(
		`SELECT COALESCE(SUM(requests), 0) FROM telemetry_daily_split WHERE session_id = ? AND day = ? AND attributed = ?`,
		int64(sid), day, attributed,
	).Scan(&got).Error; err != nil {
		t.Fatalf("sum daily split requests: %v", err)
	}
	if got != want {
		t.Fatalf("telemetry_daily_split requests for session %d day %s attributed %q = %d, want %d", sid, day, attributed, got, want)
	}
}

func attributionRequestAttrs(status, agentID, parentAgentID, workflowRunID string, tokens Tokens) map[string]AttributeValue {
	attrs := map[string]AttributeValue{
		"model":                 StringValue("claude-x"),
		"duration_ms":           DoubleValue(100),
		"request_status":        StringValue(status),
		"input_tokens":          IntValue(tokens.Input),
		"output_tokens":         IntValue(tokens.Output),
		"cache_read_tokens":     IntValue(tokens.CacheRead),
		"cache_creation_tokens": IntValue(tokens.CacheCreation),
	}
	if agentID != "" {
		attrs["agent_id"] = StringValue(agentID)
	}
	if parentAgentID != "" {
		attrs["parent_agent_id"] = StringValue(parentAgentID)
	}
	if workflowRunID != "" {
		attrs["workflow.run_id"] = StringValue(workflowRunID)
	}
	return attrs
}

func agentEventAttrs(agentID, parentAgentID, workflowRunID string) map[string]AttributeValue {
	attrs := make(map[string]AttributeValue)
	if agentID != "" {
		attrs["agent_id"] = StringValue(agentID)
	}
	if parentAgentID != "" {
		attrs["parent_agent_id"] = StringValue(parentAgentID)
	}
	if workflowRunID != "" {
		attrs["workflow.run_id"] = StringValue(workflowRunID)
	}
	return attrs
}

// TestStoreAttributionResolutionMatrix checks attribution resolution and aggregate placement for each outcome.
func TestStoreAttributionResolutionMatrix(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local)
	day := base.Format("2006-01-02")
	tokens := Tokens{Input: 11, Output: 22, CacheRead: 33, CacheCreation: 44}

	t.Run("direct agent link", func(t *testing.T) {
		t.Parallel()
		handle := openTelemetryTestDB(t)
		result := mustStoreBatch(t, handle, Batch{
			Events: []BatchEvent{
				makeBatchEvent(t, "key-1", 1, base, "api_request", 1, base, attributionRequestAttrs("ok", "a1", "", "", tokens)),
			},
			Links: linkTable{{kind: ledger.LinkAgent, ref: "a1"}: 7},
		}, nil)
		if result.InsertedEvents != 1 {
			t.Fatalf("InsertedEvents = %d, want 1", result.InsertedEvents)
		}
		events := readEvents(t, handle)
		if len(events) != 1 || events[0].AgentID != "a1" || events[0].WorkflowRunID != "" ||
			events[0].Attributed != link || events[0].LinkID != 7 {
			t.Fatalf("events = %+v, want one api_request linked to 7", events)
		}
		requireAgentRows(t, handle, []agentRow{{RunID: result.NewRuns["key-1"], AgentID: "a1"}})
		requireLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, day, 1, tokens))
		requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, link, 1, tokens))
	})

	t.Run("multi level ancestor agent link beats workflows", func(t *testing.T) {
		t.Parallel()
		handle := openTelemetryTestDB(t)
		result := mustStoreBatch(t, handle, Batch{
			Events: []BatchEvent{
				makeBatchEvent(t, "key-1", 1, base, "user_prompt", 1, base, agentEventAttrs("a3", "", "wf_ancestor")),
				makeBatchEvent(t, "key-1", 1, base, "user_prompt", 2, base, agentEventAttrs("a2", "a3", "")),
				makeBatchEvent(t, "key-1", 1, base, "api_request", 3, base, attributionRequestAttrs("ok", "a1", "a2", "wf_ev", tokens)),
			},
			Links: linkTable{
				{kind: ledger.LinkAgent, ref: "a3"}:             12,
				{kind: ledger.LinkWorkflow, ref: "wf_ev"}:       20,
				{kind: ledger.LinkWorkflow, ref: "wf_ancestor"}: 21,
			},
		}, nil)
		if result.InsertedEvents != 3 {
			t.Fatalf("InsertedEvents = %d, want 3", result.InsertedEvents)
		}
		events := readEvents(t, handle)
		if len(events) != 3 {
			t.Fatalf("events = %+v, want 3", events)
		}
		req := events[2]
		if req.Name != "api_request" || req.AgentID != "a1" || req.WorkflowRunID != "wf_ev" ||
			req.Attributed != link || req.LinkID != 12 {
			t.Fatalf("api_request row = %+v, want linked to 12", req)
		}
		requireAgentRows(t, handle, []agentRow{
			{RunID: result.NewRuns["key-1"], AgentID: "a1", ParentAgentID: "a2", WorkflowRunID: "wf_ev"},
			{RunID: result.NewRuns["key-1"], AgentID: "a2", ParentAgentID: "a3"},
			{RunID: result.NewRuns["key-1"], AgentID: "a3", WorkflowRunID: "wf_ancestor"},
		})
		requireLinkTokenRows(t, handle, linkTokenRowsFor(12, 1, day, 1, tokens))
		requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, link, 1, tokens))
	})

	t.Run("event workflow link before ancestor workflow", func(t *testing.T) {
		t.Parallel()
		handle := openTelemetryTestDB(t)
		result := mustStoreBatch(t, handle, Batch{
			Events: []BatchEvent{
				makeBatchEvent(t, "key-1", 1, base, "user_prompt", 1, base, agentEventAttrs("a_parent", "", "wf_ancestor")),
				makeBatchEvent(t, "key-1", 1, base, "api_request", 2, base, attributionRequestAttrs("ok", "a_child", "a_parent", "wf_event", tokens)),
			},
			Links: linkTable{
				{kind: ledger.LinkWorkflow, ref: "wf_event"}:    20,
				{kind: ledger.LinkWorkflow, ref: "wf_ancestor"}: 21,
			},
		}, nil)
		if result.InsertedEvents != 2 {
			t.Fatalf("InsertedEvents = %d, want 2", result.InsertedEvents)
		}
		events := readEvents(t, handle)
		if len(events) != 2 || events[1].Attributed != link || events[1].LinkID != 20 {
			t.Fatalf("events = %+v, want event workflow link 20", events)
		}
		requireLinkTokenRows(t, handle, linkTokenRowsFor(20, 1, day, 1, tokens))
		requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, link, 1, tokens))
	})

	t.Run("ancestor workflow link", func(t *testing.T) {
		t.Parallel()
		handle := openTelemetryTestDB(t)
		result := mustStoreBatch(t, handle, Batch{
			Events: []BatchEvent{
				makeBatchEvent(t, "key-1", 1, base, "user_prompt", 1, base, agentEventAttrs("a_parent", "", "wf_parent")),
				makeBatchEvent(t, "key-1", 1, base, "api_request", 2, base, attributionRequestAttrs("ok", "a_child", "a_parent", "", tokens)),
			},
			Links: linkTable{{kind: ledger.LinkWorkflow, ref: "wf_parent"}: 21},
		}, nil)
		if result.InsertedEvents != 2 {
			t.Fatalf("InsertedEvents = %d, want 2", result.InsertedEvents)
		}
		events := readEvents(t, handle)
		if len(events) != 2 || events[1].Attributed != link || events[1].LinkID != 21 {
			t.Fatalf("events = %+v, want ancestor workflow link 21", events)
		}
		requireLinkTokenRows(t, handle, linkTokenRowsFor(21, 1, day, 1, tokens))
		requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, link, 1, tokens))
	})

	t.Run("workflow link without agent id", func(t *testing.T) {
		t.Parallel()
		handle := openTelemetryTestDB(t)
		result := mustStoreBatch(t, handle, Batch{
			Events: []BatchEvent{
				makeBatchEvent(t, "key-1", 1, base, "api_request", 1, base, attributionRequestAttrs("ok", "", "", "wf_main", tokens)),
			},
			Links: linkTable{{kind: ledger.LinkWorkflow, ref: "wf_main"}: 30},
		}, nil)
		if result.InsertedEvents != 1 {
			t.Fatalf("InsertedEvents = %d, want 1", result.InsertedEvents)
		}
		events := readEvents(t, handle)
		if len(events) != 1 || events[0].AgentID != "" || events[0].WorkflowRunID != "wf_main" ||
			events[0].Attributed != link || events[0].LinkID != 30 {
			t.Fatalf("events = %+v, want workflow link 30", events)
		}
		requireAgentRows(t, handle, nil)
		requireLinkTokenRows(t, handle, linkTokenRowsFor(30, 1, day, 1, tokens))
		requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, link, 1, tokens))
	})

	t.Run("agent link takes precedence over workflow", func(t *testing.T) {
		t.Parallel()
		handle := openTelemetryTestDB(t)
		mustStoreBatch(t, handle, Batch{
			Events: []BatchEvent{
				makeBatchEvent(t, "key-1", 1, base, "api_request", 1, base, attributionRequestAttrs("ok", "a1", "", "wf1", tokens)),
			},
			Links: linkTable{
				{kind: ledger.LinkAgent, ref: "a1"}:     7,
				{kind: ledger.LinkWorkflow, ref: "wf1"}: 20,
			},
		}, nil)
		events := readEvents(t, handle)
		if len(events) != 1 || events[0].Attributed != link || events[0].LinkID != 7 {
			t.Fatalf("events = %+v, want direct agent link 7", events)
		}
		requireLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, day, 1, tokens))
		requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, link, 1, tokens))
	})

	t.Run("main session requests are overhead", func(t *testing.T) {
		t.Parallel()
		handle := openTelemetryTestDB(t)
		second := Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4}
		mustStoreBatch(t, handle, Batch{
			Events: []BatchEvent{
				makeBatchEvent(t, "key-1", 1, base, "api_request", 1, base, attributionRequestAttrs("ok", "", "", "", tokens)),
				makeBatchEvent(t, "key-1", 1, base, "api_request", 2, base, attributionRequestAttrs("failed", "", "", "wf_missing", second)),
			},
			Links: linkTable{{kind: ledger.LinkWorkflow, ref: "wf_other"}: 30},
		}, nil)
		events := readEvents(t, handle)
		if len(events) != 2 || events[0].Attributed != overhead || events[0].LinkID != 0 ||
			events[0].WorkflowRunID != "" || events[1].Attributed != overhead || events[1].LinkID != 0 ||
			events[1].WorkflowRunID != "wf_missing" {
			t.Fatalf("events = %+v, want overhead with zero link IDs", events)
		}
		wantTokens := Tokens{Input: 12, Output: 24, CacheRead: 36, CacheCreation: 48}
		requireAgentRows(t, handle, nil)
		requireLinkTokenRows(t, handle, nil)
		requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, overhead, 2, wantTokens))
	})

	t.Run("unregistered agent is unattributed", func(t *testing.T) {
		t.Parallel()
		handle := openTelemetryTestDB(t)
		result := mustStoreBatch(t, handle, Batch{
			Events: []BatchEvent{
				makeBatchEvent(t, "key-1", 1, base, "api_request", 1, base, attributionRequestAttrs("cancelled", "a_unknown", "", "wf_missing", tokens)),
			},
			Links: linkTable{{kind: ledger.LinkWorkflow, ref: "wf_other"}: 20},
		}, nil)
		events := readEvents(t, handle)
		if len(events) != 1 || events[0].Attributed != unattributed || events[0].LinkID != 0 ||
			events[0].AgentID != "a_unknown" || events[0].WorkflowRunID != "wf_missing" {
			t.Fatalf("events = %+v, want unattributed", events)
		}
		requireAgentRows(t, handle, []agentRow{{
			RunID: result.NewRuns["key-1"], AgentID: "a_unknown", WorkflowRunID: "wf_missing",
		}})
		requireLinkTokenRows(t, handle, nil)
		requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, unattributed, 1, tokens))
	})
}

// TestStoreAttributionTokenRowsAndRequestCounts checks token rows and that request counts are stored only in input rows for linked, zero-token, overhead and unattributed requests.
func TestStoreAttributionTokenRowsAndRequestCounts(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local)
	day := base.Format("2006-01-02")

	okTokens := Tokens{Input: 100, Output: 20, CacheRead: 30, CacheCreation: 40}
	failedTokens := Tokens{Input: 10, Output: 2, CacheRead: 3, CacheCreation: 4}
	overheadTokens := Tokens{Input: 5, Output: 6, CacheRead: 7, CacheCreation: 8}
	unattributedTokens := Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4}
	linkTokens := Tokens{Input: 110, Output: 22, CacheRead: 33, CacheCreation: 44}

	batch := Batch{
		Events: []BatchEvent{
			makeBatchEvent(t, "key-1", 1, base, "api_request", 1, base, attributionRequestAttrs("ok", "a1", "", "", okTokens)),
			makeBatchEvent(t, "key-1", 1, base, "api_request", 2, base, attributionRequestAttrs("failed", "a1", "", "", failedTokens)),
			makeBatchEvent(t, "key-1", 1, base, "api_request", 3, base, attributionRequestAttrs("cancelled", "a1", "", "", Tokens{})),
			makeBatchEvent(t, "key-1", 1, base, "api_request", 4, base, attributionRequestAttrs("ok", "a2", "", "", Tokens{})),
			makeBatchEvent(t, "key-1", 1, base, "api_request", 5, base, attributionRequestAttrs("ok", "", "", "", overheadTokens)),
			makeBatchEvent(t, "key-1", 1, base, "api_request", 6, base, attributionRequestAttrs("ok", "a_unknown", "", "", unattributedTokens)),
			makeBatchEvent(t, "key-2", 2, base.Add(time.Minute), "api_request", 1, base.Add(time.Minute), attributionRequestAttrs("ok", "", "", "", Tokens{})),
		},
		Links: linkTable{
			{kind: ledger.LinkAgent, ref: "a1"}: 7,
			{kind: ledger.LinkAgent, ref: "a2"}: 8,
		},
	}
	result := mustStoreBatch(t, handle, batch, nil)
	if result.InsertedEvents != len(batch.Events) {
		t.Fatalf("InsertedEvents = %d, want %d", result.InsertedEvents, len(batch.Events))
	}

	events := readEvents(t, handle)
	if len(events) != len(batch.Events) {
		t.Fatalf("events = %+v, want %d rows", events, len(batch.Events))
	}
	type wantAttribution struct {
		attributed string
		linkID     ledger.LinkID
	}
	wantEvents := []wantAttribution{
		{link, 7},
		{link, 7},
		{link, 7},
		{link, 8},
		{overhead, 0},
		{unattributed, 0},
		{overhead, 0},
	}
	for i, want := range wantEvents {
		if events[i].Attributed != want.attributed || events[i].LinkID != want.linkID {
			t.Fatalf("event %d attribution = (%q, %d), want (%q, %d)", i, events[i].Attributed, events[i].LinkID, want.attributed, want.linkID)
		}
	}

	wantLinkRows := make([]linkTokenRow, 0)
	wantLinkRows = append(wantLinkRows, linkTokenRowsFor(7, 1, day, 3, linkTokens)...)
	wantLinkRows = append(wantLinkRows, linkTokenRowsFor(8, 1, day, 1, Tokens{})...)
	requireLinkTokenRows(t, handle, wantLinkRows)

	wantSplitRows := make([]dailySplitRow, 0)
	wantAttributed := Tokens{
		Input:         linkTokens.Input,
		Output:        linkTokens.Output,
		CacheRead:     linkTokens.CacheRead,
		CacheCreation: linkTokens.CacheCreation,
	}
	wantSplitRows = append(wantSplitRows, dailySplitRowsFor(1, day, link, 4, wantAttributed)...)
	wantSplitRows = append(wantSplitRows, dailySplitRowsFor(1, day, overhead, 1, overheadTokens)...)
	wantSplitRows = append(wantSplitRows, dailySplitRowsFor(1, day, unattributed, 1, unattributedTokens)...)
	wantSplitRows = append(wantSplitRows, dailySplitRowsFor(2, day, overhead, 1, Tokens{})...)
	requireDailySplitRows(t, handle, wantSplitRows)

	requireLinkTokenRequestSum(t, handle, 7, 1, day, 3)
	requireLinkTokenRequestSum(t, handle, 8, 1, day, 1)
	requireDailySplitRequestSum(t, handle, 1, day, link, 4)
	requireDailySplitRequestSum(t, handle, 1, day, overhead, 1)
	requireDailySplitRequestSum(t, handle, 1, day, unattributed, 1)
	requireDailySplitRequestSum(t, handle, 2, day, overhead, 1)

	if rows := readLinkTokenRows(t, handle); len(rows) != 5 {
		t.Fatalf("link token rows = %+v, want 4 rows for link 7 and one input row for link 8", rows)
	}
	for _, row := range readLinkTokenRows(t, handle) {
		if row.Type != tokenTypeInput && (row.Requests != 0 || row.Tokens == 0) {
			t.Fatalf("non-input link token row = %+v, want nonzero tokens and zero requests", row)
		}
	}
	link8Rows := make([]linkTokenRow, 0, 1)
	for _, row := range readLinkTokenRows(t, handle) {
		if row.LinkID == 8 {
			link8Rows = append(link8Rows, row)
		}
	}
	if len(link8Rows) != 1 || link8Rows[0].Type != tokenTypeInput || link8Rows[0].Tokens != 0 || link8Rows[0].Requests != 1 {
		t.Fatalf("link 8 rows = %+v, want only input row with tokens 0 and requests 1", link8Rows)
	}
	session2Rows := make([]dailySplitRow, 0, 1)
	for _, row := range readDailySplitRows(t, handle) {
		if row.SessionID == 2 {
			session2Rows = append(session2Rows, row)
		}
	}
	if len(session2Rows) != 1 || session2Rows[0].Type != tokenTypeInput || session2Rows[0].Tokens != 0 || session2Rows[0].Requests != 1 {
		t.Fatalf("session 2 split rows = %+v, want only input row with tokens 0 and requests 1", session2Rows)
	}

	daily := readDaily(t, handle)
	if len(daily) != 2 || daily[0].APIRequests != 6 || daily[1].APIRequests != 1 {
		t.Fatalf("daily = %+v, want session 1 requests 6 and session 2 requests 1", daily)
	}
}

// TestStoreAttributionNonRequestEventsAndAgentRows checks agent columns and rows for non-request events and duplicate events.
func TestStoreAttributionNonRequestEventsAndAgentRows(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local)

	promptAttrs := agentEventAttrs("a1", "a_parent", "wf_first")
	promptAttrs["prompt_length"] = IntValue(5)
	promptAttrs["not_in_whitelist"] = StringValue("SECRET-not-kept")
	var retained []BatchEvent
	retained = append(retained, makeBatchEvent(t, "key-1", 1, base, "user_prompt", 1, base, promptAttrs))
	toolAttrs := agentEventAttrs("a1", "", "")
	toolAttrs["tool_name"] = StringValue("Read")
	toolAttrs["success"] = BoolValue(true)
	toolAttrs["duration_ms"] = DoubleValue(10)
	retained = append(retained, makeBatchEvent(t, "key-1", 1, base, "tool_result", 2, base.Add(time.Minute), toolAttrs))
	errorAttrs := agentEventAttrs("a1", "a_new", "")
	errorAttrs["model"] = StringValue("claude-x")
	errorAttrs["status_code"] = IntValue(500)
	errorAttrs["duration_ms"] = DoubleValue(20)
	retained = append(retained, makeBatchEvent(t, "key-1", 1, base, "api_error", 3, base.Add(2*time.Minute), errorAttrs))
	linkedAttrs := agentEventAttrs("a_linked", "", "wf_linked")
	linkedAttrs["prompt_length"] = IntValue(1)
	retained = append(retained, makeBatchEvent(t, "key-1", 1, base, "user_prompt", 4, base.Add(3*time.Minute), linkedAttrs))
	plainAttrs := map[string]AttributeValue{"tool_name": StringValue("Bash"), "success": BoolValue(false), "duration_ms": DoubleValue(5)}
	retained = append(retained, makeBatchEvent(t, "key-1", 1, base, "tool_result", 5, base.Add(4*time.Minute), plainAttrs))
	workflowAttrs := agentEventAttrs("a1", "", "wf_later")
	workflowAttrs["prompt_length"] = IntValue(6)
	retained = append(retained, makeBatchEvent(t, "key-1", 1, base, "user_prompt", 6, base.Add(5*time.Minute), workflowAttrs))
	emptyAttrs := agentEventAttrs("a1", "", "")
	emptyAttrs["prompt_length"] = IntValue(7)
	retained = append(retained, makeBatchEvent(t, "key-1", 1, base, "user_prompt", 7, base.Add(6*time.Minute), emptyAttrs))

	links := linkTable{
		{kind: ledger.LinkAgent, ref: "a_linked"}:     7,
		{kind: ledger.LinkWorkflow, ref: "wf_linked"}: 20,
	}
	result := mustStoreBatch(t, handle, Batch{Events: retained, Links: links}, nil)
	if result.InsertedEvents != len(retained) {
		t.Fatalf("InsertedEvents = %d, want %d", result.InsertedEvents, len(retained))
	}
	events := readEvents(t, handle)
	if len(events) != len(retained) {
		t.Fatalf("events = %+v, want %d rows", events, len(retained))
	}
	type wantEventColumns struct {
		agentID       string
		workflowRunID string
	}
	wantColumns := []wantEventColumns{
		{"a1", "wf_first"},
		{"a1", ""},
		{"a1", ""},
		{"a_linked", "wf_linked"},
		{"", ""},
		{"a1", "wf_later"},
		{"a1", ""},
	}
	for i, want := range wantColumns {
		row := events[i]
		if row.AgentID != want.agentID || row.WorkflowRunID != want.workflowRunID ||
			row.Attributed != "" || row.LinkID != 0 {
			t.Fatalf("event %d columns = %+v, want agent=%q workflow=%q and empty attribution", i, row, want.agentID, want.workflowRunID)
		}
	}

	runID := result.NewRuns["key-1"]
	requireAgentRows(t, handle, []agentRow{
		{RunID: runID, AgentID: "a1", ParentAgentID: "a_new", WorkflowRunID: "wf_later"},
		{RunID: runID, AgentID: "a_linked", WorkflowRunID: "wf_linked"},
	})
	requireLinkTokenRows(t, handle, nil)
	requireDailySplitRows(t, handle, nil)

	second := mustStoreBatch(t, handle, Batch{
		Events: []BatchEvent{
			makeBatchEvent(t, "key-2", 2, base, "user_prompt", 1, base, map[string]AttributeValue{
				"prompt_length":   IntValue(2),
				"agent_id":        StringValue("a1"),
				"parent_agent_id": StringValue("p_other"),
				"workflow.run_id": StringValue("wf_other"),
			}),
		},
	}, nil)
	runID2 := second.NewRuns["key-2"]
	if runID2 == 0 || runID2 == runID {
		t.Fatalf("second run ID = %d, first run ID = %d, want distinct nonzero IDs", runID2, runID)
	}
	requireAgentRows(t, handle, []agentRow{
		{RunID: runID, AgentID: "a1", ParentAgentID: "a_new", WorkflowRunID: "wf_later"},
		{RunID: runID, AgentID: "a_linked", WorkflowRunID: "wf_linked"},
		{RunID: runID2, AgentID: "a1", ParentAgentID: "p_other", WorkflowRunID: "wf_other"},
	})

	dupAttrs := agentEventAttrs("a1", "p_changed", "wf_changed")
	dupAttrs["prompt_length"] = IntValue(9)
	dup := mustStoreBatch(t, handle, Batch{
		Events: []BatchEvent{
			makeBatchEvent(t, "key-1", 1, base, "user_prompt", 1, base, dupAttrs),
		},
	}, result.NewRuns)
	if dup.InsertedEvents != 0 {
		t.Fatalf("duplicate InsertedEvents = %d, want 0", dup.InsertedEvents)
	}
	requireAgentRows(t, handle, []agentRow{
		{RunID: runID, AgentID: "a1", ParentAgentID: "a_new", WorkflowRunID: "wf_later"},
		{RunID: runID, AgentID: "a_linked", WorkflowRunID: "wf_linked"},
		{RunID: runID2, AgentID: "a1", ParentAgentID: "p_other", WorkflowRunID: "wf_other"},
	})
	if got := readEvents(t, handle); len(got) != len(retained)+1 {
		t.Fatalf("event rows after duplicate = %d, want %d", len(got), len(retained)+1)
	}

	dump := dbtest.Dump(t, handle)
	for _, forbidden := range []string{"key-1", "key-2", "SECRET-not-kept"} {
		if strings.Contains(dump, forbidden) {
			t.Fatalf("database dump contains %q:\n%s", forbidden, dump)
		}
	}
}

// TestStoreAttributionDuplicateBatchNoDoubleCount checks that resending a batch does not duplicate events, agents or aggregates.
func TestStoreAttributionDuplicateBatchNoDoubleCount(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local)
	day := base.Format("2006-01-02")
	tokens := Tokens{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40}

	batch := Batch{
		Events: []BatchEvent{
			makeBatchEvent(t, "key-1", 1, base, "user_prompt", 1, base, agentEventAttrs("a1", "a_parent", "wf1")),
			makeBatchEvent(t, "key-1", 1, base, "api_request", 2, base, attributionRequestAttrs("ok", "a1", "", "", tokens)),
			makeBatchEvent(t, "key-1", 1, base, "api_request", 2, base, attributionRequestAttrs("ok", "a1", "", "", tokens)),
		},
		Links: linkTable{{kind: ledger.LinkAgent, ref: "a1"}: 7},
	}
	first := mustStoreBatch(t, handle, batch, nil)
	if first.InsertedEvents != 2 {
		t.Fatalf("first InsertedEvents = %d, want 2", first.InsertedEvents)
	}
	runID := first.NewRuns["key-1"]
	requireAgentRows(t, handle, []agentRow{{RunID: runID, AgentID: "a1", ParentAgentID: "a_parent", WorkflowRunID: "wf1"}})
	requireLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, day, 1, tokens))
	requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, link, 1, tokens))

	second := mustStoreBatch(t, handle, batch, first.NewRuns)
	if second.InsertedEvents != 0 || len(second.NewRuns) != 0 {
		t.Fatalf("second result = %+v, want no inserted events and no new runs", second)
	}
	if events := readEvents(t, handle); len(events) != 2 {
		t.Fatalf("events after resend = %d, want 2", len(events))
	}
	requireAgentRows(t, handle, []agentRow{{RunID: runID, AgentID: "a1", ParentAgentID: "a_parent", WorkflowRunID: "wf1"}})
	requireLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, day, 1, tokens))
	requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, link, 1, tokens))
}

const (
	attributionLocalDayChildEnv = "TELEMETRY_STORE_ATTRIBUTION_LOCAL_DAY_CHILD"
	attributionLocalDayTZ       = "Asia/Shanghai"
)

// TestStoreAttributionLocalDay checks that aggregates use the local date of the event time.
func TestStoreAttributionLocalDay(t *testing.T) {
	if os.Getenv(attributionLocalDayChildEnv) == "1" {
		assertStoreAttributionLocalDay(t)
		return
	}

	env := make([]string, 0, len(os.Environ())+2)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "TZ=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "TZ="+attributionLocalDayTZ, attributionLocalDayChildEnv+"=1")

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.count=1", "-test.v")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("local-day attribution check in TZ=%s failed: %v\n%s", attributionLocalDayTZ, err, out)
	}
}

func assertStoreAttributionLocalDay(t *testing.T) {
	t.Helper()
	handle := openTelemetryTestDB(t)
	beforeBoundary := time.Date(2026, 12, 17, 15, 30, 0, 0, time.UTC)
	afterBoundary := time.Date(2026, 12, 17, 16, 30, 0, 0, time.UTC)
	firstTokens := Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4}
	secondTokens := Tokens{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40}

	mustStoreBatch(t, handle, Batch{
		Events: []BatchEvent{
			makeBatchEvent(t, "key-1", 1, beforeBoundary, "api_request", 1, beforeBoundary, attributionRequestAttrs("ok", "a1", "", "", firstTokens)),
			makeBatchEvent(t, "key-1", 1, afterBoundary, "api_request", 2, afterBoundary, attributionRequestAttrs("ok", "a1", "", "", secondTokens)),
		},
		Links: linkTable{{kind: ledger.LinkAgent, ref: "a1"}: 7},
	}, nil)

	wantLinkRows := make([]linkTokenRow, 0)
	wantLinkRows = append(wantLinkRows, linkTokenRowsFor(7, 1, "2026-12-17", 1, firstTokens)...)
	wantLinkRows = append(wantLinkRows, linkTokenRowsFor(7, 1, "2026-12-18", 1, secondTokens)...)
	requireLinkTokenRows(t, handle, wantLinkRows)

	wantSplitRows := make([]dailySplitRow, 0)
	wantSplitRows = append(wantSplitRows, dailySplitRowsFor(1, "2026-12-17", link, 1, firstTokens)...)
	wantSplitRows = append(wantSplitRows, dailySplitRowsFor(1, "2026-12-18", link, 1, secondTokens)...)
	requireDailySplitRows(t, handle, wantSplitRows)
}

// TestAttributionAggregateApplyDelta checks token and request deltas, row deletion and rollback behavior of applyAttributionDelta.
func TestAttributionAggregateApplyDelta(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	day := "2026-12-17"
	link7 := attribution{attributed: link, linkID: 7}
	link8 := attribution{attributed: link, linkID: 8}
	overheadAttr := attribution{attributed: overhead}
	unattributedAttr := attribution{attributed: unattributed}
	apply := func(old, new attribution, tokens Tokens) {
		t.Helper()
		err := dbtx.Write(context.Background(), handle, func(tx *gorm.DB) error {
			return applyAttributionDelta(tx, 1, day, old, new, tokens)
		})
		if err != nil {
			t.Fatalf("applyAttributionDelta(%+v, %+v): %v", old, new, err)
		}
	}

	firstTokens := Tokens{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 0}
	secondTokens := Tokens{Input: 5, Output: 0, CacheRead: 0, CacheCreation: 0}

	apply(attribution{}, attribution{}, firstTokens)
	apply(link7, link7, firstTokens)
	requireLinkTokenRows(t, handle, nil)
	requireDailySplitRows(t, handle, nil)

	apply(attribution{}, link7, firstTokens)
	requireLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, day, 1, firstTokens))
	requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, link, 1, firstTokens))
	requireLinkTokenRequestSum(t, handle, 7, 1, day, 1)
	requireDailySplitRequestSum(t, handle, 1, day, link, 1)

	apply(attribution{}, link7, secondTokens)
	combined := Tokens{Input: 15, Output: 20, CacheRead: 30, CacheCreation: 0}
	requireLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, day, 2, combined))
	requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, link, 2, combined))
	requireLinkTokenRequestSum(t, handle, 7, 1, day, 2)
	requireDailySplitRequestSum(t, handle, 1, day, link, 2)

	apply(link7, link8, secondTokens)
	wantLinkRows := append(
		linkTokenRowsFor(7, 1, day, 1, firstTokens),
		linkTokenRowsFor(8, 1, day, 1, secondTokens)...,
	)
	requireLinkTokenRows(t, handle, wantLinkRows)
	requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, link, 2, combined))
	requireLinkTokenRequestSum(t, handle, 7, 1, day, 1)
	requireLinkTokenRequestSum(t, handle, 8, 1, day, 1)
	requireDailySplitRequestSum(t, handle, 1, day, link, 2)

	apply(link8, overheadAttr, secondTokens)
	requireLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, day, 1, firstTokens))
	wantSplitRows := append(
		dailySplitRowsFor(1, day, link, 1, firstTokens),
		dailySplitRowsFor(1, day, overhead, 1, secondTokens)...,
	)
	requireDailySplitRows(t, handle, wantSplitRows)
	requireLinkTokenRequestSum(t, handle, 8, 1, day, 0)
	for _, row := range readLinkTokenRows(t, handle) {
		if row.LinkID == 8 {
			t.Fatalf("link 8 row remains after reattribution: %+v", row)
		}
	}
	requireDailySplitRequestSum(t, handle, 1, day, link, 1)
	requireDailySplitRequestSum(t, handle, 1, day, overhead, 1)

	apply(overheadAttr, unattributedAttr, secondTokens)
	requireLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, day, 1, firstTokens))
	requireDailySplitRows(t, handle, append(
		dailySplitRowsFor(1, day, link, 1, firstTokens),
		dailySplitRowsFor(1, day, unattributed, 1, secondTokens)...,
	))
	requireLinkTokenRequestSum(t, handle, 7, 1, day, 1)
	requireDailySplitRequestSum(t, handle, 1, day, link, 1)
	requireDailySplitRequestSum(t, handle, 1, day, overhead, 0)
	requireDailySplitRequestSum(t, handle, 1, day, unattributed, 1)

	apply(unattributedAttr, attribution{}, secondTokens)
	requireLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, day, 1, firstTokens))
	requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, link, 1, firstTokens))
	requireLinkTokenRequestSum(t, handle, 7, 1, day, 1)
	requireDailySplitRequestSum(t, handle, 1, day, link, 1)
	requireDailySplitRequestSum(t, handle, 1, day, unattributed, 0)
	for _, row := range readDailySplitRows(t, handle) {
		if row.Attributed == unattributed {
			t.Fatalf("unattributed split row remains after reattribution: %+v", row)
		}
	}
}

// TestStoreAttributionRollsBackOnEveryWriteFailure checks that a failed write leaves no partial events, agents or aggregates.
func TestStoreAttributionRollsBackOnEveryWriteFailure(t *testing.T) {
	t.Parallel()
	handle, fault := openTelemetryTestDBWithFault(t)
	base := time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local)
	day := base.Format("2006-01-02")
	tokens := Tokens{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40}
	batch := Batch{
		Events: []BatchEvent{
			makeBatchEvent(t, "key-1", 1, base, "user_prompt", 1, base, agentEventAttrs("a1", "a_parent", "wf1")),
			makeBatchEvent(t, "key-1", 1, base, "api_request", 2, base, attributionRequestAttrs("ok", "a1", "", "", tokens)),
			makeBatchEvent(t, "key-2", 2, base, "api_request", 1, base, attributionRequestAttrs("ok", "", "", "", Tokens{Input: 1})),
			makeBatchEvent(t, "key-2", 2, base, "tool_result", 2, base, map[string]AttributeValue{
				"tool_name": StringValue("Read"), "success": BoolValue(true), "duration_ms": DoubleValue(3),
			}),
		},
		Links: linkTable{{kind: ledger.LinkAgent, ref: "a1"}: 7},
	}
	do := func() error {
		return dbtx.Write(context.Background(), handle, func(tx *gorm.DB) error {
			_, err := StoreBatch(tx, batch, nil)
			return err
		})
	}
	dbtest.FailEachWrite(t, handle, fault, do)

	if events := readEvents(t, handle); len(events) != len(batch.Events) {
		t.Fatalf("events = %d, want %d", len(events), len(batch.Events))
	}
	runs := readRuns(t, handle)
	var runID RunID
	for _, run := range runs {
		if run.SessionID == 1 {
			runID = run.ID
		}
	}
	if runID == 0 {
		t.Fatalf("runs = %+v, want a run for session 1", runs)
	}
	requireAgentRows(t, handle, []agentRow{{RunID: runID, AgentID: "a1", ParentAgentID: "a_parent", WorkflowRunID: "wf1"}})
	requireLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, day, 1, tokens))
	wantSplit := append(
		dailySplitRowsFor(1, day, link, 1, tokens),
		dailySplitRowsFor(2, day, overhead, 1, Tokens{Input: 1})...,
	)
	requireDailySplitRows(t, handle, wantSplit)
}
