package telemetry

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sort"
	"strconv"
	"testing"
	"time"

	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcev1 "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	telemetrysvc "github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	otelMetricsPath = "/otel/v1/metrics"
	otelLogsPath    = "/otel/v1/logs"
)

func newTelemetryHarness(t *testing.T, opts ...testkit.Option) *testkit.Harness {
	t.Helper()
	all := append([]testkit.Option{testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	})}, opts...)
	h := testkit.NewHarness(t, all...)
	h.Start()
	h.Settle()
	h.Clock().Advance(100 * time.Millisecond)
	h.Settle()
	return h
}

func advanceTelemetry(t *testing.T, h *testkit.Harness, d time.Duration) {
	t.Helper()
	h.Clock().Advance(d)
	h.Settle()
	h.Clock().Advance(100 * time.Millisecond)
	h.Settle()
}

func flushTelemetry(t *testing.T, h *testkit.Harness) {
	t.Helper()
	advanceTelemetry(t, h, 5*time.Second)
}

func flushTelemetryUntil(t *testing.T, h *testkit.Harness, what string, cond func() bool) {
	t.Helper()
	flushTelemetry(t, h)
	if cond() {
		return
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		h.Clock().Advance(100 * time.Millisecond)
		h.Settle()
	}
}

func stopHarnessWithClock(t *testing.T, h *testkit.Harness) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.Stop()
	}()
	deadline := time.Now().Add(20 * time.Second)
	for {
		select {
		case <-done:
			return
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("service did not stop within 20s")
		}
		h.Clock().Advance(100 * time.Millisecond)
		select {
		case <-done:
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func anyString(value string) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: value}}
}

func anyInt(value int64) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_IntValue{IntValue: value}}
}

func anyDouble(value float64) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_DoubleValue{DoubleValue: value}}
}

func anyBool(value bool) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_BoolValue{BoolValue: value}}
}

func keyValues(attrs map[string]*commonv1.AnyValue) []*commonv1.KeyValue {
	keys := make([]string, 0, len(attrs))
	for key := range attrs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]*commonv1.KeyValue, 0, len(keys))
	for _, key := range keys {
		out = append(out, &commonv1.KeyValue{Key: key, Value: attrs[key]})
	}
	return out
}

func logRecord(eventName string, sequence int64, at time.Time, attrs map[string]*commonv1.AnyValue) *logsv1.LogRecord {
	all := map[string]*commonv1.AnyValue{
		"event.name":      anyString(eventName),
		"event.sequence":  anyInt(sequence),
		"event.timestamp": anyString(at.UTC().Format(time.RFC3339Nano)),
	}
	for key, value := range attrs {
		all[key] = value
	}
	return &logsv1.LogRecord{
		EventName:    eventName,
		TimeUnixNano: uint64(at.UTC().UnixNano()),
		Attributes:   keyValues(all),
	}
}

func resourceLogs(resourceAttrs map[string]*commonv1.AnyValue, records ...*logsv1.LogRecord) *logsv1.ResourceLogs {
	return &logsv1.ResourceLogs{
		Resource:  &resourcev1.Resource{Attributes: keyValues(resourceAttrs)},
		ScopeLogs: []*logsv1.ScopeLogs{{LogRecords: records}},
	}
}

func logsBody(t *testing.T, resources ...*logsv1.ResourceLogs) []byte {
	t.Helper()
	data, err := proto.Marshal(&collectorlogs.ExportLogsServiceRequest{ResourceLogs: resources})
	if err != nil {
		t.Fatalf("marshal logs request: %v", err)
	}
	return data
}

func userPromptRecords(count int, startSequence int64, at time.Time) []*logsv1.LogRecord {
	records := make([]*logsv1.LogRecord, count)
	for i := range records {
		records[i] = logRecord("user_prompt", startSequence+int64(i), at, map[string]*commonv1.AnyValue{
			"prompt_length": anyInt(int64(10 + i)),
		})
	}
	return records
}

func userPromptLogs(t *testing.T, count int, startSequence int64, at time.Time) []byte {
	t.Helper()
	return logsBody(t, resourceLogs(nil, userPromptRecords(count, startSequence, at)...))
}

