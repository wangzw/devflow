package telemetry

import (
	"errors"

	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcev1 "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// The wire scanner counts and validates records before decoding so a request
// over maxRequestRecords only unmarshals the records it keeps. Count passes
// allocate nothing per record; streaming decodes at most the limit.
const maxWireDepth = 1000

var (
	errMalformedWire = errors.New("telemetry: malformed protobuf")
	errRecordLimit   = errors.New("telemetry: record limit reached")
)

type wireField struct {
	num     protowire.Number
	typ     protowire.Type
	bytes   []byte
	varint  uint64
	fixed32 uint32
	fixed64 uint64
}

type wireCursor struct {
	raw []byte
}

func (c *wireCursor) next() (wireField, bool, error) {
	if len(c.raw) == 0 {
		return wireField{}, false, nil
	}
	num, typ, n := protowire.ConsumeTag(c.raw)
	if n < 0 {
		return wireField{}, false, protowire.ParseError(n)
	}
	c.raw = c.raw[n:]
	field := wireField{num: num, typ: typ}
	switch typ {
	case protowire.BytesType:
		value, m := protowire.ConsumeBytes(c.raw)
		if m < 0 {
			return wireField{}, false, protowire.ParseError(m)
		}
		field.bytes = value
		c.raw = c.raw[m:]
	case protowire.VarintType:
		value, m := protowire.ConsumeVarint(c.raw)
		if m < 0 {
			return wireField{}, false, protowire.ParseError(m)
		}
		field.varint = value
		c.raw = c.raw[m:]
	case protowire.Fixed32Type:
		value, m := protowire.ConsumeFixed32(c.raw)
		if m < 0 {
			return wireField{}, false, protowire.ParseError(m)
		}
		field.fixed32 = value
		c.raw = c.raw[m:]
	case protowire.Fixed64Type:
		value, m := protowire.ConsumeFixed64(c.raw)
		if m < 0 {
			return wireField{}, false, protowire.ParseError(m)
		}
		field.fixed64 = value
		c.raw = c.raw[m:]
	case protowire.StartGroupType:
		m := protowire.ConsumeFieldValue(num, typ, c.raw)
		if m < 0 {
			return wireField{}, false, protowire.ParseError(m)
		}
		c.raw = c.raw[m:]
	default:
		return wireField{}, false, errMalformedWire
	}
	return field, true, nil
}

func requireWire(field wireField, typ protowire.Type) error {
	if field.typ != typ {
		return errMalformedWire
	}
	return nil
}

func validateAnyValue(raw []byte, depth int) error {
	if depth > maxWireDepth {
		return errMalformedWire
	}
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 1, 7:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
		case 2, 3, 8:
			if err := requireWire(field, protowire.VarintType); err != nil {
				return err
			}
		case 4:
			if err := requireWire(field, protowire.Fixed64Type); err != nil {
				return err
			}
		case 5:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateAnyValueArray(field.bytes, depth+1); err != nil {
				return err
			}
		case 6:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateAnyValueList(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateAnyValueArray(raw []byte, depth int) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		if field.num == 1 {
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateAnyValue(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateAnyValueList(raw []byte, depth int) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		if field.num == 1 {
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateKeyValue(raw []byte, depth int) error {
	if depth > maxWireDepth {
		return errMalformedWire
	}
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 1:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
		case 2:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateAnyValue(field.bytes, depth+1); err != nil {
				return err
			}
		case 3:
			if err := requireWire(field, protowire.VarintType); err != nil {
				return err
			}
		}
	}
}

func validateEntityRef(raw []byte) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 1, 2, 3, 4:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
		}
	}
}

func validateResource(raw []byte, depth int) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 1:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		case 2:
			if err := requireWire(field, protowire.VarintType); err != nil {
				return err
			}
		case 3:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateEntityRef(field.bytes); err != nil {
				return err
			}
		}
	}
}

func validateInstrumentationScope(raw []byte, depth int) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 1, 2:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
		case 3:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		case 4:
			if err := requireWire(field, protowire.VarintType); err != nil {
				return err
			}
		}
	}
}

