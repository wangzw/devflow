package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/metrics"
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
	trainPage := train.EventsPage{
		Events: []train.Event{
			{
				ID: 3, Type: "segment_landed", At: t3, Target: "main", SchemaVersion: 1,
				SegmentID: 103, Base: "base-3", Head: "head-3", LandedAt: t3, DurationSeconds: 42,
			},
			{
				ID: 1, Type: "run_started", At: t1, Target: "main", SchemaVersion: 1,
				SegmentID: 101, RunID: 11, RunURL: "https://example.test/runs/11", Trigger: "initial", StartedAt: t1,
			},
			{ID: 2, Type: "future_event", At: t2, Target: "main", SchemaVersion: 1, Reason: "x"},
			{
				ID: 1, Type: "run_finished", At: t1, Target: "main", SchemaVersion: 1,
				SegmentID: 101, RunID: 11, Verdict: "passed", Conclusion: "success",
			},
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
		context.Background(), "main", 7, 10, train.EventsPage{})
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
		trainPage := train.EventsPage{Events: []train.Event{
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
		trainPage := train.EventsPage{Events: []train.Event{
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
			trainPage := train.EventsPage{Events: []train.Event{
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
		trainPage := train.EventsPage{Events: []train.Event{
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
		trainPage := train.EventsPage{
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
		trainPage := train.EventsPage{Events: []train.Event{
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
		trainPage := train.EventsPage{Events: []train.Event{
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
		"segment_blocked",
		"segment_landed",
		"target_breakage_opened",
		"target_breakage_closed",
		"target_paused",
		"target_resumed",
		"target_changed_externally",
		"target_missing",
		"target_capacity_available",
		"submit_window_claimed",
		"submit_window_granted",
		"submit_window_ended",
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

	t.Run("new event types keep zero value payload fields", func(t *testing.T) {
		at := time.Date(2026, 3, 4, 6, 7, 8, 0, time.UTC)
		page, delivered, incompatible, err := projectEvents(context.Background(), "main", 0, 10, train.EventsPage{
			Events: []train.Event{
				{ID: 1, Type: "segment_blocked", At: at, Target: "main", SchemaVersion: 1, SegmentID: 9},
				{ID: 2, Type: "target_capacity_available", At: at, Target: "main", SchemaVersion: 1},
			},
		})
		if err != nil || incompatible != nil {
			t.Fatalf("projectEvents() = (%+v, %v, %v), want two projected events", page, incompatible, err)
		}
		if len(page.Events) != 2 {
			t.Fatalf("events = %+v, want two events", page.Events)
		}
		if !reflect.DeepEqual(delivered, []string{"segment_blocked", "target_capacity_available"}) {
			t.Errorf("delivered = %v, want segment_blocked and target_capacity_available", delivered)
		}
		blocked := page.Events[0]
		if !blocked.Known || blocked.SegmentID == nil || *blocked.SegmentID != 9 {
			t.Errorf("segment_blocked = %+v, want known with segment_id 9", blocked)
		}
		wantBlocked := map[string]any{"schema_version": 1, "blocked_by": "", "detail": ""}
		if !reflect.DeepEqual(blocked.Payload, wantBlocked) {
			t.Errorf("segment_blocked payload = %#v, want %#v", blocked.Payload, wantBlocked)
		}
		capacity := page.Events[1]
		if !capacity.Known || capacity.SegmentID != nil {
			t.Errorf("target_capacity_available = %+v, want known with nil segment_id", capacity)
		}
		wantCapacity := map[string]any{
			"schema_version": 1,
			"open":           json.Number("0"),
			"capacity":       json.Number("0"),
		}
		if !reflect.DeepEqual(capacity.Payload, wantCapacity) {
			t.Errorf("target_capacity_available payload = %#v, want %#v", capacity.Payload, wantCapacity)
		}
		for _, change := range page.Events {
			for _, internal := range []string{"segment_branch", "segment_head", "segment_session_id", "actor_session_id", "window_session_id"} {
				if _, exists := change.Payload[internal]; exists {
					t.Errorf("%s payload leaks internal column %q", change.Type, internal)
				}
			}
		}
	})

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

type changesHandlerTestStatusCall struct {
	project string
	target  string
}

type changesHandlerTestEventsCall struct {
	project string
	request train.EventsQuery
	ctx     context.Context
}

type changesHandlerTestReader struct {
	mu sync.Mutex

	statusFn     func(context.Context, string, string) (train.StatusResponse, error)
	statusCursor int64
	eventsFn     func(context.Context, string, train.EventsQuery) (train.EventsPage, error)

	statusCalls []changesHandlerTestStatusCall
	eventsCalls []changesHandlerTestEventsCall
}

func (r *changesHandlerTestReader) StatusWithCursor(ctx context.Context, project, target string) (train.StatusResponse, int64, error) {
	r.mu.Lock()
	r.statusCalls = append(r.statusCalls, changesHandlerTestStatusCall{project: project, target: target})
	fn := r.statusFn
	cursor := r.statusCursor
	r.mu.Unlock()
	if fn == nil {
		return train.StatusResponse{Target: target}, cursor, nil
	}
	status, err := fn(ctx, project, target)
	if err != nil {
		return train.StatusResponse{}, 0, err
	}
	return status, cursor, nil
}

func (r *changesHandlerTestReader) Config(context.Context, string) (train.ConfigResponse, error) {
	return train.ConfigResponse{}, nil
}

func (r *changesHandlerTestReader) Report(context.Context, string, train.ReportRequest) (train.ReportResponse, error) {
	return train.ReportResponse{}, nil
}

func (r *changesHandlerTestReader) ReportWithAggregate(context.Context, string, train.ReportRequest) (train.ReportResponse, train.ReportAggregate, error) {
	return train.ReportResponse{}, train.ReportAggregate{VoidedByReason: map[string]int{}}, nil
}

func (r *changesHandlerTestReader) ReadEvents(ctx context.Context, project string, q train.EventsQuery) (train.EventsPage, error) {
	r.mu.Lock()
	r.eventsCalls = append(r.eventsCalls, changesHandlerTestEventsCall{project: project, request: q, ctx: ctx})
	fn := r.eventsFn
	r.mu.Unlock()
	if fn == nil {
		return train.EventsPage{}, nil
	}
	return fn(ctx, project, q)
}

func (r *changesHandlerTestReader) statusSnapshot() []changesHandlerTestStatusCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]changesHandlerTestStatusCall(nil), r.statusCalls...)
}

func (r *changesHandlerTestReader) eventsSnapshot() []changesHandlerTestEventsCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]changesHandlerTestEventsCall(nil), r.eventsCalls...)
}

type changesHandlerTestRequestCall struct {
	project string
	op      string
	status  int
}

type changesHandlerTestDeliveredCall struct {
	project   string
	eventType string
}

type changesHandlerTestIncompatibleCall struct {
	project   string
	target    string
	eventType string
}

type changesHandlerTestCounters struct {
	mu           sync.Mutex
	requests     []changesHandlerTestRequestCall
	delivered    []changesHandlerTestDeliveredCall
	incompatible []changesHandlerTestIncompatibleCall
}

func (c *changesHandlerTestCounters) addRequest(project, operation string, status int) {
	c.mu.Lock()
	c.requests = append(c.requests, changesHandlerTestRequestCall{project: project, op: operation, status: status})
	c.mu.Unlock()
}

func (c *changesHandlerTestCounters) addDelivered(project, eventType string) {
	c.mu.Lock()
	c.delivered = append(c.delivered, changesHandlerTestDeliveredCall{project: project, eventType: eventType})
	c.mu.Unlock()
}

func (c *changesHandlerTestCounters) addIncompatible(project, target, eventType string) {
	c.mu.Lock()
	c.incompatible = append(c.incompatible, changesHandlerTestIncompatibleCall{project: project, target: target, eventType: eventType})
	c.mu.Unlock()
}

func (c *changesHandlerTestCounters) snapshot() ([]changesHandlerTestDeliveredCall, []changesHandlerTestIncompatibleCall) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]changesHandlerTestDeliveredCall(nil), c.delivered...),
		append([]changesHandlerTestIncompatibleCall(nil), c.incompatible...)
}

func changesHandlerTestNewEngine(reader trainReader, counters counterRecorder, pageSize int,
	now func() time.Time, logger *slog.Logger,
) *gin.Engine {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	cfg := defaultConfig()
	cfg.Enabled = true
	if pageSize > 0 {
		cfg.PageSize = pageSize
	}
	h := &observeHandlers{
		cfg:    cfg,
		train:  reader,
		logger: logger,
		now:    now,
	}
	h.changes = newChangesService(reader, logger, counters, cfg.PageSize, now)
	return observeHandlersTestEngine(h)
}

func changesHandlerTestDo(engine *gin.Engine, path string, query url.Values,
	ctx context.Context, accept string,
) *httptest.ResponseRecorder {
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	req := httptest.NewRequest(http.MethodGet, target, nil).WithContext(ctx)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	return recorder
}

func changesHandlerTestDecodePage(t *testing.T, recorder *httptest.ResponseRecorder) ChangePage {
	t.Helper()
	var page ChangePage
	if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode ChangePage: %v; body=%s", err, recorder.Body.String())
	}
	return page
}

func changesHandlerTestLogEntries(t *testing.T, buf *bytes.Buffer, message string) []map[string]any {
	t.Helper()
	var entries []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		if entry["msg"] == message {
			entries = append(entries, entry)
		}
	}
	return entries
}

func changesHandlerTestSequenceClock(times ...time.Time) (func() time.Time, *int) {
	calls := 0
	return func() time.Time {
		index := calls
		calls++
		if index >= len(times) {
			return times[len(times)-1]
		}
		return times[index]
	}, &calls
}

// TestObserveChangesHandlerLatestCursorNoEvents checks project and Accept
// validation, Status error mapping and omitted-cursor pages that never call
// Events.
func TestObserveChangesHandlerLatestCursorNoEvents(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC)
	projectQuery := url.Values{"project": {"acme/app"}}
	changesPath := "/api/v1/observe/trains/main/changes"

	t.Run("project and accept validation", func(t *testing.T) {
		reader := &changesHandlerTestReader{}
		engine := changesHandlerTestNewEngine(reader, nil, 10, func() time.Time { return now }, nil)
		for _, query := range []url.Values{
			nil,
			{"project": {""}},
			{"project": {"bad"}},
			{"project": {"acme/"}},
			{"project": {"acme/a/b"}},
			{"project": {"   "}},
		} {
			rec := changesHandlerTestDo(engine, changesPath, query, nil, "")
			body := observeHandlersTestAssertProblem(t, rec, apperr.InvalidArgument, http.StatusBadRequest)
			if !strings.Contains(body.Detail, "owner/repo") && !strings.Contains(body.Detail, "project") {
				t.Errorf("detail = %q, want project owner/repo explanation", body.Detail)
			}
		}
		rec := changesHandlerTestDo(engine, changesPath, projectQuery, nil, observeAcceptMediaType+"; version=2")
		body := observeHandlersTestAssertProblem(t, rec, apperr.InvalidArgument, http.StatusBadRequest)
		if !strings.Contains(body.Detail, "unsupported observe API version") {
			t.Errorf("detail = %q, want unsupported observe API version", body.Detail)
		}
		if calls := reader.statusSnapshot(); len(calls) != 0 {
			t.Errorf("Status calls = %+v, want none", calls)
		}
		if calls := reader.eventsSnapshot(); len(calls) != 0 {
			t.Errorf("Events calls = %+v, want none", calls)
		}
	})

	t.Run("status errors map apperr", func(t *testing.T) {
		cases := []struct {
			name       string
			err        error
			wantCode   apperr.Code
			wantStatus int
		}{
			{
				name: "unknown project", err: apperr.New(apperr.UnknownProject, "project acme/app is not registered"),
				wantCode: apperr.UnknownProject, wantStatus: http.StatusNotFound,
			},
			{
				name: "unknown target", err: apperr.New(apperr.NotFound, "target is not registered"),
				wantCode: apperr.NotFound, wantStatus: http.StatusNotFound,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				reader := &changesHandlerTestReader{
					statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
						return train.StatusResponse{}, tc.err
					},
				}
				engine := changesHandlerTestNewEngine(reader, nil, 10, func() time.Time { return now }, nil)
				rec := changesHandlerTestDo(engine, changesPath, projectQuery, nil, "")
				observeHandlersTestAssertProblem(t, rec, tc.wantCode, tc.wantStatus)
				if calls := reader.eventsSnapshot(); len(calls) != 0 {
					t.Errorf("Events calls = %+v, want none", calls)
				}
			})
		}
	})

	t.Run("omitted cursor returns latest empty page without events", func(t *testing.T) {
		reader := &changesHandlerTestReader{
			statusFn: func(_ context.Context, project, target string) (train.StatusResponse, error) {
				if project != "acme/app" || target != "main" {
					t.Errorf("Status(%q, %q), want (acme/app, main)", project, target)
				}
				return train.StatusResponse{Target: target}, nil
			},
			statusCursor: 10,
		}
		engine := changesHandlerTestNewEngine(reader, nil, 10, func() time.Time { return now }, nil)
		query := url.Values{"project": {"acme/app"}, "wait": {"2"}}
		rec := changesHandlerTestDo(engine, changesPath, query, nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		observeHandlersTestAssertSuccessHeaders(t, rec)
		if got := rec.Header().Get(observeHeaderCursor); got != "10" {
			t.Errorf("%s = %q, want 10", observeHeaderCursor, got)
		}
		page := changesHandlerTestDecodePage(t, rec)
		want := ChangePage{
			Schema:             observeChangesSchema,
			Cursor:             10,
			NextCursor:         10,
			HasMore:            false,
			EventSchema:        nil,
			SupportedSchema:    observeEventSchema,
			UnsupportedEventID: nil,
			Events:             []Change{},
		}
		if !reflect.DeepEqual(page, want) {
			t.Errorf("ChangePage = %+v, want %+v", page, want)
		}
		var raw map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode raw page: %v", err)
		}
		if events, ok := raw["events"].([]any); !ok || len(events) != 0 {
			t.Errorf("events = %#v, want empty array", raw["events"])
		}
		if raw["event_schema"] != nil || raw["unsupported_event_id"] != nil {
			t.Errorf("nullable fields = %v/%v, want null", raw["event_schema"], raw["unsupported_event_id"])
		}
		if raw["supported_schema"] != observeEventSchema {
			t.Errorf("supported_schema = %v, want %q", raw["supported_schema"], observeEventSchema)
		}
		if calls := reader.eventsSnapshot(); len(calls) != 0 {
			t.Errorf("Events calls = %+v, want none", calls)
		}
		if calls := reader.statusSnapshot(); len(calls) != 1 || calls[0].project != "acme/app" || calls[0].target != "main" {
			t.Errorf("Status calls = %+v, want one acme/app main call", calls)
		}
	})

	t.Run("explicit cursor latest and wait boundaries forward to Events", func(t *testing.T) {
		cases := []struct {
			name       string
			cursor     string
			wait       string
			wantCursor Cursor
			wantSince  int64
			wantWait   int
		}{
			{name: "cursor_latest_wait_30", cursor: "10", wait: "30", wantCursor: 10, wantSince: 10, wantWait: 30},
			{name: "cursor_4_wait_0", cursor: "4", wait: "0", wantCursor: 4, wantSince: 4, wantWait: 0},
			{name: "cursor_0_default_wait", cursor: "0", wantCursor: 0, wantSince: 0, wantWait: 0},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				reader := &changesHandlerTestReader{
					statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
						return train.StatusResponse{Target: "main"}, nil
					},
					statusCursor: 10,
					eventsFn: func(context.Context, string, train.EventsQuery) (train.EventsPage, error) {
						return train.EventsPage{NextCursor: 10}, nil
					},
				}
				engine := changesHandlerTestNewEngine(reader, nil, 10, func() time.Time { return now }, nil)
				query := url.Values{"project": {"acme/app"}, "cursor": {tc.cursor}}
				if tc.wait != "" {
					query.Set("wait", tc.wait)
				}
				rec := changesHandlerTestDo(engine, changesPath, query, nil, "")
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
				}
				if got := rec.Header().Get(observeHeaderCursor); got != strconv.FormatInt(int64(tc.wantCursor), 10) {
					t.Errorf("%s = %q, want %d", observeHeaderCursor, got, tc.wantCursor)
				}
				page := changesHandlerTestDecodePage(t, rec)
				if page.Cursor != tc.wantCursor || page.NextCursor != tc.wantCursor || len(page.Events) != 0 {
					t.Errorf("page = %+v, want empty page at cursor %d", page, tc.wantCursor)
				}
				calls := reader.eventsSnapshot()
				if len(calls) != 1 {
					t.Fatalf("Events calls = %d, want 1", len(calls))
				}
				if calls[0].project != "acme/app" ||
					!changesEventsQueryMatches(calls[0].request, "main", tc.wantSince, time.Duration(tc.wantWait)*time.Second, 10) {
					t.Errorf("Events call = %+v, want project acme/app main since %d wait %ds limit 10",
						calls[0], tc.wantSince, tc.wantWait)
				}
			})
		}
	})

	t.Run("target tilde decoded", func(t *testing.T) {
		reader := &changesHandlerTestReader{
			statusFn: func(_ context.Context, project, target string) (train.StatusResponse, error) {
				if project != "acme/app" || target != "feature/foo" {
					t.Errorf("Status(%q, %q), want (acme/app, feature/foo)", project, target)
				}
				return train.StatusResponse{Target: target}, nil
			},
			statusCursor: 2,
		}
		engine := changesHandlerTestNewEngine(reader, nil, 10, func() time.Time { return now }, nil)
		rec := changesHandlerTestDo(engine, "/api/v1/observe/trains/feature~foo/changes", projectQuery, nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get(observeHeaderCursor); got != "2" {
			t.Errorf("%s = %q, want 2", observeHeaderCursor, got)
		}
		page := changesHandlerTestDecodePage(t, rec)
		if page.Cursor != 2 || page.NextCursor != 2 || len(page.Events) != 0 {
			t.Errorf("page = %+v, want empty cursor 2 page", page)
		}
	})

	t.Run("invalid cursor and wait", func(t *testing.T) {
		cases := []struct {
			name   string
			cursor string
			wait   string
		}{
			{"cursor_negative", "-1", ""},
			{"cursor_nonnumeric", "abc", ""},
			{"cursor_out_of_range", "11", ""},
			{"cursor_decimal", "1.5", ""},
			{"wait_negative", "", "-1"},
			{"wait_over_max", "", "31"},
			{"wait_nonnumeric", "", "abc"},
			{"wait_decimal", "", "1.5"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				reader := &changesHandlerTestReader{
					statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
						return train.StatusResponse{}, nil
					},
					statusCursor: 10,
				}
				engine := changesHandlerTestNewEngine(reader, nil, 10, func() time.Time { return now }, nil)
				query := url.Values{"project": {"acme/app"}}
				if tc.cursor != "" {
					query.Set("cursor", tc.cursor)
				}
				if tc.wait != "" {
					query.Set("wait", tc.wait)
				}
				rec := changesHandlerTestDo(engine, changesPath, query, nil, "")
				observeHandlersTestAssertProblem(t, rec, apperr.InvalidArgument, http.StatusBadRequest)
				if calls := reader.eventsSnapshot(); len(calls) != 0 {
					t.Errorf("Events calls = %+v, want none", calls)
				}
			})
		}
	})
}

