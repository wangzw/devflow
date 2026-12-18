package telemetry

import (
	"testing"
	"time"

	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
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