func validateLogRecord(raw []byte, depth int) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 1, 11:
			if err := requireWire(field, protowire.Fixed64Type); err != nil {
				return err
			}
		case 2, 7:
			if err := requireWire(field, protowire.VarintType); err != nil {
				return err
			}
		case 3, 9, 10, 12:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
		case 5:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateAnyValue(field.bytes, depth+1); err != nil {
				return err
			}
		case 6:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		case 8:
			if err := requireWire(field, protowire.Fixed32Type); err != nil {
				return err
			}
		}
	}
}

func validateExemplar(raw []byte, depth int) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 2, 3, 6:
			if err := requireWire(field, protowire.Fixed64Type); err != nil {
				return err
			}
		case 4, 5:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
		case 7:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateNumberDataPoint(raw []byte, depth int) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 2, 3, 4, 6:
			if err := requireWire(field, protowire.Fixed64Type); err != nil {
				return err
			}
		case 5:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateExemplar(field.bytes, depth+1); err != nil {
				return err
			}
		case 7:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		case 8:
			if err := requireWire(field, protowire.VarintType); err != nil {
				return err
			}
		}
	}
}

func validatePackedOrFixed64(field wireField) error {
	if field.typ != protowire.BytesType && field.typ != protowire.Fixed64Type {
		return errMalformedWire
	}
	return nil
}

func validateHistogramDataPoint(raw []byte, depth int) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 2, 3, 4, 5, 11, 12:
			if err := requireWire(field, protowire.Fixed64Type); err != nil {
				return err
			}
		case 6, 7:
			if err := validatePackedOrFixed64(field); err != nil {
				return err
			}
		case 8:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateExemplar(field.bytes, depth+1); err != nil {
				return err
			}
		case 9:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		case 10:
			if err := requireWire(field, protowire.VarintType); err != nil {
				return err
			}
		}
	}
}

func validateExponentialBuckets(raw []byte) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 1:
			if err := requireWire(field, protowire.VarintType); err != nil {
				return err
			}
		case 2:
			if field.typ != protowire.BytesType && field.typ != protowire.VarintType {
				return errMalformedWire
			}
		}
	}
}

func validateExponentialHistogramDataPoint(raw []byte, depth int) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 1:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		case 2, 3, 4, 5, 7, 12, 13, 14:
			if err := requireWire(field, protowire.Fixed64Type); err != nil {
				return err
			}
		case 6, 10:
			if err := requireWire(field, protowire.VarintType); err != nil {
				return err
			}
		case 8, 9:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateExponentialBuckets(field.bytes); err != nil {
				return err
			}
		case 11:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateExemplar(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateValueAtQuantile(raw []byte) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		if field.num == 1 || field.num == 2 {
			if err := requireWire(field, protowire.Fixed64Type); err != nil {
				return err
			}
		}
	}
}

func validateSummaryDataPoint(raw []byte, depth int) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 2, 3, 4, 5:
			if err := requireWire(field, protowire.Fixed64Type); err != nil {
				return err
			}
		case 6:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateValueAtQuantile(field.bytes); err != nil {
				return err
			}
		case 7:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		case 8:
			if err := requireWire(field, protowire.VarintType); err != nil {
				return err
			}
		}
	}
}

func validateMetricDataPoint(kind protowire.Number, raw []byte, depth int) error {
	switch kind {
	case 5, 7:
		return validateNumberDataPoint(raw, depth)
	case 9:
		return validateHistogramDataPoint(raw, depth)
	case 10:
		return validateExponentialHistogramDataPoint(raw, depth)
	case 11:
		return validateSummaryDataPoint(raw, depth)
	default:
		return errMalformedWire
	}
}

func validateMetricData(kind protowire.Number, raw []byte, depth int) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 1:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateMetricDataPoint(kind, field.bytes, depth+1); err != nil {
				return err
			}
		case 2:
			if kind == 5 || kind == 11 {
				continue
			}
			if err := requireWire(field, protowire.VarintType); err != nil {
				return err
			}
		case 3:
			if kind != 7 {
				continue
			}
			if err := requireWire(field, protowire.VarintType); err != nil {
				return err
			}
		}
	}
}

