package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/mcp/events"
	"github.com/vislake/speed/pkg/mcp/manifest"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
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
	for _, phrase := range []string{"train.events", "segment_id", "types", "16 KiB", "details_omitted", "events.id", "explicit project", "owner/repo", "global across projects"} {
		if !strings.Contains(declared.Description, phrase) {
			t.Errorf("Description does not mention %q: %s", phrase, declared.Description)
		}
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

	t.Run("source trims large payloads and train.events keeps the full event", func(t *testing.T) {
		env := newTrainEventTestEnv(t)
		svc := env.resolve(t, "acme/app")
		largeTag := strings.Repeat("t", 20000)
		seeded := trainEventTestSeed(t, env, svc, "main", EventDraft{
			Type: "segment_accepted",
			At:   storeTestBaseTime,
			Payload: map[string]any{
				"target": "main", "schema_version": 1, "segment_id": 7, "kind": "urgent",
				"branch": "train/main/test", "base": "base", "head": "head", "tag": largeTag,
				"requested_by": "requested-drop", "reason": "kept-reason",
			},
		})
		stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
		page, err := stream.Read(context.Background(), "0", time.Time{})
		if err != nil || len(page.Events) != 1 {
			t.Fatalf("Read = (%+v, %v), want one event", page, err)
		}
		raw := page.Events[0].Payload.(json.RawMessage)
		if len(raw) >= eventPayloadMaxBytes {
			t.Errorf("source payload length = %d, want under %d", len(raw), eventPayloadMaxBytes)
		}
		var object map[string]any
		if decodeErr := json.Unmarshal(raw, &object); decodeErr != nil {
			t.Fatalf("decoding source payload: %v", decodeErr)
		}
		if object["details_omitted"] != true {
			t.Errorf("source payload details_omitted = %v, want true", object["details_omitted"])
		}
		assertTrainEventTrimmedKeySet(t, seeded[0], raw)
		for _, dropped := range []string{"tag", "base", "requested_by"} {
			if _, ok := object[dropped]; ok {
				t.Errorf("source trimmed payload kept %q", dropped)
			}
		}
		if schemaErr := validateTrainEventJSON(t, payloadSchema, raw); schemaErr != nil {
			t.Errorf("Payload schema rejected source trimmed payload: %v", schemaErr)
		}
		resp, err := svc.Events(context.Background(), EventsRequest{Target: "main", Since: "0"})
		if err != nil || len(resp.Events) != 1 {
			t.Fatalf("Events = (%+v, %v), want one event", resp, err)
		}
		if resp.Events[0].Tag != largeTag {
			t.Errorf("train.events tag length = %d, want the full %d-byte tag", len(resp.Events[0].Tag), len(largeTag))
		}
	})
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

type trainEventTestEnv struct {
	manager  *Manager
	db       *gorm.DB
	clk      *managerTestClock
	sess     *managerResolveSessions
	projects map[string]external.Project
}

func trainEventTestProject(id external.ProjectID, name string) external.Project {
	return external.Project{ID: id, Name: name, Target: "main", Clone: "/tmp/" + name}
}

func trainEventTestConfig(project external.Project) Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = project.Target
	if cfg.DefaultTarget == "" {
		cfg.DefaultTarget = "main"
	}
	cfg.AllowedTargets = []string{"main", "integ/*"}
	return cfg
}

func newTrainEventTestEnv(t *testing.T, projects ...external.Project) *trainEventTestEnv {
	t.Helper()
	return newTrainEventTestEnvWithConfig(t, func(project external.Project) (Config, error) {
		return trainEventTestConfig(project), nil
	}, projects...)
}

func newTrainEventTestEnvWithConfig(t *testing.T, configFor func(external.Project) (Config, error), projects ...external.Project) *trainEventTestEnv {
	t.Helper()
	managerTestUseBaselineSeams(t)
	if len(projects) == 0 {
		projects = []external.Project{trainEventTestProject(701, "acme/app")}
	}
	byName := make(map[string]external.Project, len(projects))
	for _, project := range projects {
		byName[project.Name] = project
	}
	sess := &managerResolveSessions{}
	sess.fn = func(_ context.Context, _ *gorm.DB, explicit string) (external.Project, error) {
		if project, ok := byName[explicit]; ok {
			return project, nil
		}
		if !strings.Contains(explicit, "/") {
			return external.Project{}, apperr.New(apperr.InvalidArgument, "invalid project %q", explicit)
		}
		if explicit == "acme/invalid" {
			return external.Project{}, apperr.New(apperr.InvalidArgument, "project is invalid")
		}
		return external.Project{}, apperr.New(apperr.UnknownProject, "registered projects: acme/app")
	}
	ext := &managerTestExternal{}
	clk := newManagerTestClock()
	opts := managerTestOptions(t, ext, clk)
	opts.Sessions = sess
	opts.ConfigFor = configFor
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	return &trainEventTestEnv{manager: m, db: opts.DB, clk: clk, sess: sess, projects: byName}
}

func (e *trainEventTestEnv) resolve(t *testing.T, project string) *Service {
	t.Helper()
	svc, err := e.manager.Resolve(context.Background(), project)
	if err != nil {
		t.Fatalf("Resolve(%q) error = %v", project, err)
	}
	return svc
}

func trainEventTestSeedTarget(t *testing.T, env *trainEventTestEnv, svc *Service, target string) {
	t.Helper()
	repo := svc.repoKey()
	if _, found, err := svc.store.targetByKey(env.db, repo, target); err != nil {
		t.Fatalf("loading target %s/%s: %v", repo, target, err)
	} else if found {
		return
	}
	if err := svc.store.createTarget(env.db, storeTestTargetRow(repo, target)); err != nil {
		t.Fatalf("creating target %s/%s: %v", repo, target, err)
	}
}

func trainEventTestSeed(t *testing.T, env *trainEventTestEnv, svc *Service, target string, drafts ...EventDraft) []Event {
	t.Helper()
	seeded, _ := storeTestAppend(t, env.db, svc.store, svc.repoKey(), target, drafts...)
	return seeded
}

func trainEventTestPaused(at time.Time, reason string) EventDraft {
	return EventDraft{
		Type: "target_paused",
		At:   at,
		Payload: TargetPausedPayload{
			Target:        "main",
			SchemaVersion: 1,
			Since:         at,
			Reason:        reason,
			RequestedBy:   "tester",
		},
	}
}

