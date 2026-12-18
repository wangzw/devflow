package testkit

import (
	"bytes"
	compressgzip "compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"

	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	resourcev1 "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
)

const sessionResourceAttribute = "devflow.session"

// ExportPartialSuccess is the partial_success field of an OTLP export response.
type ExportPartialSuccess struct {
	// Rejected is the number of rejected data points or log records.
	Rejected int64
	// Message is the rejection reason written by the service.
	Message string
}

// ExportResult is the outcome of one FakeSession.Export call.
type ExportResult struct {
	// Status is the HTTP status code, or zero when Err is set before a response arrived.
	Status int
	// PartialSuccess is set when the response carried a partial_success message.
	PartialSuccess *ExportPartialSuccess
	// Err reports a connection failure, use after Exit, an unknown signal, or a
	// malformed response body.
	Err error
}

// Export posts body as an OTLP protobuf request to the service's otel endpoint
// for signal ("metrics" or "logs"), adding the session key as the resource
// attribute devflow.session to every resource in the request. When the session
// has no key, the body is sent unchanged. gzip compresses the request body and
// sets Content-Encoding: gzip. It is safe for concurrent use, does not fail the
// test, and reports failures in ExportResult.Err.
func (s *FakeSession) Export(signal string, body []byte, gzip bool) ExportResult {
	if s.exited.Load() {
		return ExportResult{Err: errSessionExited}
	}
	path, kind, ok := exportSignalPath(signal)
	if !ok {
		return ExportResult{Err: fmt.Errorf("testkit: export signal %q is not metrics or logs", signal)}
	}
	done := s.startRequest()
	defer done()

	payload := body
	if s.key != "" {
		payload = injectSessionResourceAttribute(kind, payload, s.key)
	}
	if gzip {
		var compressed bytes.Buffer
		writer := compressgzip.NewWriter(&compressed)
		if _, err := writer.Write(payload); err != nil {
			return ExportResult{Err: fmt.Errorf("testkit: compressing export body: %w", err)}
		}
		if err := writer.Close(); err != nil {
			return ExportResult{Err: fmt.Errorf("testkit: compressing export body: %w", err)}
		}
		payload = compressed.Bytes()
	}

	ctx, _ := withCallDeadline(context.Background(), s.callTimeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return ExportResult{Err: fmt.Errorf("testkit: building export request: %w", err)}
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	if gzip {
		req.Header.Set("Content-Encoding", "gzip")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return ExportResult{Err: fmt.Errorf("testkit: exporting telemetry to %s: %w", path, err)}
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		return ExportResult{Status: resp.StatusCode, Err: fmt.Errorf("testkit: reading export response: %w", readErr)}
	}
	if closeErr != nil {
		return ExportResult{Status: resp.StatusCode, Err: fmt.Errorf("testkit: closing export response: %w", closeErr)}
	}
	result := ExportResult{Status: resp.StatusCode}
	if resp.StatusCode != http.StatusOK {
		return result
	}
	partial, err := decodeExportPartialSuccess(kind, raw)
	if err != nil {
		return ExportResult{Status: resp.StatusCode, Err: err}
	}
	result.PartialSuccess = partial
	return result
}

type exportSignal int

const (
	exportMetrics exportSignal = iota + 1
	exportLogs
)

func exportSignalPath(signal string) (string, exportSignal, bool) {
	switch signal {
	case "metrics", "/otel/v1/metrics":
		return "/otel/v1/metrics", exportMetrics, true
	case "logs", "/otel/v1/logs":
		return "/otel/v1/logs", exportLogs, true
	default:
		return "", 0, false
	}
}

func injectSessionResourceAttribute(kind exportSignal, body []byte, key string) []byte {
	switch kind {
	case exportMetrics:
		var request collectormetrics.ExportMetricsServiceRequest
		if err := proto.Unmarshal(body, &request); err != nil {
			return body
		}
		for _, resourceMetrics := range request.GetResourceMetrics() {
			if resourceMetrics == nil {
				continue
			}
			resourceMetrics.Resource = withSessionResourceAttribute(resourceMetrics.GetResource(), key)
		}
		encoded, err := proto.Marshal(&request)
		if err != nil {
			return body
		}
		return encoded
	case exportLogs:
		var request collectorlogs.ExportLogsServiceRequest
		if err := proto.Unmarshal(body, &request); err != nil {
			return body
		}
		for _, resourceLogs := range request.GetResourceLogs() {
			if resourceLogs == nil {
				continue
			}
			resourceLogs.Resource = withSessionResourceAttribute(resourceLogs.GetResource(), key)
		}
		encoded, err := proto.Marshal(&request)
		if err != nil {
			return body
		}
		return encoded
	default:
		return body
	}
}

func withSessionResourceAttribute(resource *resourcev1.Resource, key string) *resourcev1.Resource {
	if resource == nil {
		resource = &resourcev1.Resource{}
	}
	value := &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: key}}
	for _, attribute := range resource.GetAttributes() {
		if attribute != nil && attribute.GetKey() == sessionResourceAttribute {
			attribute.Value = value
			return resource
		}
	}
	resource.Attributes = append(resource.GetAttributes(), &commonv1.KeyValue{
		Key:   sessionResourceAttribute,
		Value: value,
	})
	return resource
}

func decodeExportPartialSuccess(kind exportSignal, raw []byte) (*ExportPartialSuccess, error) {
	switch kind {
	case exportMetrics:
		var response collectormetrics.ExportMetricsServiceResponse
		if err := proto.Unmarshal(raw, &response); err != nil {
			return nil, fmt.Errorf("testkit: decoding metrics export response: %w", err)
		}
		if partial := response.GetPartialSuccess(); partial != nil {
			return &ExportPartialSuccess{
				Rejected: partial.GetRejectedDataPoints(),
				Message:  partial.GetErrorMessage(),
			}, nil
		}
	case exportLogs:
		var response collectorlogs.ExportLogsServiceResponse
		if err := proto.Unmarshal(raw, &response); err != nil {
			return nil, fmt.Errorf("testkit: decoding logs export response: %w", err)
		}
		if partial := response.GetPartialSuccess(); partial != nil {
			return &ExportPartialSuccess{
				Rejected: partial.GetRejectedLogRecords(),
				Message:  partial.GetErrorMessage(),
			}, nil
		}
	}
	return nil, nil
}
