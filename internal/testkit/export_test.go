package testkit

import (
	"bytes"
	"testing"

	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcev1 "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
)

// TestInjectSessionResourceAttribute checks that every resource receives the
// session key, an existing devflow.session attribute is replaced, and malformed
// bodies pass through unchanged.
func TestInjectSessionResourceAttribute(t *testing.T) {
	body, err := proto.Marshal(&collectorlogs.ExportLogsServiceRequest{
		ResourceLogs: []*logsv1.ResourceLogs{
			{Resource: &resourcev1.Resource{}},
			{
				Resource: &resourcev1.Resource{Attributes: []*commonv1.KeyValue{
					{Key: "service.name", Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: "claude-code"}}},
					{Key: "devflow.session", Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: "old-key"}}},
				}},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	encoded := injectSessionResourceAttribute(exportLogs, body, "new-key")
	var request collectorlogs.ExportLogsServiceRequest
	if err := proto.Unmarshal(encoded, &request); err != nil {
		t.Fatalf("unmarshal injected request: %v", err)
	}
	if len(request.ResourceLogs) != 2 {
		t.Fatalf("resources = %d, want 2", len(request.ResourceLogs))
	}
	for i, resourceLogs := range request.ResourceLogs {
		attrs := map[string]string{}
		for _, attr := range resourceLogs.GetResource().GetAttributes() {
			if attr.GetValue().GetStringValue() != "" || attr.GetKey() == "devflow.session" {
				attrs[attr.GetKey()] = attr.GetValue().GetStringValue()
			}
		}
		if attrs["devflow.session"] != "new-key" {
			t.Errorf("resource %d devflow.session = %q, want new-key", i, attrs["devflow.session"])
		}
		if i == 1 && attrs["service.name"] != "claude-code" {
			t.Errorf("resource 1 service.name = %q, want claude-code", attrs["service.name"])
		}
	}

	invalid := []byte{0xff, 0xff, 0xff}
	unchanged := injectSessionResourceAttribute(exportLogs, invalid, "new-key")
	if !bytes.Equal(unchanged, invalid) {
		t.Errorf("malformed body changed from %x to %x", invalid, unchanged)
	}
}