func trainEventTestDraftForType(eventType string, at time.Time, segmentID int64) EventDraft {
	payload := map[string]any{}
	if segmentID > 0 {
		payload["segment_id"] = segmentID
	}
	switch eventType {
	case "segment_accepted":
		payload["kind"] = "segment"
		payload["branch"] = "train/main/test"
		payload["base"] = "base"
		payload["head"] = "head"
		payload["tag"] = "tag"
		payload["requested_by"] = "tester"
	case "segment_retry_requested":
		payload["requested_by"] = "tester"
		payload["run_ids"] = []int64{10}
	case "run_started":
		payload["run_id"] = 10
		payload["run_url"] = "https://example.test/runs/10"
		payload["trigger"] = "initial"
		payload["started_at"] = at
	case "run_finished":
		payload["run_id"] = 10
		payload["run_url"] = "https://example.test/runs/10"
		payload["verdict"] = "passed"
		payload["conclusion"] = "success"
		payload["started_at"] = at
		payload["ended_at"] = at
		payload["failed_jobs"] = []string{}
		payload["failed_tests"] = []string{}
	case "segment_failed":
		payload["run_ids"] = []int64{10}
		payload["failure"] = FailureEvidence{
			Checks: []FailureCheck{{
				Check:  "check",
				AppID:  1,
				Source: "check_run",
				Tests:  []string{"TestExample"},
			}},
			DiffFiles:     []string{"internal/train/example.go"},
			DiffFileCount: 1,
			Attempts:      1,
		}
	case "segment_passed":
		payload["run_ids"] = []int64{10}
		payload["accepted_failure"] = false
		payload["reason"] = ""
	case "segment_voided":
		payload["branch"] = "train/main/test"
		payload["head"] = "head"
		payload["reason"] = "cancelled"
		payload["reason_detail"] = "detail"
		payload["by"] = "tester"
		payload["next_base"] = "base"
	case "segment_landed":
		payload["base"] = "base"
		payload["head"] = "head"
		payload["landed_at"] = at
		payload["duration_seconds"] = 1
	case "target_breakage_opened":
		payload["since"] = at
		payload["failing"] = []FailureCheck{}
		payload["last_passed"] = "head"
	case "target_breakage_closed":
		payload["since"] = at
		payload["closed_at"] = at
		payload["fixed_by"] = FixedBy{SegmentID: 1, Head: "head"}
	case "target_paused":
		payload["since"] = at
		payload["reason"] = "paused"
		payload["requested_by"] = "tester"
	case "target_resumed":
		payload["since"] = at
		payload["reason"] = "resumed"
		payload["requested_by"] = "tester"
	case "target_changed_externally":
		payload["previous_head"] = "old"
		payload["new_head"] = "new"
		payload["voided_segments"] = []int64{}
	case "target_missing":
		payload["last_head"] = "head"
		payload["voided_segments"] = []int64{}
	}
	return EventDraft{Type: eventType, At: at, Payload: payload}
}

func trainEventTestSource(env *trainEventTestEnv) events.Source {
	return newTrainEventSource(env.manager)
}

func openTrainEventStream(t *testing.T, env *trainEventTestEnv, arguments string) *trainEventStream {
	t.Helper()
	source := trainEventTestSource(env)
	stream, err := source.Open(context.Background(), events.Caller{}, json.RawMessage(arguments))
	if err != nil {
		t.Fatalf("Open(%s): %v", arguments, err)
	}
	ts, ok := stream.(*trainEventStream)
	if !ok {
		stream.Close()
		t.Fatalf("Open returned %T, want *trainEventStream", stream)
	}
	t.Cleanup(ts.Close)
	return ts
}

