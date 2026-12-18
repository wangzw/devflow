package telemetry

import (
	"bytes"
	"io"
	"net/http"
	"sort"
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

	"github.com/wangzw/devflow/internal/host"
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
		time.Sleep(20 * time.Millisecond)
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
		time.Sleep(20 * time.Millisecond)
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
