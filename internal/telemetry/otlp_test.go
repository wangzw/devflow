package telemetry

import (
	"math"
	"reflect"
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
// marks out-of-range values invalid.
func TestEventSequenceDoubleOverflow(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		value     *commonv1.AnyValue
		want      int64
		wantValid bool
	}{
		{"fractional double", anyDouble(3.9), 3, true},
		{"negative double", anyDouble(-4.7), -4, true},
		{"min int64 double", anyDouble(-math.Exp2(63)), math.MinInt64, true},
		{"max representing double", anyDouble(math.Exp2(63) - 1024), math.MaxInt64 - 1023, true},
		{"max int64 boundary overflow", anyDouble(math.Exp2(63)), 0, false},
		{"large positive overflow", anyDouble(math.MaxFloat64), 0, false},
		{"large negative overflow", anyDouble(-math.MaxFloat64), 0, false},
		{"positive infinity", anyDouble(math.Inf(1)), 0, false},
		{"negative infinity", anyDouble(math.Inf(-1)), 0, false},
		{"not a number", anyDouble(math.NaN()), 0, false},
		{"string overflow", anyString("9223372036854775808"), 0, false},
		{"string negative", anyString("-5"), -5, true},
		{"int", anyInt(math.MaxInt64), math.MaxInt64, true},
		{"bool", anyBool(true), 0, false},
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
			if got := records[0].sequenceValid; got != tc.wantValid {
				t.Errorf("sequence valid = %v, want %v", got, tc.wantValid)
			}
		})
	}
}

func logRecordWithoutSequence(eventName string, at time.Time) *logsv1.LogRecord {
	return &logsv1.LogRecord{
		TimeUnixNano: uint64(at.UTC().UnixNano()),
		Attributes: keyValues(map[string]*commonv1.AnyValue{
			"event.name":      anyString(eventName),
			"event.timestamp": anyString(at.UTC().Format(time.RFC3339Nano)),
		}),
	}
}

