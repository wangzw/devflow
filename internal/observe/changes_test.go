package observe

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/train"
)

func requireChangesError(t *testing.T, err error, code apperr.Code) *apperr.Error {
	t.Helper()
	appErr := requireObserveAppErr(t, err, code)
	problem := apperr.Problem(appErr)
	if !apperr.InNamespace(problem.Type) {
		t.Errorf("problem type = %q, want urn:devflow: namespace", problem.Type)
	}
	if problem.Status != apperr.Status(code) {
		t.Errorf("problem status = %d, want %d", problem.Status, apperr.Status(code))
	}
	return appErr
}

func mustDecodeChangesRawEvent(t *testing.T, raw string) changesRawEvent {
	t.Helper()
	row, err := decodeChangesRawEvent(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("decodeChangesRawEvent(%s) error = %v", raw, err)
	}
	return row
}

func TestChangesParseCursorAndWait(t *testing.T) {
	t.Parallel()

	cursor, provided, err := parseCursor("", 9)
	if err != nil || provided || cursor != 9 {
		t.Errorf("parseCursor empty = (%d, %v, %v), want (9, false, nil)", cursor, provided, err)
	}
	for raw, want := range map[string]int64{"0": 0, "5": 5, "9": 9} {
		got, gotProvided, parseErr := parseCursor(raw, 9)
		if parseErr != nil || !gotProvided || got != want {
			t.Errorf("parseCursor(%q) = (%d, %v, %v), want (%d, true, nil)", raw, got, gotProvided, parseErr, want)
		}
	}
	cursorErrors := []struct {
		raw        string
		wantDetail string
	}{
		{raw: "-1", wantDetail: "non-negative"},
		{raw: "abc", wantDetail: "non-negative"},
		{raw: "10", wantDetail: "cursor is greater than the latest cursor 9"},
		{raw: "1.5", wantDetail: "non-negative"},
		{raw: "999999999999999999999", wantDetail: "non-negative"},
		{raw: "5?token=secret-token", wantDetail: "non-negative"},
	}
	for _, tc := range cursorErrors {
		got, gotProvided, parseErr := parseCursor(tc.raw, 9)
		if got != 0 || !gotProvided {
			t.Errorf("parseCursor(%q) = (%d, %v), want (0, true)", tc.raw, got, gotProvided)
		}
		appErr := requireChangesError(t, parseErr, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, tc.wantDetail) {
			t.Errorf("parseCursor(%q) detail = %q, want substring %q", tc.raw, appErr.Detail, tc.wantDetail)
		}
		if strings.Contains(appErr.Detail, "secret-token") {
			t.Errorf("parseCursor(%q) detail = %q, leaks sensitive text", tc.raw, appErr.Detail)
		}
	}

	for _, raw := range []string{"", "0"} {
		wait, waitErr := parseWait(raw)
		if waitErr != nil || wait != 0 {
			t.Errorf("parseWait(%q) = (%d, %v), want (0, nil)", raw, wait, waitErr)
		}
	}
	for raw, want := range map[string]int{"30": 30, "1": 1, "15": 15} {
		wait, waitErr := parseWait(raw)
		if waitErr != nil || wait != want {
			t.Errorf("parseWait(%q) = (%d, %v), want (%d, nil)", raw, wait, waitErr, want)
		}
	}
	for _, raw := range []string{"-1", "31", "abc", "1.5", "30?token=secret-token"} {
		wait, waitErr := parseWait(raw)
		if wait != 0 {
			t.Errorf("parseWait(%q) = %d, want 0", raw, wait)
		}
		appErr := requireChangesError(t, waitErr, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "0 to 30") {
			t.Errorf("parseWait(%q) detail = %q, want range hint", raw, appErr.Detail)
		}
		if strings.Contains(appErr.Detail, "secret-token") {
			t.Errorf("parseWait(%q) detail = %q, leaks sensitive text", raw, appErr.Detail)
		}
	}
}