func trainEventTestArgs(project, target string) string {
	raw, err := json.Marshal(map[string]string{"project": project, "target": target})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func trainEventTestPageIDs(t *testing.T, page events.Page) []int64 {
	t.Helper()
	ids := make([]int64, 0, len(page.Events))
	for _, event := range page.Events {
		id, err := strconv.ParseInt(event.ID, 10, 64)
		if err != nil {
			t.Fatalf("event ID %q: %v", event.ID, err)
		}
		ids = append(ids, id)
	}
	return ids
}

func trainEventTestCommit(t *testing.T, actor *targetActor, drafts ...EventDraft) []Event {
	t.Helper()
	result, err := actor.commit(context.Background(), func(_ *gorm.DB, batch *eventBatch) error {
		for _, draft := range drafts {
			batch.Add(draft)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("committing events: %v", err)
	}
	return result.Events
}

func trainEventTestMarkInvalid(t *testing.T, env *trainEventTestEnv, svc *Service, target string, invalid bool) {
	t.Helper()
	var value any
	if invalid {
		value = storeTestBaseTime
	}
	if err := env.db.Table("train_targets").
		Where("repo = ? AND target = ?", svc.repoKey(), target).
		Update("invalid_at", value).Error; err != nil {
		t.Fatalf("updating invalid_at for %s: %v", target, err)
	}
}

// TestTrainEventOpenArgumentValidation checks that Open enforces the explicit
// project argument, strict field set, target, segment and type filters without
// contacting GitHub or requiring a session caller.
func TestTrainEventOpenArgumentValidation(t *testing.T) {
	env := newTrainEventTestEnv(t)
	source := trainEventTestSource(env)
	invalid := []string{
		`null`, `[]`, `{`, `{}`,
		`{"project":"acme/app"}`,
		`{"target":"main"}`,
		`{"project":null,"target":"main"}`,
		`{"project":123,"target":"main"}`,
		`{"project":"","target":"main"}`,
		`{"project":"acme","target":"main"}`,
		`{"project":"acme/app/extra","target":"main"}`,
		`{"project":"/app","target":"main"}`,
		`{"project":"acme/","target":"main"}`,
		`{"project":"acme/a b","target":"main"}`,
		`{"project":"acme/unknown","target":"main"}`,
		`{"project":"acme/invalid","target":"main"}`,
		`{"project":"acme/app","target":null}`,
		`{"project":"acme/app","target":123}`,
		`{"project":"acme/app","target":""}`,
		`{"project":"acme/app","target":"."}`,
		`{"project":"acme/app","target":".."}`,
		`{"project":"acme/app","target":"main/x"}`,
		`{"project":"acme/app","target":"main","extra":true}`,
		`{"project":"acme/app","target":"main","segment_id":0}`,
		`{"project":"acme/app","target":"main","segment_id":-1}`,
		`{"project":"acme/app","target":"main","segment_id":1.5}`,
		`{"project":"acme/app","target":"main","segment_id":null}`,
		`{"project":"acme/app","target":"main","segment_id":"1"}`,
		`{"project":"acme/app","target":"main","types":[]}`,
		`{"project":"acme/app","target":"main","types":null}`,
		`{"project":"acme/app","target":"main","types":["segment_landed","segment_landed"]}`,
		`{"project":"acme/app","target":"main","types":["bogus"]}`,
		`{"project":"acme/app","target":"main","types":[1]}`,
		`{"project":"acme/app","target":"main","types":"segment_landed"}`,
	}
	for _, arguments := range invalid {
		stream, err := source.Open(context.Background(), events.Caller{}, json.RawMessage(arguments))
		if err == nil || !errors.Is(err, events.ErrInvalidArguments) {
			if stream != nil {
				stream.Close()
			}
			t.Errorf("Open(%s) = (%v, %v), want ErrInvalidArguments", arguments, stream, err)
		}
	}
	for _, valid := range []string{
		`{"project":"acme/app","target":"main"}`,
		`{"project":"acme/app","target":"main","segment_id":1,"types":["segment_landed"]}`,
		`{"project":"acme/app","target":"main","types":["segment_accepted","segment_failed","segment_landed","segment_voided"]}`,
	} {
		stream, err := source.Open(context.Background(), events.Caller{}, json.RawMessage(valid))
		if err != nil {
			t.Errorf("Open(%s): %v", valid, err)
			continue
		}
		stream.Close()
	}
	sessionCalls, explicit, nilTx, writeTx := env.sess.snapshot()
	if sessionCalls != 5 {
		t.Errorf("ProjectOf calls = %d (%v), want 5 resolved project lookups", sessionCalls, explicit)
	}
	if nilTx || writeTx {
		t.Errorf("ProjectOf transaction = nil:%v write:%v, want one real read-only transaction", nilTx, writeTx)
	}
	for _, project := range explicit {
		if project == "" {
			t.Errorf("ProjectOf received empty explicit project: %v", explicit)
		}
	}
}

// TestTrainEventOpenTargetDecodingAndEnded checks target path decoding,
// allowed-target checks, ended mapping and project runtime error mapping.
func TestTrainEventOpenTargetDecodingAndEnded(t *testing.T) {
	ctx := context.Background()
	env := newTrainEventTestEnv(t)
	svc := env.resolve(t, "acme/app")
	trainEventTestSeedTarget(t, env, svc, "integ/release-1")
	seeded := trainEventTestSeed(t, env, svc, "integ/release-1",
		trainEventTestPaused(storeTestBaseTime, "paused"))[0]
	source := trainEventTestSource(env)

	stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"integ~release-1"}`)
	if stream.target != "integ/release-1" {
		t.Errorf("decoded target = %q, want integ/release-1", stream.target)
	}
	latest, err := stream.Latest(ctx)
	if err != nil || latest != strconv.FormatInt(seeded.ID, 10) {
		t.Errorf("Latest = (%q, %v), want %d", latest, err, seeded.ID)
	}
	page, err := stream.Read(ctx, "0", time.Time{})
	if err != nil || len(page.Events) != 1 {
		t.Fatalf("Read = (%+v, %v), want one event", page, err)
	}
	payload, ok := page.Events[0].Payload.(json.RawMessage)
	if !ok || !strings.Contains(string(payload), `"target":"integ/release-1"`) {
		t.Errorf("event payload = %s, want target integ/release-1", payload)
	}

	if _, openErr := source.Open(ctx, events.Caller{}, json.RawMessage(`{"project":"acme/app","target":"integ/release-1"}`)); !errors.Is(openErr, events.ErrInvalidArguments) {
		t.Errorf("raw slash target error = %v, want ErrInvalidArguments", openErr)
	}
	if _, openErr := source.Open(ctx, events.Caller{}, json.RawMessage(`{"project":"acme/app","target":"other"}`)); !errors.Is(openErr, events.ErrInvalidArguments) {
		t.Errorf("disallowed target error = %v, want ErrInvalidArguments", openErr)
	}
	if _, openErr := source.Open(ctx, events.Caller{}, json.RawMessage(`{"project":"acme/app","target":"integ~missing"}`)); !errors.Is(openErr, events.ErrEnded) {
		t.Errorf("unregistered target error = %v, want ErrEnded", openErr)
	}
	trainEventTestMarkInvalid(t, env, svc, "main", true)
	if _, openErr := source.Open(ctx, events.Caller{}, json.RawMessage(`{"project":"acme/app","target":"main"}`)); !errors.Is(openErr, events.ErrEnded) {
		t.Errorf("invalid target error = %v, want ErrEnded", openErr)
	}

	badCfgEnv := newTrainEventTestEnvWithConfig(t, func(project external.Project) (Config, error) {
		cfg := trainEventTestConfig(project)
		cfg.PollInterval = 0
		return cfg, nil
	}, trainEventTestProject(702, "acme/badcfg"))
	badCfgSource := trainEventTestSource(badCfgEnv)
	_, err = badCfgSource.Open(ctx, events.Caller{}, json.RawMessage(`{"project":"acme/badcfg","target":"main"}`))
	if err == nil || errors.Is(err, events.ErrInvalidArguments) || errors.Is(err, events.ErrEnded) {
		t.Errorf("bad config Open error = %v, want wrapped temporary error", err)
	} else if !strings.Contains(err.Error(), "config-error") {
		t.Errorf("bad config Open error = %q, want config-error detail", err)
	}
}

// TestTrainEventFilters checks type, segment and combined filters advance the
// cursor past filtered events and match train.events payloads.
func TestTrainEventFilters(t *testing.T) {
	env := newTrainEventTestEnv(t)
	svc := env.resolve(t, "acme/app")
	drafts := make([]EventDraft, 0, len(allTrainEventTypes))
	segmentTypes := map[string]int64{
		"segment_accepted": 1, "segment_retry_requested": 1, "run_started": 1, "run_finished": 1,
		"segment_failed": 2, "segment_passed": 2, "segment_voided": 2, "segment_landed": 2,
	}
	for i, eventType := range allTrainEventTypes {
		drafts = append(drafts, trainEventTestDraftForType(eventType, storeTestBaseTime.Add(time.Duration(i)*time.Minute), segmentTypes[eventType]))
	}
	seeded := trainEventTestSeed(t, env, svc, "main", drafts...)
	if len(seeded) != 14 {
		t.Fatalf("seeded %d events, want 14", len(seeded))
	}
	lastID := strconv.FormatInt(seeded[len(seeded)-1].ID, 10)
	ctx := context.Background()

	all := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
	page, err := all.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("Read all: %v", err)
	}
	if len(page.Events) != 14 || page.More || page.Truncated || page.Cursor != lastID {
		t.Fatalf("Read all = %d events cursor=%q more=%v truncated=%v, want 14 cursor %s", len(page.Events), page.Cursor, page.More, page.Truncated, lastID)
	}
	gotTypes := map[string]bool{}
	for _, event := range page.Events {
		var obj map[string]any
		raw, ok := event.Payload.(json.RawMessage)
		if !ok {
			t.Fatalf("payload type = %T", event.Payload)
		}
		if decodeErr := json.Unmarshal(raw, &obj); decodeErr != nil {
			t.Fatalf("decoding event payload: %v", decodeErr)
		}
		gotTypes[obj["type"].(string)] = true
		if event.ID != event.Cursor {
			t.Errorf("event ID %q != cursor %q", event.ID, event.Cursor)
		}
	}
	for _, eventType := range allTrainEventTypes {
		if !gotTypes[eventType] {
			t.Errorf("unfiltered subscription did not deliver %q", eventType)
		}
	}

	byType := openTrainEventStream(t, env, `{"project":"acme/app","target":"main","types":["segment_landed"]}`)
	page, err = byType.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("Read by type: %v", err)
	}
	if len(page.Events) != 1 || page.Cursor != lastID || page.More {
		t.Fatalf("Read by type = %d events cursor=%q more=%v, want 1 cursor %s", len(page.Events), page.Cursor, page.More, lastID)
	}
	if page.Events[0].ID != strconv.FormatInt(seeded[7].ID, 10) {
		t.Errorf("segment_landed event ID = %s, want %d", page.Events[0].ID, seeded[7].ID)
	}

	bySegment := openTrainEventStream(t, env, `{"project":"acme/app","target":"main","segment_id":1}`)
	page, err = bySegment.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("Read by segment: %v", err)
	}
	segmentOne := map[string]bool{}
	for _, event := range page.Events {
		raw := event.Payload.(json.RawMessage)
		var obj map[string]any
		_ = json.Unmarshal(raw, &obj)
		segmentOne[obj["type"].(string)] = true
	}
	for _, want := range []string{"segment_accepted", "segment_retry_requested", "run_started", "run_finished"} {
		if !segmentOne[want] {
			t.Errorf("segment_id=1 subscription missing %q", want)
		}
	}
	if len(segmentOne) != 4 {
		t.Errorf("segment_id=1 delivered %v, want four segment events", segmentOne)
	}
	if page.Cursor != lastID {
		t.Errorf("segment_id=1 cursor = %q, want last raw id %s", page.Cursor, lastID)
	}

	combined := openTrainEventStream(t, env, `{"project":"acme/app","target":"main","segment_id":2,"types":["segment_landed"]}`)
	page, err = combined.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("Read combined filter: %v", err)
	}
	if len(page.Events) != 1 || page.Events[0].ID != strconv.FormatInt(seeded[7].ID, 10) {
		t.Errorf("combined filter events = %+v, want landed event %d", page.Events, seeded[7].ID)
	}

	filteredOut := openTrainEventStream(t, env, `{"project":"acme/app","target":"main","segment_id":99,"types":["segment_landed"]}`)
	page, err = filteredOut.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("Read filtered out: %v", err)
	}
	if len(page.Events) != 0 || page.Cursor != lastID || page.More || page.Truncated {
		t.Errorf("filtered out page = %+v, want empty cursor %s no more", page, lastID)
	}

	resp, err := svc.Events(ctx, EventsRequest{Target: "main", Since: "0", Limit: "1000"})
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if len(resp.Events) != 14 {
		t.Fatalf("Events returned %d events, want 14", len(resp.Events))
	}
	allPage, err := all.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("re-reading all: %v", err)
	}
	for i, event := range resp.Events {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatalf("marshaling events[%d]: %v", i, err)
		}
		got := allPage.Events[i].Payload.(json.RawMessage)
		var wantObj, gotObj map[string]any
		if err := json.Unmarshal(raw, &wantObj); err != nil {
			t.Fatalf("decoding events[%d]: %v", i, err)
		}
		if err := json.Unmarshal(got, &gotObj); err != nil {
			t.Fatalf("decoding subscription payload[%d]: %v", i, err)
		}
		if !reflect.DeepEqual(gotObj, wantObj) {
			t.Errorf("event %d subscription payload = %v, want train.events payload %v", i+1, gotObj, wantObj)
		}
	}
}

// TestTrainEventCursorsAndTruncation checks canonical cursor parsing, known
// ranges and truncation cursor selection.
func TestTrainEventCursorsAndTruncation(t *testing.T) {
	env := newTrainEventTestEnv(t)
	svc := env.resolve(t, "acme/app")
	drafts := make([]EventDraft, 5)
	for i := range drafts {
		drafts[i] = trainEventTestPaused(storeTestBaseTime.Add(time.Duration(i)*time.Minute), fmt.Sprintf("paused-%d", i))
	}
	seeded := trainEventTestSeed(t, env, svc, "main", drafts...)
	ids := make([]int64, len(seeded))
	for i, event := range seeded {
		ids[i] = event.ID
	}
	ctx := context.Background()

	stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
	page, err := stream.Read(ctx, "0", time.Time{})
	if err != nil || len(page.Events) != 5 || page.Cursor != strconv.FormatInt(ids[4], 10) || page.Truncated || page.More {
		t.Fatalf("Read(0) = %+v, %v; want 5 events cursor %d", page, err, ids[4])
	}
	for _, after := range []string{"01", "abc", "+1", "00", " 1"} {
		page, err = stream.Read(ctx, after, time.Time{})
		if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != "0" {
			t.Errorf("Read(%q) with C=0 = %+v, %v; want truncated cursor 0", after, page, err)
		}
	}
	mid := strconv.FormatInt(ids[1], 10)
	page, err = stream.Read(ctx, mid, time.Time{})
	if err != nil || len(page.Events) != 3 || page.Cursor != strconv.FormatInt(ids[4], 10) || page.Truncated {
		t.Fatalf("Read(mid) = %+v, %v; want 3 events cursor %d", page, err, ids[4])
	}
	if page.Events[0].ID != strconv.FormatInt(ids[2], 10) {
		t.Errorf("Read(mid) first event = %s, want %d", page.Events[0].ID, ids[2])
	}

	if deleteErr := svc.store.deleteEventsThrough(env.db, svc.repoKey(), "main", ids[1]); deleteErr != nil {
		t.Fatalf("deleting events through %d: %v", ids[1], deleteErr)
	}
	oldest := strconv.FormatInt(ids[1], 10)
	for _, after := range []string{"0" + oldest, "000" + oldest} {
		page, err = stream.Read(ctx, after, time.Time{})
		if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != oldest {
			t.Errorf("Read(noncanonical value equal to C %q) = %+v, %v; want truncated cursor %s", after, page, err, oldest)
		}
	}
	page, err = stream.Read(ctx, oldest, time.Time{})
	if err != nil || len(page.Events) != 3 || page.Cursor != strconv.FormatInt(ids[4], 10) || page.Truncated {
		t.Fatalf("Read(oldest cursor) = %+v, %v; want events after oldest", page, err)
	}
	for _, after := range []string{"0", strconv.FormatInt(ids[0], 10)} {
		page, err = stream.Read(ctx, after, time.Time{})
		if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != oldest {
			t.Errorf("Read(%q) after cleanup = %+v, %v; want truncated cursor %s", after, page, err, oldest)
		}
	}
	page, err = stream.Read(ctx, strconv.FormatInt(ids[4]+1, 10), time.Time{})
	if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != oldest {
		t.Errorf("Read(ahead) = %+v, %v; want truncated cursor %s", page, err, oldest)
	}
	for _, after := range []string{"", "01", "00", "+1", "-1", " 1", "1.0", "abc", "99999999999999999999999999"} {
		page, err = stream.Read(ctx, after, time.Time{})
		if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != oldest || page.Cursor == after {
			t.Errorf("Read(invalid cursor %q) = %+v, %v; want truncated cursor %s", after, page, err, oldest)
		}
	}
}

// TestTrainEventNotBefore checks the notBefore floor and truncation cursor
// across zero, middle and late times.
func TestTrainEventNotBefore(t *testing.T) {
	env := newTrainEventTestEnv(t)
	svc := env.resolve(t, "acme/app")
	base := storeTestBaseTime
	drafts := []EventDraft{
		trainEventTestPaused(base, "e1"),
		trainEventTestPaused(base.Add(time.Minute), "e2"),
		trainEventTestPaused(base.Add(2*time.Minute), "e3"),
		trainEventTestPaused(base.Add(3*time.Minute), "e4"),
	}
	seeded := trainEventTestSeed(t, env, svc, "main", drafts...)
	ids := make([]int64, len(seeded))
	for i, event := range seeded {
		ids[i] = event.ID
	}
	ctx := context.Background()
	stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)

	all, err := stream.Read(ctx, "0", time.Time{})
	if err != nil || len(all.Events) != 4 || all.Truncated {
		t.Fatalf("Read zero notBefore = %+v, %v", all, err)
	}
	beforeFirst, err := stream.Read(ctx, "0", base.Add(-time.Minute))
	if err != nil || len(beforeFirst.Events) != 4 || beforeFirst.Truncated {
		t.Fatalf("Read before first event = %+v, %v", beforeFirst, err)
	}

	middle := base.Add(2 * time.Minute)
	secondID := strconv.FormatInt(ids[1], 10)
	page, err := stream.Read(ctx, "0", middle)
	if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != secondID {
		t.Fatalf("Read(0, middle) = %+v, %v; want truncated cursor %s", page, err, secondID)
	}
	page, err = stream.Read(ctx, secondID, middle)
	if err != nil || page.Truncated || len(page.Events) != 2 {
		t.Fatalf("Read(floor, middle) = %+v, %v; want e3 and e4", page, err)
	}
	if page.Events[0].ID != strconv.FormatInt(ids[2], 10) || page.Events[1].ID != strconv.FormatInt(ids[3], 10) {
		t.Errorf("Read(floor, middle) events = %v, want %d and %d", page.Events, ids[2], ids[3])
	}
	page, err = stream.Read(ctx, strconv.FormatInt(ids[3], 10), middle)
	if err != nil || page.Truncated || len(page.Events) != 0 || page.Cursor != strconv.FormatInt(ids[3], 10) {
		t.Errorf("Read(after floor, middle) = %+v, %v; want empty", page, err)
	}
	page, err = stream.Read(ctx, secondID, base.Add(10*time.Minute))
	if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != strconv.FormatInt(ids[3], 10) {
		t.Errorf("Read(floor, after all) = %+v, %v; want truncated cursor %d", page, err, ids[3])
	}
	page, err = stream.Read(ctx, strconv.FormatInt(ids[3], 10), base.Add(10*time.Minute))
	if err != nil || page.Truncated || len(page.Events) != 0 {
		t.Errorf("Read(last, after all) = %+v, %v; want empty not truncated", page, err)
	}
	for _, after := range []string{"bogus", strconv.FormatInt(ids[3]+1, 10)} {
		page, err = stream.Read(ctx, after, middle)
		if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != secondID {
			t.Errorf("Read(%q, middle) = %+v, %v; want truncated cursor %s", after, page, err, secondID)
		}
	}
}

// TestTrainEventPageBudget checks the exact 512 KiB page boundary and complete
// reassembly from continuation cursors.
func TestTrainEventPageBudget(t *testing.T) {
	env := newTrainEventTestEnv(t)
	svc := env.resolve(t, "acme/app")
	base := storeTestBaseTime
	drafts := make([]EventDraft, 40)
	for i := range drafts {
		drafts[i] = trainEventTestPaused(base.Add(time.Duration(i)*time.Second), strings.Repeat("x", 14000))
	}
	seeded := trainEventTestSeed(t, env, svc, "main", drafts...)
	stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
	ctx := context.Background()

	const wantBudget = 512 * 1024
	expectedUsed := 0
	expectedCount := 0
	for _, event := range seeded {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatalf("marshaling seeded event %d: %v", event.ID, err)
		}
		if len(raw) > eventPayloadMaxBytes {
			t.Fatalf("fixture event %d marshaled to %d bytes, above trim limit", event.ID, len(raw))
		}
		cost := len(raw)
		if expectedCount > 0 {
			cost++
		}
		if expectedCount > 0 && expectedUsed+cost > wantBudget {
			break
		}
		expectedUsed += cost
		expectedCount++
	}
	if expectedCount == 0 || expectedCount >= len(seeded) || expectedCount >= trainEventPageScanLimit {
		t.Fatalf("fixture expected first page count = %d of %d, want budget-bound below scan limit", expectedCount, len(seeded))
	}
	expectedCursor := strconv.FormatInt(seeded[expectedCount-1].ID, 10)
	first, err := stream.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("first Read: %v", err)
	}
	if len(first.Events) != expectedCount || !first.More || first.Cursor != expectedCursor {
		t.Fatalf("first page = %d events cursor=%q more=%v, want %d events cursor %q more=true",
			len(first.Events), first.Cursor, first.More, expectedCount, expectedCursor)
	}
	firstUsed := 0
	for i, event := range first.Events {
		raw, ok := event.Payload.(json.RawMessage)
		if !ok {
			t.Fatalf("payload type = %T", event.Payload)
		}
		if i > 0 {
			firstUsed++
		}
		firstUsed += len(raw)
	}
	if firstUsed != expectedUsed || firstUsed > wantBudget {
		t.Errorf("first page payload bytes = %d, want %d at most %d", firstUsed, expectedUsed, wantBudget)
	}
	nextRaw, _ := json.Marshal(seeded[expectedCount])
	if firstUsed+1+len(nextRaw) <= wantBudget {
		t.Errorf("adding next event (%d bytes) would keep the page within %d bytes; budget boundary not reached",
			len(nextRaw), wantBudget)
	}

	var collected []string
	after := "0"
	pages := 0
	for {
		page, err := stream.Read(ctx, after, time.Time{})
		if err != nil {
			t.Fatalf("Read after %s: %v", after, err)
		}
		if page.Truncated {
			t.Fatalf("unexpected truncation at %s", after)
		}
		used := 0
		for i, event := range page.Events {
			raw, ok := event.Payload.(json.RawMessage)
			if !ok {
				t.Fatalf("payload type = %T", event.Payload)
			}
			if i > 0 {
				used++
			}
			used += len(raw)
			collected = append(collected, event.ID)
		}
		if used > wantBudget {
			t.Errorf("page %d payloads used %d bytes, want at most %d", pages, used, wantBudget)
		}
		pages++
		if page.Cursor == after {
			t.Fatalf("page %d cursor did not advance past %s", pages, after)
		}
		after = page.Cursor
		if !page.More {
			break
		}
		if pages > len(seeded) {
			t.Fatal("pagination did not terminate")
		}
	}
	if pages < 2 {
		t.Fatalf("pages = %d, want at least 2", pages)
	}
	if len(collected) != len(seeded) {
		t.Fatalf("collected %d events, want %d", len(collected), len(seeded))
	}
	want := make([]string, len(seeded))
	sort.Strings(collected)
	for i, event := range seeded {
		want[i] = strconv.FormatInt(event.ID, 10)
	}
	sort.Strings(want)
	if !reflect.DeepEqual(collected, want) {
		t.Errorf("collected ids = %v, want %v", collected, want)
	}
}

// TestTrainEventTruncationWithCleanupAndNotBefore checks truncated cursors use
// max(C, F) without loops for cleanup and notBefore combinations.
func TestTrainEventTruncationWithCleanupAndNotBefore(t *testing.T) {
	ctx := context.Background()
	base := storeTestBaseTime
	makeStream := func(t *testing.T, env *trainEventTestEnv) (*trainEventStream, *Service, []Event) {
		t.Helper()
		svc := env.resolve(t, "acme/app")
		drafts := make([]EventDraft, 5)
		for i := range drafts {
			drafts[i] = trainEventTestPaused(base.Add(time.Duration(i)*time.Minute), fmt.Sprintf("paused-%d", i))
		}
		seeded := trainEventTestSeed(t, env, svc, "main", drafts...)
		return openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`), svc, seeded
	}

	env := newTrainEventTestEnv(t)
	stream, svc, seeded := makeStream(t, env)
	if deleteErr := svc.store.deleteEventsThrough(env.db, svc.repoKey(), "main", seeded[1].ID); deleteErr != nil {
		t.Fatalf("deleting events through %d: %v", seeded[1].ID, deleteErr)
	}

	early := base.Add(-time.Minute)
	page, err := stream.Read(ctx, "0", early)
	if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != strconv.FormatInt(seeded[1].ID, 10) {
		t.Fatalf("Read with C>0, F=0 = %+v, %v; want truncated cursor %d", page, err, seeded[1].ID)
	}
	page, err = stream.Read(ctx, page.Cursor, early)
	if err != nil || page.Truncated || len(page.Events) != 3 {
		t.Fatalf("Read after max(C,0) = %+v, %v; want three retained events without looping", page, err)
	}

	late := base.Add(10 * time.Minute)
	page, err = stream.Read(ctx, "0", late)
	if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != strconv.FormatInt(seeded[4].ID, 10) {
		t.Fatalf("Read with F>C = %+v, %v; want truncated cursor %d", page, err, seeded[4].ID)
	}
	page, err = stream.Read(ctx, page.Cursor, late)
	if err != nil || page.Truncated || len(page.Events) != 0 {
		t.Fatalf("Read after max(C,F) = %+v, %v; want empty not truncated", page, err)
	}

	envInconsistent := newTrainEventTestEnv(t)
	inconsistentStream, svcInconsistent, inconsistent := makeStream(t, envInconsistent)
	if updateErr := envInconsistent.db.Table("train_targets").
		Where("repo = ? AND target = ?", svcInconsistent.repoKey(), "main").
		Update("cleaned_event_id", inconsistent[3].ID).Error; updateErr != nil {
		t.Fatalf("setting cleaned_event_id above floor: %v", updateErr)
	}
	mid := base.Add(time.Minute + 30*time.Second)
	page, err = inconsistentStream.Read(ctx, "0", mid)
	if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != strconv.FormatInt(inconsistent[3].ID, 10) {
		t.Fatalf("Read with C>F>0 = %+v, %v; want truncated cursor C %d", page, err, inconsistent[3].ID)
	}
	page, err = inconsistentStream.Read(ctx, page.Cursor, mid)
	if err != nil || page.Truncated || len(page.Events) != 1 || page.Events[0].ID != strconv.FormatInt(inconsistent[4].ID, 10) {
		t.Fatalf("Read from max(C,F)=C = %+v, %v; want event %d without looping", page, err, inconsistent[4].ID)
	}
	page, err = inconsistentStream.Read(ctx, "bogus", mid)
	if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != strconv.FormatInt(inconsistent[3].ID, 10) {
		t.Fatalf("Read invalid cursor with C>F>0 = %+v, %v; want truncated cursor C %d", page, err, inconsistent[3].ID)
	}
}

