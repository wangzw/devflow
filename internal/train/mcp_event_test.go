package train

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/mcp/manifest"
)

var eventTestTime = time.Date(2026, 12, 14, 9, 42, 10, 0, time.UTC)

var allTrainEventTypes = []string{
	"segment_accepted", "segment_retry_requested", "run_started", "run_finished",
	"segment_failed", "segment_passed", "segment_voided", "segment_landed",
	"target_breakage_opened", "target_breakage_closed", "target_paused",
	"target_resumed", "target_changed_externally", "target_missing",
}

func resolveTrainEventSchema(t *testing.T, raw json.RawMessage) *jsonschema.Resolved {
	t.Helper()
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("decoding schema %s: %v", raw, err)
	}
	resolved, err := schema.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
	if err != nil {
		t.Fatalf("resolving schema %s: %v", raw, err)
	}
	return resolved
}

func validateTrainEventJSON(t *testing.T, resolved *jsonschema.Resolved, raw []byte) error {
	t.Helper()
	var instance any
	if err := json.Unmarshal(raw, &instance); err != nil {
		t.Fatalf("decoding instance %s: %v", raw, err)
	}
	return resolved.Validate(instance)
}

func validateTrainEventValue(t *testing.T, resolved *jsonschema.Resolved, value any) error {
	t.Helper()
	return resolved.Validate(value)
}

func trainEventJSONKeySet(t *testing.T, raw []byte) map[string]bool {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatalf("decoding JSON object %s: %v", raw, err)
	}
	keys := make(map[string]bool, len(object))
	for key := range object {
		keys[key] = true
	}
	return keys
}

func assertTrainEventTrimmedKeySet(t *testing.T, event Event, payload []byte) map[string]bool {
	t.Helper()
	full, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshaling full event %d: %v", event.ID, err)
	}
	fullKeys := trainEventJSONKeySet(t, full)
	want := map[string]bool{"id": true, "type": true, "at": true, "target": true, "schema_version": true}
	for _, field := range []string{
		"segment_id", "kind", "branch", "head", "reason", "next_base",
		"landed_at", "duration_seconds", "accepted_failure", "fixed_by",
	} {
		if fullKeys[field] {
			want[field] = true
		}
	}
	want["details_omitted"] = true
	got := trainEventJSONKeySet(t, payload)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("trimmed payload keys for %s = %v, want exactly %v", event.Type, got, want)
	}
	return got
}

