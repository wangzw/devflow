package notify

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/vislake/speed/pkg/mcp/eventsgen"
)

func TestNotifyEventPayloadSchemaGeneration(t *testing.T) {
	generated, err := eventsgen.Schema(notifyEventPayload{})
	if err != nil {
		t.Fatalf("eventsgen.Schema(notifyEventPayload{}): %v", err)
	}
	if !json.Valid(generated) {
		t.Fatalf("generated payload schema is not valid JSON: %s", generated)
	}

	name := filepath.Join("openapi", "notify_event_payload.json")
	if os.Getenv("UPDATE") == "1" {
		if mkdirErr := os.MkdirAll(filepath.Dir(name), 0o755); mkdirErr != nil {
			t.Fatalf("creating openapi directory: %v", mkdirErr)
		}
		if writeErr := os.WriteFile(name, generated, 0o644); writeErr != nil {
			t.Fatalf("writing %s: %v", name, writeErr)
		}
		return
	}

	onDisk, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("reading %s: %v (run UPDATE=1 to generate)", name, err)
	}
	if !bytes.Equal(onDisk, generated) {
		t.Errorf("%s differs from the generated schema; run UPDATE=1 to regenerate", name)
	}
	if !bytes.Equal(eventPayloadSchema, generated) {
		t.Errorf("embedded eventPayloadSchema differs from the generated schema")
	}

	var payloadSchema, notificationSchema map[string]any
	if decodeErr := json.Unmarshal(generated, &payloadSchema); decodeErr != nil {
		t.Fatalf("decoding payload schema: %v", decodeErr)
	}
	notificationRaw, err := eventsgen.Schema(notifyNotification{})
	if err != nil {
		t.Fatalf("eventsgen.Schema(notifyNotification{}): %v", err)
	}
	if err := json.Unmarshal(notificationRaw, &notificationSchema); err != nil {
		t.Fatalf("decoding notification schema: %v", err)
	}

	payloadProps, ok := payloadSchema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("payload schema properties = %#v, want an object", payloadSchema["properties"])
	}
	notificationProps, ok := notificationSchema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("notification schema properties = %#v, want an object", notificationSchema["properties"])
	}

	if len(payloadProps) != len(notificationProps)+1 {
		t.Errorf("payload schema has %d properties, want notification's %d plus details_omitted",
			len(payloadProps), len(notificationProps))
	}
	for name, want := range notificationProps {
		got, found := payloadProps[name]
		if !found {
			t.Errorf("payload schema has no property %q", name)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("payload property %q = %#v, want %#v", name, got, want)
		}
	}
	for name := range payloadProps {
		if name == "details_omitted" {
			continue
		}
		if _, exists := notificationProps[name]; !exists {
			t.Errorf("payload schema has unexpected property %q", name)
		}
	}

	detailsAny, ok := payloadProps["details_omitted"]
	if !ok {
		t.Fatalf("payload schema has no details_omitted property")
	}
	details, ok := detailsAny.(map[string]any)
	if !ok {
		t.Fatalf("details_omitted schema = %#v, want an object", detailsAny)
	}
	if details["type"] != "boolean" {
		t.Errorf("details_omitted type = %v, want boolean", details["type"])
	}

	schemaRequired := func(schema map[string]any) []string {
		raw, _ := schema["required"].([]any)
		names := make([]string, 0, len(raw))
		for _, value := range raw {
			name, _ := value.(string)
			names = append(names, name)
		}
		slices.Sort(names)
		return names
	}
	payloadRequired := schemaRequired(payloadSchema)
	notificationRequired := schemaRequired(notificationSchema)
	if !slices.Equal(payloadRequired, notificationRequired) {
		t.Errorf("payload required = %v, want %v", payloadRequired, notificationRequired)
	}
	if slices.Contains(payloadRequired, "details_omitted") {
		t.Errorf("payload required = %v includes optional details_omitted", payloadRequired)
	}
}