// TestObserveChangesLongPollProjectionAndHeaders checks long-poll Events calls,
// event projection, truncation, incompatibility, headers, logs and per-project
// counters.
func TestObserveChangesLongPollProjectionAndHeaders(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC)
	changesPath := "/api/v1/observe/trains/main/changes"
	t1 := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)

	t.Run("sorted truncated page and projected events", func(t *testing.T) {
		reader := &changesHandlerTestReader{
			statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: "main"}, nil
			},
			statusCursor: 10,
			eventsFn: func(context.Context, string, train.EventsQuery) (train.EventsPage, error) {
				return train.EventsPage{
					Events: []train.Event{
						{
							ID: 7, Type: "segment_landed", At: t3, Target: "main", SchemaVersion: 1,
							SegmentID: 103, Base: "base-7", Head: "head-7", LandedAt: t3, DurationSeconds: 42,
						},
						{
							ID: 5, Type: "run_started", At: t1, Target: "main", SchemaVersion: 1,
							SegmentID: 101, RunID: 11, RunURL: "https://example.test/runs/11", Trigger: "initial", StartedAt: t1,
						},
						{ID: 6, Type: "future_event", At: t2, Target: "main", SchemaVersion: 1, Reason: "x"},
					},
					NextCursor: 7,
				}, nil
			},
		}
		counters := &changesHandlerTestCounters{}
		engine := changesHandlerTestNewEngine(reader, counters, 2, func() time.Time { return now }, nil)
		query := url.Values{"project": {"acme/app"}, "cursor": {"0"}, "wait": {"2"}}
		rec := changesHandlerTestDo(engine, changesPath, query, nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		observeHandlersTestAssertSuccessHeaders(t, rec)
		if got := rec.Header().Get(observeHeaderCursor); got != "6" {
			t.Errorf("%s = %q, want 6", observeHeaderCursor, got)
		}
		page := changesHandlerTestDecodePage(t, rec)
		if page.Schema != observeChangesSchema || page.Cursor != 0 || page.NextCursor != 6 ||
			!page.HasMore || page.SupportedSchema != observeEventSchema ||
			page.EventSchema != nil || page.UnsupportedEventID != nil {
			t.Errorf("page envelope = %+v, want changes/v1 cursor 0 next 6 has_more true", page)
		}
		if len(page.Events) != 2 || page.Events[0].Cursor != 5 || page.Events[0].Type != "run_started" ||
			page.Events[1].Cursor != 6 || page.Events[1].Type != "future_event" {
			t.Fatalf("events = %+v, want cursors 5 and 6 in ascending order", page.Events)
		}
		if !page.Events[0].Known || page.Events[0].Schema != observeEventSchema ||
			page.Events[0].Target != "main" || page.Events[0].SegmentID == nil ||
			*page.Events[0].SegmentID != 101 || !page.Events[0].At.Equal(t1) {
			t.Errorf("first event = %+v, want projected run_started for target main", page.Events[0])
		}
		if page.Events[1].Known {
			t.Errorf("future_event Known = true, want false")
		}
		for index, event := range page.Events {
			for _, excluded := range []string{"id", "type", "at", "segment_id", "target"} {
				if _, exists := event.Payload[excluded]; exists {
					t.Errorf("event[%d] payload contains excluded key %q", index, excluded)
				}
			}
			if event.Payload["schema_version"] != float64(1) {
				t.Errorf("event[%d] payload schema_version = %#v, want 1", index, event.Payload["schema_version"])
			}
		}
		calls := reader.eventsSnapshot()
		if len(calls) != 1 {
			t.Fatalf("Events calls = %d, want 1", len(calls))
		}
		if calls[0].project != "acme/app" {
			t.Errorf("Events project = %q, want acme/app", calls[0].project)
		}
		if !changesEventsQueryMatches(calls[0].request, "main", 0, 2*time.Second, 2) {
			t.Errorf("Events request = %+v, want main since 0 wait 2s limit 2", calls[0].request)
		}
		delivered, incompatible := counters.snapshot()
		wantDelivered := []changesHandlerTestDeliveredCall{
			{project: "acme/app", eventType: "run_started"},
			{project: "acme/app", eventType: "future_event"},
		}
		if !reflect.DeepEqual(delivered, wantDelivered) {
			t.Errorf("delivered counters = %+v, want %+v", delivered, wantDelivered)
		}
		if len(incompatible) != 0 {
			t.Errorf("incompatible counters = %+v, want none", incompatible)
		}
	})

	t.Run("train has_more merges into page", func(t *testing.T) {
		reader := &changesHandlerTestReader{
			statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: "main"}, nil
			},
			statusCursor: 5,
			eventsFn: func(context.Context, string, train.EventsQuery) (train.EventsPage, error) {
				return train.EventsPage{
					Events: []train.Event{
						{ID: 2, Type: "segment_accepted", At: t2, Target: "main", SchemaVersion: 1, SegmentID: 2},
					},
					NextCursor: 2,
					HasMore:    true,
				}, nil
			},
		}
		engine := changesHandlerTestNewEngine(reader, nil, 10, func() time.Time { return now }, nil)
		query := url.Values{"project": {"acme/app"}, "cursor": {"1"}}
		rec := changesHandlerTestDo(engine, changesPath, query, nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		page := changesHandlerTestDecodePage(t, rec)
		if !page.HasMore || page.Cursor != 1 || page.NextCursor != 2 || len(page.Events) != 1 {
			t.Errorf("page = %+v, want has_more true cursor 1 next 2 one event", page)
		}
		if got := rec.Header().Get(observeHeaderCursor); got != "2" {
			t.Errorf("%s = %q, want 2", observeHeaderCursor, got)
		}
		calls := reader.eventsSnapshot()
		if len(calls) != 1 || calls[0].request.Wait != 0 || calls[0].request.Limit != 10 {
			t.Errorf("Events calls = %+v, want one with wait 0 limit 10", calls)
		}
	})

	t.Run("incompatible stops page logs and counts", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
		reader := &changesHandlerTestReader{
			statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: "main"}, nil
			},
			statusCursor: 5,
			eventsFn: func(context.Context, string, train.EventsQuery) (train.EventsPage, error) {
				return train.EventsPage{
					Events: []train.Event{
						{ID: 2, Type: "segment_passed", At: t2, Target: "main", SchemaVersion: 1, SegmentID: 2},
						{ID: 3, Type: "run_future", At: t3, Target: "main", SchemaVersion: 2, SegmentID: 3},
						{ID: 4, Type: "run_finished", At: t3, Target: "main", SchemaVersion: 1, SegmentID: 4},
					},
					NextCursor: 4,
				}, nil
			},
		}
		counters := &changesHandlerTestCounters{}
		engine := changesHandlerTestNewEngine(reader, counters, 10, func() time.Time { return now }, logger)
		query := url.Values{"project": {"acme/app"}, "cursor": {"1"}}
		rec := changesHandlerTestDo(engine, changesPath, query, nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get(observeHeaderCursor); got != "2" {
			t.Errorf("%s = %q, want 2", observeHeaderCursor, got)
		}
		page := changesHandlerTestDecodePage(t, rec)
		if len(page.Events) != 1 || page.Events[0].Cursor != 2 || page.Events[0].Type != "segment_passed" {
			t.Fatalf("events = %+v, want only segment_passed cursor 2", page.Events)
		}
		if page.Cursor != 1 || page.NextCursor != 2 || !page.HasMore ||
			page.UnsupportedEventID == nil || *page.UnsupportedEventID != 3 ||
			page.EventSchema == nil || *page.EventSchema != "devflow.observe.event/v2" ||
			page.SupportedSchema != observeEventSchema {
			t.Errorf("page = %+v, want unsupported event 3 schema v2 has_more true", page)
		}
		delivered, incompatible := counters.snapshot()
		if !reflect.DeepEqual(delivered, []changesHandlerTestDeliveredCall{{project: "acme/app", eventType: "segment_passed"}}) {
			t.Errorf("delivered counters = %+v", delivered)
		}
		if !reflect.DeepEqual(incompatible, []changesHandlerTestIncompatibleCall{{project: "acme/app", target: "main", eventType: "run_future"}}) {
			t.Errorf("incompatible counters = %+v", incompatible)
		}
		warnings := changesHandlerTestLogEntries(t, &logBuf, "observe.schema_incompatible")
		if len(warnings) != 1 {
			t.Fatalf("schema_incompatible warnings = %v, want 1", warnings)
		}
		warning := warnings[0]
		if warning["level"] != "WARN" || warning["target"] != "main" ||
			warning["event_type"] != "run_future" ||
			warning["event_schema"] != "devflow.observe.event/v2" ||
			warning["cursor"] != float64(1) {
			t.Errorf("schema_incompatible warning = %v", warning)
		}
		if logs := changesHandlerTestLogEntries(t, &logBuf, "observe.train_read_failed"); len(logs) != 0 {
			t.Errorf("unexpected train_read_failed logs = %v", logs)
		}
	})

	t.Run("two projects stay isolated", func(t *testing.T) {
		reader := &changesHandlerTestReader{
			statusFn: func(_ context.Context, project, target string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: target}, nil
			},
			statusCursor: 5,
			eventsFn: func(_ context.Context, project string, q train.EventsQuery) (train.EventsPage, error) {
				return train.EventsPage{
					Events: []train.Event{
						{ID: 1, Type: "segment_accepted", At: t1, Target: q.Target, SchemaVersion: 1, SegmentID: 1},
					},
					NextCursor: 1,
				}, nil
			},
		}
		counters := &changesHandlerTestCounters{}
		engine := changesHandlerTestNewEngine(reader, counters, 10, func() time.Time { return now }, nil)
		for _, project := range []string{"acme/a", "acme/b"} {
			query := url.Values{"project": {project}, "cursor": {"0"}}
			rec := changesHandlerTestDo(engine, "/api/v1/observe/trains/feature~x/changes", query, nil, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("%s status = %d, want 200: %s", project, rec.Code, rec.Body.String())
			}
			page := changesHandlerTestDecodePage(t, rec)
			if len(page.Events) != 1 || page.Events[0].Target != "feature/x" ||
				page.Events[0].Payload["schema_version"] != float64(1) {
				t.Errorf("%s page = %+v, want event for target feature/x", project, page)
			}
		}
		calls := reader.eventsSnapshot()
		if len(calls) != 2 || calls[0].project != "acme/a" || calls[1].project != "acme/b" ||
			calls[0].request.Target != "feature/x" || calls[1].request.Target != "feature/x" {
			t.Errorf("Events calls = %+v, want acme/a then acme/b for feature/x", calls)
		}
		delivered, _ := counters.snapshot()
		want := []changesHandlerTestDeliveredCall{
			{project: "acme/a", eventType: "segment_accepted"},
			{project: "acme/b", eventType: "segment_accepted"},
		}
		if !reflect.DeepEqual(delivered, want) {
			t.Errorf("delivered counters = %+v, want %+v", delivered, want)
		}
	})
}