// TestTrainEventReadsAreReadOnly checks Latest and Read use read-only
// transactions without writes, honor caller cancellation and surface temporary
// storage failures.
func TestTrainEventReadsAreReadOnly(t *testing.T) {
	t.Run("queries run in read-only transactions without writes", func(t *testing.T) {
		env := newTrainEventTestEnv(t)
		svc := env.resolve(t, "acme/app")
		seeded := trainEventTestSeed(t, env, svc, "main", trainEventTestPaused(storeTestBaseTime, "paused"))
		stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
		ctx := context.Background()

		var (
			mu                          sync.Mutex
			insideTarget, insideEvent   int
			outsideTarget, outsideEvent int
			writes                      []string
			removeOnce                  sync.Once
		)
		recordQuery := func(queryDB *gorm.DB) {
			statement := queryDB.Statement.SQL.String()
			table := queryDB.Statement.Table
			isTarget := strings.Contains(table, "train_targets") || strings.Contains(statement, "train_targets")
			isEvent := strings.Contains(table, "train_events") || strings.Contains(statement, "train_events")
			if !isTarget && !isEvent {
				return
			}
			_, inTx := queryDB.Statement.ConnPool.(gorm.TxCommitter)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case isEvent && inTx:
				insideEvent++
			case isEvent && !inTx:
				outsideEvent++
			case isTarget && inTx:
				insideTarget++
			case isTarget && !inTx:
				outsideTarget++
			}
		}
		recordWrite := func(queryDB *gorm.DB) {
			mu.Lock()
			writes = append(writes, queryDB.Statement.Table)
			mu.Unlock()
		}
		const (
			queryCallback  = "test:train-event-readonly-query"
			createCallback = "test:train-event-readonly-create"
			updateCallback = "test:train-event-readonly-update"
			deleteCallback = "test:train-event-readonly-delete"
		)
		env.db.Callback().Query().After("gorm:query").Register(queryCallback, recordQuery)
		env.db.Callback().Row().After("gorm:row").Register(queryCallback, recordQuery)
		env.db.Callback().Create().Before("gorm:create").Register(createCallback, recordWrite)
		env.db.Callback().Update().Before("gorm:update").Register(updateCallback, recordWrite)
		env.db.Callback().Delete().Before("gorm:delete").Register(deleteCallback, recordWrite)
		remove := func() {
			removeOnce.Do(func() {
				env.db.Callback().Query().Remove(queryCallback)
				env.db.Callback().Row().Remove(queryCallback)
				env.db.Callback().Create().Remove(createCallback)
				env.db.Callback().Update().Remove(updateCallback)
				env.db.Callback().Delete().Remove(deleteCallback)
			})
		}
		t.Cleanup(remove)

		if _, err := stream.Latest(ctx); err != nil {
			t.Fatalf("Latest: %v", err)
		}
		page, err := stream.Read(ctx, "0", storeTestBaseTime)
		if err != nil || len(page.Events) != 1 {
			t.Fatalf("Read = (%+v, %v), want one event", page, err)
		}
		remove()

		mu.Lock()
		gotInsideTarget, gotInsideEvent := insideTarget, insideEvent
		gotOutsideTarget, gotOutsideEvent := outsideTarget, outsideEvent
		gotWrites := append([]string(nil), writes...)
		mu.Unlock()
		if gotInsideTarget < 2 {
			t.Errorf("target queries inside transaction = %d, want at least 2", gotInsideTarget)
		}
		if gotInsideEvent < 2 {
			t.Errorf("event queries inside transaction = %d, want at least 2", gotInsideEvent)
		}
		if gotOutsideTarget != 0 || gotOutsideEvent != 0 {
			t.Errorf("queries outside transaction = target:%d event:%d, want 0", gotOutsideTarget, gotOutsideEvent)
		}
		if len(gotWrites) != 0 {
			t.Errorf("write callbacks = %v, want none", gotWrites)
		}
		row, found, err := svc.store.targetByKey(env.db, svc.repoKey(), "main")
		if err != nil || !found {
			t.Fatalf("loading target after reads: found=%v err=%v", found, err)
		}
		if row.LastCursor != seeded[0].ID {
			t.Errorf("persisted last_cursor = %d, want %d", row.LastCursor, seeded[0].ID)
		}
	})

	t.Run("pre-canceled context skips database", func(t *testing.T) {
		env := newTrainEventTestEnv(t)
		svc := env.resolve(t, "acme/app")
		trainEventTestSeed(t, env, svc, "main", trainEventTestPaused(storeTestBaseTime, "paused"))
		stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)

		var mu sync.Mutex
		queries := 0
		const callbackName = "test:train-event-pre-canceled-queries"
		env.db.Callback().Query().Before("gorm:query").Register(callbackName, func(*gorm.DB) {
			mu.Lock()
			queries++
			mu.Unlock()
		})
		t.Cleanup(func() { env.db.Callback().Query().Remove(callbackName) })

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if page, err := stream.Read(ctx, "0", time.Time{}); !errors.Is(err, context.Canceled) || len(page.Events) != 0 {
			t.Fatalf("pre-canceled Read = (%+v, %v), want context.Canceled without events", page, err)
		}
		if latest, err := stream.Latest(ctx); !errors.Is(err, context.Canceled) || latest != "" {
			t.Fatalf("pre-canceled Latest = (%q, %v), want context.Canceled with empty cursor", latest, err)
		}
		mu.Lock()
		gotQueries := queries
		mu.Unlock()
		if gotQueries != 0 {
			t.Errorf("pre-canceled Read and Latest ran %d queries, want none", gotQueries)
		}
	})

	t.Run("caller cancellation mid-read returns context error", func(t *testing.T) {
		env := newTrainEventTestEnv(t)
		svc := env.resolve(t, "acme/app")
		trainEventTestSeed(t, env, svc, "main", trainEventTestPaused(storeTestBaseTime, "paused"))
		stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		entered := make(chan struct{})
		var once sync.Once
		const callbackName = "test:train-event-cancel-mid-read"
		env.db.Callback().Query().After("gorm:query").Register(callbackName, func(queryDB *gorm.DB) {
			if queryDB.Statement.Table != "train_targets" {
				return
			}
			once.Do(func() {
				cancel()
				close(entered)
			})
		})
		t.Cleanup(func() { env.db.Callback().Query().Remove(callbackName) })

		page, err := stream.Read(ctx, "0", time.Time{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Read with caller cancel = (%+v, %v), want context.Canceled", page, err)
		}
		if len(page.Events) != 0 {
			t.Errorf("Read returned %d events after caller cancel, want no page", len(page.Events))
		}
		select {
		case <-entered:
		default:
			t.Fatal("Read returned before the target query ran")
		}
	})

	t.Run("temporary storage failure is wrapped", func(t *testing.T) {
		env := newTrainEventTestEnv(t)
		svc := env.resolve(t, "acme/app")
		trainEventTestSeed(t, env, svc, "main", trainEventTestPaused(storeTestBaseTime, "paused"))
		stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)

		injected := errors.New("injected sqlite failure")
		const callbackName = "test:train-event-injected-failure"
		env.db.Callback().Query().Before("gorm:query").Register(callbackName, func(queryDB *gorm.DB) {
			queryDB.AddError(injected)
		})
		t.Cleanup(func() { env.db.Callback().Query().Remove(callbackName) })
		if _, err := stream.Latest(context.Background()); !errors.Is(err, injected) || errors.Is(err, events.ErrEnded) || errors.Is(err, events.ErrInvalidArguments) {
			t.Errorf("Latest with injected failure error = %v, want wrapping %v as temporary", err, injected)
		}
		if _, err := stream.Read(context.Background(), "0", time.Time{}); !errors.Is(err, injected) || errors.Is(err, events.ErrEnded) || errors.Is(err, events.ErrInvalidArguments) {
			t.Errorf("Read with injected failure error = %v, want wrapping %v as temporary", err, injected)
		}
	})
}

