package telemetry

import (
	"math"
	"runtime"
	"testing"
	"time"

	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
)

func TestParseLogsRequest(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 10, 20, 30, 123, time.UTC)
	record := testLogRecord("user_prompt", 7, at, map[string]*commonv1.AnyValue{
		"prompt_length": anyInt(42),
		"delivery.mode": anyString("interactive"),
		"flag":          anyBool(true),
		"ratio":         anyDouble(1.5),
		"ignored_list":  {Value: &commonv1.AnyValue_ArrayValue{ArrayValue: &commonv1.ArrayValue{}}},
	})
	eventNameOnly := &logsv1.LogRecord{
		EventName:    "api_request",
		TimeUnixNano: uint64(at.UnixNano()),
		Attributes: keyValues(map[string]*commonv1.AnyValue{
			"event.sequence": anyString("9"),
			"model":          anyString("claude-sonnet-5"),
		}),
	}
	raw := logsRequestBytes(t,
		resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("key-1"),
			"service.name":    anyString("claude-code"),
		}), record, eventNameOnly),
		resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("${DEVFLOW_SESSION}"),
		}), testLogRecord("user_prompt", 1, at, nil)),
	)
	records, tooMany, err := parseLogsRequest(raw)
	if err != nil {
		t.Fatalf("parseLogsRequest: %v", err)
	}
	if tooMany != 0 {
		t.Fatalf("tooMany = %d, want 0", tooMany)
	}
	if len(records) != 3 {
		t.Fatalf("records = %d, want 3", len(records))
	}
	first := records[0]
	if !first.hasKey || first.key != "key-1" {
		t.Errorf("first key = (%q, %v), want (key-1, true)", first.key, first.hasKey)
	}
	if first.kind != recordEvent || !first.supported || first.event.Name != "user_prompt" {
		t.Errorf("first event = %+v, want user_prompt event", first)
	}
	if first.event.Sequence != 7 || !first.event.At.Equal(at) {
		t.Errorf("first event sequence/at = %d / %v, want 7 / %v", first.event.Sequence, first.event.At, at)
	}
	if first.event.Attrs["prompt_length"] != IntValue(42) ||
		first.event.Attrs["delivery.mode"] != StringValue("interactive") ||
		first.event.Attrs["flag"] != BoolValue(true) ||
		first.event.Attrs["ratio"] != DoubleValue(1.5) {
		t.Errorf("first event attrs = %+v", first.event.Attrs)
	}
	if _, ok := first.event.Attrs["ignored_list"]; ok {
		t.Errorf("non-scalar attribute was converted: %+v", first.event.Attrs["ignored_list"])
	}
	second := records[1]
	if second.event.Name != "api_request" || second.event.Sequence != 9 {
		t.Errorf("second event = %+v", second.event)
	}
	if !second.event.At.Equal(at) {
		t.Errorf("second event fallback time = %v, want %v", second.event.At, at)
	}
	if records[2].hasKey || records[2].key != "" {
		t.Errorf("template session key = (%q, %v), want missing", records[2].key, records[2].hasKey)
	}
}

func TestParseLogsRequestSessionKeyVariants(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		attr *commonv1.AnyValue
		want string
	}{
		{"missing", nil, ""},
		{"empty", anyString(""), ""},
		{"template", anyString("${TOKEN}"), ""},
		{"non-string", anyInt(5), ""},
		{"valid", anyString("abc"), "abc"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			attrs := map[string]*commonv1.AnyValue{}
			if tc.attr != nil {
				attrs["devflow.session"] = tc.attr
			}
			raw := logsRequestBytes(t, resourceLogs(resourceWithAttrs(attrs), testLogRecord("user_prompt", 1, at, nil)))
			records, _, err := parseLogsRequest(raw)
			if err != nil {
				t.Fatalf("parseLogsRequest: %v", err)
			}
			if len(records) != 1 {
				t.Fatalf("records = %d, want 1", len(records))
			}
			if records[0].key != tc.want || records[0].hasKey != (tc.want != "") {
				t.Fatalf("key = (%q, %v), want (%q, %v)", records[0].key, records[0].hasKey, tc.want, tc.want != "")
			}
		})
	}
}

