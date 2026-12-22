package telemetry

import (
	"math"
	"strconv"
	"strings"
	"time"

	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcev1 "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
)

const (
	otelMetricsPath = "/otel/v1/metrics"
	otelLogsPath    = "/otel/v1/logs"
	otelContentType = "application/x-protobuf"
	sessionKeyAttr  = "devflow.session"

	maxRequestRecords    = 10000
	directDecodeMaxBytes = 64 << 10
)

type recordKind uint8

const (
	recordEvent recordKind = iota + 1
	recordPoint
)

type rawRecord struct {
	key           string
	hasKey        bool
	kind          recordKind
	supported     bool
	sequenceValid bool
	event         LogRecord
	point         MetricPoint
}

type rawCollector struct {
	records []rawRecord
	total   int
}

func (c *rawCollector) add(record rawRecord) {
	if c.total < maxRequestRecords {
		c.records = append(c.records, record)
	}
	c.total++
}

func (c *rawCollector) tooMany() int {
	if c.total > maxRequestRecords {
		return c.total - maxRequestRecords
	}
	return 0
}

func parseMetricsRequest(raw []byte) ([]rawRecord, int, error) {
	total, err := countMetricPoints(raw)
	if err != nil {
		return nil, 0, err
	}
	if total > maxRequestRecords || len(raw) > directDecodeMaxBytes {
		records, err := streamMetricsRequest(raw)
		if err != nil {
			return nil, 0, err
		}
		return records, total - len(records), nil
	}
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

func numberPointRecord(key string, hasKey bool, name string, point *metricsv1.NumberDataPoint) rawRecord {
	if point == nil {
		return rawRecord{key: key, hasKey: hasKey, kind: recordPoint}
	}
	value := 0.0
	switch typed := point.GetValue().(type) {
	case *metricsv1.NumberDataPoint_AsDouble:
		value = typed.AsDouble
	case *metricsv1.NumberDataPoint_AsInt:
		value = float64(typed.AsInt)
	}
	return rawRecord{
		key:       key,
		hasKey:    hasKey,
		kind:      recordPoint,
		supported: true,
		point: MetricPoint{
			Name:    name,
			StartAt: unixNanoTime(point.GetStartTimeUnixNano()),
			At:      unixNanoTime(point.GetTimeUnixNano()),
			Value:   value,
			Attrs:   attributesToMap(point.GetAttributes()),
		},
	}
}

func parseLogsRequest(raw []byte) ([]rawRecord, int, error) {
	total, err := countLogRecords(raw)
	if err != nil {
		return nil, 0, err
	}
	if total > maxRequestRecords || len(raw) > directDecodeMaxBytes {
		records, err := streamLogsRequest(raw)
		if err != nil {
			return nil, 0, err
		}
		return records, total - len(records), nil
	}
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

func logRecord(key string, hasKey bool, record *logsv1.LogRecord) rawRecord {
	attrs := attributesToMap(record.GetAttributes())
	name := record.GetEventName()
	if attrName, ok := attrs["event.name"]; ok && attrName.Kind == ValueString && attrName.Str != "" {
		name = attrName.Str
	}
	sequence, sequenceValid := eventSequence(attrs)
	return rawRecord{
		key:           key,
		hasKey:        hasKey,
		kind:          recordEvent,
		supported:     true,
		sequenceValid: sequenceValid,
		event: LogRecord{
			Name:     name,
			Sequence: sequence,
			At:       eventTime(attrs, record.GetTimeUnixNano(), record.GetObservedTimeUnixNano()),
			Attrs:    attrs,
		},
	}
}

func sessionKeyFromResource(resource *resourcev1.Resource) (string, bool) {
	if resource == nil {
		return "", false
	}
	var key string
	for _, attribute := range resource.GetAttributes() {
		if attribute == nil || attribute.GetKey() != sessionKeyAttr {
			continue
		}
		value := attribute.GetValue()
		if value == nil {
			key = ""
			continue
		}
		stringValue, ok := value.GetValue().(*commonv1.AnyValue_StringValue)
		if !ok {
			key = ""
			continue
		}
		key = stringValue.StringValue
	}
	if key == "" || len(key) > maxSessionKeyBytes || (strings.HasPrefix(key, "${") && strings.HasSuffix(key, "}")) {
		return "", false
	}
	return key, true
}

func attributesToMap(attributes []*commonv1.KeyValue) map[string]AttributeValue {
	out := make(map[string]AttributeValue, len(attributes))
	for _, attribute := range attributes {
		if attribute == nil || attribute.GetKey() == "" {
			continue
		}
		value, ok := attributeValue(attribute.GetValue())
		if !ok {
			continue
		}
		out[attribute.GetKey()] = value
	}
	return out
}

func attributeValue(value *commonv1.AnyValue) (AttributeValue, bool) {
	if value == nil {
		return AttributeValue{}, false
	}
	switch typed := value.GetValue().(type) {
	case *commonv1.AnyValue_StringValue:
		return StringValue(typed.StringValue), true
	case *commonv1.AnyValue_BoolValue:
		return BoolValue(typed.BoolValue), true
	case *commonv1.AnyValue_IntValue:
		return IntValue(typed.IntValue), true
	case *commonv1.AnyValue_DoubleValue:
		return DoubleValue(typed.DoubleValue), true
	default:
		return AttributeValue{}, false
	}
}

func eventSequence(attrs map[string]AttributeValue) (int64, bool) {
	value, ok := attrs["event.sequence"]
	if !ok {
		return 0, false
	}
	switch value.Kind {
	case ValueInt:
		return value.Int, true
	case ValueDouble:
		if math.IsNaN(value.Double) || math.IsInf(value.Double, 0) ||
			value.Double < -9223372036854775808.0 || value.Double >= 9223372036854775808.0 {
			return 0, false
		}
		return int64(value.Double), true
	case ValueString:
		parsed, err := strconv.ParseInt(value.Str, 10, 64)
		if err != nil {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

func eventTime(attrs map[string]AttributeValue, recordTime, observedTime uint64) time.Time {
	if value, ok := attrs["event.timestamp"]; ok {
		if parsed, valid := parseEventTimestamp(value); valid {
			return parsed
		}
	}
	if recordTime != 0 {
		return unixNanoTime(recordTime)
	}
	if observedTime != 0 {
		return unixNanoTime(observedTime)
	}
	return time.Time{}
}

func parseEventTimestamp(value AttributeValue) (time.Time, bool) {
	switch value.Kind {
	case ValueString:
		parsed, err := time.Parse(time.RFC3339Nano, value.Str)
		if err != nil {
			if nanos, parseErr := strconv.ParseInt(value.Str, 10, 64); parseErr == nil && nanos >= 0 {
				return time.Unix(0, nanos).UTC(), true
			}
			return time.Time{}, false
		}
		return parsed.UTC().Round(0), true
	case ValueInt:
		if value.Int < 0 {
			return time.Time{}, false
		}
		return time.Unix(0, value.Int).UTC(), true
	default:
		return time.Time{}, false
	}
}

func unixNanoTime(nanos uint64) time.Time {
	if nanos == 0 || nanos > math.MaxInt64 {
		return time.Time{}
	}
	return time.Unix(0, int64(nanos)).UTC()
}