func validateMetric(raw []byte, depth int) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 1, 2, 3:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
		case 5, 7, 9, 10, 11:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateMetricData(field.num, field.bytes, depth+1); err != nil {
				return err
			}
		case 12:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateScopeLogs(raw []byte) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 1:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateInstrumentationScope(field.bytes, 1); err != nil {
				return err
			}
		case 2:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateLogRecord(field.bytes, 1); err != nil {
				return err
			}
		case 3:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
		}
	}
}

func validateResourceLogs(raw []byte) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 1:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateResource(field.bytes, 1); err != nil {
				return err
			}
		case 2:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateScopeLogs(field.bytes); err != nil {
				return err
			}
		case 3:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
		}
	}
}

func validateScopeMetrics(raw []byte) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 1:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateInstrumentationScope(field.bytes, 1); err != nil {
				return err
			}
		case 2:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateMetric(field.bytes, 1); err != nil {
				return err
			}
		case 3:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
		}
	}
}

func validateResourceMetrics(raw []byte) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		switch field.num {
		case 1:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateResource(field.bytes, 1); err != nil {
				return err
			}
		case 2:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			if err := validateScopeMetrics(field.bytes); err != nil {
				return err
			}
		case 3:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
		}
	}
}

func countLogRecords(raw []byte) (int, error) {
	total := 0
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil {
			return 0, err
		}
		if !ok {
			return total, nil
		}
		if field.num != 1 {
			continue
		}
		if wireErr := requireWire(field, protowire.BytesType); wireErr != nil {
			return 0, wireErr
		}
		if validateErr := validateResourceLogs(field.bytes); validateErr != nil {
			return 0, validateErr
		}
		count, err := countResourceLogs(field.bytes)
		if err != nil {
			return 0, err
		}
		total += count
	}
}

func countResourceLogs(raw []byte) (int, error) {
	total := 0
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil {
			return 0, err
		}
		if !ok {
			return total, nil
		}
		if field.num != 2 {
			continue
		}
		records := wireCursor{raw: field.bytes}
		for {
			recordField, more, err := records.next()
			if err != nil {
				return 0, err
			}
			if !more {
				break
			}
			if recordField.num == 2 {
				total++
			}
		}
	}
}

func countMetricPoints(raw []byte) (int, error) {
	total := 0
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil {
			return 0, err
		}
		if !ok {
			return total, nil
		}
		if field.num != 1 {
			continue
		}
		if wireErr := requireWire(field, protowire.BytesType); wireErr != nil {
			return 0, wireErr
		}
		if validateErr := validateResourceMetrics(field.bytes); validateErr != nil {
			return 0, validateErr
		}
		count, err := countResourceMetrics(field.bytes)
		if err != nil {
			return 0, err
		}
		total += count
	}
}

func countResourceMetrics(raw []byte) (int, error) {
	total := 0
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil {
			return 0, err
		}
		if !ok {
			return total, nil
		}
		if field.num != 2 {
			continue
		}
		scopes := wireCursor{raw: field.bytes}
		for {
			scopeField, more, err := scopes.next()
			if err != nil {
				return 0, err
			}
			if !more {
				break
			}
			if scopeField.num != 2 {
				continue
			}
			count, err := metricPointCount(scopeField.bytes)
			if err != nil {
				return 0, err
			}
			total += count
		}
	}
}

func metricPointCount(raw []byte) (int, error) {
	var lastKind protowire.Number
	var lastData []byte
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil {
			return 0, err
		}
		if !ok {
			break
		}
		switch field.num {
		case 5, 7, 9, 10, 11:
			lastKind = field.num
			lastData = field.bytes
		}
	}
	if lastKind == 0 {
		return 0, nil
	}
	count := 0
	data := wireCursor{raw: lastData}
	for {
		field, ok, err := data.next()
		if err != nil {
			return 0, err
		}
		if !ok {
			return count, nil
		}
		if field.num == 1 {
			count++
		}
	}
}

func mergeResourceField(raw []byte) (*resourcev1.Resource, error) {
	var resource *resourcev1.Resource
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil {
			return nil, err
		}
		if !ok {
			return resource, nil
		}
		if field.num != 1 {
			continue
		}
		if err := requireWire(field, protowire.BytesType); err != nil {
			return nil, err
		}
		parsed := &resourcev1.Resource{}
		if err := proto.Unmarshal(field.bytes, parsed); err != nil {
			return nil, err
		}
		if resource == nil {
			resource = parsed
			continue
		}
		proto.Merge(resource, parsed)
	}
}