// TestTrainEventTypeDeclarationAndSchemas checks the declared event type, its schemas, schema validation and Guard binding.
func TestTrainEventTypeDeclarationAndSchemas(t *testing.T) {
	declared := &trainEventType
	if declared.Name != "train.event" || declared.Title != "Train event" || !reflect.DeepEqual(declared.Servers, []string{"devflow"}) || declared.Guard != "train.status" {
		t.Errorf("type declaration = %+v, want name train.event, title Train event, server devflow, guard train.status", declared)
	}
	for _, phrase := range []string{"train.events", "segment_id", "types", "16 KiB", "details_omitted", "decimal train_events.id value", "explicit project", "owner/repo", "global across projects"} {
		if !strings.Contains(declared.Description, phrase) {
			t.Errorf("Description does not mention %q: %s", phrase, declared.Description)
		}
	}
	if strings.Contains(declared.Description, "decimal events.id value") {
		t.Errorf("Description still mentions old events.id phrase: %s", declared.Description)
	}
	if strings.Contains(string(declared.Arguments), "x-mcp-header") || strings.Contains(string(declared.Payload), "x-mcp-header") {
		t.Error("Arguments or Payload carries an x-mcp-header annotation")
	}
	guardFound := false
	for _, operation := range trainOperations {
		if operation.Descriptor().ID == declared.Guard {
			guardFound = true
		}
	}
	if !guardFound {
		t.Errorf("Guard %q is not a train operation", declared.Guard)
	}

	var arguments map[string]any
	if err := json.Unmarshal(declared.Arguments, &arguments); err != nil {
		t.Fatalf("decoding Arguments: %v", err)
	}
	if arguments["type"] != "object" || arguments["additionalProperties"] != false {
		t.Errorf("Arguments type/additionalProperties = %v/%v", arguments["type"], arguments["additionalProperties"])
	}
	argProps, ok := arguments["properties"].(map[string]any)
	if !ok || len(argProps) != 4 {
		t.Fatalf("Arguments properties = %v, want project, target, segment_id and types", arguments["properties"])
	}
	for _, name := range []string{"project", "target", "segment_id", "types"} {
		if _, exists := argProps[name]; !exists {
			t.Errorf("Arguments missing property %q", name)
		}
	}
	projectSchema, ok := argProps["project"].(map[string]any)
	if !ok {
		t.Fatalf("Arguments project property = %T, want object", argProps["project"])
	}
	if projectSchema["type"] != "string" || projectSchema["minLength"] != float64(1) {
		t.Errorf("Arguments project schema = %v, want non-empty string", projectSchema)
	}
	const wantProjectPattern = `^(?:[A-Za-z0-9._-]{3,}|[A-Za-z0-9_-]|[A-Za-z0-9._-][A-Za-z0-9_-]|[A-Za-z0-9_-][A-Za-z0-9._-])/(?:[A-Za-z0-9._-]{3,}|[A-Za-z0-9_-]|[A-Za-z0-9._-][A-Za-z0-9_-]|[A-Za-z0-9_-][A-Za-z0-9._-])$`
	if projectSchema["pattern"] != wantProjectPattern {
		t.Errorf("Arguments project pattern = %v, want %s", projectSchema["pattern"], wantProjectPattern)
	}
	projectDescription, _ := projectSchema["description"].(string)
	if !strings.Contains(projectDescription, "owner/repo") || !strings.Contains(projectDescription, "explicit") {
		t.Errorf("Arguments project description = %q, want a valid project full name described as explicit", projectDescription)
	}
	required := arguments["required"].([]any)
	if len(required) != 2 || required[0] != "project" || required[1] != "target" {
		t.Errorf("Arguments required = %v, want [project target]", required)
	}

	built, err := manifest.BuildOperation(
		[]core.Resource[speedhttp.Spec]{{Module: "train", Value: trainSpec}},
		declared.Guard,
		manifest.Options{DeclaredEndpoints: []string{trainSpec.Endpoint}},
	)
	if err != nil {
		t.Fatalf("building Guard operation %q: %v", declared.Guard, err)
	}
	if built.Method != http.MethodGet {
		t.Errorf("Guard method = %q, want GET", built.Method)
	}
	if built.SuccessMediaType != "application/json" {
		t.Errorf("Guard success media type = %q, want application/json", built.SuccessMediaType)
	}
	if !slices.Contains(built.Query, "project") || slices.Contains(built.Query, "target") {
		t.Errorf("Guard query parameters = %v, want only project", built.Query)
	}
	if !slices.Contains(built.PathParams, "target") {
		t.Errorf("Guard path parameters = %v, want target", built.PathParams)
	}
	guardSchema, ok := built.Definition.InputSchema.(map[string]any)
	if !ok {
		t.Fatalf("Guard input schema type = %T, want map[string]any", built.Definition.InputSchema)
	}
	var guardRequired []string
	switch required := guardSchema["required"].(type) {
	case []string:
		guardRequired = required
	case []any:
		for _, value := range required {
			name, isString := value.(string)
			if !isString {
				t.Fatalf("Guard required entry %v is %T, want string", value, value)
			}
			guardRequired = append(guardRequired, name)
		}
	}
	if !slices.Contains(guardRequired, "target") {
		t.Errorf("Guard required parameters = %v, want target", guardRequired)
	}
	if slices.Contains(guardRequired, "project") {
		t.Errorf("Guard required parameters = %v, want project optional", guardRequired)
	}
	for _, name := range guardRequired {
		if _, exists := argProps[name]; !exists {
			t.Errorf("Guard required parameter %q is not an Arguments property", name)
		}
	}
	guardProperties, _ := guardSchema["properties"].(map[string]any)
	if _, exists := guardProperties["project"]; !exists {
		t.Errorf("Guard input schema lacks optional project parameter: %v", keysAny(guardProperties))
	}

	var payload map[string]any
	if err = json.Unmarshal(declared.Payload, &payload); err != nil {
		t.Fatalf("decoding Payload: %v", err)
	}
	if payload["type"] != "object" {
		t.Errorf("Payload type = %v, want object", payload["type"])
	}
	payloadDescription, _ := payload["description"].(string)
	if !strings.Contains(payloadDescription, "persisted devflow train event") {
		t.Errorf("Payload description = %q, want persisted devflow train event", payloadDescription)
	}
	if strings.Contains(payloadDescription, "merge-train event") {
		t.Errorf("Payload description still mentions merge-train event: %q", payloadDescription)
	}
	payloadProps := payload["properties"].(map[string]any)
	requiredPayload := payload["required"].([]any)
	wantRequired := []string{"id", "type", "at", "target", "schema_version"}
	if len(requiredPayload) != len(wantRequired) {
		t.Errorf("Payload required = %v, want %v", requiredPayload, wantRequired)
	}
	for _, name := range wantRequired {
		found := false
		for _, item := range requiredPayload {
			if item == name {
				found = true
			}
		}
		if !found {
			t.Errorf("Payload required %v missing %q", requiredPayload, name)
		}
	}
	enumValues, ok := payloadProps["type"].(map[string]any)["enum"].([]any)
	if !ok || len(enumValues) != len(allTrainEventTypes) {
		t.Fatalf("Payload type enum = %v, want %d event types", payloadProps["type"], len(allTrainEventTypes))
	}
	gotEnum := make([]string, 0, len(enumValues))
	for _, item := range enumValues {
		gotEnum = append(gotEnum, item.(string))
	}
	wantEnum := append([]string(nil), allTrainEventTypes...)
	sort.Strings(gotEnum)
	sort.Strings(wantEnum)
	if !reflect.DeepEqual(gotEnum, wantEnum) {
		t.Errorf("Payload type enum = %v, want %v", gotEnum, wantEnum)
	}
	details, ok := payloadProps["details_omitted"].(map[string]any)
	if !ok || details["type"] != "boolean" {
		t.Errorf("details_omitted property = %v, want boolean", payloadProps["details_omitted"])
	}

	argSchema := resolveTrainEventSchema(t, declared.Arguments)
	for _, valid := range []map[string]any{
		{"project": "owner/repo", "target": "main"},
		{"project": "owner/repo", "target": "main", "segment_id": 1, "types": []any{"segment_landed"}},
		{"project": "owner/repo", "target": "integ~release-1", "types": []any{"segment_failed", "segment_landed"}},
		{"project": ".hidden/repo", "target": "main"},
		{"project": "owner/...", "target": "main"},
		{"project": "Owner/Repo.v2", "target": "main"},
	} {
		if err = validateTrainEventValue(t, argSchema, valid); err != nil {
			t.Errorf("Arguments rejected valid %v: %v", valid, err)
		}
	}
	for _, invalid := range []map[string]any{
		{},
		{"project": "owner/repo"},
		{"target": "main"},
		{"project": "", "target": "main"},
		{"project": "not-a-project", "target": "main"},
		{"project": "owner/repo/extra", "target": "main"},
		{"project": ".", "target": "main"},
		{"project": "..", "target": "main"},
		{"project": "./repo", "target": "main"},
		{"project": "../repo", "target": "main"},
		{"project": "owner/.", "target": "main"},
		{"project": "owner/..", "target": "main"},
		{"project": "owner//repo", "target": "main"},
		{"project": "owner/repo@41", "target": "main"},
		{"project": "/repo", "target": "main"},
		{"project": "owner/", "target": "main"},
		{"project": "/", "target": "main"},
		{"project": " owner/repo", "target": "main"},
		{"project": "owner/repo ", "target": "main"},
		{"project": "owner/re po", "target": "main"},
		{"project": 1, "target": "main"},
		{"project": "owner/repo", "target": ""},
		{"project": "owner/repo", "target": "main", "segment_id": 0},
		{"project": "owner/repo", "target": "main", "segment_id": -1},
		{"project": "owner/repo", "target": "main", "segment_id": 1.5},
		{"project": "owner/repo", "target": "main", "types": []any{}},
		{"project": "owner/repo", "target": "main", "types": []any{"segment_landed", "segment_landed"}},
		{"project": "owner/repo", "target": "main", "types": []any{"bogus"}},
		{"project": "owner/repo", "target": "main", "types": []any{1}},
		{"project": "owner/repo", "target": "main", "extra": true},
	} {
		if err = validateTrainEventValue(t, argSchema, invalid); err == nil {
			t.Errorf("Arguments accepted invalid %v, want refusal", invalid)
		}
	}

	payloadSchema := resolveTrainEventSchema(t, declared.Payload)
	full := Event{
		ID: 1, Type: "segment_failed", At: eventTestTime, Target: "main", SchemaVersion: 1,
		SegmentID: 2, RunIDs: []int64{10},
		Failure: &FailureEvidence{
			Checks: []FailureCheck{{
				Check:  "check",
				AppID:  1,
				Source: "check_run",
				Tests:  []string{"TestExample"},
			}},
			DiffFiles:     []string{"internal/train/example.go"},
			DiffFileCount: 1,
			Attempts:      1,
		},
	}
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshaling full event: %v", err)
	}
	if err := validateTrainEventJSON(t, payloadSchema, raw); err != nil {
		t.Errorf("Payload schema rejected full event %s: %v", raw, err)
	}
	trimmed := map[string]any{
		"id": 2, "type": "segment_failed", "at": eventTestTime, "target": "main", "schema_version": 1,
		"segment_id": 2, "details_omitted": true,
	}
	trimmedRaw, _ := json.Marshal(trimmed)
	if err := validateTrainEventJSON(t, payloadSchema, trimmedRaw); err != nil {
		t.Errorf("Payload schema rejected trimmed payload %s: %v", trimmedRaw, err)
	}
}

