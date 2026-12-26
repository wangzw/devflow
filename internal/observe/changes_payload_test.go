package observe

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/train"
)

func TestChangesProjectedPayloadFieldsMatchStableTable(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 14, 9, 42, 10, 0, time.UTC)
	const zeroTime = "0001-01-01T00:00:00Z"
	zero := json.Number("0")

	type payloadCase struct {
		name           string
		event          train.Event
		wantKeys       []string
		wantPayload    map[string]any
		wantSegment    bool
		wantAbsentKeys []string
	}

	segmentEvent := func(id int64, eventType string) train.Event {
		return train.Event{
			ID:            id,
			Type:          eventType,
			At:            at,
			Target:        "main",
			SchemaVersion: 1,
			SegmentID:     100 + id,
		}
	}
	targetEvent := func(id int64, eventType string) train.Event {
		return train.Event{
			ID:            id,
			Type:          eventType,
			At:            at,
			Target:        "main",
			SchemaVersion: 1,
		}
	}

	urgentAccepted := segmentEvent(2, "segment_accepted")
	urgentAccepted.Kind = "urgent"

	cases := []payloadCase{
		{
			name:        "segment_accepted normal",
			event:       segmentEvent(1, "segment_accepted"),
			wantKeys:    []string{"schema_version", "kind", "branch", "base", "head", "tag", "requested_by"},
			wantSegment: true,
			wantPayload: map[string]any{
				"schema_version": 1,
				"kind":           "",
				"branch":         "",
				"base":           "",
				"head":           "",
				"tag":            "",
				"requested_by":   "",
			},
			wantAbsentKeys: []string{"reason", "voided_segments"},
		},
		{
			name:        "segment_accepted urgent",
			event:       urgentAccepted,
			wantKeys:    []string{"schema_version", "kind", "branch", "base", "head", "tag", "requested_by", "reason", "voided_segments"},
			wantSegment: true,
			wantPayload: map[string]any{
				"schema_version":  1,
				"kind":            "urgent",
				"branch":          "",
				"base":            "",
				"head":            "",
				"tag":             "",
				"requested_by":    "",
				"reason":          "",
				"voided_segments": []any{},
			},
		},
		{
			name:        "segment_retry_requested",
			event:       segmentEvent(3, "segment_retry_requested"),
			wantKeys:    []string{"schema_version", "requested_by", "run_ids"},
			wantSegment: true,
			wantPayload: map[string]any{
				"schema_version": 1,
				"requested_by":   "",
				"run_ids":        []any{},
			},
		},
		{
			name:        "run_started",
			event:       segmentEvent(4, "run_started"),
			wantKeys:    []string{"schema_version", "run_id", "run_url", "trigger", "started_at"},
			wantSegment: true,
			wantPayload: map[string]any{
				"schema_version": 1,
				"run_id":         zero,
				"run_url":        "",
				"trigger":        "",
				"started_at":     zeroTime,
			},
		},
		{
			name:        "run_finished",
			event:       segmentEvent(5, "run_finished"),
			wantKeys:    []string{"schema_version", "run_id", "run_url", "verdict", "conclusion", "started_at", "ended_at", "failed_jobs", "failed_tests"},
			wantSegment: true,
			wantPayload: map[string]any{
				"schema_version": 1,
				"run_id":         zero,
				"run_url":        "",
				"verdict":        "",
				"conclusion":     "",
				"started_at":     zeroTime,
				"ended_at":       zeroTime,
				"failed_jobs":    []any{},
				"failed_tests":   []any{},
			},
		},
		{
			name:        "segment_failed",
			event:       segmentEvent(6, "segment_failed"),
			wantKeys:    []string{"schema_version", "run_ids", "failure"},
			wantSegment: true,
			wantPayload: map[string]any{
				"schema_version": 1,
				"run_ids":        []any{},
				"failure": map[string]any{
					"checks":          []any{},
					"diff_files":      []any{},
					"diff_file_count": zero,
					"attempts":        zero,
				},
			},
		},
		{
			name:        "segment_passed",
			event:       segmentEvent(7, "segment_passed"),
			wantKeys:    []string{"schema_version", "run_ids", "accepted_failure", "reason"},
			wantSegment: true,
			wantPayload: map[string]any{
				"schema_version":   1,
				"run_ids":          []any{},
				"accepted_failure": false,
				"reason":           "",
			},
		},
		{
			name:        "segment_voided",
			event:       segmentEvent(8, "segment_voided"),
			wantKeys:    []string{"schema_version", "branch", "head", "reason", "reason_detail", "by", "next_base"},
			wantSegment: true,
			wantPayload: map[string]any{
				"schema_version": 1,
				"branch":         "",
				"head":           "",
				"reason":         "",
				"reason_detail":  "",
				"by":             "",
				"next_base":      "",
			},
		},
		{
			name:        "segment_blocked",
			event:       segmentEvent(9, "segment_blocked"),
			wantKeys:    []string{"schema_version", "blocked_by", "detail"},
			wantSegment: true,
			wantPayload: map[string]any{
				"schema_version": 1,
				"blocked_by":     "",
				"detail":         "",
			},
		},
		{
			name:        "segment_landed",
			event:       segmentEvent(10, "segment_landed"),
			wantKeys:    []string{"schema_version", "base", "head", "landed_at", "duration_seconds"},
			wantSegment: true,
			wantPayload: map[string]any{
				"schema_version":   1,
				"base":             "",
				"head":             "",
				"landed_at":        zeroTime,
				"duration_seconds": zero,
			},
		},
		{
			name:        "target_breakage_opened",
			event:       targetEvent(11, "target_breakage_opened"),
			wantKeys:    []string{"schema_version", "since", "failing", "last_passed"},
			wantSegment: false,
			wantPayload: map[string]any{
				"schema_version": 1,
				"since":          zeroTime,
				"failing":        []any{},
				"last_passed":    "",
			},
		},
		{
			name:        "target_breakage_closed",
			event:       targetEvent(12, "target_breakage_closed"),
			wantKeys:    []string{"schema_version", "since", "closed_at", "fixed_by"},
			wantSegment: false,
			wantPayload: map[string]any{
				"schema_version": 1,
				"since":          zeroTime,
				"closed_at":      zeroTime,
				"fixed_by": map[string]any{
					"segment_id": zero,
					"head":       "",
				},
			},
		},
		{
			name:        "target_paused",
			event:       targetEvent(13, "target_paused"),
			wantKeys:    []string{"schema_version", "since", "reason", "requested_by"},
			wantSegment: false,
			wantPayload: map[string]any{
				"schema_version": 1,
				"since":          zeroTime,
				"reason":         "",
				"requested_by":   "",
			},
		},
		{
			name:        "target_resumed",
			event:       targetEvent(14, "target_resumed"),
			wantKeys:    []string{"schema_version", "since", "reason", "requested_by"},
			wantSegment: false,
			wantPayload: map[string]any{
				"schema_version": 1,
				"since":          zeroTime,
				"reason":         "",
				"requested_by":   "",
			},
		},
		{
			name:        "target_changed_externally",
			event:       targetEvent(15, "target_changed_externally"),
			wantKeys:    []string{"schema_version", "previous_head", "new_head", "voided_segments"},
			wantSegment: false,
			wantPayload: map[string]any{
				"schema_version":  1,
				"previous_head":   "",
				"new_head":        "",
				"voided_segments": []any{},
			},
		},
		{
			name:        "target_missing",
			event:       targetEvent(16, "target_missing"),
			wantKeys:    []string{"schema_version", "last_head", "voided_segments"},
			wantSegment: false,
			wantPayload: map[string]any{
				"schema_version":  1,
				"last_head":       "",
				"voided_segments": []any{},
			},
		},
		{
			name:        "target_capacity_available",
			event:       targetEvent(17, "target_capacity_available"),
			wantKeys:    []string{"schema_version", "open", "capacity"},
			wantSegment: false,
			wantPayload: map[string]any{
				"schema_version": 1,
				"open":           zero,
				"capacity":       zero,
			},
		},
		{
			name:        "submit_window_claimed",
			event:       targetEvent(18, "submit_window_claimed"),
			wantKeys:    []string{"schema_version", "window_id", "tag", "requested_by", "position"},
			wantSegment: false,
			wantPayload: map[string]any{
				"schema_version": 1,
				"window_id":      zero,
				"tag":            "",
				"requested_by":   "",
				"position":       zero,
			},
		},
		{
			name:        "submit_window_granted",
			event:       targetEvent(19, "submit_window_granted"),
			wantKeys:    []string{"schema_version", "window_id", "tag", "requested_by", "next_base", "expires_at", "queued"},
			wantSegment: false,
			wantPayload: map[string]any{
				"schema_version": 1,
				"window_id":      zero,
				"tag":            "",
				"requested_by":   "",
				"next_base":      "",
				"expires_at":     zeroTime,
				"queued":         false,
			},
		},
		{
			name:        "submit_window_ended",
			event:       targetEvent(20, "submit_window_ended"),
			wantKeys:    []string{"schema_version", "window_id", "tag", "requested_by", "end_reason", "segments", "submitted", "submitted_segment_id"},
			wantSegment: false,
			wantPayload: map[string]any{
				"schema_version":       1,
				"window_id":            zero,
				"tag":                  "",
				"requested_by":         "",
				"end_reason":           "",
				"segments":             zero,
				"submitted":            zero,
				"submitted_segment_id": nil,
			},
		},
	}

	events := make([]train.Event, len(cases))
	wantTypes := make([]string, len(cases))
	for i, tc := range cases {
		events[i] = tc.event
		wantTypes[i] = tc.event.Type
		if tc.wantSegment && tc.event.SegmentID == 0 {
			t.Fatalf("case %q has a zero SegmentID for a segment event", tc.name)
		}
		if !tc.wantSegment && tc.event.SegmentID != 0 {
			t.Fatalf("case %q has a non-zero SegmentID for a target event", tc.name)
		}
	}

	page, delivered, incompatible, err := projectEvents(context.Background(), "main", 0, len(cases), train.EventsPage{Events: events})
	if err != nil {
		t.Fatalf("projectEvents() error = %v", err)
	}
	if incompatible != nil {
		t.Fatalf("projectEvents() incompatible = %+v, want nil", incompatible)
	}
	if len(page.Events) != len(cases) {
		t.Fatalf("projectEvents() returned %d events, want %d", len(page.Events), len(cases))
	}
	if !slices.Equal(delivered, wantTypes) {
		t.Errorf("delivered = %v, want %v", delivered, wantTypes)
	}
	if page.HasMore || page.UnsupportedEventID != nil || page.EventSchema != nil {
		t.Errorf("page has_more/unsupported_event_id/event_schema = %v/%v/%v, want false/nil/nil",
			page.HasMore, changesInt64Value(page.UnsupportedEventID), changesStringValue(page.EventSchema))
	}

	envelopeForbidden := []string{"id", "type", "at", "target", "segment_id", "cursor", "schema", "known", "payload"}
	internalForbidden := []string{"segment_branch", "segment_head", "segment_session_id", "actor_session_id", "window_session_id"}
	for i, tc := range cases {
		change := page.Events[i]
		t.Run(tc.name, func(t *testing.T) {
			if change.Schema != observeEventSchema {
				t.Errorf("schema = %q, want %q", change.Schema, observeEventSchema)
			}
			if change.Type != tc.event.Type {
				t.Errorf("type = %q, want %q", change.Type, tc.event.Type)
			}
			if change.Cursor != Cursor(tc.event.ID) {
				t.Errorf("cursor = %d, want %d", change.Cursor, tc.event.ID)
			}
			if !change.At.Equal(at) {
				t.Errorf("at = %s, want %s", change.At, at)
			}
			if change.Target != "main" {
				t.Errorf("target = %q, want main", change.Target)
			}
			if !change.Known {
				t.Errorf("known = false, want true")
			}
			if tc.wantSegment {
				if change.SegmentID == nil || *change.SegmentID != tc.event.SegmentID {
					t.Errorf("segment_id = %v, want %d", changesInt64Value(change.SegmentID), tc.event.SegmentID)
				}
			} else if change.SegmentID != nil {
				t.Errorf("segment_id = %d, want nil", *change.SegmentID)
			}

			wantKeys := slices.Clone(tc.wantKeys)
			slices.Sort(wantKeys)
			gotKeys := make([]string, 0, len(change.Payload))
			for key := range change.Payload {
				gotKeys = append(gotKeys, key)
			}
			slices.Sort(gotKeys)
			if !slices.Equal(gotKeys, wantKeys) {
				t.Errorf("payload keys = %v, want %v", gotKeys, wantKeys)
			}
			if !reflect.DeepEqual(change.Payload, tc.wantPayload) {
				t.Errorf("payload = %#v, want %#v", change.Payload, tc.wantPayload)
			}
			for _, absent := range tc.wantAbsentKeys {
				if _, exists := change.Payload[absent]; exists {
					t.Errorf("payload includes absent key %q", absent)
				}
			}
			for _, forbidden := range envelopeForbidden {
				if _, exists := change.Payload[forbidden]; exists {
					t.Errorf("payload includes envelope key %q", forbidden)
				}
			}
			for _, forbidden := range internalForbidden {
				if _, exists := change.Payload[forbidden]; exists {
					t.Errorf("payload includes internal column %q", forbidden)
				}
			}
		})
	}
}