// TestEventSequenceValidity checks which event.sequence values are valid on
// both the direct and streaming decode paths.
func TestEventSequenceValidity(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		value     *commonv1.AnyValue
		missing   bool
		want      int64
		wantValid bool
	}{
		{"explicit zero", anyInt(0), false, 0, true},
		{"positive int", anyInt(7), false, 7, true},
		{"negative int", anyInt(-5), false, -5, true},
		{"max int64", anyInt(math.MaxInt64), false, math.MaxInt64, true},
		{"min int64", anyInt(math.MinInt64), false, math.MinInt64, true},
		{"fractional double", anyDouble(3.9), false, 3, true},
		{"negative double", anyDouble(-4.7), false, -4, true},
		{"min int64 double", anyDouble(-math.Exp2(63)), false, math.MinInt64, true},
		{"max representing double", anyDouble(math.Exp2(63) - 1024), false, math.MaxInt64 - 1023, true},
		{"decimal string", anyString("9"), false, 9, true},
		{"zero string", anyString("0"), false, 0, true},
		{"negative string", anyString("-5"), false, -5, true},
		{"max int64 string", anyString("9223372036854775807"), false, math.MaxInt64, true},
		{"missing", nil, true, 0, false},
		{"bool", anyBool(true), false, 0, false},
		{"non-scalar array", &commonv1.AnyValue{Value: &commonv1.AnyValue_ArrayValue{ArrayValue: &commonv1.ArrayValue{}}}, false, 0, false},
		{"not a number", anyDouble(math.NaN()), false, 0, false},
		{"positive infinity", anyDouble(math.Inf(1)), false, 0, false},
		{"negative infinity", anyDouble(math.Inf(-1)), false, 0, false},
		{"double overflow positive", anyDouble(math.MaxFloat64), false, 0, false},
		{"double overflow negative", anyDouble(-math.MaxFloat64), false, 0, false},
		{"double upper boundary", anyDouble(math.Exp2(63)), false, 0, false},
		{"string overflow", anyString("9223372036854775808"), false, 0, false},
		{"string negative overflow", anyString("-9223372036854775809"), false, 0, false},
		{"string non-integer", anyString("1.5"), false, 0, false},
		{"string empty", anyString(""), false, 0, false},
		{"string whitespace", anyString(" 5"), false, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var record *logsv1.LogRecord
			if tc.missing {
				record = logRecordWithoutSequence("user_prompt", at)
			} else {
				record = testLogRecord("user_prompt", 0, at, map[string]*commonv1.AnyValue{
					"event.sequence": tc.value,
				})
			}
			raw := logsRequestBytes(t, resourceLogs(resourceWithAttrs(nil), record))
			direct, _, err := parseLogsRequest(raw)
			if err != nil {
				t.Fatalf("parseLogsRequest: %v", err)
			}
			streamed, err := streamLogsRequest(raw)
			if err != nil {
				t.Fatalf("streamLogsRequest: %v", err)
			}
			for source, records := range map[string][]rawRecord{"direct": direct, "streaming": streamed} {
				if len(records) != 1 {
					t.Fatalf("%s records = %d, want 1", source, len(records))
				}
				if got := records[0].event.Sequence; got != tc.want {
					t.Errorf("%s event sequence = %d, want %d", source, got, tc.want)
				}
				if got := records[0].sequenceValid; got != tc.wantValid {
					t.Errorf("%s sequence valid = %v, want %v", source, got, tc.wantValid)
				}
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

func appendWireVarintField(dst []byte, num protowire.Number, value uint64) []byte {
	dst = protowire.AppendTag(dst, num, protowire.VarintType)
	return protowire.AppendVarint(dst, value)
}

func appendWireFixed64Field(dst []byte, num protowire.Number, value uint64) []byte {
	dst = protowire.AppendTag(dst, num, protowire.Fixed64Type)
	return protowire.AppendFixed64(dst, value)
}

func appendWireBytesField(dst []byte, num protowire.Number, value []byte) []byte {
	dst = protowire.AppendTag(dst, num, protowire.BytesType)
	return protowire.AppendBytes(dst, value)
}

func wireNumberPointBytes(value float64, at time.Time) []byte {
	var point []byte
	point = appendWireFixed64Field(point, 3, uint64(at.UTC().UnixNano()))
	point = appendWireFixed64Field(point, 4, math.Float64bits(value))
	return point
}

func wireDataOccurrence(field protowire.Number, points ...[]byte) []byte {
	var data []byte
	for _, point := range points {
		data = appendWireMessage(data, 1, point)
	}
	return appendWireMessage(nil, field, data)
}

func wireMetricWithFields(name string, fields ...[]byte) []byte {
	metric := appendWireMessage(nil, 1, []byte(name))
	for _, field := range fields {
		metric = append(metric, field...)
	}
	return metric
}

func wireSessionResource() []byte {
	kv := appendWireMessage(nil, 1, []byte("devflow.session"))
	value := appendWireMessage(nil, 1, []byte("key-wire"))
	kv = appendWireMessage(kv, 2, value)
	return appendWireMessage(nil, 1, kv)
}

func wireMetricsRequestFromMetrics(metrics ...[]byte) []byte {
	var scope []byte
	for _, metric := range metrics {
		scope = appendWireMessage(scope, 2, metric)
	}
	resourceMetrics := appendWireMessage(nil, 1, wireSessionResource())
	resourceMetrics = appendWireMessage(resourceMetrics, 2, scope)
	return appendWireMessage(nil, 1, resourceMetrics)
}

func wireLogsRequestFromRecords(records ...[]byte) []byte {
	var scope []byte
	for _, record := range records {
		scope = appendWireMessage(scope, 2, record)
	}
	resourceLogs := appendWireMessage(nil, 1, wireSessionResource())
	resourceLogs = appendWireMessage(resourceLogs, 2, scope)
	return appendWireMessage(nil, 1, resourceLogs)
}

// nestedAnyValueBytes builds an AnyValue whose innermost AnyValue is
// nestingLevel message levels from the request root, where baseLevel is the
// level of the attribute AnyValue. An array layer adds two message levels and
// a list layer adds three, so any offset of at least two from baseLevel can be
// encoded.
func nestedAnyValueBytes(t *testing.T, nestingLevel, baseLevel int) []byte {
	t.Helper()
	delta := nestingLevel - baseLevel
	if delta < 0 {
		t.Fatalf("nesting level %d is above base level %d", nestingLevel, baseLevel)
	}
	var wrappers []protowire.Number
	if delta%2 != 0 {
		wrappers = append(wrappers, 6, 1, 2)
		delta -= 3
	}
	if delta < 0 || delta%2 != 0 {
		t.Fatalf("nesting level %d cannot be built from base level %d", nestingLevel, baseLevel)
	}
	for i := 0; i < delta/2; i++ {
		wrappers = append(wrappers, 5, 1)
	}
	leaf := appendWireMessage(nil, 1, []byte("v"))
	sizes := make([]int, len(wrappers)+1)
	sizes[len(wrappers)] = len(leaf)
	for i := len(wrappers) - 1; i >= 0; i-- {
		inner := sizes[i+1]
		sizes[i] = protowire.SizeTag(wrappers[i]) + protowire.SizeVarint(uint64(inner)) + inner
	}
	out := make([]byte, 0, sizes[0])
	for i, field := range wrappers {
		out = protowire.AppendTag(out, field, protowire.BytesType)
		out = protowire.AppendVarint(out, uint64(sizes[i+1]))
	}
	out = append(out, leaf...)
	if len(out) != sizes[0] {
		t.Fatalf("nested AnyValue length = %d, want %d", len(out), sizes[0])
	}
	return out
}

func nestedLogsRequestBytes(t *testing.T, depth int) []byte {
	t.Helper()
	attr := appendWireMessage(nil, 1, []byte("k"))
	attr = appendWireMessage(attr, 2, nestedAnyValueBytes(t, depth, 6))
	return wireLogsRequestFromRecords(appendWireMessage(nil, 6, attr))
}

func nestedMetricsRequestBytes(t *testing.T, depth int) []byte {
	t.Helper()
	attr := appendWireMessage(nil, 1, []byte("k"))
	attr = appendWireMessage(attr, 2, nestedAnyValueBytes(t, depth, 8))
	point := appendWireMessage(nil, 7, attr)
	gauge := appendWireMessage(nil, 1, point)
	metric := appendWireMessage(nil, 1, []byte("m"))
	metric = appendWireMessage(metric, 5, gauge)
	return wireMetricsRequestFromMetrics(metric)
}

func protoMetricsParse(raw []byte) ([]rawRecord, int, error) {
	var request collectormetrics.ExportMetricsServiceRequest
	if err := proto.Unmarshal(raw, &request); err != nil {
		return nil, 0, err
	}
	var collector rawCollector
	for _, resourceMetrics := range request.GetResourceMetrics() {
		key, hasKey := sessionKeyFromResource(resourceMetrics.GetResource())
		for _, scopeMetrics := range resourceMetrics.GetScopeMetrics() {
			for _, metric := range scopeMetrics.GetMetrics() {
				name := metric.GetName()
				switch data := metric.GetData().(type) {
				case *metricsv1.Metric_Gauge:
					for _, point := range data.Gauge.GetDataPoints() {
						collector.add(numberPointRecord(key, hasKey, name, point))
					}
				case *metricsv1.Metric_Sum:
					for _, point := range data.Sum.GetDataPoints() {
						collector.add(numberPointRecord(key, hasKey, name, point))
					}
				case *metricsv1.Metric_Histogram:
					for range data.Histogram.GetDataPoints() {
						collector.add(rawRecord{key: key, hasKey: hasKey, kind: recordPoint})
					}
				case *metricsv1.Metric_ExponentialHistogram:
					for range data.ExponentialHistogram.GetDataPoints() {
						collector.add(rawRecord{key: key, hasKey: hasKey, kind: recordPoint})
					}
				case *metricsv1.Metric_Summary:
					for range data.Summary.GetDataPoints() {
						collector.add(rawRecord{key: key, hasKey: hasKey, kind: recordPoint})
					}
				}
			}
		}
	}
	return collector.records, collector.tooMany(), nil
}

func protoLogsParse(raw []byte) ([]rawRecord, int, error) {
	var request collectorlogs.ExportLogsServiceRequest
	if err := proto.Unmarshal(raw, &request); err != nil {
		return nil, 0, err
	}
	var collector rawCollector
	for _, resourceLogs := range request.GetResourceLogs() {
		key, hasKey := sessionKeyFromResource(resourceLogs.GetResource())
		for _, scopeLogs := range resourceLogs.GetScopeLogs() {
			for _, record := range scopeLogs.GetLogRecords() {
				if record == nil {
					collector.add(rawRecord{key: key, hasKey: hasKey, kind: recordEvent})
					continue
				}
				collector.add(logRecord(key, hasKey, record))
			}
		}
	}
	return collector.records, collector.tooMany(), nil
}

func assertRawRecordsEqual(t *testing.T, got, want []rawRecord) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("records = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("record %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func assertMetricsParseMatchesProto(t *testing.T, raw []byte) ([]rawRecord, int) {
	t.Helper()
	records, tooMany, err := parseMetricsRequest(raw)
	want, wantTooMany, protoErr := protoMetricsParse(raw)
	if protoErr != nil {
		t.Fatalf("reference proto.Unmarshal rejected %d-byte metrics request: %v", len(raw), protoErr)
	}
	if err != nil {
		t.Fatalf("parseMetricsRequest(%d bytes): %v", len(raw), err)
	}
	assertRawRecordsEqual(t, records, want)
	if tooMany != wantTooMany {
		t.Fatalf("tooMany = %d, want %d", tooMany, wantTooMany)
	}
	return records, tooMany
}

func assertLogsParseMatchesProto(t *testing.T, raw []byte) ([]rawRecord, int) {
	t.Helper()
	records, tooMany, err := parseLogsRequest(raw)
	want, wantTooMany, protoErr := protoLogsParse(raw)
	if protoErr != nil {
		t.Fatalf("reference proto.Unmarshal rejected %d-byte logs request: %v", len(raw), protoErr)
	}
	if err != nil {
		t.Fatalf("parseLogsRequest(%d bytes): %v", len(raw), err)
	}
	assertRawRecordsEqual(t, records, want)
	if tooMany != wantTooMany {
		t.Fatalf("tooMany = %d, want %d", tooMany, wantTooMany)
	}
	return records, tooMany
}

func assertMetricsParseRejected(t *testing.T, raw []byte) {
	t.Helper()
	if _, _, protoErr := protoMetricsParse(raw); protoErr == nil {
		t.Fatalf("reference proto.Unmarshal accepted invalid %d-byte metrics request", len(raw))
	}
	if _, _, err := parseMetricsRequest(raw); err == nil {
		t.Fatalf("parseMetricsRequest accepted invalid %d-byte metrics request", len(raw))
	}
}

func assertLogsParseRejected(t *testing.T, raw []byte) {
	t.Helper()
	if _, _, protoErr := protoLogsParse(raw); protoErr == nil {
		t.Fatalf("reference proto.Unmarshal accepted invalid %d-byte logs request", len(raw))
	}
	if _, _, err := parseLogsRequest(raw); err == nil {
		t.Fatalf("parseLogsRequest accepted invalid %d-byte logs request", len(raw))
	}
}

func decodeSizeVariants(t *testing.T, base []byte) []struct {
	name string
	raw  []byte
} {
	t.Helper()
	if len(base) > directDecodeMaxBytes {
		t.Fatalf("base request is %d bytes, over the direct limit %d", len(base), directDecodeMaxBytes)
	}
	return []struct {
		name string
		raw  []byte
	}{
		{"base", base},
		{"direct-limit", paddedProtobufBody(t, base, directDecodeMaxBytes)},
		{"streaming", paddedProtobufBody(t, base, directDecodeMaxBytes+1)},
	}
}

// TestParseMetricsRequestMergesRepeatedOneof checks that repeated same-kind
// metric oneof fields merge like proto.Unmarshal while a switch to another
// oneof member replaces the previous data, across the direct/streaming split.
func TestParseMetricsRequestMergesRepeatedOneof(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	p1 := wireNumberPointBytes(1, at)
	p2 := wireNumberPointBytes(2, at)
	p3 := wireNumberPointBytes(3, at)
	emptyPoint := []byte{}
	cases := []struct {
		name          string
		metric        []byte
		wantRecords   int
		wantSupported bool
		wantValues    []float64
	}{
		{
			name:          "repeated gauge",
			metric:        wireMetricWithFields("m", wireDataOccurrence(5, p1), wireDataOccurrence(5, p2)),
			wantRecords:   2,
			wantSupported: true,
			wantValues:    []float64{1, 2},
		},
		{
			name:          "repeated sum",
			metric:        wireMetricWithFields("m", wireDataOccurrence(7, p1), wireDataOccurrence(7, p2)),
			wantRecords:   2,
			wantSupported: true,
			wantValues:    []float64{1, 2},
		},
		{
			name:        "repeated histogram",
			metric:      wireMetricWithFields("m", wireDataOccurrence(9, emptyPoint), wireDataOccurrence(9, emptyPoint, emptyPoint)),
			wantRecords: 3,
		},
		{
			name:        "repeated exponential histogram",
			metric:      wireMetricWithFields("m", wireDataOccurrence(10, emptyPoint), wireDataOccurrence(10, emptyPoint, emptyPoint)),
			wantRecords: 3,
		},
		{
			name:        "repeated summary",
			metric:      wireMetricWithFields("m", wireDataOccurrence(11, emptyPoint), wireDataOccurrence(11, emptyPoint, emptyPoint)),
			wantRecords: 3,
		},
		{
			name:          "switch gauge to sum",
			metric:        wireMetricWithFields("m", wireDataOccurrence(5, p1), wireDataOccurrence(7, p2, p3)),
			wantRecords:   2,
			wantSupported: true,
			wantValues:    []float64{2, 3},
		},
		{
			name:          "switch back to gauge",
			metric:        wireMetricWithFields("m", wireDataOccurrence(5, p1), wireDataOccurrence(7, p2), wireDataOccurrence(5, p1, p2)),
			wantRecords:   2,
			wantSupported: true,
			wantValues:    []float64{1, 2},
		},
		{
			name:        "switch sum to histogram",
			metric:      wireMetricWithFields("m", wireDataOccurrence(7, p1), wireDataOccurrence(7, p2), wireDataOccurrence(9, emptyPoint)),
			wantRecords: 1,
		},
		{
			name:        "switch gauge to repeated histogram",
			metric:      wireMetricWithFields("m", wireDataOccurrence(5, p3), wireDataOccurrence(9, emptyPoint), wireDataOccurrence(9, emptyPoint, emptyPoint)),
			wantRecords: 3,
		},
		{
			name: "repeated gauge split by wrong wire type",
			metric: wireMetricWithFields("m",
				wireDataOccurrence(5, p1),
				appendWireVarintField(nil, 5, 1),
				wireDataOccurrence(5, p2),
			),
			wantRecords:   2,
			wantSupported: true,
			wantValues:    []float64{1, 2},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := wireMetricsRequestFromMetrics(tc.metric)
			for _, variant := range decodeSizeVariants(t, base) {
				records, tooMany := assertMetricsParseMatchesProto(t, variant.raw)
				if len(records) != tc.wantRecords || tooMany != 0 {
					t.Fatalf("%s: records/tooMany = %d/%d, want %d/0", variant.name, len(records), tooMany, tc.wantRecords)
				}
				if tc.wantSupported {
					for i, wantValue := range tc.wantValues {
						if !records[i].supported || records[i].kind != recordPoint || records[i].point.Value != wantValue {
							t.Fatalf("%s: record %d = %+v, want supported value %v", variant.name, i, records[i], wantValue)
						}
					}
				} else {
					for i, record := range records {
						if record.supported || record.kind != recordPoint || !record.hasKey || record.key != "key-wire" {
							t.Fatalf("%s: record %d = %+v, want unsupported keyed point", variant.name, i, record)
						}
					}
				}
			}
		})
	}
}

// TestParseMetricsRequestDuplicateOneofTooMany checks the repeated-oneof case
// from the review: 5001 metrics with two gauge occurrences each contain 10002
// points, so streaming keeps 10000 and reports 2 too-many drops.
func TestParseMetricsRequestDuplicateOneofTooMany(t *testing.T) {
	t.Parallel()
	metric := wireMetricWithFields("m", wireDataOccurrence(5, []byte{}), wireDataOccurrence(5, []byte{}))
	var scope []byte
	for i := 0; i < 5001; i++ {
		scope = appendWireMessage(scope, 2, metric)
	}
	resourceMetrics := appendWireMessage(nil, 1, wireSessionResource())
	resourceMetrics = appendWireMessage(resourceMetrics, 2, scope)
	raw := appendWireMessage(nil, 1, resourceMetrics)

	total, err := countMetricPoints(raw)
	if err != nil {
		t.Fatalf("countMetricPoints: %v", err)
	}
	if total != 10002 {
		t.Fatalf("countMetricPoints = %d, want 10002", total)
	}
	records, tooMany, err := parseMetricsRequest(raw)
	if err != nil {
		t.Fatalf("parseMetricsRequest: %v", err)
	}
	if len(records) != maxRequestRecords || tooMany != 2 {
		t.Fatalf("records/tooMany = %d/%d, want %d/2", len(records), tooMany, maxRequestRecords)
	}
	for i, record := range records {
		if !record.supported || record.kind != recordPoint || record.point.Name != "m" {
			t.Fatalf("record %d = %+v, want supported m point", i, record)
		}
	}
}

// TestParseMetricsRequestRejectsProtoInvalidAcrossThreshold checks that
// malformed data points, invalid UTF-8 metric strings, and invalid packed
// values are rejected on both sides of the streaming threshold.
func TestParseMetricsRequestRejectsProtoInvalidAcrossThreshold(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	invalidUTF8Metric := appendWireMessage(nil, 1, []byte{0xff})
	invalidUTF8Metric = append(invalidUTF8Metric, wireDataOccurrence(5, wireNumberPointBytes(1, at))...)
	invalidHistAttr := appendWireMessage(nil, 1, []byte("k"))
	invalidHistAttr = appendWireMessage(invalidHistAttr, 2, appendWireMessage(nil, 1, []byte{0xff}))
	invalidSummaryAttr := appendWireMessage(nil, 1, []byte{0xff})
	invalidHistPacked := wireMetricWithFields("m", wireDataOccurrence(9, appendWireBytesField(nil, 6, []byte{1, 2, 3, 4})))
	invalidBoundsPacked := wireMetricWithFields("m", wireDataOccurrence(9, appendWireBytesField(nil, 7, []byte{1, 2, 3})))
	invalidExpBuckets := wireMetricWithFields("m", wireDataOccurrence(10, appendWireMessage(nil, 8, appendWireBytesField(nil, 2, []byte{0x80}))))
	invalidHistAttrMetric := wireMetricWithFields("m", wireDataOccurrence(9, appendWireMessage(nil, 9, invalidHistAttr)))
	invalidSummaryAttrMetric := wireMetricWithFields("m", wireDataOccurrence(11, appendWireMessage(nil, 7, invalidSummaryAttr)))
	cases := []struct {
		name   string
		metric []byte
	}{
		{"histogram packed bucket counts length", invalidHistPacked},
		{"histogram packed bounds length", invalidBoundsPacked},
		{"exponential packed bucket varints", invalidExpBuckets},
		{"histogram attribute UTF-8", invalidHistAttrMetric},
		{"summary attribute UTF-8", invalidSummaryAttrMetric},
		{"metric name UTF-8", invalidUTF8Metric},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := wireMetricsRequestFromMetrics(tc.metric)
			for _, variant := range decodeSizeVariants(t, base) {
				assertMetricsParseRejected(t, variant.raw)
			}
		})
	}
}

// TestParseMetricsRequestAcceptsPackedAndUTF8AcrossThreshold checks that valid
// packed scalar arrays and non-ASCII metric names pass validation on both sides
// of the streaming threshold.
func TestParseMetricsRequestAcceptsPackedAndUTF8AcrossThreshold(t *testing.T) {
	t.Parallel()
	histPoint := appendWireBytesField(nil, 6, []byte{1, 0, 0, 0, 0, 0, 0, 0})
	histPoint = appendWireBytesField(histPoint, 7, []byte{0, 0, 0, 0, 0, 0, 0, 0})
	histMetric := wireMetricWithFields("指标", wireDataOccurrence(9, histPoint))
	buckets := appendWireBytesField(nil, 2, []byte{0x00, 0x7f, 0x80, 0x01})
	expPoint := appendWireMessage(nil, 8, buckets)
	expMetric := wireMetricWithFields("m2", wireDataOccurrence(10, expPoint))
	base := wireMetricsRequestFromMetrics(histMetric, expMetric)
	for _, variant := range decodeSizeVariants(t, base) {
		records, tooMany := assertMetricsParseMatchesProto(t, variant.raw)
		if len(records) != 2 || tooMany != 0 {
			t.Fatalf("%s: records/tooMany = %d/%d, want 2/0", variant.name, len(records), tooMany)
		}
	}
}

// TestParseMetricsRequestTreatsWrongWireTypeAsUnknown checks that a known
// field with an unexpected wire type is skipped like proto.Unmarshal does,
// instead of being rejected, on both sides of the streaming threshold.
func TestParseMetricsRequestTreatsWrongWireTypeAsUnknown(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	nameWrongType := appendWireVarintField(nil, 1, 5)
	nameWrongType = append(nameWrongType, wireDataOccurrence(5, wireNumberPointBytes(2.5, at))...)

	pointStartWrongType := appendWireVarintField(nil, 2, 5)
	pointStartWrongType = append(pointStartWrongType, wireNumberPointBytes(4.5, at)...)
	pointStartWrongType = appendWireFixed64Field(pointStartWrongType, 3, uint64(at.UTC().UnixNano()))
	nestedWrongType := wireMetricWithFields("m", wireDataOccurrence(5, pointStartWrongType))

	gaugeWrongType := appendWireMessage(nil, 1, []byte("m"))
	gaugeWrongType = append(gaugeWrongType, appendWireVarintField(nil, 5, 1)...)
	gaugeWrongType = append(gaugeWrongType, wireDataOccurrence(7, wireNumberPointBytes(5.5, at))...)

	cases := []struct {
		name      string
		metric    []byte
		wantName  string
		wantStart time.Time
		wantValue float64
	}{
		{"metric name varint", nameWrongType, "", time.Time{}, 2.5},
		{"number point start time varint", nestedWrongType, "m", time.Time{}, 4.5},
		{"gauge field varint before sum", gaugeWrongType, "m", time.Time{}, 5.5},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := wireMetricsRequestFromMetrics(tc.metric)
			for _, variant := range decodeSizeVariants(t, base) {
				records, tooMany := assertMetricsParseMatchesProto(t, variant.raw)
				if len(records) != 1 || tooMany != 0 {
					t.Fatalf("%s: records/tooMany = %d/%d, want 1/0", variant.name, len(records), tooMany)
				}
				record := records[0]
				if !record.supported || record.kind != recordPoint || record.point.Name != tc.wantName ||
					!record.point.StartAt.Equal(tc.wantStart) || record.point.Value != tc.wantValue {
					t.Fatalf("%s: record = %+v, want name %q start %v value %v", variant.name, record, tc.wantName, tc.wantStart, tc.wantValue)
				}
			}
		})
	}
}