// TestTrainEventLatest checks Latest reads last_cursor for present, invalid and
// missing target rows.
func TestTrainEventLatest(t *testing.T) {
	ctx := context.Background()
	env := newTrainEventTestEnv(t)
	svc := env.resolve(t, "acme/app")
	stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
	latest, err := stream.Latest(ctx)
	if err != nil || latest != "0" {
		t.Fatalf("Latest with no events = (%q, %v), want 0", latest, err)
	}
	seeded := trainEventTestSeed(t, env, svc, "main", trainEventTestPaused(storeTestBaseTime, "paused"))
	latest, err = stream.Latest(ctx)
	if err != nil || latest != strconv.FormatInt(seeded[0].ID, 10) {
		t.Fatalf("Latest with events = (%q, %v), want %d", latest, err, seeded[0].ID)
	}
	trainEventTestMarkInvalid(t, env, svc, "main", true)
	latest, err = stream.Latest(ctx)
	if err != nil || latest != strconv.FormatInt(seeded[0].ID, 10) {
		t.Fatalf("Latest with invalid target = (%q, %v), want %d", latest, err, seeded[0].ID)
	}
	if deleteErr := env.db.Exec("DELETE FROM train_events WHERE repo = ? AND target = ?", svc.repoKey(), "main").Error; deleteErr != nil {
		t.Fatalf("deleting events: %v", deleteErr)
	}
	if deleteErr := env.db.Exec("DELETE FROM train_targets WHERE repo = ? AND target = ?", svc.repoKey(), "main").Error; deleteErr != nil {
		t.Fatalf("deleting target row: %v", deleteErr)
	}
	latest, err = stream.Latest(ctx)
	if err != nil || latest != "0" {
		t.Fatalf("Latest without target row = (%q, %v), want 0", latest, err)
	}
}