func TestParseMetricsRequest(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	at := start.Add(time.Minute)
	intPoint := &metricsv1.NumberDataPoint{
		StartTimeUnixNano: uint64(start.UnixNano()),
		TimeUnixNano:      uint64(at.UnixNano()),
		Value:             &metricsv1.NumberDataPoint_AsInt{AsInt: 12},
		Attributes: keyValues(map[string]*commonv1.AnyValue{
			"model": anyString("m"),
		}),
	}
	histogram := &metricsv1.Metric{
		Name: "claude_code.token.usage",
		Data: &metricsv1.Metric_Histogram{Histogram: &metricsv1.Histogram{
			DataPoints: []*metricsv1.HistogramDataPoint{{TimeUnixNano: uint64(at.UnixNano())}},
		}},
	}
	raw := metricsRequestBytes(t,
		resourceMetrics(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("key-m"),
		}),
			gaugeMetric("claude_code.token.usage", numberDataPoint(start, at, 3.5, map[string]*commonv1.AnyValue{"type": anyString("input")}), intPoint),
			histogram,
		),
		resourceMetrics(resourceWithAttrs(nil), gaugeMetric("claude_code.session.count", numberDataPoint(start, at, 1, nil))),
	)
	records, tooMany, err := parseMetricsRequest(raw)
	if err != nil {
		t.Fatalf("parseMetricsRequest: %v", err)
	}
	if tooMany != 0 || len(records) != 4 {
		t.Fatalf("parseMetricsRequest = %d records, tooMany %d; want 4, 0", len(records), tooMany)
	}
	if records[0].point.Value != 3.5 || records[0].point.Name != "claude_code.token.usage" ||
		!records[0].point.StartAt.Equal(start) || !records[0].point.At.Equal(at) {
		t.Errorf("first point = %+v", records[0].point)
	}
	if records[1].point.Value != 12 || records[1].point.Attrs["model"] != StringValue("m") {
		t.Errorf("int point = %+v", records[1].point)
	}
	if records[2].supported || !records[2].hasKey || records[2].key != "key-m" {
		t.Errorf("histogram record = %+v, want unsupported with key key-m", records[2])
	}
	if records[3].hasKey || !records[3].supported || records[3].point.Value != 1 {
		t.Errorf("resource without key record = %+v, want missing key, supported, value 1", records[3])
	}
}

// TestParseMetricsRequestSumExponentialHistogramAndSummary checks Sum number
// points and unsupported ExponentialHistogram and Summary point counting.
func TestParseMetricsRequestSumExponentialHistogramAndSummary(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	at := start.Add(time.Minute)
	sumPoint := numberDataPoint(start, at, 4.5, map[string]*commonv1.AnyValue{"type": anyString("added")})
	expHistogram := &metricsv1.Metric{
		Name: "claude_code.token.usage",
		Data: &metricsv1.Metric_ExponentialHistogram{ExponentialHistogram: &metricsv1.ExponentialHistogram{
			DataPoints: []*metricsv1.ExponentialHistogramDataPoint{{TimeUnixNano: uint64(at.UnixNano())}},
		}},
	}
	summary := &metricsv1.Metric{
		Name: "claude_code.cost.usage",
		Data: &metricsv1.Metric_Summary{Summary: &metricsv1.Summary{
			DataPoints: []*metricsv1.SummaryDataPoint{{TimeUnixNano: uint64(at.UnixNano())}},
		}},
	}
	sum := &metricsv1.Metric{
		Name: "claude_code.lines_of_code.count",
		Data: &metricsv1.Metric_Sum{Sum: &metricsv1.Sum{DataPoints: []*metricsv1.NumberDataPoint{sumPoint}}},
	}
	raw := metricsRequestBytes(t, resourceMetrics(resourceWithAttrs(map[string]*commonv1.AnyValue{
		"devflow.session": anyString("key-sum"),
	}), sum, expHistogram, summary))
	records, tooMany, err := parseMetricsRequest(raw)
	if err != nil {
		t.Fatalf("parseMetricsRequest: %v", err)
	}
	if tooMany != 0 || len(records) != 3 {
		t.Fatalf("parseMetricsRequest = %d records, tooMany %d; want 3, 0", len(records), tooMany)
	}
	if !records[0].supported || records[0].kind != recordPoint || records[0].point.Value != 4.5 ||
		records[0].point.Name != "claude_code.lines_of_code.count" ||
		!records[0].point.StartAt.Equal(start) || !records[0].point.At.Equal(at) ||
		records[0].point.Attrs["type"] != StringValue("added") {
		t.Errorf("sum record = %+v", records[0])
	}
	for i, record := range records[1:] {
		if record.supported || !record.hasKey || record.key != "key-sum" || record.kind != recordPoint {
			t.Errorf("non-number metric %d record = %+v, want unsupported point with key", i, record)
		}
	}
}