func apiRequestRecord(sequence int64, at time.Time, tokens telemetrysvc.Tokens, agentID, parentAgentID, workflowRunID string) *logsv1.LogRecord {
	attrs := map[string]*commonv1.AnyValue{
		"model":                 anyString("claude-test-model"),
		"duration_ms":           anyDouble(100),
		"request_status":        anyString("ok"),
		"input_tokens":          anyInt(tokens.Input),
		"output_tokens":         anyInt(tokens.Output),
		"cache_read_tokens":     anyInt(tokens.CacheRead),
		"cache_creation_tokens": anyInt(tokens.CacheCreation),
	}
	if agentID != "" {
		attrs["agent_id"] = anyString(agentID)
	}
	if parentAgentID != "" {
		attrs["parent_agent_id"] = anyString(parentAgentID)
	}
	if workflowRunID != "" {
		attrs["workflow.run_id"] = anyString(workflowRunID)
	}
	return logRecord("api_request", sequence, at, attrs)
}

func apiRequestRecords(startSequence int64, count int, at time.Time, tokens telemetrysvc.Tokens, agentID, parentAgentID, workflowRunID string) []*logsv1.LogRecord {
	records := make([]*logsv1.LogRecord, count)
	for i := range records {
		records[i] = apiRequestRecord(startSequence+int64(i), at, tokens, agentID, parentAgentID, workflowRunID)
	}
	return records
}

func exportLogRecords(t *testing.T, s *testkit.FakeSession, records ...*logsv1.LogRecord) {
	t.Helper()
	result := s.Export("logs", logsBody(t, resourceLogs(nil, records...)), false)
	if result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
		t.Fatalf("logs export = %+v, want 200 without partial success", result)
	}
}

type ledgerCreateOutput struct {
	Items []struct {
		ID int64 `json:"id"`
	} `json:"items"`
}

func ledgerCreateItems(t *testing.T, s *testkit.FakeSession, items []map[string]any) []int64 {
	t.Helper()
	var out ledgerCreateOutput
	s.Do(t, "ledger.create", map[string]any{"items": items}, &out)
	if len(out.Items) != len(items) {
		t.Fatalf("ledger.create returned %d items, want %d", len(out.Items), len(items))
	}
	ids := make([]int64, len(out.Items))
	for i, item := range out.Items {
		if item.ID == 0 {
			t.Fatalf("ledger.create item %d has zero ID", i)
		}
		ids[i] = item.ID
	}
	return ids
}

func ledgerLinkAgent(t *testing.T, s *testkit.FakeSession, item int64, kind, ref string) ledger.LinkID {
	t.Helper()
	var out struct {
		Link struct {
			ID ledger.LinkID `json:"id"`
		} `json:"link"`
	}
	s.Do(t, "ledger.link_agent", map[string]any{
		"item": strconv.FormatInt(item, 10), "kind": kind, "ref": ref,
	}, &out)
	if out.Link.ID == 0 {
		t.Fatalf("ledger.link_agent returned link %+v, want nonzero ID", out.Link)
	}
	return out.Link.ID
}

func ledgerUnlinkAgent(t *testing.T, s *testkit.FakeSession, linkID ledger.LinkID, reason string) {
	t.Helper()
	var out struct {
		Link struct {
			ID ledger.LinkID `json:"id"`
		} `json:"link"`
	}
	s.Do(t, "ledger.unlink_agent", map[string]any{"link": linkID, "reason": reason}, &out)
	if out.Link.ID != linkID {
		t.Fatalf("ledger.unlink_agent returned link %d, want %d", out.Link.ID, linkID)
	}
}

func queryLinkTokens(t testing.TB, h *testkit.Harness, links []ledger.LinkID) map[ledger.LinkID]telemetrysvc.Tokens {
	t.Helper()
	svc := testkit.Resolve[telemetrysvc.Service](h)
	var got map[ledger.LinkID]telemetrysvc.Tokens
	err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
		var readErr error
		got, readErr = svc.LinkTokens(tx, links)
		return readErr
	})
	if err != nil {
		t.Fatalf("LinkTokens: %v", err)
	}
	return got
}