// TestObserveChangesCancelAndErrorMapping checks caller cancellation pages,
// apperr mapping for Status and Events failures, and sanitized read logs.
func TestObserveChangesCancelAndErrorMapping(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC)
	changesPath := "/api/v1/observe/trains/main/changes"

	assertEmptyCanceledPage := func(t *testing.T, rec *httptest.ResponseRecorder, wantCursor Cursor) {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		observeHandlersTestAssertSuccessHeaders(t, rec)
		if got := rec.Header().Get(observeHeaderCursor); got != changesJSONCursor(wantCursor) {
			t.Errorf("%s = %q, want %s", observeHeaderCursor, got, changesJSONCursor(wantCursor))
		}
		page := changesHandlerTestDecodePage(t, rec)
		want := ChangePage{
			Schema:          observeChangesSchema,
			Cursor:          wantCursor,
			NextCursor:      wantCursor,
			SupportedSchema: observeEventSchema,
			Events:          []Change{},
		}
		if !reflect.DeepEqual(page, want) {
			t.Errorf("canceled page = %+v, want %+v", page, want)
		}
	}

	t.Run("status canceled returns empty page with request cursor", func(t *testing.T) {
		for _, tc := range []struct {
			cursor     string
			wantCursor Cursor
		}{
			{cursor: "4", wantCursor: 4},
			{cursor: "", wantCursor: 0},
			{cursor: "abc", wantCursor: 0},
		} {
			var logBuf bytes.Buffer
			reader := &changesHandlerTestReader{
				statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
					return train.StatusResponse{}, context.Canceled
				},
			}
			engine := changesHandlerTestNewEngine(reader, nil, 10, func() time.Time { return now },
				slog.New(slog.NewJSONHandler(&logBuf, nil)))
			query := url.Values{"project": {"acme/app"}}
			if tc.cursor != "" {
				query.Set("cursor", tc.cursor)
			}
			rec := changesHandlerTestDo(engine, changesPath, query, nil, "")
			assertEmptyCanceledPage(t, rec, tc.wantCursor)
			if calls := reader.eventsSnapshot(); len(calls) != 0 {
				t.Errorf("Events calls = %+v, want none", calls)
			}
			if logs := changesHandlerTestLogEntries(t, &logBuf, "observe.train_read_failed"); len(logs) != 0 {
				t.Errorf("canceled request logged read failure: %v", logs)
			}
		}
	})

	t.Run("request canceled before status", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		reader := &changesHandlerTestReader{
			statusFn: func(ctx context.Context, _, _ string) (train.StatusResponse, error) {
				return train.StatusResponse{}, ctx.Err()
			},
		}
		engine := changesHandlerTestNewEngine(reader, nil, 10, func() time.Time { return now }, nil)
		query := url.Values{"project": {"acme/app"}, "cursor": {"3"}}
		rec := changesHandlerTestDo(engine, changesPath, query, ctx, "")
		assertEmptyCanceledPage(t, rec, 3)
	})

	t.Run("events canceled returns empty page with base cursor", func(t *testing.T) {
		reader := &changesHandlerTestReader{
			statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: "main"}, nil
			},
			statusCursor: 10,
			eventsFn: func(context.Context, string, train.EventsQuery) (train.EventsPage, error) {
				return train.EventsPage{}, context.Canceled
			},
		}
		engine := changesHandlerTestNewEngine(reader, nil, 10, func() time.Time { return now }, nil)
		query := url.Values{"project": {"acme/app"}, "cursor": {"4"}, "wait": {"2"}}
		rec := changesHandlerTestDo(engine, changesPath, query, nil, "")
		assertEmptyCanceledPage(t, rec, 4)
	})

	t.Run("request canceled during events", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		reader := &changesHandlerTestReader{
			statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: "main"}, nil
			},
			statusCursor: 10,
			eventsFn: func(ctx context.Context, _ string, _ train.EventsQuery) (train.EventsPage, error) {
				cancel()
				return train.EventsPage{}, ctx.Err()
			},
		}
		engine := changesHandlerTestNewEngine(reader, nil, 10, func() time.Time { return now }, nil)
		query := url.Values{"project": {"acme/app"}, "cursor": {"4"}, "wait": {"2"}}
		rec := changesHandlerTestDo(engine, changesPath, query, ctx, "")
		assertEmptyCanceledPage(t, rec, 4)
	})

	t.Run("errors map apperr and log redacted", func(t *testing.T) {
		cases := []struct {
			name         string
			stage        string
			err          error
			wantCode     apperr.Code
			wantStatus   int
			forbidden    []string
			forbiddenLog []string
		}{
			{
				name: "status_not_found", stage: "status",
				err:      apperr.New(apperr.NotFound, "target is not registered"),
				wantCode: apperr.NotFound, wantStatus: http.StatusNotFound,
			},
			{
				name: "status_unknown_project", stage: "status",
				err:      apperr.New(apperr.UnknownProject, "project acme/app is not registered"),
				wantCode: apperr.UnknownProject, wantStatus: http.StatusNotFound,
			},
			{
				name: "status_external_unavailable", stage: "status",
				err:      apperr.New(apperr.ExternalUnavailable, "train dependency is unavailable"),
				wantCode: apperr.ExternalUnavailable, wantStatus: http.StatusBadGateway,
			},
			{
				name: "status_deadline_exceeded", stage: "status",
				err:      context.DeadlineExceeded,
				wantCode: apperr.ExternalUnavailable, wantStatus: http.StatusBadGateway,
			},
			{
				name: "status_legacy_dependency", stage: "status",
				err: collectTestLegacyProblem{
					status:      http.StatusBadGateway,
					problemType: observeTestProblemPrefix + "dependency-unavailable",
					detail:      "fetch https://alice:secret@example.test/api?token=abc Authorization: Bearer tok123 failed",
				},
				wantCode:   apperr.ExternalUnavailable,
				wantStatus: http.StatusBadGateway,
				forbidden:  []string{"alice", "secret@", "token=abc", "tok123"},
			},
			{
				name: "status_legacy_stopping", stage: "status",
				err: collectTestLegacyProblem{
					status:      http.StatusServiceUnavailable,
					problemType: observeTestProblemPrefix + "stopping",
					detail:      "train is stopping",
				},
				wantCode:   apperr.Stopping,
				wantStatus: http.StatusServiceUnavailable,
			},
			{
				name: "status_plain_error", stage: "status",
				err:          errors.New("dial tcp 127.0.0.1:1 with password=secret-token"),
				wantCode:     apperr.Internal,
				wantStatus:   http.StatusInternalServerError,
				forbidden:    []string{"secret-token", "127.0.0.1"},
				forbiddenLog: []string{"secret-token"},
			},
			{
				name: "events_external_unavailable", stage: "events",
				err:      apperr.New(apperr.ExternalUnavailable, "train dependency is unavailable"),
				wantCode: apperr.ExternalUnavailable, wantStatus: http.StatusBadGateway,
			},
			{
				name: "events_deadline_exceeded", stage: "events",
				err:      context.DeadlineExceeded,
				wantCode: apperr.ExternalUnavailable, wantStatus: http.StatusBadGateway,
			},
			{
				name: "events_legacy_dependency", stage: "events",
				err: collectTestLegacyProblem{
					status:      http.StatusBadGateway,
					problemType: observeTestProblemPrefix + "dependency-unavailable",
					detail:      "fetch https://alice:secret@example.test/api?token=abc Authorization: Bearer tok123 failed",
				},
				wantCode:   apperr.ExternalUnavailable,
				wantStatus: http.StatusBadGateway,
				forbidden:  []string{"alice", "secret@", "token=abc", "tok123"},
			},
			{
				name: "events_plain_error", stage: "events",
				err:          errors.New("dial tcp 127.0.0.1:1 with password=secret-token"),
				wantCode:     apperr.Internal,
				wantStatus:   http.StatusInternalServerError,
				forbidden:    []string{"secret-token", "127.0.0.1"},
				forbiddenLog: []string{"secret-token"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var logBuf bytes.Buffer
				reader := &changesHandlerTestReader{
					statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
						if tc.stage == "status" {
							return train.StatusResponse{}, tc.err
						}
						return train.StatusResponse{Target: "main"}, nil
					},
					statusCursor: 10,
					eventsFn: func(context.Context, string, train.EventsQuery) (train.EventsPage, error) {
						return train.EventsPage{}, tc.err
					},
				}
				engine := changesHandlerTestNewEngine(reader, nil, 10, func() time.Time { return now },
					slog.New(slog.NewJSONHandler(&logBuf, nil)))
				query := url.Values{"project": {"acme/app"}}
				if tc.stage == "events" {
					query.Set("cursor", "4")
				}
				rec := changesHandlerTestDo(engine, changesPath, query, nil, "")
				observeHandlersTestAssertProblem(t, rec, tc.wantCode, tc.wantStatus)
				raw := rec.Body.String()
				for _, secret := range tc.forbidden {
					if strings.Contains(raw, secret) {
						t.Errorf("problem body leaked %q: %s", secret, raw)
					}
				}
				if tc.stage == "status" {
					if calls := reader.eventsSnapshot(); len(calls) != 0 {
						t.Errorf("Events calls = %+v, want none", calls)
					}
				} else if calls := reader.eventsSnapshot(); len(calls) != 1 {
					t.Errorf("Events calls = %d, want 1", len(calls))
				}
				logs := changesHandlerTestLogEntries(t, &logBuf, "observe.train_read_failed")
				if len(logs) != 1 {
					t.Fatalf("observe.train_read_failed logs = %v, want 1", logs)
				}
				entry := logs[0]
				if entry["operation"] != "observe.changes" || entry["project"] != "acme/app" || entry["target"] != "main" {
					t.Errorf("log entry = %+v, want observe.changes/acme/app/main", entry)
				}
				cause, _ := entry["cause"].(string)
				if cause == "" {
					t.Errorf("log cause is empty")
				}
				logForbidden := tc.forbiddenLog
				if logForbidden == nil {
					logForbidden = tc.forbidden
				}
				for _, secret := range logForbidden {
					if strings.Contains(cause, secret) {
						t.Errorf("log cause leaked %q: %q", secret, cause)
					}
				}
				if strings.Contains(tc.name, "legacy_dependency") && !strings.Contains(cause, "[redacted]") {
					t.Errorf("log cause = %q, want redacted credentials", cause)
				}
			})
		}
	})
}