// TestTrainEventWakeAndClose checks commits wake Changed, Read sees the event,
// target ending closes Changed and Close is idempotent.
func TestTrainEventWakeAndClose(t *testing.T) {
	ctx := context.Background()
	env := newTrainEventTestEnv(t)
	stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
	signal := stream.Changed()
	committedAt := storeTestBaseTime.Add(time.Minute)
	committed := trainEventTestCommit(t, stream.actor, trainEventTestPaused(committedAt, "committed"))
	if len(committed) != 1 {
		t.Fatalf("committed %d events, want 1", len(committed))
	}
	select {
	case <-signal:
	case <-time.After(2 * time.Second):
		t.Fatal("Changed channel was not closed after commit")
	}
	page, err := stream.Read(ctx, "0", time.Time{})
	if err != nil || len(page.Events) != 1 {
		t.Fatalf("Read after commit = (%+v, %v), want one event", page, err)
	}
	raw := page.Events[0].Payload.(json.RawMessage)
	if !strings.Contains(string(raw), `"reason":"committed"`) {
		t.Errorf("committed event payload = %s", raw)
	}
	stream.Close()
	stream.Close()

	endingEnv := newTrainEventTestEnv(t)
	endingSvc := endingEnv.resolve(t, "acme/app")
	missing := trainEventTestSeed(t, endingEnv, endingSvc, "main",
		trainEventTestDraftForType("target_missing", storeTestBaseTime, 0))[0]
	endingStream := openTrainEventStream(t, endingEnv, `{"project":"acme/app","target":"main"}`)
	endingChanged := endingStream.Changed()
	trainEventTestMarkInvalid(t, endingEnv, endingSvc, "main", true)
	page, err = endingStream.Read(ctx, "0", time.Time{})
	if err != nil || len(page.Events) != 1 || page.Events[0].ID != strconv.FormatInt(missing.ID, 10) || page.More {
		t.Fatalf("Read triggering ending = (%+v, %v), want one target_missing event", page, err)
	}
	select {
	case <-endingChanged:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("Changed channel did not close within 200ms after ending was observed")
	}
	select {
	case <-endingStream.Changed():
	default:
		t.Fatal("Changed after ending observation is not already closed")
	}
	if _, err := endingStream.Read(ctx, page.Cursor, time.Time{}); !errors.Is(err, events.ErrEnded) {
		t.Fatalf("Read after Changed closed = %v, want ErrEnded", err)
	}
}

