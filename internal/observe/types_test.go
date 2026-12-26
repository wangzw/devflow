package observe

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

func decodeJSONObject(t *testing.T, value any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("json.Marshal(%T): %v", value, err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("json.Unmarshal(%T): %v; JSON %s", value, err, encoded)
	}
	return decoded
}

func assertJSONKeys(t *testing.T, label string, got map[string]any, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s keys = %v, want %v", label, sortedKeys(got), want)
	}
	for _, key := range want {
		if _, ok := got[key]; !ok {
			t.Errorf("%s missing key %q; got %v", label, key, sortedKeys(got))
		}
	}
}

func sortedKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

type wireField struct {
	name      string
	required  bool
	nullable  bool
	omitempty bool
}

func assertWireFields(t *testing.T, value any, want []wireField) {
	t.Helper()
	typ := reflect.TypeOf(value)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	got := make([]wireField, 0, typ.NumField())
	for index := 0; index < typ.NumField(); index++ {
		field := typ.Field(index)
		if field.PkgPath != "" {
			continue
		}
		tag := field.Tag.Get("json")
		name, options, _ := strings.Cut(tag, ",")
		if name == "" || name == "-" {
			continue
		}
		got = append(got, wireField{
			name:      name,
			required:  field.Tag.Get("required") == "true",
			nullable:  field.Tag.Get("nullable") == "true",
			omitempty: strings.Contains(","+options+",", ",omitempty,"),
		})
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s wire fields = %+v, want %+v", typ.Name(), got, want)
	}
}