// TestParseLogsRequestParityAcrossThreshold checks UTF-8 validation past the
// record limit and wrong wire types for known log fields on both sides of the
// streaming threshold.
func TestParseLogsRequestParityAcrossThreshold(t *testing.T) {
	t.Parallel()
	t.Run("invalid UTF-8 event name", func(t *testing.T) {
		t.Parallel()
		base := wireLogsRequestFromRecords(appendWireMessage(nil, 12, []byte{0xff}))
		for _, variant := range decodeSizeVariants(t, base) {
			assertLogsParseRejected(t, variant.raw)
		}
	})
	t.Run("invalid UTF-8 event name past record limit", func(t *testing.T) {
		t.Parallel()
		var scope []byte
		for i := 0; i < maxRequestRecords; i++ {
			scope = appendWireMessage(scope, 2, nil)
		}
		scope = appendWireMessage(scope, 2, appendWireMessage(nil, 12, []byte{0xff}))
		resourceLogs := appendWireMessage(nil, 2, scope)
		raw := appendWireMessage(nil, 1, resourceLogs)
		if len(raw) > directDecodeMaxBytes {
			t.Fatalf("base request is %d bytes, over the direct limit", len(raw))
		}
		for _, variant := range []struct {
			name string
			raw  []byte
		}{
			{"base", raw},
			{"streaming", paddedProtobufBody(t, raw, directDecodeMaxBytes+1)},
		} {
			assertLogsParseRejected(t, variant.raw)
		}
	})
	t.Run("wrong wire type event name", func(t *testing.T) {
		t.Parallel()
		attr := appendWireMessage(nil, 1, []byte("event.name"))
		attr = appendWireMessage(attr, 2, appendWireMessage(nil, 1, []byte("user_prompt")))
		record := appendWireMessage(nil, 6, attr)
		record = appendWireVarintField(record, 12, 7)
		base := wireLogsRequestFromRecords(record)
		for _, variant := range decodeSizeVariants(t, base) {
			records, tooMany := assertLogsParseMatchesProto(t, variant.raw)
			if len(records) != 1 || tooMany != 0 {
				t.Fatalf("%s: records/tooMany = %d/%d, want 1/0", variant.name, len(records), tooMany)
			}
			if !records[0].supported || records[0].event.Name != "user_prompt" {
				t.Fatalf("%s: record = %+v, want user_prompt event", variant.name, records[0])
			}
		}
	})
}