// TestTrainEventProjectIsolation checks two projects with the same target names
// never read or wake each other's events.
func TestTrainEventProjectIsolation(t *testing.T) {
	first := trainEventTestProject(801, "acme/first")
	second := trainEventTestProject(802, "acme/second")
	env := newTrainEventTestEnv(t, first, second)
	svcFirst := env.resolve(t, first.Name)
	svcSecond := env.resolve(t, second.Name)
	if svcFirst.repoKey() != "project:801" || svcSecond.repoKey() != "project:802" {
		t.Fatalf("repo keys = %q/%q, want project:801/project:802", svcFirst.repoKey(), svcSecond.repoKey())
	}
	base := storeTestBaseTime
	firstA := trainEventTestSeed(t, env, svcFirst, "main", trainEventTestPaused(base, "a1"))[0]
	secondB := trainEventTestSeed(t, env, svcSecond, "main", trainEventTestPaused(base.Add(time.Minute), "b1"))[0]
	firstC := trainEventTestSeed(t, env, svcFirst, "main", trainEventTestPaused(base.Add(2*time.Minute), "a2"))[0]
	secondD := trainEventTestSeed(t, env, svcSecond, "main", trainEventTestPaused(base.Add(3*time.Minute), "b2"))[0]

	streamFirst := openTrainEventStream(t, env, trainEventTestArgs(first.Name, "main"))
	streamSecond := openTrainEventStream(t, env, trainEventTestArgs(second.Name, "main"))
	ctx := context.Background()

	pageFirst, err := streamFirst.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("first Read: %v", err)
	}
	if got, want := trainEventTestPageIDs(t, pageFirst), []int64{firstA.ID, firstC.ID}; !slices.Equal(got, want) {
		t.Errorf("first project event ids = %v, want %v", got, want)
	}
	if pageFirst.Cursor != strconv.FormatInt(firstC.ID, 10) || pageFirst.More || pageFirst.Truncated {
		t.Errorf("first project page = cursor %q more=%v truncated=%v", pageFirst.Cursor, pageFirst.More, pageFirst.Truncated)
	}
	pageSecond, err := streamSecond.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("second Read: %v", err)
	}
	if got, want := trainEventTestPageIDs(t, pageSecond), []int64{secondB.ID, secondD.ID}; !slices.Equal(got, want) {
		t.Errorf("second project event ids = %v, want %v", got, want)
	}

	latestFirst, err := streamFirst.Latest(ctx)
	if err != nil || latestFirst != strconv.FormatInt(firstC.ID, 10) {
		t.Errorf("first Latest = (%q, %v), want %d", latestFirst, err, firstC.ID)
	}
	latestSecond, err := streamSecond.Latest(ctx)
	if err != nil || latestSecond != strconv.FormatInt(secondD.ID, 10) {
		t.Errorf("second Latest = (%q, %v), want %d", latestSecond, err, secondD.ID)
	}

	// The notBefore floor must only count this project's events.
	late := base.Add(time.Hour)
	floorFirst, err := streamFirst.Read(ctx, "0", late)
	if err != nil || !floorFirst.Truncated || len(floorFirst.Events) != 0 || floorFirst.Cursor != strconv.FormatInt(firstC.ID, 10) {
		t.Errorf("first notBefore floor = %+v, %v; want truncated cursor %d without second project id %d",
			floorFirst, err, firstC.ID, secondD.ID)
	}
	floorSecond, err := streamSecond.Read(ctx, "0", late)
	if err != nil || !floorSecond.Truncated || len(floorSecond.Events) != 0 || floorSecond.Cursor != strconv.FormatInt(secondD.ID, 10) {
		t.Errorf("second notBefore floor = %+v, %v; want truncated cursor %d", floorSecond, err, secondD.ID)
	}

	// A target registered in one project is not visible in the other.
	trainEventTestSeedTarget(t, env, svcFirst, "integ/only-first")
	onlyFirstStream := openTrainEventStream(t, env, trainEventTestArgs(first.Name, "integ~only-first"))
	if onlyFirstStream.target != "integ/only-first" {
		t.Errorf("first project decoded target = %q", onlyFirstStream.target)
	}
	if _, openErr := trainEventTestSource(env).Open(ctx, events.Caller{},
		json.RawMessage(trainEventTestArgs(second.Name, "integ~only-first"))); !errors.Is(openErr, events.ErrEnded) {
		t.Errorf("second project open of first-only target error = %v, want ErrEnded", openErr)
	}

	// Commits wake only their own project's subscriptions.
	signalFirst := streamFirst.Changed()
	signalSecond := streamSecond.Changed()
	secondNew := trainEventTestCommit(t, streamSecond.actor, trainEventTestPaused(base.Add(4*time.Minute), "b3"))
	select {
	case <-signalSecond:
	case <-time.After(2 * time.Second):
		t.Fatal("second project Changed did not close after its commit")
	}
	select {
	case <-signalFirst:
		t.Fatal("first project Changed woke for a second-project commit")
	case <-time.After(150 * time.Millisecond):
	}
	firstNew := trainEventTestCommit(t, streamFirst.actor, trainEventTestPaused(base.Add(5*time.Minute), "a3"))
	select {
	case <-signalFirst:
	case <-time.After(2 * time.Second):
		t.Fatal("first project Changed did not close after its commit")
	}
	afterFirst, err := streamFirst.Read(ctx, strconv.FormatInt(firstC.ID, 10), time.Time{})
	if err != nil {
		t.Fatalf("first Read after commits: %v", err)
	}
	if got, want := trainEventTestPageIDs(t, afterFirst), []int64{firstNew[0].ID}; !slices.Equal(got, want) {
		t.Errorf("first project new event ids = %v, want %v", got, want)
	}
	afterSecond, err := streamSecond.Read(ctx, strconv.FormatInt(secondD.ID, 10), time.Time{})
	if err != nil {
		t.Fatalf("second Read after commits: %v", err)
	}
	if got, want := trainEventTestPageIDs(t, afterSecond), []int64{secondNew[0].ID}; !slices.Equal(got, want) {
		t.Errorf("second project new event ids = %v, want %v", got, want)
	}

	// Cleanup in one project does not remove the other project's events.
	if deleteErr := svcFirst.store.deleteEventsThrough(env.db, svcFirst.repoKey(), "main", firstNew[0].ID); deleteErr != nil {
		t.Fatalf("cleanup first project events: %v", deleteErr)
	}
	secondRetained, err := svcSecond.store.eventsAfter(env.db, svcSecond.repoKey(), "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("reading second project events after first cleanup: %v", err)
	}
	if len(secondRetained) != 3 || secondRetained[2].ID != secondNew[0].ID {
		t.Errorf("second project retained events = %+v, want all three", secondRetained)
	}
}
