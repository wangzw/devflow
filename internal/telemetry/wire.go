package telemetry

import (
	"errors"
	"unicode/utf8"

	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcev1 "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// The wire scanner counts and validates records before decoding so a request
// over maxRequestRecords only unmarshals the records it keeps. Count passes
// allocate nothing per record; streaming decodes at most the limit.
const maxWireDepth = protowire.DefaultRecursionLimit

var (
	errMalformedWire = errors.New("telemetry: malformed protobuf")
	errInvalidUTF8   = errors.New("telemetry: invalid UTF-8 string")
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
	// ConsumeTag accepts field numbers up to MaxInt32; proto.Unmarshal
	// rejects numbers above MaxValidNumber.
	if num > protowire.MaxValidNumber {
		return wireField{}, false, errMalformedWire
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

func validateUTF8(raw []byte) error {
	if !utf8.Valid(raw) {
		return errInvalidUTF8
	}
	return nil
}

// validatePackedFixed64 accepts the packed and unpacked encodings. A known
// field with another wire type is treated as unknown, matching proto.Unmarshal.
func validatePackedFixed64(field wireField) error {
	switch field.typ {
	case protowire.Fixed64Type:
		return nil
	case protowire.BytesType:
		if len(field.bytes)%8 != 0 {
			return errMalformedWire
		}
		return nil
	default:
		return nil
	}
}

// validatePackedVarint accepts the packed and unpacked encodings and rejects a
// packed payload with a truncated or overflowing varint.
func validatePackedVarint(field wireField) error {
	switch field.typ {
	case protowire.VarintType:
		return nil
	case protowire.BytesType:
		raw := field.bytes
		for len(raw) > 0 {
			_, n := protowire.ConsumeVarint(raw)
			if n < 0 {
				return errMalformedWire
			}
			raw = raw[n:]
		}
		return nil
	default:
		return nil
	}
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
		case 1:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateUTF8(field.bytes); err != nil {
				return err
			}
		case 5:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateAnyValueArray(field.bytes, depth+1); err != nil {
				return err
			}
		case 6:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateAnyValueList(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateAnyValueArray(raw []byte, depth int) error {
	if depth > maxWireDepth {
		return errMalformedWire
	}
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		if field.num != 1 || field.typ != protowire.BytesType {
			continue
		}
		if err := validateAnyValue(field.bytes, depth+1); err != nil {
			return err
		}
	}
}

func validateAnyValueList(raw []byte, depth int) error {
	if depth > maxWireDepth {
		return errMalformedWire
	}
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		if field.num != 1 || field.typ != protowire.BytesType {
			continue
		}
		if err := validateKeyValue(field.bytes, depth+1); err != nil {
			return err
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
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateUTF8(field.bytes); err != nil {
				return err
			}
		case 2:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateAnyValue(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateEntityRef(raw []byte, depth int) error {
	if depth > maxWireDepth {
		return errMalformedWire
	}
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		if field.num < 1 || field.num > 4 || field.typ != protowire.BytesType {
			continue
		}
		if err := validateUTF8(field.bytes); err != nil {
			return err
		}
	}
}

func validateResource(raw []byte, depth int) error {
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
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		case 3:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateEntityRef(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateInstrumentationScope(raw []byte, depth int) error {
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
		case 1, 2:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateUTF8(field.bytes); err != nil {
				return err
			}
		case 3:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateLogRecord(raw []byte, depth int) error {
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
		case 3, 12:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateUTF8(field.bytes); err != nil {
				return err
			}
		case 5:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateAnyValue(field.bytes, depth+1); err != nil {
				return err
			}
		case 6:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateExemplar(raw []byte, depth int) error {
	if depth > maxWireDepth {
		return errMalformedWire
	}
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		if field.num == 7 && field.typ == protowire.BytesType {
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateNumberDataPoint(raw []byte, depth int) error {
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
		case 5:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateExemplar(field.bytes, depth+1); err != nil {
				return err
			}
		case 7:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateHistogramDataPoint(raw []byte, depth int) error {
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
		case 6, 7:
			if err := validatePackedFixed64(field); err != nil {
				return err
			}
		case 8:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateExemplar(field.bytes, depth+1); err != nil {
				return err
			}
		case 9:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateExponentialBuckets(raw []byte, depth int) error {
	if depth > maxWireDepth {
		return errMalformedWire
	}
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		if field.num == 2 {
			if err := validatePackedVarint(field); err != nil {
				return err
			}
		}
	}
}

func validateExponentialHistogramDataPoint(raw []byte, depth int) error {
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
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		case 8, 9:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateExponentialBuckets(field.bytes, depth+1); err != nil {
				return err
			}
		case 11:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateExemplar(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateValueAtQuantile(raw []byte, depth int) error {
	if depth > maxWireDepth {
		return errMalformedWire
	}
	cursor := wireCursor{raw: raw}
	for {
		_, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
	}
}

func validateSummaryDataPoint(raw []byte, depth int) error {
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
		case 6:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateValueAtQuantile(field.bytes, depth+1); err != nil {
				return err
			}
		case 7:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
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
	if depth > maxWireDepth {
		return errMalformedWire
	}
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil || !ok {
			return err
		}
		if field.num != 1 || field.typ != protowire.BytesType {
			continue
		}
		if err := validateMetricDataPoint(kind, field.bytes, depth+1); err != nil {
			return err
		}
	}
}

func validateMetric(raw []byte, depth int) error {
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
		case 1, 2, 3:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateUTF8(field.bytes); err != nil {
				return err
			}
		case 5, 7, 9, 10, 11:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateMetricData(field.num, field.bytes, depth+1); err != nil {
				return err
			}
		case 12:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateKeyValue(field.bytes, depth+1); err != nil {
				return err
			}
		}
	}
}

func validateScopeLogs(raw []byte, depth int) error {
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
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateInstrumentationScope(field.bytes, depth+1); err != nil {
				return err
			}
		case 2:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateLogRecord(field.bytes, depth+1); err != nil {
				return err
			}
		case 3:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateUTF8(field.bytes); err != nil {
				return err
			}
		}
	}
}

func validateResourceLogs(raw []byte, depth int) error {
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
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateResource(field.bytes, depth+1); err != nil {
				return err
			}
		case 2:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateScopeLogs(field.bytes, depth+1); err != nil {
				return err
			}
		case 3:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateUTF8(field.bytes); err != nil {
				return err
			}
		}
	}
}

func validateScopeMetrics(raw []byte, depth int) error {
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
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateInstrumentationScope(field.bytes, depth+1); err != nil {
				return err
			}
		case 2:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateMetric(field.bytes, depth+1); err != nil {
				return err
			}
		case 3:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateUTF8(field.bytes); err != nil {
				return err
			}
		}
	}
}

func validateResourceMetrics(raw []byte, depth int) error {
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
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateResource(field.bytes, depth+1); err != nil {
				return err
			}
		case 2:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateScopeMetrics(field.bytes, depth+1); err != nil {
				return err
			}
		case 3:
			if field.typ != protowire.BytesType {
				continue
			}
			if err := validateUTF8(field.bytes); err != nil {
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
		if field.num != 1 || field.typ != protowire.BytesType {
			continue
		}
		if validateErr := validateResourceLogs(field.bytes, 2); validateErr != nil {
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
		if field.num != 2 || field.typ != protowire.BytesType {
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
			if recordField.num == 2 && recordField.typ == protowire.BytesType {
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
		if field.num != 1 || field.typ != protowire.BytesType {
			continue
		}
		if validateErr := validateResourceMetrics(field.bytes, 2); validateErr != nil {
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
		if field.num != 2 || field.typ != protowire.BytesType {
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
			if scopeField.num != 2 || scopeField.typ != protowire.BytesType {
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
	total := 0
	var kind protowire.Number
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil {
			return 0, err
		}
		if !ok {
			return total, nil
		}
		switch field.num {
		case 5, 7, 9, 10, 11:
			if field.typ != protowire.BytesType {
				continue
			}
			points, err := countDataPoints(field.bytes)
			if err != nil {
				return 0, err
			}
			if field.num == kind {
				total += points
			} else {
				kind = field.num
				total = points
			}
		}
	}
}

func countDataPoints(raw []byte) (int, error) {
	count := 0
	cursor := wireCursor{raw: raw}
	for {
		field, ok, err := cursor.next()
		if err != nil {
			return 0, err
		}
		if !ok {
			return count, nil
		}
		if field.num == 1 && field.typ == protowire.BytesType {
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
		if field.num != 1 || field.typ != protowire.BytesType {
			continue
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
		if field.num != 1 || field.typ != protowire.BytesType {
			continue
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
		if field.num != 2 || field.typ != protowire.BytesType {
			continue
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
		if field.num != 2 || field.typ != protowire.BytesType {
			continue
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
		if field.num != 1 || field.typ != protowire.BytesType {
			continue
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
		if field.num != 2 || field.typ != protowire.BytesType {
			continue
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
		if field.num != 2 || field.typ != protowire.BytesType {
			continue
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
	dataOwned := false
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
			if field.typ != protowire.BytesType {
				continue
			}
			nameBytes = field.bytes
		case 5, 7, 9, 10, 11:
			if field.typ != protowire.BytesType {
				continue
			}
			if field.num == dataKind {
				if len(field.bytes) == 0 {
					continue
				}
				if !dataOwned {
					merged := make([]byte, 0, len(data)+len(field.bytes))
					merged = append(merged, data...)
					merged = append(merged, field.bytes...)
					data = merged
					dataOwned = true
					continue
				}
				data = append(data, field.bytes...)
				continue
			}
			dataKind = field.num
			data = field.bytes
			dataOwned = false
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
		if field.num != 1 || field.typ != protowire.BytesType {
			continue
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
		default:
			return errMalformedWire
		}
	}
}