// TestParseRequestsRejectFieldNumberAboveMaxValidAcrossThreshold checks that
// field numbers above protowire.MaxValidNumber are rejected on both sides of
// the streaming threshold while MaxValidNumber itself is accepted.
func TestParseRequestsRejectFieldNumberAboveMaxValidAcrossThreshold(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	point := wireNumberPointBytes(1, at)
	histPoint := appendWireBytesField(nil, 6, make([]byte, 8))
	metric := wireMetricWithFields("m", wireDataOccurrence(5, point), wireDataOccurrence(9, histPoint))
	metricsBase := wireMetricsRequestFromMetrics(metric)

	scopeMetrics := appendWireMessage(nil, 2, metric)
	scopeMetrics = append(scopeMetrics, appendWireVarintField(nil, protowire.MaxValidNumber+1, 1)...)
	resourceMetrics := appendWireMessage(nil, 1, wireSessionResource())
	resourceMetrics = appendWireMessage(resourceMetrics, 2, scopeMetrics)
	metricsScopeRaw := appendWireMessage(nil, 1, resourceMetrics)

	gaugeData := appendWireMessage(nil, 1, point)
	gaugeData = append(gaugeData, appendWireVarintField(nil, protowire.MaxValidNumber+1, 1)...)
	gaugeMetric := appendWireMessage(nil, 1, []byte("m"))
	gaugeMetric = appendWireMessage(gaugeMetric, 5, gaugeData)

	histData := append(append([]byte(nil), histPoint...), appendWireVarintField(nil, protowire.MaxValidNumber+1, 1)...)
	histMetric := appendWireMessage(nil, 1, []byte("m"))
	histMetric = appendWireMessage(histMetric, 9, histData)

	record := appendWireMessage(nil, 12, []byte("user_prompt"))
	scopeLogs := appendWireMessage(nil, 2, record)
	scopeLogs = append(scopeLogs, appendWireVarintField(nil, protowire.MaxValidNumber+1, 1)...)
	resourceLogs := appendWireMessage(nil, 1, wireSessionResource())
	resourceLogs = appendWireMessage(resourceLogs, 2, scopeLogs)
	logsScopeRaw := appendWireMessage(nil, 1, resourceLogs)

	rejected := []struct {
		name string
		raw  []byte
		logs bool
	}{
		{"metrics top", append(append([]byte(nil), metricsBase...), appendWireVarintField(nil, protowire.MaxValidNumber+1, 1)...), false},
		{"metrics metric", wireMetricsRequestFromMetrics(append(append([]byte(nil), metric...), appendWireVarintField(nil, protowire.MaxValidNumber+1, 1)...)), false},
		{"metrics scope", metricsScopeRaw, false},
		{"metrics gauge", wireMetricsRequestFromMetrics(append([]byte(nil), gaugeMetric...)), false},
		{"metrics histogram point", wireMetricsRequestFromMetrics(append([]byte(nil), histMetric...)), false},
		{"logs top", append(append([]byte(nil), wireLogsRequestFromRecords(record)...), appendWireVarintField(nil, protowire.MaxValidNumber+1, 1)...), true},
		{"logs scope", logsScopeRaw, true},
	}
	for _, tc := range rejected {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, variant := range decodeSizeVariants(t, tc.raw) {
				if tc.logs {
					assertLogsParseRejected(t, variant.raw)
				} else {
					assertMetricsParseRejected(t, variant.raw)
				}
			}
		})
	}

	acceptedMetrics := append(append([]byte(nil), metricsBase...), appendWireVarintField(nil, protowire.MaxValidNumber, 1)...)
	for _, variant := range decodeSizeVariants(t, acceptedMetrics) {
		records, tooMany := assertMetricsParseMatchesProto(t, variant.raw)
		if len(records) != 1 || tooMany != 0 {
			t.Fatalf("metrics max valid %s: records/tooMany = %d/%d, want 1/0", variant.name, len(records), tooMany)
		}
	}
	acceptedLogs := append(append([]byte(nil), wireLogsRequestFromRecords(record)...), appendWireVarintField(nil, protowire.MaxValidNumber, 1)...)
	for _, variant := range decodeSizeVariants(t, acceptedLogs) {
		records, tooMany := assertLogsParseMatchesProto(t, variant.raw)
		if len(records) != 1 || tooMany != 0 {
			t.Fatalf("logs max valid %s: records/tooMany = %d/%d, want 1/0", variant.name, len(records), tooMany)
		}
	}
}