func streamLogsRequest(raw []byte) ([]rawRecord, error) {
	records := make([]rawRecord, 0, maxRequestRecords)
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil {
			return nil, err
		}
		if !ok {
			return records, nil
		}
		if field.num != 1 {
			continue
		}
		if wireErr := requireWire(field, protowire.BytesType); wireErr != nil {
			return nil, wireErr
		}
		err = streamResourceLogs(field.bytes, &records)
		if errors.Is(err, errRecordLimit) {
			return records, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func streamResourceLogs(raw []byte, records *[]rawRecord) error {
	resource, err := mergeResourceField(raw)
	if err != nil {
		return err
	}
	key, hasKey := sessionKeyFromResource(resource)
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		if field.num != 2 {
			continue
		}
		if err := requireWire(field, protowire.BytesType); err != nil {
			return err
		}
		if err := streamScopeLogs(field.bytes, key, hasKey, records); err != nil {
			return err
		}
	}
}

func streamScopeLogs(raw []byte, key string, hasKey bool, records *[]rawRecord) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		if field.num != 2 {
			continue
		}
		if err := requireWire(field, protowire.BytesType); err != nil {
			return err
		}
		if len(*records) >= maxRequestRecords {
			return errRecordLimit
		}
		record := &logsv1.LogRecord{}
		if err := proto.Unmarshal(field.bytes, record); err != nil {
			return err
		}
		*records = append(*records, logRecord(key, hasKey, record))
	}
}

func streamMetricsRequest(raw []byte) ([]rawRecord, error) {
	records := make([]rawRecord, 0, maxRequestRecords)
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil {
			return nil, err
		}
		if !ok {
			return records, nil
		}
		if field.num != 1 {
			continue
		}
		if wireErr := requireWire(field, protowire.BytesType); wireErr != nil {
			return nil, wireErr
		}
		err = streamResourceMetrics(field.bytes, &records)
		if errors.Is(err, errRecordLimit) {
			return records, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func streamResourceMetrics(raw []byte, records *[]rawRecord) error {
	resource, err := mergeResourceField(raw)
	if err != nil {
		return err
	}
	key, hasKey := sessionKeyFromResource(resource)
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		if field.num != 2 {
			continue
		}
		if err := requireWire(field, protowire.BytesType); err != nil {
			return err
		}
		if err := streamScopeMetrics(field.bytes, key, hasKey, records); err != nil {
			return err
		}
	}
}

func streamScopeMetrics(raw []byte, key string, hasKey bool, records *[]rawRecord) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		if field.num != 2 {
			continue
		}
		if err := requireWire(field, protowire.BytesType); err != nil {
			return err
		}
		if err := streamMetric(field.bytes, key, hasKey, records); err != nil {
			return err
		}
	}
}

func streamMetric(raw []byte, key string, hasKey bool, records *[]rawRecord) error {
	var nameBytes []byte
	var dataKind protowire.Number
	var data []byte
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		switch field.num {
		case 1:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			nameBytes = field.bytes
		case 5, 7, 9, 10, 11:
			if err := requireWire(field, protowire.BytesType); err != nil {
				return err
			}
			dataKind = field.num
			data = field.bytes
		}
	}
	if dataKind == 0 {
		return nil
	}
	return streamMetricData(dataKind, data, key, hasKey, string(nameBytes), records)
}

func streamMetricData(kind protowire.Number, raw []byte, key string, hasKey bool, name string, records *[]rawRecord) error {
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		if field.num != 1 {
			continue
		}
		if err := requireWire(field, protowire.BytesType); err != nil {
			return err
		}
		if len(*records) >= maxRequestRecords {
			return errRecordLimit
		}
		switch kind {
		case 5, 7:
			point := &metricsv1.NumberDataPoint{}
			if err := proto.Unmarshal(field.bytes, point); err != nil {
				return err
			}
			*records = append(*records, numberPointRecord(key, hasKey, name, point))
		case 9, 10, 11:
			*records = append(*records, rawRecord{key: key, hasKey: hasKey, kind: recordPoint})
		}
	}
}