// TestObserveTypesSchemasAndJSONShapes checks the renamed schemas and media
// type, the wire field tags, and representative JSON shapes.
func TestObserveTypesSchemasAndJSONShapes(t *testing.T) {
	t.Parallel()

	if observeSchema != "devflow.observe/v1" {
		t.Errorf("observeSchema = %q", observeSchema)
	}
	if fleetViewSchema != "devflow.observe.fleet/v1" {
		t.Errorf("fleetViewSchema = %q", fleetViewSchema)
	}
	if trainViewSchema != "devflow.observe.train/v1" {
		t.Errorf("trainViewSchema = %q", trainViewSchema)
	}
	if observeChangesSchema != "devflow.observe.changes/v1" {
		t.Errorf("observeChangesSchema = %q", observeChangesSchema)
	}
	if observeReportSchema != "devflow.observe.report/v1" {
		t.Errorf("observeReportSchema = %q", observeReportSchema)
	}
	if observeEventSchema != "devflow.observe.event/v1" {
		t.Errorf("observeEventSchema = %q", observeEventSchema)
	}
	if observeEventSchemaVersionKey != "devflow.observe.event/v" {
		t.Errorf("observeEventSchemaVersionKey = %q", observeEventSchemaVersionKey)
	}
	if observeEventSchemaVersionKey+"1" != observeEventSchema {
		t.Errorf("event schema key + version = %q, want %q", observeEventSchemaVersionKey+"1", observeEventSchema)
	}
	if observeAcceptMediaType != "application/vnd.devflow.observe+json" {
		t.Errorf("observeAcceptMediaType = %q", observeAcceptMediaType)
	}
	if observeJSONMediaType != "application/json; charset=utf-8" {
		t.Errorf("observeJSONMediaType = %q", observeJSONMediaType)
	}
	if observeMetricsMediaType != "text/plain; version=0.0.4; charset=utf-8" {
		t.Errorf("observeMetricsMediaType = %q", observeMetricsMediaType)
	}
	if observeHeaderSchema != "X-Devflow-Observe-Schema" || observeHeaderCursor != "X-Devflow-Observe-Cursor" ||
		observeHeaderETag != "ETag" || observeHeaderCacheControl != "Cache-Control" ||
		observeCacheControlValue != "no-store" {
		t.Errorf("unexpected observe header constants")
	}
	for _, value := range []string{
		observeSchema, fleetViewSchema, trainViewSchema, observeChangesSchema,
		observeReportSchema, observeEventSchema, observeEventSchemaVersionKey, observeAcceptMediaType,
	} {
		if strings.Contains(strings.ToLower(value), "merge-train") {
			t.Errorf("schema/media value %q still contains merge-train", value)
		}
	}

	now := time.Date(2026, 2, 3, 4, 5, 6, 7, time.UTC)
	cursor := Cursor(42)
	if encoded, _ := json.Marshal(cursor); string(encoded) != "42" {
		t.Errorf("Cursor JSON = %s, want 42", encoded)
	}

	change := Change{
		Cursor:    42,
		Schema:    observeEventSchema,
		Type:      "segment_accepted",
		At:        now,
		Target:    "main",
		SegmentID: nil,
		Known:     true,
		Payload:   map[string]any{"schema_version": 1, "segment_id": 42},
	}
	changeJSON := decodeJSONObject(t, change)
	assertJSONKeys(t, "Change", changeJSON, []string{
		"cursor", "schema", "type", "at", "target", "segment_id", "known", "payload",
	})
	if changeJSON["segment_id"] != nil {
		t.Errorf("Change segment_id = %v, want null", changeJSON["segment_id"])
	}
	payload, payloadOK := changeJSON["payload"].(map[string]any)
	if !payloadOK {
		t.Fatalf("Change payload = %T, want object", changeJSON["payload"])
	}
	if _, ok := payload["schema_version"]; !ok {
		t.Errorf("Change payload keys = %v, want schema_version", payload)
	}
	if changeJSON["schema"] != "devflow.observe.event/v1" {
		t.Errorf("Change schema = %v", changeJSON["schema"])
	}
	if _, ok := changeJSON["project"]; ok {
		t.Error("Change JSON contains project body field")
	}

	page := ChangePage{
		Schema:          observeChangesSchema,
		Cursor:          3,
		NextCursor:      9,
		HasMore:         true,
		EventSchema:     nil,
		SupportedSchema: observeEventSchema,
		Events:          []Change{},
	}
	pageJSON := decodeJSONObject(t, page)
	assertJSONKeys(t, "ChangePage", pageJSON, []string{
		"schema", "cursor", "next_cursor", "has_more", "event_schema", "supported_schema",
		"unsupported_event_id", "events",
	})
	if events, ok := pageJSON["events"].([]any); !ok || len(events) != 0 {
		t.Errorf("ChangePage events = %#v, want empty array", pageJSON["events"])
	}
	if pageJSON["event_schema"] != nil || pageJSON["unsupported_event_id"] != nil {
		t.Errorf("ChangePage nullable fields = %v/%v, want null", pageJSON["event_schema"], pageJSON["unsupported_event_id"])
	}
	if pageJSON["supported_schema"] != "devflow.observe.event/v1" {
		t.Errorf("ChangePage supported_schema = %v", pageJSON["supported_schema"])
	}
	if _, ok := pageJSON["project"]; ok {
		t.Error("ChangePage JSON contains project body field")
	}

	trainView := TrainView{
		Schema:     trainViewSchema,
		Target:     "main",
		Cursor:     7,
		ObservedAt: now,
		Head:       "abc",
		NextBase:   "abc",
		Phase:      "unknown",
		Segments:   []SegmentView{},
		Breakage:   nil,
		Paused:     nil,
		Resources:  []ResourceView{},
	}
	viewJSON := decodeJSONObject(t, trainView)
	assertJSONKeys(t, "TrainView", viewJSON, []string{
		"schema", "target", "cursor", "observed_at", "head", "next_base", "phase",
		"segments", "breakage", "paused", "resources",
	})
	if viewJSON["schema"] != "devflow.observe.train/v1" {
		t.Errorf("TrainView schema = %v", viewJSON["schema"])
	}
	if viewJSON["phase"] != "unknown" {
		t.Errorf("TrainView phase = %v, want unknown", viewJSON["phase"])
	}
	if segments, ok := viewJSON["segments"].([]any); !ok || len(segments) != 0 {
		t.Errorf("TrainView segments = %#v, want empty array", viewJSON["segments"])
	}
	if resources, ok := viewJSON["resources"].([]any); !ok || len(resources) != 0 {
		t.Errorf("TrainView resources = %#v, want empty array", viewJSON["resources"])
	}
	if viewJSON["breakage"] != nil || viewJSON["paused"] != nil {
		t.Errorf("TrainView nullable fields = %v/%v, want null", viewJSON["breakage"], viewJSON["paused"])
	}
	if _, ok := viewJSON["project"]; ok {
		t.Error("TrainView JSON contains project body field")
	}

	segment := SegmentView{
		ID: 1, Position: 2, Kind: "segment", Branch: "b", Base: "a", Head: "b",
		State: "accepted", Phase: "queued", Tag: "t", RequestedBy: "r",
		AcceptedAt: now, AgeSeconds: 5, Blocker: BlockerView{Reason: "none"},
		Failure: json.RawMessage("null"),
	}
	segmentJSON := decodeJSONObject(t, segment)
	assertJSONKeys(t, "SegmentView", segmentJSON, []string{
		"id", "position", "kind", "branch", "base", "head", "state", "phase", "tag",
		"check_pr", "requested_by", "accepted_at", "age_seconds", "blocker", "failure",
	})
	if checkPR, ok := segmentJSON["check_pr"]; !ok || checkPR != nil {
		t.Errorf("SegmentView check_pr = %v (present %v), want null", checkPR, ok)
	}
	blockerJSON, blockerOK := segmentJSON["blocker"].(map[string]any)
	if !blockerOK {
		t.Fatalf("SegmentView blocker = %T", segmentJSON["blocker"])
	}
	assertJSONKeys(t, "BlockerView", blockerJSON, []string{"reason", "detail"})
	if blockerJSON["detail"] != nil {
		t.Errorf("BlockerView detail = %v, want null", blockerJSON["detail"])
	}
	if segmentJSON["failure"] != nil {
		t.Errorf("SegmentView failure = %v, want null", segmentJSON["failure"])
	}

	resource := ResourceView{Pool: "hosted", Kind: "hosted"}
	resourceJSON := decodeJSONObject(t, resource)
	assertJSONKeys(t, "ResourceView", resourceJSON, []string{
		"pool", "kind", "online", "busy", "pending", "max_concurrent_jobs", "in_progress", "available",
	})
	if resourceJSON["max_concurrent_jobs"] != nil || resourceJSON["available"] != nil {
		t.Errorf("ResourceView nullable fields = %v/%v, want null", resourceJSON["max_concurrent_jobs"], resourceJSON["available"])
	}

	fleet := FleetView{
		Schema: fleetViewSchema,
		Targets: []FleetEntry{{
			Target: "main",
			Source: "configured",
			Phase:  "unknown",
		}},
	}
	fleetJSON := decodeJSONObject(t, fleet)
	assertJSONKeys(t, "FleetView", fleetJSON, []string{"schema", "targets"})
	if fleetJSON["schema"] != "devflow.observe.fleet/v1" {
		t.Errorf("FleetView schema = %v", fleetJSON["schema"])
	}
	targets, targetsOK := fleetJSON["targets"].([]any)
	if !targetsOK || len(targets) != 1 {
		t.Fatalf("FleetView targets = %#v, want one entry", fleetJSON["targets"])
	}
	entryJSON, entryOK := targets[0].(map[string]any)
	if !entryOK {
		t.Fatalf("FleetEntry = %T", targets[0])
	}
	assertJSONKeys(t, "FleetEntry", entryJSON, []string{
		"target", "source", "phase", "cursor", "head", "next_base", "open_segments",
		"failed_segments", "broken", "paused", "observed_at",
	})
	if entryJSON["phase"] != "unknown" {
		t.Errorf("FleetEntry phase = %v, want unknown", entryJSON["phase"])
	}
	if _, ok := entryJSON["project"]; ok {
		t.Error("FleetEntry JSON contains project body field")
	}

	report := ReportView{
		Schema:  observeReportSchema,
		From:    now.Add(-time.Hour),
		To:      now,
		Targets: []TargetReport{},
		Total:   ReportTotals{VoidedByReason: map[string]int{}},
		Errors:  []ReportError{},
	}
	reportJSON := decodeJSONObject(t, report)
	assertJSONKeys(t, "ReportView", reportJSON, []string{"schema", "from", "to", "targets", "total", "errors"})
	if reportJSON["schema"] != "devflow.observe.report/v1" {
		t.Errorf("ReportView schema = %v", reportJSON["schema"])
	}
	if targets, ok := reportJSON["targets"].([]any); !ok || len(targets) != 0 {
		t.Errorf("ReportView targets = %#v, want empty array", reportJSON["targets"])
	}
	if errorsList, ok := reportJSON["errors"].([]any); !ok || len(errorsList) != 0 {
		t.Errorf("ReportView errors = %#v, want empty array", reportJSON["errors"])
	}
	totalsJSON, totalsOK := reportJSON["total"].(map[string]any)
	if !totalsOK {
		t.Fatalf("ReportView total = %T", reportJSON["total"])
	}
	assertJSONKeys(t, "ReportTotals", totalsJSON, []string{
		"landed", "voided_by_reason", "check_runs", "check_passed", "check_failed",
		"first_pass_numerator", "first_pass_denominator", "median_time_to_land_seconds",
		"open_breakages", "breakage_seconds", "retries", "urgent_inserts",
	})
	voidedByReason, voidedOK := totalsJSON["voided_by_reason"].(map[string]any)
	if !voidedOK || len(voidedByReason) != 0 {
		t.Errorf("ReportTotals voided_by_reason = %#v, want empty object", totalsJSON["voided_by_reason"])
	}
	if _, ok := totalsJSON["first_pass"]; ok {
		t.Error("ReportTotals first_pass present with nil pointer, want omitted")
	}

	targetReport := TargetReport{
		Target:      "main",
		Landed:      []reportLanded{},
		Voided:      []reportVoided{},
		Breakages:   []reportBreakage{},
		Performance: json.RawMessage("null"),
		HasMore:     json.RawMessage("null"),
	}
	targetReportJSON := decodeJSONObject(t, targetReport)
	assertJSONKeys(t, "TargetReport", targetReportJSON, []string{
		"target", "landed", "voided", "checks", "rates", "breakages", "retries",
		"urgent_inserts", "performance", "has_more",
	})
	ratesJSON, ratesOK := targetReportJSON["rates"].(map[string]any)
	if !ratesOK {
		t.Fatalf("TargetReport rates = %T", targetReportJSON["rates"])
	}
	assertJSONKeys(t, "reportRates", ratesJSON, []string{
		"first_pass_numerator", "first_pass_denominator", "median_time_to_land_seconds",
	})

	assertWireFields(t, Change{}, []wireField{
		{name: "cursor", required: true},
		{name: "schema", required: true},
		{name: "type", required: true},
		{name: "at", required: true},
		{name: "target", required: true},
		{name: "segment_id", required: true, nullable: true},
		{name: "known", required: true},
		{name: "payload", required: true},
	})
	assertWireFields(t, ChangePage{}, []wireField{
		{name: "schema", required: true},
		{name: "cursor", required: true},
		{name: "next_cursor", required: true},
		{name: "has_more", required: true},
		{name: "event_schema", required: true, nullable: true},
		{name: "supported_schema", required: true},
		{name: "unsupported_event_id", required: true, nullable: true},
		{name: "events", required: true},
	})
	assertWireFields(t, TrainView{}, []wireField{
		{name: "schema", required: true},
		{name: "target", required: true},
		{name: "cursor", required: true},
		{name: "observed_at", required: true},
		{name: "head", required: true},
		{name: "next_base", required: true},
		{name: "phase", required: true},
		{name: "segments", required: true},
		{name: "breakage", required: true, nullable: true},
		{name: "paused", required: true, nullable: true},
		{name: "resources", required: true},
	})
	assertWireFields(t, SegmentView{}, []wireField{
		{name: "id", required: true},
		{name: "position", required: true},
		{name: "kind", required: true},
		{name: "branch", required: true},
		{name: "base", required: true},
		{name: "head", required: true},
		{name: "state", required: true},
		{name: "phase", required: true},
		{name: "tag", required: true},
		{name: "check_pr", required: true, nullable: true},
		{name: "requested_by", required: true},
		{name: "accepted_at", required: true},
		{name: "age_seconds", required: true},
		{name: "blocker", required: true},
		{name: "failure", required: true},
	})
	assertWireFields(t, BlockerView{}, []wireField{
		{name: "reason", required: true},
		{name: "detail", required: true},
	})
	assertWireFields(t, ResourceView{}, []wireField{
		{name: "pool", required: true},
		{name: "kind", required: true},
		{name: "online", required: true},
		{name: "busy", required: true},
		{name: "pending", required: true},
		{name: "max_concurrent_jobs", required: true, nullable: true},
		{name: "in_progress", required: true},
		{name: "available", required: true, nullable: true},
	})
	assertWireFields(t, BreakageView{}, []wireField{
		{name: "since", required: true},
		{name: "failing", required: true},
		{name: "last_passed", required: true, nullable: true},
	})
	assertWireFields(t, PausedView{}, []wireField{
		{name: "since", required: true},
		{name: "reason", required: true},
	})
	assertWireFields(t, FleetView{}, []wireField{
		{name: "schema", required: true},
		{name: "targets", required: true},
	})
	assertWireFields(t, FleetEntry{}, []wireField{
		{name: "target", required: true},
		{name: "source", required: true},
		{name: "phase", required: true},
		{name: "cursor", required: true},
		{name: "head", required: true},
		{name: "next_base", required: true},
		{name: "open_segments", required: true},
		{name: "failed_segments", required: true},
		{name: "broken", required: true},
		{name: "paused", required: true},
		{name: "observed_at", required: true},
	})
	assertWireFields(t, ReportView{}, []wireField{
		{name: "schema", required: true},
		{name: "from", required: true},
		{name: "to", required: true},
		{name: "targets", required: true},
		{name: "total", required: true},
		{name: "errors", required: true},
	})
	assertWireFields(t, TargetReport{}, []wireField{
		{name: "target", required: true},
		{name: "landed", required: true},
		{name: "voided", required: true},
		{name: "checks", required: true},
		{name: "rates", required: true},
		{name: "breakages", required: true},
		{name: "retries", required: true},
		{name: "urgent_inserts", required: true},
		{name: "performance", required: true},
		{name: "has_more", required: true},
	})
	assertWireFields(t, ReportTotals{}, []wireField{
		{name: "landed", required: true},
		{name: "voided_by_reason", required: true},
		{name: "check_runs", required: true},
		{name: "check_passed", required: true},
		{name: "check_failed", required: true},
		{name: "first_pass", omitempty: true},
		{name: "first_pass_numerator", required: true},
		{name: "first_pass_denominator", required: true},
		{name: "median_time_to_land_seconds", required: true},
		{name: "open_breakages", required: true},
		{name: "breakage_seconds", required: true},
		{name: "retries", required: true},
		{name: "urgent_inserts", required: true},
	})
	assertWireFields(t, ReportError{}, []wireField{
		{name: "target", required: true},
		{name: "cause", required: true},
	})
	assertWireFields(t, reportLanded{}, []wireField{
		{name: "segment_id", required: true},
		{name: "tag", required: true},
		{name: "base", required: true},
		{name: "head", required: true},
		{name: "landed_at", required: true},
		{name: "duration_seconds", required: true},
		{name: "check_pr", required: true, nullable: true},
	})
	assertWireFields(t, reportVoided{}, []wireField{
		{name: "segment_id", required: true},
		{name: "tag", required: true},
		{name: "reason", required: true},
		{name: "reason_detail", required: true},
		{name: "voided_at", required: true},
	})
	assertWireFields(t, reportChecks{}, []wireField{
		{name: "runs", required: true},
		{name: "passed", required: true},
		{name: "failed", required: true},
		{name: "median_run_seconds", required: true},
	})
	assertWireFields(t, reportRates{}, []wireField{
		{name: "first_pass", omitempty: true},
		{name: "first_pass_numerator", required: true},
		{name: "first_pass_denominator", required: true},
		{name: "median_time_to_land_seconds", required: true},
	})
	assertWireFields(t, reportBreakage{}, []wireField{
		{name: "since", required: true},
		{name: "failing", required: true},
		{name: "closed_at", omitempty: true},
	})
}