// TestParseRequestsMaxWireDepthBoundary checks that a request whose deepest
// message is at maxWireDepth is accepted while one level deeper is rejected,
// matching proto.Unmarshal across the direct and streaming decode paths.
func TestParseRequestsMaxWireDepthBoundary(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		logs   bool
		depth  int
		wantOK bool
		build  func(*testing.T, int) []byte
	}{
		{"logs at limit", true, maxWireDepth, true, nestedLogsRequestBytes},
		{"logs above limit", true, maxWireDepth + 1, false, nestedLogsRequestBytes},
		{"metrics at limit", false, maxWireDepth, true, nestedMetricsRequestBytes},
		{"metrics above limit", false, maxWireDepth + 1, false, nestedMetricsRequestBytes},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := tc.build(t, tc.depth)
			for _, variant := range decodeSizeVariants(t, raw) {
				if !tc.wantOK {
					if tc.logs {
						assertLogsParseRejected(t, variant.raw)
					} else {
						assertMetricsParseRejected(t, variant.raw)
					}
					continue
				}
				if tc.logs {
					records, tooMany := assertLogsParseMatchesProto(t, variant.raw)
					if len(records) != 1 || tooMany != 0 {
						t.Fatalf("%s: records/tooMany = %d/%d, want 1/0", variant.name, len(records), tooMany)
					}
					continue
				}
				records, tooMany := assertMetricsParseMatchesProto(t, variant.raw)
				if len(records) != 1 || tooMany != 0 {
					t.Fatalf("%s: records/tooMany = %d/%d, want 1/0", variant.name, len(records), tooMany)
				}
				if !records[0].supported || records[0].point.Name != "m" {
					t.Fatalf("%s: record = %+v, want supported m point", variant.name, records[0])
				}
			}
		})
	}
}