// TestTrainEventPayloadTrimming checks the 16 KiB boundary and exact trimmed key sets.
func TestTrainEventPayloadTrimming(t *testing.T) {
	small := Event{
		ID: 1, Type: "target_paused", At: eventTestTime, Target: "main", SchemaVersion: 1,
		Since: eventTestTime, Reason: "maintenance", RequestedBy: "operator",
	}
	full, err := trainEventPayload(small)
	if err != nil {
		t.Fatalf("trainEventPayload(small): %v", err)
	}
	wantFull, _ := json.Marshal(small)
	var gotObject, wantObject map[string]any
	if err = json.Unmarshal(full, &gotObject); err != nil {
		t.Fatalf("decoding small payload: %v", err)
	}
	if err = json.Unmarshal(wantFull, &wantObject); err != nil {
		t.Fatalf("decoding full event: %v", err)
	}
	if !reflect.DeepEqual(gotObject, wantObject) {
		t.Errorf("small payload = %v, want full event %v", gotObject, wantObject)
	}
	if _, ok := gotObject["details_omitted"]; ok {
		t.Error("small payload carries details_omitted")
	}

	exact := trainEventWithDetailSize(t, eventPayloadMaxBytes)
	raw, err := trainEventPayload(exact)
	if err != nil {
		t.Fatalf("trainEventPayload(exact): %v", err)
	}
	if len(raw) != eventPayloadMaxBytes {
		t.Fatalf("exact boundary payload length = %d, want %d", len(raw), eventPayloadMaxBytes)
	}
	var exactObject map[string]any
	if err = json.Unmarshal(raw, &exactObject); err != nil {
		t.Fatalf("decoding exact boundary payload: %v", err)
	}
	if _, ok := exactObject["details_omitted"]; ok {
		t.Error("payload exactly at 16384 bytes was trimmed")
	}

	over := trainEventWithDetailSize(t, eventPayloadMaxBytes+1)
	trimmed, err := trainEventPayload(over)
	if err != nil {
		t.Fatalf("trainEventPayload(over): %v", err)
	}
	if len(trimmed) >= eventPayloadMaxBytes {
		t.Errorf("trimmed payload length = %d, want under %d", len(trimmed), eventPayloadMaxBytes)
	}
	var trimmedObject map[string]any
	if err = json.Unmarshal(trimmed, &trimmedObject); err != nil {
		t.Fatalf("decoding trimmed payload: %v", err)
	}
	if trimmedObject["details_omitted"] != true {
		t.Errorf("trimmed payload details_omitted = %v, want true", trimmedObject["details_omitted"])
	}
	if _, ok := trimmedObject["reason_detail"]; ok {
		t.Error("trimmed payload kept reason_detail")
	}
	if _, ok := trimmedObject["by"]; ok {
		t.Error("trimmed payload kept by")
	}
	if _, ok := trimmedObject["next_base"]; !ok {
		t.Error("trimmed payload dropped next_base")
	}
	trimmedKeys := assertTrainEventTrimmedKeySet(t, over, trimmed)
	for _, field := range []string{"id", "type", "at", "target", "schema_version", "segment_id", "branch", "head", "next_base"} {
		if !trimmedKeys[field] {
			t.Errorf("trimmed payload omitted bounded field %q", field)
		}
	}

	payloadSchema := resolveTrainEventSchema(t, trainEventType.Payload)
	if err = validateTrainEventJSON(t, payloadSchema, trimmed); err != nil {
		t.Errorf("Payload schema rejected trimmed payload: %v", err)
	}

	accepted := Event{
		ID: 8, Type: "segment_accepted", At: eventTestTime, Target: "main", SchemaVersion: 1,
		SegmentID: 3, Kind: "urgent", Branch: "train/main/test", Base: "base-drop", Head: "head",
		Tag: strings.Repeat("t", 20000), RequestedBy: "requested-drop", Reason: "kept-reason",
	}
	acceptedRaw, err := trainEventPayload(accepted)
	if err != nil {
		t.Fatalf("trainEventPayload(accepted): %v", err)
	}
	var acceptedObject map[string]any
	if err = json.Unmarshal(acceptedRaw, &acceptedObject); err != nil {
		t.Fatalf("decoding accepted payload: %v", err)
	}
	if len(acceptedRaw) >= eventPayloadMaxBytes || acceptedObject["details_omitted"] != true {
		t.Errorf("accepted payload was not trimmed: len=%d object=%v", len(acceptedRaw), acceptedObject)
	}
	assertTrainEventTrimmedKeySet(t, accepted, acceptedRaw)
	for _, dropped := range []string{"tag", "base", "requested_by", "voided_segments"} {
		if _, ok := acceptedObject[dropped]; ok {
			t.Errorf("accepted trimmed payload kept %q", dropped)
		}
	}
	if err = validateTrainEventJSON(t, payloadSchema, acceptedRaw); err != nil {
		t.Errorf("Payload schema rejected accepted trimmed payload: %v", err)
	}
}

func trainEventWithDetailSize(t *testing.T, size int) Event {
	t.Helper()
	event := Event{
		ID: 6, Type: "segment_voided", At: eventTestTime, Target: "main", SchemaVersion: 1,
		SegmentID: 2, Branch: "train/main/test", Head: "head", Reason: "cancelled", By: "tester", NextBase: "base",
	}
	base, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshaling base event: %v", err)
	}
	pad := size - len(base)
	if pad < 0 {
		t.Fatalf("requested event size %d is below base size %d", size, len(base))
	}
	event.ReasonDetail = strings.Repeat("x", pad)
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshaling sized event: %v", err)
	}
	if len(raw) != size {
		t.Fatalf("sized event marshaled to %d bytes, want %d", len(raw), size)
	}
	return event
}