func queryLinkTokensByDay(t testing.TB, h *testkit.Harness, links []ledger.LinkID, from, to telemetrysvc.Day) map[telemetrysvc.Day]telemetrysvc.Tokens {
	t.Helper()
	svc := testkit.Resolve[telemetrysvc.Service](h)
	var got map[telemetrysvc.Day]telemetrysvc.Tokens
	err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
		var readErr error
		got, readErr = svc.LinkTokensByDay(tx, links, from, to)
		return readErr
	})
	if err != nil {
		t.Fatalf("LinkTokensByDay: %v", err)
	}
	return got
}

func querySessionUsage(t testing.TB, h *testkit.Harness, sessions []session.SessionID, from, to telemetrysvc.Day) map[session.SessionID]telemetrysvc.Usage {
	t.Helper()
	svc := testkit.Resolve[telemetrysvc.Service](h)
	var got map[session.SessionID]telemetrysvc.Usage
	err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
		var readErr error
		got, readErr = svc.SessionUsage(tx, sessions, from, to)
		return readErr
	})
	if err != nil {
		t.Fatalf("SessionUsage: %v", err)
	}
	return got
}

func telemetryLocalDay(at time.Time) telemetrysvc.Day {
	return telemetrysvc.Day(at.In(time.Local).Format("2006-01-02"))
}

type telemetryAttributionRow struct {
	Sequence   int64         `gorm:"column:sequence"`
	Name       string        `gorm:"column:name"`
	Attributed string        `gorm:"column:attributed"`
	LinkID     ledger.LinkID `gorm:"column:link_id"`
}

func telemetryAttributionRows(t testing.TB, h *testkit.Harness, sessionID int64) []telemetryAttributionRow {
	t.Helper()
	var rows []telemetryAttributionRow
	query := h.DB().Raw(`SELECT sequence, name, attributed, link_id FROM telemetry_events`)
	if sessionID != 0 {
		query = h.DB().Raw(`SELECT sequence, name, attributed, link_id FROM telemetry_events WHERE session_id = ? ORDER BY sequence`, sessionID)
	}
	if err := query.Scan(&rows).Error; err != nil {
		t.Fatalf("read event attribution: %v", err)
	}
	return rows
}

func telemetryAttributedCount(t testing.TB, h *testkit.Harness, attributed string, linkID ledger.LinkID) int64 {
	t.Helper()
	var count int64
	if err := h.DB().Table("telemetry_events").
		Where("attributed = ? AND link_id = ?", attributed, int64(linkID)).
		Count(&count).Error; err != nil {
		t.Fatalf("count attributed events: %v", err)
	}
	return count
}

func telemetryStateLedgerSeq(t testing.TB, h *testkit.Harness) int64 {
	t.Helper()
	var seq int64
	if err := h.DB().Raw(`SELECT COALESCE(ledger_seq, 0) FROM telemetry_state LIMIT 1`).Scan(&seq).Error; err != nil {
		t.Fatalf("read telemetry ledger_seq: %v", err)
	}
	return seq
}

func ledgerLatestChangeSeq(t testing.TB, h *testkit.Harness) int64 {
	t.Helper()
	var seq int64
	if err := h.DB().Raw(`SELECT COALESCE(MAX(seq), 0) FROM ledger_changes`).Scan(&seq).Error; err != nil {
		t.Fatalf("read latest ledger change seq: %v", err)
	}
	return seq
}

func telemetryCleanupLastAt(t testing.TB, db *gorm.DB) time.Time {
	t.Helper()
	var rows []struct {
		LastCleanupAt time.Time `gorm:"column:last_cleanup_at"`
	}
	if err := db.Raw(`SELECT last_cleanup_at FROM telemetry_state LIMIT 1`).Scan(&rows).Error; err != nil {
		t.Fatalf("read cleanup time: %v", err)
	}
	if len(rows) == 0 {
		return time.Time{}
	}
	return rows[0].LastCleanupAt
}

func advanceUntil(t *testing.T, h *testkit.Harness, step time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		h.Clock().Advance(step)
		time.Sleep(10 * time.Millisecond)
	}
}

func resourceMetrics(attrs map[string]*commonv1.AnyValue, metrics ...*metricsv1.Metric) *metricsv1.ResourceMetrics {
	return &metricsv1.ResourceMetrics{
		Resource:     &resourcev1.Resource{Attributes: keyValues(attrs)},
		ScopeMetrics: []*metricsv1.ScopeMetrics{{Metrics: metrics}},
	}
}