func TestChangesDecodeEventAndSchemaVersion(t *testing.T) {
	t.Parallel()

	const validRaw = `{"id":7,"type":"run_started","at":"2026-03-04T05:06:07.123456789Z","segment_id":3,"schema_version":1,"run_id":9,"extra":{"nested":true}}`
	row, decodeErr := decodeChangesRawEvent(json.RawMessage(validRaw))
	if decodeErr != nil {
		t.Fatalf("decodeChangesRawEvent(valid) error = %v", decodeErr)
	}
	if row.cursor != 7 || row.eventType != "run_started" || !row.schemaOK || row.schemaMajor != 1 {
		t.Errorf("decoded row = cursor %d type %q schemaOK %v major %d, want 7 run_started true 1",
			row.cursor, row.eventType, row.schemaOK, row.schemaMajor)
	}
	if schema := row.eventSchema(); schema != nil {
		t.Errorf("eventSchema() for v1 = %q, want nil", *schema)
	}
	at, atErr := eventTime(row.fields)
	wantAt := time.Date(2026, 3, 4, 5, 6, 7, 123456789, time.UTC)
	if atErr != nil || !at.Equal(wantAt) {
		t.Errorf("eventTime(valid) = (%v, %v), want %v", at, atErr, wantAt)
	}
	segmentID, segmentErr := eventSegmentID(row.fields)
	if segmentErr != nil || segmentID == nil || *segmentID != 3 {
		t.Errorf("eventSegmentID(valid) = (%v, %v), want 3", segmentID, segmentErr)
	}

	schemaCases := []struct {
		name       string
		raw        string
		wantOK     bool
		wantMajor  int64
		wantSchema *string
	}{
		{name: "missing", raw: `{"id":1}`, wantOK: true, wantMajor: 1},
		{name: "one", raw: `{"id":1,"schema_version":1}`, wantOK: true, wantMajor: 1},
		{name: "one decimal", raw: `{"id":1,"schema_version":1.0}`},
		{name: "exponent", raw: `{"id":1,"schema_version":1e0}`},
		{name: "two", raw: `{"id":1,"schema_version":2}`, wantOK: true, wantMajor: 2, wantSchema: changesStringPtr("devflow.observe.event/v2")},
		{name: "seven", raw: `{"id":1,"schema_version":7}`, wantOK: true, wantMajor: 7, wantSchema: changesStringPtr("devflow.observe.event/v7")},
		{name: "zero", raw: `{"id":1,"schema_version":0}`},
		{name: "negative", raw: `{"id":1,"schema_version":-1}`},
		{name: "string", raw: `{"id":1,"schema_version":"2"}`},
		{name: "decimal", raw: `{"id":1,"schema_version":1.5}`},
		{name: "null", raw: `{"id":1,"schema_version":null}`},
	}
	for _, tc := range schemaCases {
		t.Run("schema/"+tc.name, func(t *testing.T) {
			got := mustDecodeChangesRawEvent(t, tc.raw)
			if got.schemaOK != tc.wantOK || got.schemaMajor != tc.wantMajor {
				t.Errorf("parseSchemaVersion(%s) = (%v, %d), want (%v, %d)",
					tc.raw, got.schemaOK, got.schemaMajor, tc.wantOK, tc.wantMajor)
			}
			gotSchema := got.eventSchema()
			if !reflect.DeepEqual(gotSchema, tc.wantSchema) {
				t.Errorf("eventSchema(%s) = %v, want %v", tc.raw, changesStringValue(gotSchema), changesStringValue(tc.wantSchema))
			}
		})
	}

	decodeCases := []struct {
		name string
		raw  string
	}{
		{name: "malformed", raw: `{"id":`},
		{name: "trailing", raw: `{"id":1}{"id":2}`},
		{name: "array", raw: `[]`},
		{name: "null", raw: `null`},
		{name: "string", raw: `"event"`},
		{name: "missing id", raw: `{"type":"run_started"}`},
		{name: "null id", raw: `{"id":null}`},
		{name: "string id", raw: `{"id":"secret-token"}`},
		{name: "fractional id", raw: `{"id":1.5}`},
		{name: "bool id", raw: `{"id":true}`},
		{name: "number type", raw: `{"id":1,"type":42}`},
		{name: "object type", raw: `{"id":1,"type":{"secret-token":true}}`},
	}
	for _, tc := range decodeCases {
		t.Run("decode/"+tc.name, func(t *testing.T) {
			_, err := decodeChangesRawEvent(json.RawMessage(tc.raw))
			appErr := requireChangesError(t, err, apperr.Internal)
			if appErr.Detail == "" {
				t.Errorf("decode error detail is empty")
			}
			if strings.Contains(appErr.Detail, "secret-token") || strings.Contains(appErr.Detail, "42") {
				t.Errorf("decode error detail = %q, leaks event content", appErr.Detail)
			}
		})
	}

	row = mustDecodeChangesRawEvent(t, `{"id":1,"type":null}`)
	if row.eventType != "" || !row.schemaOK || row.schemaMajor != 1 {
		t.Errorf("null type row = type %q schemaOK %v major %d, want empty true 1",
			row.eventType, row.schemaOK, row.schemaMajor)
	}
	row = mustDecodeChangesRawEvent(t, `{"id":1}`)
	if row.eventType != "" {
		t.Errorf("missing type = %q, want empty", row.eventType)
	}

	atCases := []struct {
		name    string
		raw     string
		want    time.Time
		wantErr bool
	}{
		{name: "missing", raw: `{"id":1}`, want: time.Time{}},
		{name: "null", raw: `{"id":1,"at":null}`, want: time.Time{}},
		{name: "rfc3339", raw: `{"id":1,"at":"2026-03-04T05:06:07Z"}`, want: time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)},
		{name: "offset", raw: `{"id":1,"at":"2026-03-04T13:06:07.5+08:00"}`, want: time.Date(2026, 3, 4, 5, 6, 7, 500000000, time.UTC)},
		{name: "number", raw: `{"id":1,"at":12}`, wantErr: true},
		{name: "invalid", raw: `{"id":1,"at":"secret-token"}`, wantErr: true},
	}
	for _, tc := range atCases {
		t.Run("at/"+tc.name, func(t *testing.T) {
			fields := mustDecodeChangesRawEvent(t, tc.raw).fields
			got, err := eventTime(fields)
			if tc.wantErr {
				appErr := requireChangesError(t, err, apperr.Internal)
				if strings.Contains(appErr.Detail, "secret-token") {
					t.Errorf("eventTime error detail = %q, leaks value", appErr.Detail)
				}
				return
			}
			if err != nil {
				t.Fatalf("eventTime() error = %v", err)
			}
			if !got.Equal(tc.want) {
				t.Errorf("eventTime() = %v, want %v", got, tc.want)
			}
		})
	}

	segmentCases := []struct {
		name    string
		raw     string
		want    *int64
		wantErr bool
	}{
		{name: "missing", raw: `{"id":1}`, want: nil},
		{name: "null", raw: `{"id":1,"segment_id":null}`, want: nil},
		{name: "zero", raw: `{"id":1,"segment_id":0}`, want: changesInt64Ptr(0)},
		{name: "positive", raw: `{"id":1,"segment_id":7}`, want: changesInt64Ptr(7)},
		{name: "fractional", raw: `{"id":1,"segment_id":1.5}`, wantErr: true},
		{name: "string", raw: `{"id":1,"segment_id":"secret-token"}`, wantErr: true},
		{name: "bool", raw: `{"id":1,"segment_id":false}`, wantErr: true},
	}
	for _, tc := range segmentCases {
		t.Run("segment/"+tc.name, func(t *testing.T) {
			fields := mustDecodeChangesRawEvent(t, tc.raw).fields
			got, err := eventSegmentID(fields)
			if tc.wantErr {
				appErr := requireChangesError(t, err, apperr.Internal)
				if strings.Contains(appErr.Detail, "secret-token") {
					t.Errorf("eventSegmentID error detail = %q, leaks value", appErr.Detail)
				}
				return
			}
			if err != nil {
				t.Fatalf("eventSegmentID() error = %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("eventSegmentID() = %v, want %v", changesInt64Value(got), changesInt64Value(tc.want))
			}
		})
	}

	integerCases := []struct {
		name  string
		value any
		want  int64
		ok    bool
	}{
		{name: "number int", value: json.Number("42"), want: 42, ok: true},
		{name: "number negative", value: json.Number("-3"), want: -3, ok: true},
		{name: "number exponent", value: json.Number("1e2"), want: 100, ok: true},
		{name: "number fractional", value: json.Number("1.5"), ok: false},
		{name: "number text", value: json.Number("abc"), ok: false},
		{name: "int", value: int(5), want: 5, ok: true},
		{name: "int64", value: int64(-6), want: -6, ok: true},
		{name: "float integral", value: float64(2.0), want: 2, ok: true},
		{name: "float fractional", value: float64(2.5), ok: false},
		{name: "float nan", value: math.NaN(), ok: false},
		{name: "float inf", value: math.Inf(1), ok: false},
		{name: "string", value: "5", ok: false},
		{name: "nil", value: nil, ok: false},
		{name: "bool", value: true, ok: false},
	}
	for _, tc := range integerCases {
		t.Run("integer/"+tc.name, func(t *testing.T) {
			got, ok := integerValue(tc.value)
			if ok != tc.ok || got != tc.want {
				t.Errorf("integerValue(%#v) = (%d, %v), want (%d, %v)", tc.value, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestChangesProjectEventsOrderingAndPayload(t *testing.T) {
	t.Parallel()

	const raw = `{"id":12,"type":"run_started","at":"2026-03-04T05:06:07Z","target":"other","segment_id":4,"schema_version":1,"run_id":9,"custom_field":{"k":"v"},"nested":[1,2]}`
	row := mustDecodeChangesRawEvent(t, raw)
	change, err := row.change("feature/x")
	if err != nil {
		t.Fatalf("change() error = %v", err)
	}
	wantAt := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if change.Cursor != 12 || change.Schema != observeEventSchema || change.Type != "run_started" ||
		!change.At.Equal(wantAt) || change.Target != "feature/x" || change.SegmentID == nil ||
		*change.SegmentID != 4 || !change.Known {
		t.Errorf("change() = %+v, want envelope for event 12 target feature/x", change)
	}
	for _, excluded := range []string{"id", "type", "at", "segment_id", "target"} {
		if _, exists := change.Payload[excluded]; exists {
			t.Errorf("payload contains excluded key %q", excluded)
		}
	}
	if change.Payload["schema_version"] != 1 {
		t.Errorf("payload schema_version = %#v, want 1", change.Payload["schema_version"])
	}
	if change.Payload["run_id"] != json.Number("9") {
		t.Errorf("payload run_id = %#v, want json.Number(9)", change.Payload["run_id"])
	}
	if !reflect.DeepEqual(change.Payload["custom_field"], map[string]any{"k": "v"}) {
		t.Errorf("payload custom_field = %#v, want kept unknown field", change.Payload["custom_field"])
	}
	if !reflect.DeepEqual(change.Payload["nested"], []any{json.Number("1"), json.Number("2")}) {
		t.Errorf("payload nested = %#v, want kept numeric array", change.Payload["nested"])
	}
	if len(change.Payload) != 4 {
		t.Errorf("payload keys = %v, want only schema_version, run_id, custom_field, nested", changesPayloadKeys(change.Payload))
	}

	row = mustDecodeChangesRawEvent(t, `{"id":1,"type":"future_event","foo":"bar"}`)
	change, err = row.change("main")
	if err != nil {
		t.Fatalf("change(future_event) error = %v", err)
	}
	if change.Known {
		t.Errorf("future_event Known = true, want false")
	}
	if change.Target != "main" || change.SegmentID != nil {
		t.Errorf("change(future_event) target = %q segment = %v, want main nil", change.Target, change.SegmentID)
	}
	wantPayload := map[string]any{"schema_version": 1, "foo": "bar"}
	if !reflect.DeepEqual(change.Payload, wantPayload) {
		t.Errorf("future_event payload = %#v, want %#v", change.Payload, wantPayload)
	}

	t1 := time.Date(2026, 3, 4, 1, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 3, 4, 2, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 3, 4, 3, 0, 0, 0, time.UTC)
	trainPage := train.EventsResponse{
		Events: []train.Event{
			{ID: 3, Type: "segment_landed", At: t3, Target: "main", SchemaVersion: 1,
				SegmentID: 103, Base: "base-3", Head: "head-3", LandedAt: t3, DurationSeconds: 42},
			{ID: 1, Type: "run_started", At: t1, Target: "main", SchemaVersion: 1,
				SegmentID: 101, RunID: 11, RunURL: "https://example.test/runs/11", Trigger: "initial", StartedAt: t1},
			{ID: 2, Type: "future_event", At: t2, Target: "main", SchemaVersion: 1, Reason: "x"},
			{ID: 1, Type: "run_finished", At: t1, Target: "main", SchemaVersion: 1,
				SegmentID: 101, RunID: 11, Verdict: "passed", Conclusion: "success"},
		},
	}
	page, delivered, incompatible, projectErr := projectEvents(context.Background(), "release/1", 0, 10, trainPage)
	if projectErr != nil {
		t.Fatalf("projectEvents() error = %v", projectErr)
	}
	if incompatible != nil {
		t.Errorf("incompatible = %+v, want nil", incompatible)
	}
	if page.Schema != observeChangesSchema || page.Cursor != 0 || page.NextCursor != 3 ||
		page.SupportedSchema != observeEventSchema || page.HasMore ||
		page.EventSchema != nil || page.UnsupportedEventID != nil {
		t.Errorf("page envelope = %+v, want schema changes/v1 cursor 0 next 3 has_more false", page)
	}
	wantTypes := []string{"run_started", "run_finished", "future_event", "segment_landed"}
	if !reflect.DeepEqual(delivered, wantTypes) {
		t.Errorf("delivered = %v, want %v", delivered, wantTypes)
	}
	wantCursors := []Cursor{1, 1, 2, 3}
	if len(page.Events) != len(wantCursors) {
		t.Fatalf("events len = %d, want %d", len(page.Events), len(wantCursors))
	}
	for index, change := range page.Events {
		if change.Cursor != wantCursors[index] || change.Type != wantTypes[index] {
			t.Errorf("event[%d] = cursor %d type %q, want %d %q",
				index, change.Cursor, change.Type, wantCursors[index], wantTypes[index])
		}
		if change.Schema != observeEventSchema || change.Target != "release/1" {
			t.Errorf("event[%d] schema/target = %q/%q, want event schema and request target", index, change.Schema, change.Target)
		}
		if change.Payload["schema_version"] != 1 {
			t.Errorf("event[%d] payload schema_version = %#v, want 1", index, change.Payload["schema_version"])
		}
		for _, excluded := range []string{"id", "type", "at", "segment_id", "target"} {
			if _, exists := change.Payload[excluded]; exists {
				t.Errorf("event[%d] payload contains excluded key %q", index, excluded)
			}
		}
	}
	if page.Events[2].Known {
		t.Errorf("future_event Known = true, want false")
	}
	if page.Events[2].SegmentID != nil {
		t.Errorf("future_event SegmentID = %v, want nil", *page.Events[2].SegmentID)
	}
	if page.Events[3].SegmentID == nil || *page.Events[3].SegmentID != 103 {
		t.Errorf("segment_landed SegmentID = %v, want 103", changesInt64Value(page.Events[3].SegmentID))
	}
	if !page.Events[3].At.Equal(t3) {
		t.Errorf("segment_landed At = %v, want %v", page.Events[3].At, t3)
	}
	if page.Events[3].Payload["duration_seconds"] != json.Number("42") {
		t.Errorf("segment_landed duration_seconds = %#v, want json.Number(42)", page.Events[3].Payload["duration_seconds"])
	}

	emptyPage, emptyDelivered, emptyIncompatible, emptyErr := projectEvents(
		context.Background(), "main", 7, 10, train.EventsResponse{})
	if emptyErr != nil || emptyIncompatible != nil {
		t.Fatalf("projectEvents(empty) = (%+v, %v, %v), want empty page", emptyPage, emptyIncompatible, emptyErr)
	}
	if emptyPage.Cursor != 7 || emptyPage.NextCursor != 7 || emptyPage.HasMore ||
		emptyPage.EventSchema != nil || emptyPage.UnsupportedEventID != nil ||
		emptyPage.Events == nil || len(emptyPage.Events) != 0 || len(emptyDelivered) != 0 {
		t.Errorf("empty page = %+v delivered %v, want cursor 7 next 7 empty events", emptyPage, emptyDelivered)
	}
	if !reflect.DeepEqual(emptyPage.SupportedSchema, observeEventSchema) {
		t.Errorf("empty page supported schema = %q, want %q", emptyPage.SupportedSchema, observeEventSchema)
	}
}

func TestChangesProjectEventsIncompatibleAndTruncation(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

	t.Run("incompatible stops page", func(t *testing.T) {
		trainPage := train.EventsResponse{Events: []train.Event{
			{ID: 1, Type: "run_started", At: at, Target: "main", SchemaVersion: 1, SegmentID: 1},
			{ID: 2, Type: "segment_landed", At: at, Target: "main", SchemaVersion: 2, SegmentID: 2},
			{ID: 3, Type: "run_finished", At: at, Target: "main", SchemaVersion: 1, SegmentID: 3},
		}}
		page, delivered, incompatible, err := projectEvents(context.Background(), "main", 0, 10, trainPage)
		if err != nil {
			t.Fatalf("projectEvents() error = %v", err)
		}
		if len(page.Events) != 1 || page.Events[0].Cursor != 1 {
			t.Fatalf("events = %+v, want only cursor 1", page.Events)
		}
		if page.Cursor != 0 || page.NextCursor != 1 || !page.HasMore {
			t.Errorf("page cursor/next/has_more = %d/%d/%v, want 0/1/true", page.Cursor, page.NextCursor, page.HasMore)
		}
		if page.UnsupportedEventID == nil || *page.UnsupportedEventID != 2 {
			t.Errorf("unsupported_event_id = %v, want 2", changesInt64Value(page.UnsupportedEventID))
		}
		if page.EventSchema == nil || *page.EventSchema != "devflow.observe.event/v2" {
			t.Errorf("event_schema = %v, want devflow.observe.event/v2", changesStringValue(page.EventSchema))
		}
		if !reflect.DeepEqual(delivered, []string{"run_started"}) {
			t.Errorf("delivered = %v, want [run_started]", delivered)
		}
		if incompatible == nil || incompatible.eventType != "segment_landed" {
			t.Errorf("incompatible = %+v, want segment_landed", incompatible)
		}
	})

	t.Run("incompatible first event", func(t *testing.T) {
		trainPage := train.EventsResponse{Events: []train.Event{
			{ID: 5, Type: "target_paused", At: at, Target: "main", SchemaVersion: 2},
		}}
		page, delivered, incompatible, err := projectEvents(context.Background(), "main", 4, 10, trainPage)
		if err != nil {
			t.Fatalf("projectEvents() error = %v", err)
		}
		if len(page.Events) != 0 || page.Events == nil {
			t.Errorf("events = %#v, want empty non-nil", page.Events)
		}
		if page.Cursor != 4 || page.NextCursor != 4 || !page.HasMore {
			t.Errorf("page cursor/next/has_more = %d/%d/%v, want 4/4/true", page.Cursor, page.NextCursor, page.HasMore)
		}
		if page.UnsupportedEventID == nil || *page.UnsupportedEventID != 5 {
			t.Errorf("unsupported_event_id = %v, want 5", changesInt64Value(page.UnsupportedEventID))
		}
		if page.EventSchema == nil || *page.EventSchema != "devflow.observe.event/v2" {
			t.Errorf("event_schema = %v, want devflow.observe.event/v2", changesStringValue(page.EventSchema))
		}
		if len(delivered) != 0 {
			t.Errorf("delivered = %v, want empty", delivered)
		}
		if incompatible == nil || incompatible.eventType != "target_paused" {
			t.Errorf("incompatible = %+v, want target_paused", incompatible)
		}
	})

	for _, version := range []int{0, -1} {
		t.Run("invalid schema version without major", func(t *testing.T) {
			trainPage := train.EventsResponse{Events: []train.Event{
				{ID: 5, Type: "run_started", At: at, Target: "main", SchemaVersion: version},
			}}
			page, _, incompatible, err := projectEvents(context.Background(), "main", 0, 10, trainPage)
			if err != nil {
				t.Fatalf("projectEvents() error = %v", err)
			}
			if page.EventSchema != nil {
				t.Errorf("event_schema = %q, want nil for schema_version %d", *page.EventSchema, version)
			}
			if page.UnsupportedEventID == nil || *page.UnsupportedEventID != 5 || !page.HasMore {
				t.Errorf("page unsupported/has_more = %v/%v, want 5/true",
					changesInt64Value(page.UnsupportedEventID), page.HasMore)
			}
			if incompatible == nil || incompatible.eventType != "run_started" {
				t.Errorf("incompatible = %+v, want run_started", incompatible)
			}
		})
	}

	t.Run("page size truncates", func(t *testing.T) {
		trainPage := train.EventsResponse{Events: []train.Event{
			{ID: 1, Type: "run_started", At: at, Target: "main", SchemaVersion: 1},
			{ID: 2, Type: "run_finished", At: at, Target: "main", SchemaVersion: 1},
			{ID: 3, Type: "segment_landed", At: at, Target: "main", SchemaVersion: 1},
		}}
		page, delivered, incompatible, err := projectEvents(context.Background(), "main", 0, 2, trainPage)
		if err != nil || incompatible != nil {
			t.Fatalf("projectEvents() = (%+v, %v, %v), want two events", page, incompatible, err)
		}
		if len(page.Events) != 2 || page.NextCursor != 2 || !page.HasMore {
			t.Errorf("page events/next/has_more = %d/%d/%v, want 2/2/true",
				len(page.Events), page.NextCursor, page.HasMore)
		}
		if page.UnsupportedEventID != nil || page.EventSchema != nil {
			t.Errorf("page unsupported/schema = %v/%v, want nil/nil",
				changesInt64Value(page.UnsupportedEventID), changesStringValue(page.EventSchema))
		}
		if !reflect.DeepEqual(delivered, []string{"run_started", "run_finished"}) {
			t.Errorf("delivered = %v, want [run_started run_finished]", delivered)
		}
	})

	t.Run("train page has more", func(t *testing.T) {
		trainPage := train.EventsResponse{
			Events: []train.Event{
				{ID: 1, Type: "run_started", At: at, Target: "main", SchemaVersion: 1},
			},
			HasMore: true,
		}
		page, _, _, err := projectEvents(context.Background(), "main", 0, 10, trainPage)
		if err != nil {
			t.Fatalf("projectEvents() error = %v", err)
		}
		if !page.HasMore || page.NextCursor != 1 || len(page.Events) != 1 {
			t.Errorf("page has_more/next/events = %v/%d/%d, want true/1/1", page.HasMore, page.NextCursor, len(page.Events))
		}
	})

	t.Run("exact page size is not truncated", func(t *testing.T) {
		trainPage := train.EventsResponse{Events: []train.Event{
			{ID: 1, Type: "run_started", At: at, Target: "main", SchemaVersion: 1},
			{ID: 2, Type: "run_finished", At: at, Target: "main", SchemaVersion: 1},
		}}
		page, _, _, err := projectEvents(context.Background(), "main", 0, 2, trainPage)
		if err != nil {
			t.Fatalf("projectEvents() error = %v", err)
		}
		if page.HasMore || page.NextCursor != 2 || len(page.Events) != 2 {
			t.Errorf("page has_more/next/events = %v/%d/%d, want false/2/2", page.HasMore, page.NextCursor, len(page.Events))
		}
	})

	t.Run("truncation hides later incompatible event", func(t *testing.T) {
		trainPage := train.EventsResponse{Events: []train.Event{
			{ID: 1, Type: "run_started", At: at, Target: "main", SchemaVersion: 1},
			{ID: 2, Type: "run_finished", At: at, Target: "main", SchemaVersion: 1},
			{ID: 3, Type: "segment_landed", At: at, Target: "main", SchemaVersion: 1},
			{ID: 4, Type: "target_paused", At: at, Target: "main", SchemaVersion: 2},
		}}
		page, delivered, incompatible, err := projectEvents(context.Background(), "main", 0, 2, trainPage)
		if err != nil {
			t.Fatalf("projectEvents() error = %v", err)
		}
		if len(page.Events) != 2 || page.NextCursor != 2 || !page.HasMore {
			t.Errorf("page events/next/has_more = %d/%d/%v, want 2/2/true",
				len(page.Events), page.NextCursor, page.HasMore)
		}
		if page.UnsupportedEventID != nil || page.EventSchema != nil || incompatible != nil {
			t.Errorf("unsupported/schema/incompatible = %v/%v/%+v, want nil",
				changesInt64Value(page.UnsupportedEventID), changesStringValue(page.EventSchema), incompatible)
		}
		if !reflect.DeepEqual(delivered, []string{"run_started", "run_finished"}) {
			t.Errorf("delivered = %v, want [run_started run_finished]", delivered)
		}
	})
}

func TestChangesEventTypesAndErrors(t *testing.T) {
	t.Parallel()

	if observeChangesSchema != "devflow.observe.changes/v1" {
		t.Errorf("observeChangesSchema = %q, want devflow.observe.changes/v1", observeChangesSchema)
	}
	if observeEventSchema != "devflow.observe.event/v1" {
		t.Errorf("observeEventSchema = %q, want devflow.observe.event/v1", observeEventSchema)
	}
	if observeEventSchemaVersionKey != "devflow.observe.event/v" {
		t.Errorf("observeEventSchemaVersionKey = %q, want devflow.observe.event/v", observeEventSchemaVersionKey)
	}

	known := []string{
		"segment_accepted",
		"segment_retry_requested",
		"run_started",
		"run_finished",
		"segment_failed",
		"segment_passed",
		"segment_voided",
		"segment_landed",
		"target_breakage_opened",
		"target_breakage_closed",
		"target_paused",
		"target_resumed",
		"target_changed_externally",
		"target_missing",
	}
	for _, eventType := range known {
		if !isKnownEventType(eventType) {
			t.Errorf("isKnownEventType(%q) = false, want true", eventType)
		}
	}
	unknown := []string{
		"",
		"unknown",
		"SEGMENT_ACCEPTED",
		"segment_accept",
		"target_breakage",
		" run_started",
		"target_missing_v2",
	}
	for _, eventType := range unknown {
		if isKnownEventType(eventType) {
			t.Errorf("isKnownEventType(%q) = true, want false", eventType)
		}
	}

	errorCases := []struct {
		name string
		raw  string
		at   bool
	}{
		{name: "malformed json", raw: `{"id":`},
		{name: "missing id", raw: `{"type":"run_started"}`},
		{name: "string id", raw: `{"id":"secret-token"}`},
		{name: "number type", raw: `{"id":1,"type":42}`},
		{name: "invalid at", raw: `{"id":1,"at":"secret-token"}`, at: true},
		{name: "invalid segment id", raw: `{"id":1,"segment_id":"secret-token"}`, at: true},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			row, decodeErr := decodeChangesRawEvent(json.RawMessage(tc.raw))
			var err error
			if decodeErr != nil {
				err = decodeErr
			} else if tc.at {
				_, changeErr := row.change("main")
				if changeErr != nil {
					err = changeErr
				}
			}
			appErr := requireChangesError(t, err, apperr.Internal)
			if appErr.Detail == "" {
				t.Errorf("error detail is empty")
			}
			if strings.Contains(appErr.Detail, "secret-token") {
				t.Errorf("error detail = %q, leaks sensitive value", appErr.Detail)
			}
			problem := apperr.Problem(appErr)
			if problem.Status != 500 || !apperr.InNamespace(problem.Type) {
				t.Errorf("problem = %+v, want urn:devflow internal 500", problem)
			}
		})
	}
}

func changesStringPtr(value string) *string {
	return &value
}

func changesStringValue(value *string) string {
	if value == nil {
		return "<nil>"
	}
	return *value
}

func changesInt64Ptr(value int64) *int64 {
	return &value
}

func changesInt64Value(value *int64) string {
	if value == nil {
		return "<nil>"
	}
	encoded, _ := json.Marshal(*value)
	return string(encoded)
}

func changesPayloadKeys(payload map[string]any) []string {
	keys := make([]string, 0, len(payload))
	for key := range payload {
		keys = append(keys, key)
	}
	return keys
}