func changesJSONCursor(cursor Cursor) string {
	encoded, _ := json.Marshal(cursor)
	return string(encoded)
}

func changesEventsQueryMatches(got train.EventsQuery, target string, since int64, wait time.Duration, limit int) bool {
	return got.Target == target && got.Since != nil && *got.Since == since &&
		got.Wait == wait && got.Limit == limit && got.Until == nil
}

// TestObserveChangesWaitMeterMaskingAndCounting checks the handler masks the
// downstream WaitMeter, measures long-poll wait once from its clock and only
// accumulates when wait is positive.
func TestObserveChangesWaitMeterMaskingAndCounting(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC)
	changesPath := "/api/v1/observe/trains/main/changes"
	at := now.Add(-time.Hour)

	newReader := func(eventsFn func(context.Context, string, train.EventsQuery) (train.EventsPage, error)) *changesHandlerTestReader {
		return &changesHandlerTestReader{
			statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: "main"}, nil
			},
			statusCursor: 10,
			eventsFn:     eventsFn,
		}
	}

	t.Run("wait accumulated once and downstream meter masked", func(t *testing.T) {
		meter := metrics.NewWaitMeter()
		ctx := metrics.WithWaitMeter(context.Background(), meter)
		var eventsCtx context.Context
		var innerMeter *metrics.WaitMeter
		reader := newReader(func(inner context.Context, _ string, _ train.EventsQuery) (train.EventsPage, error) {
			eventsCtx = inner
			innerMeter = metrics.WaitMeterFrom(inner)
			if innerMeter != nil {
				innerMeter.AddWait(2 * time.Second)
			}
			return train.EventsPage{
				Events: []train.Event{
					{ID: 6, Type: "run_started", At: at, Target: "main", SchemaVersion: 1, SegmentID: 1},
				},
				NextCursor: 6,
			}, nil
		})
		counters := &changesHandlerTestCounters{}
		nowFn, nowCalls := changesHandlerTestSequenceClock(now, now.Add(2*time.Second))
		engine := changesHandlerTestNewEngine(reader, counters, 4, nowFn, nil)
		query := url.Values{"project": {"acme/app"}, "cursor": {"5"}, "wait": {"2"}}
		rec := changesHandlerTestDo(engine, changesPath, query, ctx, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		page := changesHandlerTestDecodePage(t, rec)
		if len(page.Events) != 1 || page.NextCursor != 6 {
			t.Errorf("page = %+v, want one event next cursor 6", page)
		}
		if innerMeter != nil {
			t.Errorf("downstream WaitMeter = %v, want nil and masked", innerMeter)
		}
		if eventsCtx == nil || metrics.WaitMeterFrom(eventsCtx) != nil {
			t.Errorf("Events context WaitMeter = %v, want nil", metrics.WaitMeterFrom(eventsCtx))
		}
		if got := meter.Total(); got != 2*time.Second {
			t.Errorf("request WaitMeter total = %v, want 2s once", got)
		}
		if *nowCalls != 2 {
			t.Errorf("clock calls = %d, want 2", *nowCalls)
		}
		calls := reader.eventsSnapshot()
		if len(calls) != 1 || calls[0].project != "acme/app" ||
			!changesEventsQueryMatches(calls[0].request, "main", 5, 2*time.Second, 4) {
			t.Errorf("Events calls = %+v", calls)
		}
		delivered, _ := counters.snapshot()
		if !reflect.DeepEqual(delivered, []changesHandlerTestDeliveredCall{{project: "acme/app", eventType: "run_started"}}) {
			t.Errorf("delivered counters = %+v", delivered)
		}
	})

	t.Run("wait zero does not measure or add", func(t *testing.T) {
		meter := metrics.NewWaitMeter()
		ctx := metrics.WithWaitMeter(context.Background(), meter)
		var innerMeter *metrics.WaitMeter
		reader := newReader(func(inner context.Context, _ string, q train.EventsQuery) (train.EventsPage, error) {
			innerMeter = metrics.WaitMeterFrom(inner)
			return train.EventsPage{}, nil
		})
		nowFn, nowCalls := changesHandlerTestSequenceClock(now, now.Add(5*time.Second))
		engine := changesHandlerTestNewEngine(reader, nil, 4, nowFn, nil)
		query := url.Values{"project": {"acme/app"}, "cursor": {"5"}}
		rec := changesHandlerTestDo(engine, changesPath, query, ctx, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if innerMeter != nil {
			t.Errorf("downstream WaitMeter = %v, want nil", innerMeter)
		}
		if got := meter.Total(); got != 0 {
			t.Errorf("request WaitMeter total = %v, want 0", got)
		}
		if *nowCalls != 0 {
			t.Errorf("clock calls = %d, want 0 for zero wait", *nowCalls)
		}
		if calls := reader.eventsSnapshot(); len(calls) != 1 || calls[0].request.Wait != 0 {
			t.Errorf("Events calls = %+v, want one with wait 0", calls)
		}
	})

	t.Run("instant wait return is not counted", func(t *testing.T) {
		meter := metrics.NewWaitMeter()
		ctx := metrics.WithWaitMeter(context.Background(), meter)
		reader := newReader(func(context.Context, string, train.EventsQuery) (train.EventsPage, error) {
			return train.EventsPage{}, nil
		})
		nowFn, nowCalls := changesHandlerTestSequenceClock(now, now)
		engine := changesHandlerTestNewEngine(reader, nil, 4, nowFn, nil)
		query := url.Values{"project": {"acme/app"}, "cursor": {"5"}, "wait": {"2"}}
		rec := changesHandlerTestDo(engine, changesPath, query, ctx, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if got := meter.Total(); got != 0 {
			t.Errorf("request WaitMeter total = %v, want 0 for instant return", got)
		}
		if *nowCalls != 2 {
			t.Errorf("clock calls = %d, want 2", *nowCalls)
		}
	})

	t.Run("wait accumulates on error and cancel", func(t *testing.T) {
		cases := []struct {
			name       string
			err        error
			wantStatus int
			wantCode   apperr.Code
		}{
			{
				name: "error", err: apperr.New(apperr.ExternalUnavailable, "train dependency is unavailable"),
				wantStatus: http.StatusBadGateway, wantCode: apperr.ExternalUnavailable,
			},
			{name: "cancel", err: context.Canceled, wantStatus: http.StatusOK},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				meter := metrics.NewWaitMeter()
				ctx := metrics.WithWaitMeter(context.Background(), meter)
				reader := newReader(func(context.Context, string, train.EventsQuery) (train.EventsPage, error) {
					return train.EventsPage{}, tc.err
				})
				nowFn, nowCalls := changesHandlerTestSequenceClock(now, now.Add(3*time.Second))
				engine := changesHandlerTestNewEngine(reader, nil, 4, nowFn, nil)
				query := url.Values{"project": {"acme/app"}, "cursor": {"5"}, "wait": {"2"}}
				rec := changesHandlerTestDo(engine, changesPath, query, ctx, "")
				if rec.Code != tc.wantStatus {
					t.Fatalf("status = %d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
				}
				if tc.wantCode != "" {
					observeHandlersTestAssertProblem(t, rec, tc.wantCode, tc.wantStatus)
				} else {
					page := changesHandlerTestDecodePage(t, rec)
					if page.Cursor != 5 || page.NextCursor != 5 || len(page.Events) != 0 {
						t.Errorf("canceled page = %+v, want empty cursor 5", page)
					}
				}
				if got := meter.Total(); got != 3*time.Second {
					t.Errorf("request WaitMeter total = %v, want 3s", got)
				}
				if *nowCalls != 2 {
					t.Errorf("clock calls = %d, want 2", *nowCalls)
				}
			})
		}
	})

	t.Run("no request meter is safe", func(t *testing.T) {
		var innerMeter *metrics.WaitMeter
		reader := newReader(func(inner context.Context, _ string, _ train.EventsQuery) (train.EventsPage, error) {
			innerMeter = metrics.WaitMeterFrom(inner)
			return train.EventsPage{}, nil
		})
		nowFn, nowCalls := changesHandlerTestSequenceClock(now, now.Add(time.Second))
		engine := changesHandlerTestNewEngine(reader, nil, 4, nowFn, nil)
		query := url.Values{"project": {"acme/app"}, "cursor": {"5"}, "wait": {"2"}}
		rec := changesHandlerTestDo(engine, changesPath, query, nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if innerMeter != nil {
			t.Errorf("downstream WaitMeter = %v, want nil", innerMeter)
		}
		if *nowCalls != 2 {
			t.Errorf("clock calls = %d, want 2", *nowCalls)
		}
	})

	t.Run("validation failure does not start wait measurement", func(t *testing.T) {
		reader := newReader(func(context.Context, string, train.EventsQuery) (train.EventsPage, error) {
			t.Fatal("Events called on invalid cursor")
			return train.EventsPage{}, nil
		})
		nowFn, nowCalls := changesHandlerTestSequenceClock(now, now.Add(time.Second))
		engine := changesHandlerTestNewEngine(reader, nil, 4, nowFn, nil)
		query := url.Values{"project": {"acme/app"}, "cursor": {"abc"}, "wait": {"2"}}
		rec := changesHandlerTestDo(engine, changesPath, query, nil, "")
		observeHandlersTestAssertProblem(t, rec, apperr.InvalidArgument, http.StatusBadRequest)
		if *nowCalls != 0 {
			t.Errorf("clock calls = %d, want 0", *nowCalls)
		}
	})
}

type changesHandlerTestOps struct {
	mu sync.Mutex

	statusResponse train.StatusResponse
	statusCursor   int64
	eventsResponse train.EventsPage

	statusRequests []train.StatusRequest
	eventsRequests []train.EventsQuery
}

func (o *changesHandlerTestOps) StatusWithCursor(_ context.Context, in train.StatusRequest) (train.StatusResponse, int64, error) {
	o.mu.Lock()
	o.statusRequests = append(o.statusRequests, in)
	response := o.statusResponse
	cursor := o.statusCursor
	o.mu.Unlock()
	return response, cursor, nil
}

func (o *changesHandlerTestOps) Config(context.Context) (train.ConfigResponse, error) {
	return train.ConfigResponse{}, nil
}

func (o *changesHandlerTestOps) Report(context.Context, train.ReportRequest) (train.ReportResponse, error) {
	return train.ReportResponse{}, nil
}

func (o *changesHandlerTestOps) ReportWithAggregate(context.Context, train.ReportRequest) (train.ReportResponse, train.ReportAggregate, error) {
	return train.ReportResponse{}, train.ReportAggregate{VoidedByReason: map[string]int{}}, nil
}

func (o *changesHandlerTestOps) ReadEvents(_ context.Context, q train.EventsQuery) (train.EventsPage, error) {
	o.mu.Lock()
	o.eventsRequests = append(o.eventsRequests, q)
	response := o.eventsResponse
	o.mu.Unlock()
	return response, nil
}

func (o *changesHandlerTestOps) snapshot() ([]train.StatusRequest, []train.EventsQuery) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]train.StatusRequest(nil), o.statusRequests...),
		append([]train.EventsQuery(nil), o.eventsRequests...)
}