func gaugeMetric(name string, points ...*metricsv1.NumberDataPoint) *metricsv1.Metric {
	return &metricsv1.Metric{
		Name: name,
		Data: &metricsv1.Metric_Gauge{Gauge: &metricsv1.Gauge{DataPoints: points}},
	}
}

func numberDataPoint(start, at time.Time, value float64, attrs map[string]*commonv1.AnyValue) *metricsv1.NumberDataPoint {
	return &metricsv1.NumberDataPoint{
		StartTimeUnixNano: uint64(start.UTC().UnixNano()),
		TimeUnixNano:      uint64(at.UTC().UnixNano()),
		Value:             &metricsv1.NumberDataPoint_AsDouble{AsDouble: value},
		Attributes:        keyValues(attrs),
	}
}

func metricsBody(t *testing.T, resources ...*metricsv1.ResourceMetrics) []byte {
	t.Helper()
	data, err := proto.Marshal(&collectormetrics.ExportMetricsServiceRequest{ResourceMetrics: resources})
	if err != nil {
		t.Fatalf("marshal metrics request: %v", err)
	}
	return data
}

func commitMetrics(t *testing.T, start, at time.Time, points int) []byte {
	t.Helper()
	dataPoints := make([]*metricsv1.NumberDataPoint, points)
	for i := range dataPoints {
		dataPoints[i] = numberDataPoint(start, at, float64(i+1), nil)
	}
	return metricsBody(t, resourceMetrics(nil, gaugeMetric("claude_code.commit.count", dataPoints...)))
}

type rawResponse struct {
	status int
	header http.Header
	body   []byte
}

func rawPost(t *testing.T, h *testkit.Harness, path string, headers map[string]string, body []byte) rawResponse {
	t.Helper()
	client := &http.Client{Timeout: 30 * time.Second}
	req, err := http.NewRequest(http.MethodPost, h.URL()+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("building raw request: %v", err)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	response, err := client.Do(req)
	if err != nil {
		t.Fatalf("raw POST %s: %v", path, err)
	}
	raw, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil {
		t.Fatalf("read raw response: %v", readErr)
	}
	if closeErr != nil {
		t.Fatalf("close raw response: %v", closeErr)
	}
	return rawResponse{status: response.StatusCode, header: response.Header, body: raw}
}

func telemetryDropCounts(t *testing.T, db *gorm.DB) map[string]int64 {
	t.Helper()
	var rows []struct {
		Reason  string
		Records int64
	}
	if err := db.Raw(`SELECT reason, SUM(records) AS records FROM telemetry_drops GROUP BY reason`).Scan(&rows).Error; err != nil {
		t.Fatalf("read telemetry drops: %v", err)
	}
	out := make(map[string]int64, len(rows))
	for _, row := range rows {
		out[row.Reason] = row.Records
	}
	return out
}

type telemetryEventRow struct {
	ID         int64
	RunID      int64
	SessionID  int64
	Sequence   int64
	ReceivedAt time.Time
	At         time.Time
}

func telemetryEvents(t *testing.T, db *gorm.DB, sessionID int64) []telemetryEventRow {
	t.Helper()
	var rows []telemetryEventRow
	query := db.Raw(`SELECT id, run_id, session_id, sequence, received_at, at FROM telemetry_events`)
	if sessionID != 0 {
		query = db.Raw(`SELECT id, run_id, session_id, sequence, received_at, at FROM telemetry_events WHERE session_id = ? ORDER BY sequence`, sessionID)
	}
	if err := query.Scan(&rows).Error; err != nil {
		t.Fatalf("read telemetry events: %v", err)
	}
	return rows
}

func sessionIDByName(t *testing.T, db *gorm.DB, name string) int64 {
	t.Helper()
	var id int64
	if err := db.Raw(`SELECT id FROM sessions WHERE name = ?`, name).Scan(&id).Error; err != nil {
		t.Fatalf("look up session id for %q: %v", name, err)
	}
	if id == 0 {
		t.Fatalf("session %q was not found", name)
	}
	return id
}