// TestEventSequenceDoubleOverflow checks double sequence conversion and
// out-of-range values falling back to zero.
func TestEventSequenceDoubleOverflow(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		value *commonv1.AnyValue
		want  int64
	}{
		{"fractional double", anyDouble(3.9), 3},
		{"negative double", anyDouble(-4.7), -4},
		{"min int64 double", anyDouble(-math.Exp2(63)), math.MinInt64},
		{"max representing double", anyDouble(math.Exp2(63) - 1024), math.MaxInt64 - 1023},
		{"max int64 boundary overflow", anyDouble(math.Exp2(63)), 0},
		{"large positive overflow", anyDouble(math.MaxFloat64), 0},
		{"large negative overflow", anyDouble(-math.MaxFloat64), 0},
		{"positive infinity", anyDouble(math.Inf(1)), 0},
		{"negative infinity", anyDouble(math.Inf(-1)), 0},
		{"not a number", anyDouble(math.NaN()), 0},
		{"string overflow", anyString("9223372036854775808"), 0},
		{"string negative", anyString("-5"), -5},
		{"int", anyInt(math.MaxInt64), math.MaxInt64},
		{"bool", anyBool(true), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			record := testLogRecord("user_prompt", 0, at, map[string]*commonv1.AnyValue{
				"event.sequence": tc.value,
			})
			raw := logsRequestBytes(t, resourceLogs(resourceWithAttrs(nil), record))
			records, _, err := parseLogsRequest(raw)
			if err != nil {
				t.Fatalf("parseLogsRequest: %v", err)
			}
			if len(records) != 1 {
				t.Fatalf("records = %d, want 1", len(records))
			}
			if got := records[0].event.Sequence; got != tc.want {
				t.Errorf("event sequence = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestEventTimeFallbacks checks event timestamp parsing and the fallback order
// through record time, observed time and zero.
func TestEventTimeFallbacks(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 10, 20, 30, 123, time.UTC)
	observed := at.Add(time.Second)
	cases := []struct {
		name       string
		attrs      map[string]*commonv1.AnyValue
		recordTime uint64
		observed   uint64
		want       time.Time
	}{
		{"timestamp attribute", map[string]*commonv1.AnyValue{"event.timestamp": anyString(at.Format(time.RFC3339Nano))}, 0, 0, at},
		{"nanos string attribute", map[string]*commonv1.AnyValue{"event.timestamp": anyString("1700000000000000000")}, 0, 0, time.Unix(0, 1700000000000000000).UTC()},
		{"nanos int attribute", map[string]*commonv1.AnyValue{"event.timestamp": anyInt(1700000000000000000)}, 0, 0, time.Unix(0, 1700000000000000000).UTC()},
		{"invalid timestamp falls back to record time", map[string]*commonv1.AnyValue{"event.timestamp": anyString("not-a-time")}, uint64(at.UnixNano()), 0, at},
		{"negative timestamp falls back to record time", map[string]*commonv1.AnyValue{"event.timestamp": anyInt(-1)}, uint64(at.UnixNano()), 0, at},
		{"unsupported timestamp type falls back to record time", map[string]*commonv1.AnyValue{"event.timestamp": anyDouble(1)}, uint64(at.UnixNano()), 0, at},
		{"missing timestamp uses record time", nil, uint64(at.UnixNano()), uint64(observed.UnixNano()), at},
		{"missing record time uses observed time", nil, 0, uint64(observed.UnixNano()), observed},
		{"missing both times yields zero", nil, 0, 0, time.Time{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			record := &logsv1.LogRecord{
				EventName:            "user_prompt",
				TimeUnixNano:         tc.recordTime,
				ObservedTimeUnixNano: tc.observed,
				Attributes:           keyValues(tc.attrs),
			}
			raw := logsRequestBytes(t, resourceLogs(resourceWithAttrs(nil), record))
			records, _, err := parseLogsRequest(raw)
			if err != nil {
				t.Fatalf("parseLogsRequest: %v", err)
			}
			if len(records) != 1 {
				t.Fatalf("records = %d, want 1", len(records))
			}
			if got := records[0].event.At; !got.Equal(tc.want) {
				t.Errorf("event at = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseRequestsCountTooMany(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	logs := make([]*logsv1.LogRecord, maxRequestRecords+3)
	for i := range logs {
		logs[i] = testLogRecord("user_prompt", int64(i), at, nil)
	}
	rawLogs := logsRequestBytes(t, resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
		"devflow.session": anyString("k"),
	}), logs...))
	records, tooMany, err := parseLogsRequest(rawLogs)
	if err != nil {
		t.Fatalf("parseLogsRequest: %v", err)
	}
	if len(records) != maxRequestRecords || tooMany != 3 {
		t.Fatalf("logs records/tooMany = %d/%d, want %d/3", len(records), tooMany, maxRequestRecords)
	}

	points := make([]*metricsv1.NumberDataPoint, maxRequestRecords+2)
	for i := range points {
		points[i] = numberDataPoint(at, at, float64(i), nil)
	}
	rawMetrics := metricsRequestBytes(t, resourceMetrics(resourceWithAttrs(map[string]*commonv1.AnyValue{
		"devflow.session": anyString("k"),
	}), gaugeMetric("claude_code.commit.count", points...)))
	records, tooMany, err = parseMetricsRequest(rawMetrics)
	if err != nil {
		t.Fatalf("parseMetricsRequest: %v", err)
	}
	if len(records) != maxRequestRecords || tooMany != 2 {
		t.Fatalf("metrics records/tooMany = %d/%d, want %d/2", len(records), tooMany, maxRequestRecords)
	}
}

func appendWireMessage(dst []byte, num protowire.Number, message []byte) []byte {
	dst = protowire.AppendTag(dst, num, protowire.BytesType)
	return protowire.AppendBytes(dst, message)
}

func millionEmptyLogRecordsRequest(t *testing.T) []byte {
	t.Helper()
	const records = 1_000_000
	anyValue := appendWireMessage(nil, 1, []byte("key"))
	attribute := appendWireMessage(nil, 1, []byte("devflow.session"))
	attribute = appendWireMessage(attribute, 2, anyValue)
	resource := appendWireMessage(nil, 1, attribute)
	scopeLogs := make([]byte, 0, records*2)
	for i := 0; i < records; i++ {
		scopeLogs = protowire.AppendTag(scopeLogs, 2, protowire.BytesType)
		scopeLogs = protowire.AppendVarint(scopeLogs, 0)
	}
	resourceLogs := appendWireMessage(nil, 1, resource)
	resourceLogs = appendWireMessage(resourceLogs, 2, scopeLogs)
	raw := appendWireMessage(nil, 1, resourceLogs)
	if len(raw) > maxRequestBodyBytes {
		t.Fatalf("test request is %d bytes, over 4 MiB", len(raw))
	}
	return raw
}

// TestParseLogsRequestTooManyBoundsAllocation checks that a request with one
// million empty records is refused beyond the record limit without allocating
// a protobuf message per record.
func TestParseLogsRequestTooManyBoundsAllocation(t *testing.T) {
	raw := millionEmptyLogRecordsRequest(t)
	if total, err := countLogRecords(raw); err != nil || total != 1_000_000 {
		t.Fatalf("countLogRecords = %d, %v; want 1000000, nil", total, err)
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	records, tooMany, err := parseLogsRequest(raw)
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(records)
	if err != nil {
		t.Fatalf("parseLogsRequest: %v", err)
	}
	if len(records) != maxRequestRecords || tooMany != 1_000_000-maxRequestRecords {
		t.Fatalf("records/tooMany = %d/%d, want %d/%d", len(records), tooMany, maxRequestRecords, 1_000_000-maxRequestRecords)
	}
	if !records[0].hasKey || records[0].key != "key" {
		t.Fatalf("first record key = (%q, %v), want (key, true)", records[0].key, records[0].hasKey)
	}
	totalAlloc := after.TotalAlloc - before.TotalAlloc
	heapGrowth := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	t.Logf("parse allocated %d bytes, heap growth %d bytes", totalAlloc, heapGrowth)
	if totalAlloc > 32<<20 {
		t.Fatalf("parse allocated %d bytes, want at most %d", totalAlloc, 32<<20)
	}
	if heapGrowth > 16<<20 {
		t.Fatalf("heap grew by %d bytes, want at most %d", heapGrowth, 16<<20)
	}
}

// TestParseLogsRequestLargeEmptyResourcesBoundsAllocation checks that a large
// request with many empty resource groups and no records stays within the
// allocation bound.
func TestParseLogsRequestLargeEmptyResourcesBoundsAllocation(t *testing.T) {
	const resources = 1_000_000
	raw := make([]byte, 0, resources*2)
	for i := 0; i < resources; i++ {
		raw = protowire.AppendTag(raw, 1, protowire.BytesType)
		raw = protowire.AppendVarint(raw, 0)
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	records, tooMany, err := parseLogsRequest(raw)
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(records)
	if err != nil {
		t.Fatalf("parseLogsRequest: %v", err)
	}
	if len(records) != 0 || tooMany != 0 {
		t.Fatalf("records/tooMany = %d/%d, want 0/0", len(records), tooMany)
	}
	totalAlloc := after.TotalAlloc - before.TotalAlloc
	heapGrowth := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	t.Logf("parse allocated %d bytes, heap growth %d bytes", totalAlloc, heapGrowth)
	if totalAlloc > 16<<20 {
		t.Fatalf("parse allocated %d bytes, want at most %d", totalAlloc, 16<<20)
	}
	if heapGrowth > 8<<20 {
		t.Fatalf("heap grew by %d bytes, want at most %d", heapGrowth, 8<<20)
	}
}

func millionEmptyMetricPointsRequest(t *testing.T) []byte {
	t.Helper()
	const points = 1_000_000
	anyValue := appendWireMessage(nil, 1, []byte("key"))
	attribute := appendWireMessage(nil, 1, []byte("devflow.session"))
	attribute = appendWireMessage(attribute, 2, anyValue)
	resource := appendWireMessage(nil, 1, attribute)
	gauge := make([]byte, 0, points*2)
	for i := 0; i < points; i++ {
		gauge = protowire.AppendTag(gauge, 1, protowire.BytesType)
		gauge = protowire.AppendVarint(gauge, 0)
	}
	metric := appendWireMessage(nil, 1, []byte("claude_code.commit.count"))
	metric = appendWireMessage(metric, 5, gauge)
	scopeMetrics := appendWireMessage(nil, 2, metric)
	resourceMetrics := appendWireMessage(nil, 1, resource)
	resourceMetrics = appendWireMessage(resourceMetrics, 2, scopeMetrics)
	raw := appendWireMessage(nil, 1, resourceMetrics)
	if len(raw) > maxRequestBodyBytes {
		t.Fatalf("test request is %d bytes, over 4 MiB", len(raw))
	}
	return raw
}

// TestParseMetricsRequestTooManyBoundsAllocation checks that a request with one
// million empty data points is refused beyond the record limit without
// allocating a protobuf message per point.
func TestParseMetricsRequestTooManyBoundsAllocation(t *testing.T) {
	raw := millionEmptyMetricPointsRequest(t)
	if total, err := countMetricPoints(raw); err != nil || total != 1_000_000 {
		t.Fatalf("countMetricPoints = %d, %v; want 1000000, nil", total, err)
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	records, tooMany, err := parseMetricsRequest(raw)
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(records)
	if err != nil {
		t.Fatalf("parseMetricsRequest: %v", err)
	}
	if len(records) != maxRequestRecords || tooMany != 1_000_000-maxRequestRecords {
		t.Fatalf("records/tooMany = %d/%d, want %d/%d", len(records), tooMany, maxRequestRecords, 1_000_000-maxRequestRecords)
	}
	if !records[0].hasKey || records[0].key != "key" || records[0].point.Name != "claude_code.commit.count" {
		t.Fatalf("first record = %+v, want keyed commit point", records[0])
	}
	totalAlloc := after.TotalAlloc - before.TotalAlloc
	heapGrowth := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	t.Logf("parse allocated %d bytes, heap growth %d bytes", totalAlloc, heapGrowth)
	if totalAlloc > 32<<20 {
		t.Fatalf("parse allocated %d bytes, want at most %d", totalAlloc, 32<<20)
	}
	if heapGrowth > 16<<20 {
		t.Fatalf("heap grew by %d bytes, want at most %d", heapGrowth, 16<<20)
	}
}

// TestParseLogsRequestRejectsMalformedRecordPastLimit checks that bytes after
// the kept record limit are still validated.
func TestParseLogsRequestRejectsMalformedRecordPastLimit(t *testing.T) {
	scopeLogs := make([]byte, 0, (maxRequestRecords+1)*2)
	for i := 0; i <= maxRequestRecords; i++ {
		if i == maxRequestRecords {
			scopeLogs = protowire.AppendTag(scopeLogs, 2, protowire.BytesType)
			scopeLogs = protowire.AppendVarint(scopeLogs, 1)
			scopeLogs = protowire.AppendVarint(scopeLogs, protowire.EncodeTag(2, protowire.BytesType))
		} else {
			scopeLogs = protowire.AppendTag(scopeLogs, 2, protowire.BytesType)
			scopeLogs = protowire.AppendVarint(scopeLogs, 0)
		}
	}
	resourceLogs := appendWireMessage(nil, 2, scopeLogs)
	raw := appendWireMessage(nil, 1, resourceLogs)
	if _, _, err := parseLogsRequest(raw); err == nil {
		t.Fatal("parseLogsRequest accepted a malformed record past the limit")
	}
}

func TestParseRequestsRejectInvalidProtobuf(t *testing.T) {
	t.Parallel()
	if _, _, err := parseLogsRequest([]byte{0xff, 0xff}); err == nil {
		t.Error("parseLogsRequest accepted invalid protobuf")
	}
	if _, _, err := parseMetricsRequest([]byte{0xff, 0xff}); err == nil {
		t.Error("parseMetricsRequest accepted invalid protobuf")
	}
}

func TestParseRequestsAcceptEmptyPayload(t *testing.T) {
	t.Parallel()
	rawLogs, err := proto.Marshal(&collectorlogs.ExportLogsServiceRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if records, tooMany, parseErr := parseLogsRequest(rawLogs); parseErr != nil || len(records) != 0 || tooMany != 0 {
		t.Fatalf("parseLogsRequest empty = %v, %d, %d", records, tooMany, parseErr)
	}
	rawMetrics, err := proto.Marshal(&collectormetrics.ExportMetricsServiceRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if records, tooMany, parseErr := parseMetricsRequest(rawMetrics); parseErr != nil || len(records) != 0 || tooMany != 0 {
		t.Fatalf("parseMetricsRequest empty = %v, %d, %d", records, tooMany, parseErr)
	}
}