// TestObserveModuleChangesWiring checks the module wires changesService with
// the train reader, logger, page size and clock, injects counters only when
// metrics is enabled and keeps no extra resources.
func TestObserveModuleChangesWiring(t *testing.T) {
	fixedNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	build := func(t *testing.T, options Options) (*module, *observeModuleTestEndpoint) {
		t.Helper()
		router, api := observeModuleTestNewRouter()
		reg := observeModuleTestRegistry(t, router)
		ops := &changesHandlerTestOps{
			statusResponse: train.StatusResponse{Target: "main"},
			statusCursor:   5,
			eventsResponse: train.EventsPage{
				Events: []train.Event{
					{ID: 4, Type: "run_started", At: fixedNow, Target: "main", SchemaVersion: 1, SegmentID: 1},
				},
				NextCursor: 4,
			},
		}
		desc := Module(options)
		instance, err := desc.New(context.Background(), reg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		m, ok := instance.(*module)
		if !ok || m == nil {
			t.Fatalf("New returned %T, want *module", instance)
		}
		reader, ok := m.changes.train.(*managerTrainReader)
		if !ok || reader == nil {
			t.Fatalf("changes train reader = %T, want *managerTrainReader", m.changes.train)
		}
		reader.opsFor = func(*train.Service) trainServiceOps { return ops }
		if err := desc.Init(context.Background(), reg, instance); err != nil {
			t.Fatalf("Init: %v", err)
		}
		if len(desc.Resources) != 0 || len(desc.Provides) != 0 {
			t.Errorf("Resources/Provides = %v/%v, want empty", desc.Resources, desc.Provides)
		}
		engine := observeModuleTestEngine(t, api)
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
			"/api/v1/observe/trains/main/changes?project=acme/app&cursor=3", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("changes status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		if got := recorder.Header().Get(observeHeaderCursor); got != "4" {
			t.Errorf("%s = %q, want 4", observeHeaderCursor, got)
		}
		page := changesHandlerTestDecodePage(t, recorder)
		if len(page.Events) != 1 || page.Events[0].Cursor != 4 || page.NextCursor != 4 {
			t.Errorf("changes page = %+v, want one event cursor 4", page)
		}
		statusRequests, eventsRequests := ops.snapshot()
		if len(statusRequests) != 1 || statusRequests[0].Target != "main" {
			t.Errorf("Status requests = %+v, want one main request", statusRequests)
		}
		if len(eventsRequests) != 1 || !changesEventsQueryMatches(eventsRequests[0], "main", 3, 0, 7) {
			t.Errorf("Events requests = %+v, want main since 3 wait 0 limit 7", eventsRequests)
		}
		return m, api
	}

	t.Run("metrics disabled", func(t *testing.T) {
		m, api := build(t, Options{
			Enabled:  true,
			PageSize: 7,
			Clock:    observeModuleTestClock{now: fixedNow},
		})
		if m.changes == nil || m.changes.train == nil || m.changes.logger == nil || m.changes.now == nil {
			t.Fatalf("changesService = %+v, want train, logger and clock wired", m.changes)
		}
		if m.changes.train != m.handlers.train {
			t.Error("changes and handlers use different train readers")
		}
		if m.handlers.changes != m.changes {
			t.Error("handlers changes service differs from module changes service")
		}
		if m.changes.pageSize != 7 {
			t.Errorf("changes page size = %d, want 7", m.changes.pageSize)
		}
		if got := m.changes.now(); !got.Equal(fixedNow) {
			t.Errorf("changes clock now = %v, want %v", got, fixedNow)
		}
		if m.changes.counters != nil {
			t.Errorf("changes counters = %v, want nil when metrics disabled", m.changes.counters)
		}
		if len(api.routes) != 4 {
			t.Errorf("routes = %d, want 4", len(api.routes))
		}
		for _, route := range api.routes {
			if route.path == observeMetricsPath {
				t.Fatalf("metrics route registered with metrics disabled: %+v", api.routes)
			}
		}
	})

	t.Run("metrics enabled", func(t *testing.T) {
		m, api := build(t, Options{
			Enabled:  true,
			PageSize: 7,
			Metrics:  true,
			Clock:    observeModuleTestClock{now: fixedNow},
		})
		if m.changes == nil || m.changes.counters == nil {
			t.Fatalf("changes counters = %v, want enabled counter recorder", m.changes.counters)
		}
		if len(api.routes) != 5 {
			t.Errorf("routes = %d, want 5", len(api.routes))
		}
		counters, ok := m.changes.counters.(*observeCounters)
		if !ok || counters == nil {
			t.Fatalf("changes counters type = %T, want *observeCounters", m.changes.counters)
		}
		if m.counters != counters || m.metrics.counters != counters {
			t.Error("module, metrics service and changes handler use different counters")
		}
		got := collectTestFindSample(t, counters.samples(), metricsNameObserveEventsDeliveredTotal,
			map[string]string{"project": "acme/app", "type": "run_started"})
		if got.Type != metrics.MetricTypeCounter || got.Value != 1 {
			t.Errorf("delivered counter for acme/app run_started = %+v, want counter 1", got)
		}
	})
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
