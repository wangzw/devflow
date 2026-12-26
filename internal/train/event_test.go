package train

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/session"
)

func TestEventHelpers(t *testing.T) {
	for _, eventType := range []string{
		"segment_accepted", "segment_retry_requested", "run_started", "run_finished",
		"segment_failed", "segment_passed", "segment_voided", "segment_blocked",
		"segment_landed", "target_breakage_opened", "target_breakage_closed",
		"target_paused", "target_resumed", "target_changed_externally",
		"target_missing", "target_capacity_available",
		"submit_window_claimed", "submit_window_granted", "submit_window_ended",
	} {
		if !documentedEventType(eventType) {
			t.Errorf("documentedEventType(%q) = false, want true", eventType)
		}
	}
	for _, eventType := range []string{"", "unknown", "SEGMENT_ACCEPTED", "target_missing "} {
		if documentedEventType(eventType) {
			t.Errorf("documentedEventType(%q) = true, want false", eventType)
		}
	}

	if got := eventInt64Array(nil); got == nil || len(got) != 0 {
		t.Errorf("eventInt64Array(nil) = %#v, want non-nil empty slice", got)
	}
	originalInts := []int64{1, 2}
	if got := eventInt64Array(originalInts); !slices.Equal(got, originalInts) {
		t.Errorf("eventInt64Array = %v, want %v", got, originalInts)
	}
	if got := eventStringArray(nil); got == nil || len(got) != 0 {
		t.Errorf("eventStringArray(nil) = %#v, want non-nil empty slice", got)
	}
	originalStrings := []string{"a", "b"}
	if got := eventStringArray(originalStrings); !slices.Equal(got, originalStrings) {
		t.Errorf("eventStringArray = %v, want %v", got, originalStrings)
	}

	if got := eventFailureChecks(nil); got == nil || len(got) != 0 {
		t.Errorf("eventFailureChecks(nil) = %#v, want non-nil empty slice", got)
	}
	inputChecks := []FailureCheck{{Check: "unit", Tests: nil, RunID: wi1Int64Ptr(9)}}
	normalizedChecks := eventFailureChecks(inputChecks)
	if len(normalizedChecks) != 1 || normalizedChecks[0].Tests == nil || len(normalizedChecks[0].Tests) != 0 {
		t.Errorf("eventFailureChecks = %#v, want empty non-nil tests", normalizedChecks)
	}
	if normalizedChecks[0].Check != "unit" || normalizedChecks[0].RunID == nil || *normalizedChecks[0].RunID != 9 {
		t.Errorf("eventFailureChecks lost values: %#v", normalizedChecks)
	}
	if inputChecks[0].Tests != nil {
		t.Error("eventFailureChecks mutated its input")
	}

	evidence := eventFailureEvidence(FailureEvidence{DiffFileCount: 2, Attempts: 3})
	if evidence.Checks == nil || len(evidence.Checks) != 0 {
		t.Errorf("eventFailureEvidence checks = %#v, want non-nil empty slice", evidence.Checks)
	}
	if evidence.DiffFiles == nil || len(evidence.DiffFiles) != 0 {
		t.Errorf("eventFailureEvidence diff_files = %#v, want non-nil empty slice", evidence.DiffFiles)
	}
	if evidence.DiffFileCount != 2 || evidence.Attempts != 3 {
		t.Errorf("eventFailureEvidence = %#v", evidence)
	}
	full := eventFailureEvidence(FailureEvidence{
		Checks:        []FailureCheck{{Check: "unit", Tests: []string{"TestA"}}},
		DiffFiles:     []string{"file.go"},
		DiffFileCount: 2,
		Attempts:      1,
	})
	if len(full.Checks) != 1 || full.Checks[0].Check != "unit" || len(full.Checks[0].Tests) != 1 || full.DiffFiles[0] != "file.go" {
		t.Errorf("eventFailureEvidence full = %#v", full)
	}
}

func TestEventWireFormatFlattening(t *testing.T) {
	at := time.Date(2026, 12, 14, 9, 42, 10, 0, time.UTC)
	event := Event{
		ID:            1843,
		Type:          "segment_failed",
		At:            at,
		Target:        "main",
		SchemaVersion: 1,
		SegmentID:     42,
		Branch:        "train/main/20261214-093500",
		Head:          "f3a9b0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7",
		RunURL:        "https://github.com/example/project/actions/runs/902",
		Failure: &FailureEvidence{
			Checks: []FailureCheck{{
				Check:      "unit",
				AppID:      15368,
				Source:     "check_run",
				RunID:      wi1Int64Ptr(902),
				Job:        wi1StringPtr("unit"),
				Tests:      []string{"TestCacheEviction"},
				Conclusion: wi1StringPtr("failure"),
			}},
			DiffFiles:     []string{"internal/cache/eviction.go"},
			DiffFileCount: 1,
			Attempts:      1,
		},
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshalling Event: %v", err)
	}
	flat := wi1Decode(t, encoded)
	for _, field := range []string{"id", "type", "at", "target", "schema_version", "segment_id", "branch", "head", "run_url", "failure"} {
		if _, ok := flat[field]; !ok {
			t.Errorf("Event JSON lacks %q: %s", field, encoded)
		}
	}
	for _, absent := range []string{"kind", "base", "reason", "next_base", "started_at", "ended_at", "closed_at", "last_head", "voided_segments"} {
		if _, ok := flat[absent]; ok {
			t.Errorf("Event JSON includes empty field %q: %s", absent, encoded)
		}
	}
	if runIDs, ok := flat["run_ids"].([]any); !ok || len(runIDs) != 0 {
		t.Errorf("Event JSON run_ids = %#v, want empty array: %s", flat["run_ids"], encoded)
	}
	failure := flat["failure"].(map[string]any)
	checks := failure["checks"].([]any)
	check := checks[0].(map[string]any)
	if check["state"] != nil || check["target_url"] != nil || check["log_url"] != nil {
		t.Errorf("FailureCheck null fields = %v, want null", check)
	}
	if check["run_id"] != float64(902) {
		t.Errorf("FailureCheck run_id = %v, want 902", check["run_id"])
	}

	minimal, err := json.Marshal(Event{ID: 1, Type: "target_missing", At: at, Target: "main", SchemaVersion: 1})
	if err != nil {
		t.Fatalf("marshalling minimal Event: %v", err)
	}
	minimalFields := wi1Decode(t, minimal)
	if len(minimalFields) != 7 {
		t.Errorf("minimal Event has fields %v, want the five envelope fields plus last_head and voided_segments", wi1MapKeys(minimalFields))
	}
	if lastHead, ok := minimalFields["last_head"].(string); !ok || lastHead != "" {
		t.Errorf("minimal Event last_head = %#v, want empty string", minimalFields["last_head"])
	}
	if voided, ok := minimalFields["voided_segments"].([]any); !ok || len(voided) != 0 {
		t.Errorf("minimal Event voided_segments = %#v, want empty array", minimalFields["voided_segments"])
	}

	var decoded Event
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshalling Event: %v", err)
	}
	if decoded.ID != event.ID || decoded.Type != event.Type || !decoded.At.Equal(at) || decoded.Target != "main" || decoded.SchemaVersion != 1 {
		t.Errorf("Event decoded as %+v", decoded)
	}
	if decoded.Failure == nil || len(decoded.Failure.Checks) != 1 || decoded.Failure.Checks[0].Check != "unit" {
		t.Errorf("Event failure decoded as %+v", decoded.Failure)
	}
	if decoded.Failure.Checks[0].Tests == nil || decoded.Failure.Checks[0].Tests[0] != "TestCacheEviction" {
		t.Errorf("Event failure tests decoded as %+v", decoded.Failure.Checks[0].Tests)
	}
}

func TestEventDocumentedZeroValues(t *testing.T) {
	at := time.Date(2026, 12, 14, 9, 42, 10, 0, time.UTC)
	envelopeKeys := []string{"id", "type", "at", "target", "schema_version"}
	cases := []struct {
		name        string
		event       Event
		payloadKeys []string
		zeroValues  map[string]any
		absentKeys  []string
	}{
		{
			name:        "segment_accepted normal",
			event:       Event{ID: 1, Type: "segment_accepted", At: at, Target: "main", SchemaVersion: 1, SegmentID: 11},
			payloadKeys: []string{"segment_id", "kind", "branch", "base", "head", "tag", "requested_by"},
			zeroValues:  map[string]any{"kind": "", "branch": "", "base": "", "head": "", "tag": "", "requested_by": ""},
		},
		{
			name:        "segment_accepted urgent",
			event:       Event{ID: 2, Type: "segment_accepted", At: at, Target: "main", SchemaVersion: 1, SegmentID: 12, Kind: "urgent"},
			payloadKeys: []string{"segment_id", "kind", "branch", "base", "head", "tag", "requested_by", "reason", "voided_segments"},
			zeroValues:  map[string]any{"branch": "", "base": "", "head": "", "tag": "", "requested_by": "", "reason": "", "voided_segments": []any{}},
		},
		{
			name:        "segment_retry_requested",
			event:       Event{ID: 3, Type: "segment_retry_requested", At: at, Target: "main", SchemaVersion: 1, SegmentID: 13},
			payloadKeys: []string{"segment_id", "requested_by", "run_ids"},
			zeroValues:  map[string]any{"requested_by": "", "run_ids": []any{}},
		},
		{
			name:        "run_started",
			event:       Event{ID: 4, Type: "run_started", At: at, Target: "main", SchemaVersion: 1, SegmentID: 14},
			payloadKeys: []string{"segment_id", "run_id", "run_url", "trigger", "started_at"},
			zeroValues:  map[string]any{"run_id": float64(0), "run_url": "", "trigger": ""},
		},
		{
			name:        "run_finished",
			event:       Event{ID: 5, Type: "run_finished", At: at, Target: "main", SchemaVersion: 1, SegmentID: 15},
			payloadKeys: []string{"segment_id", "run_id", "run_url", "verdict", "conclusion", "started_at", "ended_at", "failed_jobs", "failed_tests"},
			zeroValues: map[string]any{
				"run_id": float64(0), "run_url": "", "verdict": "", "conclusion": "",
				"failed_jobs": []any{}, "failed_tests": []any{},
			},
		},
		{
			name:        "segment_failed",
			event:       Event{ID: 6, Type: "segment_failed", At: at, Target: "main", SchemaVersion: 1, SegmentID: 16},
			payloadKeys: []string{"segment_id", "run_ids", "failure"},
			zeroValues: map[string]any{
				"run_ids": []any{},
				"failure": map[string]any{
					"checks": []any{}, "diff_files": []any{}, "diff_file_count": float64(0), "attempts": float64(0),
				},
			},
		},
		{
			name:        "segment_passed",
			event:       Event{ID: 7, Type: "segment_passed", At: at, Target: "main", SchemaVersion: 1, SegmentID: 17},
			payloadKeys: []string{"segment_id", "run_ids", "accepted_failure", "reason"},
			zeroValues:  map[string]any{"run_ids": []any{}, "accepted_failure": false, "reason": ""},
		},
		{
			name:        "segment_voided",
			event:       Event{ID: 8, Type: "segment_voided", At: at, Target: "main", SchemaVersion: 1, SegmentID: 18},
			payloadKeys: []string{"segment_id", "branch", "head", "reason", "reason_detail", "by", "next_base"},
			zeroValues:  map[string]any{"branch": "", "head": "", "reason": "", "reason_detail": "", "by": "", "next_base": ""},
		},
		{
			name:        "segment_blocked",
			event:       Event{ID: 16, Type: "segment_blocked", At: at, Target: "main", SchemaVersion: 1, SegmentID: 20},
			payloadKeys: []string{"segment_id", "blocked_by", "detail"},
			zeroValues:  map[string]any{"blocked_by": "", "detail": ""},
			absentKeys:  []string{"open", "capacity", "branch", "base", "head"},
		},
		{
			name:        "segment_landed",
			event:       Event{ID: 9, Type: "segment_landed", At: at, Target: "main", SchemaVersion: 1, SegmentID: 19},
			payloadKeys: []string{"segment_id", "base", "head", "landed_at", "duration_seconds"},
			zeroValues:  map[string]any{"base": "", "head": "", "duration_seconds": float64(0)},
		},
		{
			name:        "target_breakage_opened",
			event:       Event{ID: 10, Type: "target_breakage_opened", At: at, Target: "main", SchemaVersion: 1},
			payloadKeys: []string{"since", "failing", "last_passed"},
			zeroValues:  map[string]any{"failing": []any{}, "last_passed": ""},
		},
		{
			name:        "target_breakage_closed",
			event:       Event{ID: 11, Type: "target_breakage_closed", At: at, Target: "main", SchemaVersion: 1},
			payloadKeys: []string{"since", "closed_at", "fixed_by"},
			zeroValues:  map[string]any{"fixed_by": map[string]any{"segment_id": float64(0), "head": ""}},
		},
		{
			name:        "target_paused",
			event:       Event{ID: 12, Type: "target_paused", At: at, Target: "main", SchemaVersion: 1},
			payloadKeys: []string{"since", "reason", "requested_by"},
			zeroValues:  map[string]any{"reason": "", "requested_by": ""},
		},
		{
			name:        "target_resumed",
			event:       Event{ID: 13, Type: "target_resumed", At: at, Target: "main", SchemaVersion: 1},
			payloadKeys: []string{"since", "reason", "requested_by"},
			zeroValues:  map[string]any{"reason": "", "requested_by": ""},
		},
		{
			name:        "target_changed_externally",
			event:       Event{ID: 14, Type: "target_changed_externally", At: at, Target: "main", SchemaVersion: 1},
			payloadKeys: []string{"previous_head", "new_head", "voided_segments"},
			zeroValues:  map[string]any{"previous_head": "", "new_head": "", "voided_segments": []any{}},
		},
		{
			name:        "target_missing",
			event:       Event{ID: 15, Type: "target_missing", At: at, Target: "main", SchemaVersion: 1},
			payloadKeys: []string{"last_head", "voided_segments"},
			zeroValues:  map[string]any{"last_head": "", "voided_segments": []any{}},
		},
		{
			name:        "target_capacity_available",
			event:       Event{ID: 17, Type: "target_capacity_available", At: at, Target: "main", SchemaVersion: 1},
			payloadKeys: []string{"open", "capacity"},
			zeroValues:  map[string]any{"open": float64(0), "capacity": float64(0)},
			absentKeys:  []string{"segment_id", "branch", "base", "head", "blocked_by", "detail"},
		},
		{
			name:        "submit_window_claimed",
			event:       Event{ID: 18, Type: "submit_window_claimed", At: at, Target: "main", SchemaVersion: 1},
			payloadKeys: []string{"window_id", "tag", "requested_by", "position"},
			zeroValues:  map[string]any{"window_id": float64(0), "tag": "", "requested_by": "", "position": float64(0)},
			absentKeys:  []string{"segment_id", "next_base", "expires_at", "queued", "end_reason", "segments", "submitted", "submitted_segment_id"},
		},
		{
			name:        "submit_window_granted",
			event:       Event{ID: 19, Type: "submit_window_granted", At: at, Target: "main", SchemaVersion: 1},
			payloadKeys: []string{"window_id", "tag", "requested_by", "next_base", "expires_at", "queued"},
			zeroValues: map[string]any{
				"window_id": float64(0), "tag": "", "requested_by": "", "next_base": "",
				"expires_at": "0001-01-01T00:00:00Z", "queued": false,
			},
			absentKeys: []string{"segment_id", "position", "end_reason", "segments", "submitted", "submitted_segment_id"},
		},
		{
			name:        "submit_window_ended",
			event:       Event{ID: 20, Type: "submit_window_ended", At: at, Target: "main", SchemaVersion: 1},
			payloadKeys: []string{"window_id", "tag", "requested_by", "end_reason", "segments", "submitted", "submitted_segment_id"},
			zeroValues: map[string]any{
				"window_id": float64(0), "tag": "", "requested_by": "", "end_reason": "",
				"segments": float64(0), "submitted": float64(0), "submitted_segment_id": nil,
			},
			absentKeys: []string{"segment_id", "position", "next_base", "expires_at", "queued"},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			encoded, err := json.Marshal(testCase.event)
			if err != nil {
				t.Fatalf("marshalling Event: %v", err)
			}
			flat := wi1Decode(t, encoded)
			wantKeys := append(append([]string(nil), envelopeKeys...), testCase.payloadKeys...)
			slices.Sort(wantKeys)
			if gotKeys := wi1MapKeys(flat); !slices.Equal(gotKeys, wantKeys) {
				t.Errorf("Event JSON keys = %v, want %v: %s", gotKeys, wantKeys, encoded)
			}
			for field, want := range testCase.zeroValues {
				got, ok := flat[field]
				if !ok {
					t.Errorf("Event JSON lacks %q: %s", field, encoded)
					continue
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("Event JSON %s = %#v, want %#v: %s", field, got, want, encoded)
				}
			}
			for _, absent := range testCase.absentKeys {
				if _, ok := flat[absent]; ok {
					t.Errorf("Event JSON includes absent field %q: %s", absent, encoded)
				}
			}
			for _, internal := range []string{"segment_branch", "segment_head", "segment_session_id", "actor_session_id", "window_session_id"} {
				if _, ok := flat[internal]; ok {
					t.Errorf("Event JSON includes internal field %q: %s", internal, encoded)
				}
			}
		})
	}
}

func TestEventBreakageClosedExternalFixedBySerialization(t *testing.T) {
	at := time.Date(2026, 12, 14, 9, 42, 10, 0, time.UTC)
	fixedBy := FixedBy{SegmentID: 0, Head: "external-head"}
	payload := TargetBreakageClosedPayload{
		Target:        "main",
		SchemaVersion: 1,
		Since:         at.Add(-time.Minute),
		ClosedAt:      at,
		FixedBy:       fixedBy,
	}
	payloadRaw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshalling TargetBreakageClosedPayload: %v", err)
	}
	var payloadFixed struct {
		FixedBy json.RawMessage `json:"fixed_by"`
	}
	if uerr := json.Unmarshal(payloadRaw, &payloadFixed); uerr != nil {
		t.Fatalf("decoding TargetBreakageClosedPayload fixed_by: %v", uerr)
	}
	if got := string(payloadFixed.FixedBy); got != `{"segment_id":0,"head":"external-head"}` {
		t.Errorf("payload fixed_by JSON = %s, want exact segment_id 0 object", got)
	}

	event := Event{
		ID:            12,
		Type:          "target_breakage_closed",
		At:            at,
		Target:        "main",
		SchemaVersion: 1,
		Since:         at.Add(-time.Minute),
		ClosedAt:      at,
		FixedBy:       &fixedBy,
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshalling Event: %v", err)
	}
	fields := wi1Decode(t, encoded)
	fixed, ok := fields["fixed_by"].(map[string]any)
	if !ok {
		t.Fatalf("Event fixed_by = %#v, want object: %s", fields["fixed_by"], encoded)
	}
	if len(fixed) != 2 || fixed["segment_id"] != float64(0) || fixed["head"] != "external-head" {
		t.Errorf("Event fixed_by = %#v, want segment_id 0 and head external-head", fixed)
	}
	var decoded Event
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshalling Event: %v", err)
	}
	if decoded.FixedBy == nil || decoded.FixedBy.SegmentID != 0 || decoded.FixedBy.Head != "external-head" {
		t.Errorf("decoded fixed_by = %+v, want 0/external-head", decoded.FixedBy)
	}
}

func TestEventUnknownTypeAndUnmarshal(t *testing.T) {
	at := time.Date(2026, 12, 14, 9, 42, 10, 0, time.UTC)
	event := Event{
		ID:            99,
		Type:          "custom_event",
		At:            at,
		Target:        "main",
		SchemaVersion: 1,
		SegmentID:     42,
		Branch:        "train/main/custom",
		Reason:        "for fun",
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshalling unknown Event: %v", err)
	}
	flat := wi1Decode(t, encoded)
	if _, ok := flat["kind"]; ok {
		t.Errorf("unknown Event JSON includes zero kind: %s", encoded)
	}
	if flat["branch"] != "train/main/custom" || flat["reason"] != "for fun" {
		t.Errorf("unknown Event JSON = %s", encoded)
	}
	aliasEncoded, err := json.Marshal(eventWireAlias(event))
	if err != nil {
		t.Fatalf("marshalling eventWireAlias: %v", err)
	}
	if !bytes.Equal(encoded, aliasEncoded) {
		t.Errorf("unknown Event JSON = %s, eventWireAlias = %s", encoded, aliasEncoded)
	}

	started := at.Add(time.Second)
	finished := at.Add(2 * time.Minute)
	raw := []byte(`{
		"id":12,"type":"run_finished","at":"2026-12-14T09:42:10Z","target":"main","schema_version":1,
		"segment_id":42,"run_id":902,"run_url":"https://example.test/run","verdict":"failed",
		"conclusion":"failure","started_at":"2026-12-14T09:42:11Z","ended_at":"2026-12-14T09:44:10Z",
		"failed_jobs":["unit"],"failed_tests":["TestA"]
	}`)
	var decoded Event
	if err = json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshalling run_finished Event: %v", err)
	}
	if decoded.ID != 12 || decoded.Type != "run_finished" || !decoded.At.Equal(at) || decoded.Target != "main" || decoded.SchemaVersion != 1 {
		t.Errorf("Event envelope decoded as %+v", decoded)
	}
	if decoded.SegmentID != 42 || decoded.RunID != 902 || decoded.RunURL != "https://example.test/run" ||
		decoded.Verdict != "failed" || decoded.Conclusion != "failure" {
		t.Errorf("Event payload decoded as %+v", decoded)
	}
	if !decoded.StartedAt.Equal(started) || !decoded.EndedAt.Equal(finished) {
		t.Errorf("Event times decoded as started %v ended %v", decoded.StartedAt, decoded.EndedAt)
	}
	if !slices.Equal(decoded.FailedJobs, []string{"unit"}) || !slices.Equal(decoded.FailedTests, []string{"TestA"}) {
		t.Errorf("Event failed lists decoded as jobs %v tests %v", decoded.FailedJobs, decoded.FailedTests)
	}

	blockedRaw := []byte(`{
		"id":21,"type":"segment_blocked","at":"2026-12-14T09:42:10Z","target":"main","schema_version":1,
		"segment_id":42,"blocked_by":"branch_protected","detail":"rejected",
		"segment_branch":"train/main/custom","segment_head":"f3a9b0c","segment_session_id":7,"actor_session_id":8
	}`)
	var blocked Event
	if err = json.Unmarshal(blockedRaw, &blocked); err != nil {
		t.Fatalf("unmarshalling segment_blocked Event: %v", err)
	}
	if blocked.SegmentID != 42 || blocked.BlockedBy != "branch_protected" || blocked.Detail != "rejected" {
		t.Errorf("segment_blocked Event decoded as %+v", blocked)
	}
	blockedEncoded, err := json.Marshal(blocked)
	if err != nil {
		t.Fatalf("remarshalling segment_blocked Event: %v", err)
	}
	blockedFlat := wi1Decode(t, blockedEncoded)
	if got, want := wi1MapKeys(blockedFlat), []string{"at", "blocked_by", "detail", "id", "schema_version", "segment_id", "target", "type"}; !slices.Equal(got, want) {
		t.Errorf("segment_blocked Event JSON keys = %v, want %v: %s", got, want, blockedEncoded)
	}
	if blockedFlat["segment_id"] != float64(42) || blockedFlat["blocked_by"] != "branch_protected" || blockedFlat["detail"] != "rejected" {
		t.Errorf("segment_blocked Event JSON values = %v, want segment_id 42 blocked_by branch_protected detail rejected: %s", blockedFlat, blockedEncoded)
	}
	for _, internal := range []string{"segment_branch", "segment_head", "segment_session_id", "actor_session_id", "window_session_id"} {
		if _, ok := blockedFlat[internal]; ok {
			t.Errorf("segment_blocked Event JSON includes internal field %q: %s", internal, blockedEncoded)
		}
	}

	capacityRaw := []byte(`{
		"id":22,"type":"target_capacity_available","at":"2026-12-14T09:42:10Z","target":"main","schema_version":1,
		"open":2,"capacity":3,
		"segment_branch":"train/main/custom","segment_head":"f3a9b0c","segment_session_id":7,"actor_session_id":8
	}`)
	var capacity Event
	if err = json.Unmarshal(capacityRaw, &capacity); err != nil {
		t.Fatalf("unmarshalling target_capacity_available Event: %v", err)
	}
	if capacity.Open != 2 || capacity.Capacity != 3 {
		t.Errorf("target_capacity_available Event decoded as %+v", capacity)
	}
	capacityEncoded, err := json.Marshal(capacity)
	if err != nil {
		t.Fatalf("remarshalling target_capacity_available Event: %v", err)
	}
	capacityFlat := wi1Decode(t, capacityEncoded)
	if got, want := wi1MapKeys(capacityFlat), []string{"at", "capacity", "id", "open", "schema_version", "target", "type"}; !slices.Equal(got, want) {
		t.Errorf("target_capacity_available Event JSON keys = %v, want %v: %s", got, want, capacityEncoded)
	}
	if capacityFlat["open"] != float64(2) || capacityFlat["capacity"] != float64(3) {
		t.Errorf("target_capacity_available Event JSON values = %v, want open 2 capacity 3: %s", capacityFlat, capacityEncoded)
	}
	for _, internal := range []string{"segment_branch", "segment_head", "segment_session_id", "actor_session_id", "window_session_id"} {
		if _, ok := capacityFlat[internal]; ok {
			t.Errorf("target_capacity_available Event JSON includes internal field %q: %s", internal, capacityEncoded)
		}
	}

	windowRaw := []byte(`{
		"id":23,"type":"submit_window_ended","at":"2026-12-14T09:42:10Z","target":"main","schema_version":1,
		"window_id":7,"tag":"batch","requested_by":"engineer-1","end_reason":"submitted",
		"segments":2,"submitted":2,"submitted_segment_id":42,
		"window_session_id":9,"segment_branch":"train/main/custom","segment_head":"f3a9b0c","segment_session_id":7,"actor_session_id":8
	}`)
	var window Event
	if err = json.Unmarshal(windowRaw, &window); err != nil {
		t.Fatalf("unmarshalling submit_window_ended Event: %v", err)
	}
	if window.WindowID != 7 || window.Tag != "batch" || window.RequestedBy != "engineer-1" ||
		window.EndReason != "submitted" || window.Segments != 2 || window.Submitted != 2 ||
		window.SubmittedSegmentID == nil || *window.SubmittedSegmentID != 42 {
		t.Errorf("submit_window_ended Event decoded as %+v", window)
	}
	windowEncoded, err := json.Marshal(window)
	if err != nil {
		t.Fatalf("remarshalling submit_window_ended Event: %v", err)
	}
	windowFlat := wi1Decode(t, windowEncoded)
	if got, want := wi1MapKeys(windowFlat), []string{"at", "end_reason", "id", "requested_by", "schema_version", "segments", "submitted", "submitted_segment_id", "tag", "target", "type", "window_id"}; !slices.Equal(got, want) {
		t.Errorf("submit_window_ended Event JSON keys = %v, want %v: %s", got, want, windowEncoded)
	}
	if windowFlat["window_id"] != float64(7) || windowFlat["submitted_segment_id"] != float64(42) ||
		windowFlat["end_reason"] != "submitted" || windowFlat["segments"] != float64(2) || windowFlat["submitted"] != float64(2) {
		t.Errorf("submit_window_ended Event JSON values = %v: %s", windowFlat, windowEncoded)
	}
	for _, internal := range []string{"segment_branch", "segment_head", "segment_session_id", "actor_session_id", "window_session_id"} {
		if _, ok := windowFlat[internal]; ok {
			t.Errorf("submit_window_ended Event JSON includes internal field %q: %s", internal, windowEncoded)
		}
	}
}

func TestEventPayloadStructs(t *testing.T) {
	since := time.Date(2026, 12, 14, 9, 50, 0, 0, time.UTC)
	payloads := []struct {
		name   string
		value  any
		fields []string
	}{
		{"SegmentAcceptedPayload", SegmentAcceptedPayload{}, []string{"target", "schema_version", "segment_id", "kind", "branch", "base", "head", "tag", "requested_by", "reason", "voided_segments"}},
		{"SegmentRetryRequestedPayload", SegmentRetryRequestedPayload{}, []string{"target", "schema_version", "segment_id", "requested_by", "run_ids"}},
		{"RunStartedPayload", RunStartedPayload{}, []string{"target", "schema_version", "segment_id", "run_id", "run_url", "trigger", "started_at"}},
		{"RunFinishedPayload", RunFinishedPayload{}, []string{"target", "schema_version", "segment_id", "run_id", "run_url", "verdict", "conclusion", "started_at", "ended_at", "failed_jobs", "failed_tests"}},
		{"SegmentFailedPayload", SegmentFailedPayload{}, []string{"target", "schema_version", "segment_id", "run_ids", "failure"}},
		{"SegmentPassedPayload", SegmentPassedPayload{}, []string{"target", "schema_version", "segment_id", "run_ids", "accepted_failure", "reason"}},
		{"SegmentVoidedPayload", SegmentVoidedPayload{}, []string{"target", "schema_version", "segment_id", "branch", "head", "reason", "reason_detail", "by", "next_base"}},
		{"SegmentBlockedPayload", SegmentBlockedPayload{}, []string{"target", "schema_version", "segment_id", "blocked_by", "detail"}},
		{"SegmentLandedPayload", SegmentLandedPayload{}, []string{"target", "schema_version", "segment_id", "base", "head", "landed_at", "duration_seconds"}},
		{"TargetBreakageOpenedPayload", TargetBreakageOpenedPayload{}, []string{"target", "schema_version", "since", "failing", "last_passed"}},
		{"TargetBreakageClosedPayload", TargetBreakageClosedPayload{}, []string{"target", "schema_version", "since", "closed_at", "fixed_by"}},
		{"TargetPausedPayload", TargetPausedPayload{}, []string{"target", "schema_version", "since", "reason", "requested_by"}},
		{"TargetResumedPayload", TargetResumedPayload{}, []string{"target", "schema_version", "since", "reason", "requested_by"}},
		{"TargetChangedExternallyPayload", TargetChangedExternallyPayload{}, []string{"target", "schema_version", "previous_head", "new_head", "voided_segments"}},
		{"TargetMissingPayload", TargetMissingPayload{}, []string{"target", "schema_version", "last_head", "voided_segments"}},
		{"TargetCapacityAvailablePayload", TargetCapacityAvailablePayload{}, []string{"target", "schema_version", "open", "capacity"}},
		{"SubmitWindowClaimedPayload", SubmitWindowClaimedPayload{}, []string{"target", "schema_version", "window_id", "tag", "requested_by", "position"}},
		{"SubmitWindowGrantedPayload", SubmitWindowGrantedPayload{}, []string{"target", "schema_version", "window_id", "tag", "requested_by", "next_base", "expires_at", "queued"}},
		{"SubmitWindowEndedPayload", SubmitWindowEndedPayload{}, []string{"target", "schema_version", "window_id", "tag", "requested_by", "end_reason", "segments", "submitted", "submitted_segment_id"}},
	}
	for _, payload := range payloads {
		got := wi1JSONFields(reflect.TypeOf(payload.value))
		want := append([]string(nil), payload.fields...)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s JSON fields = %v, want %v", payload.name, got, want)
		}
	}
	paused := TargetPausedPayload{Target: "main", SchemaVersion: 1, Since: since, Reason: "incident", RequestedBy: "op"}
	encoded, err := json.Marshal(paused)
	if err != nil {
		t.Fatalf("marshalling TargetPausedPayload: %v", err)
	}
	for _, field := range []string{"target", "schema_version", "since", "reason", "requested_by"} {
		if !bytes.Contains(encoded, []byte(`"`+field+`"`)) {
			t.Errorf("TargetPausedPayload JSON %s lacks %q", encoded, field)
		}
	}

	tagCases := []struct {
		value any
		want  map[string]string
	}{
		{
			value: SegmentBlockedPayload{},
			want: map[string]string{
				"Target":        "target,omitempty",
				"SchemaVersion": "schema_version,omitempty",
				"SegmentID":     "segment_id",
				"BlockedBy":     "blocked_by",
				"Detail":        "detail",
			},
		},
		{
			value: TargetCapacityAvailablePayload{},
			want: map[string]string{
				"Target":        "target",
				"SchemaVersion": "schema_version,omitempty",
				"Open":          "open",
				"Capacity":      "capacity",
			},
		},
		{
			value: SubmitWindowClaimedPayload{},
			want: map[string]string{
				"Target":        "target",
				"SchemaVersion": "schema_version,omitempty",
				"WindowID":      "window_id",
				"Tag":           "tag",
				"RequestedBy":   "requested_by",
				"Position":      "position",
			},
		},
		{
			value: SubmitWindowGrantedPayload{},
			want: map[string]string{
				"Target":        "target",
				"SchemaVersion": "schema_version,omitempty",
				"WindowID":      "window_id",
				"Tag":           "tag",
				"RequestedBy":   "requested_by",
				"NextBase":      "next_base",
				"ExpiresAt":     "expires_at",
				"Queued":        "queued",
			},
		},
		{
			value: SubmitWindowEndedPayload{},
			want: map[string]string{
				"Target":             "target",
				"SchemaVersion":      "schema_version,omitempty",
				"WindowID":           "window_id",
				"Tag":                "tag",
				"RequestedBy":        "requested_by",
				"EndReason":          "end_reason",
				"Segments":           "segments",
				"Submitted":          "submitted",
				"SubmittedSegmentID": "submitted_segment_id",
			},
		},
	}
	for _, testCase := range tagCases {
		typ := reflect.TypeOf(testCase.value)
		if typ.NumField() != len(testCase.want) {
			t.Errorf("%s has %d fields, want %d", typ.Name(), typ.NumField(), len(testCase.want))
		}
		for name, wantTag := range testCase.want {
			field, ok := typ.FieldByName(name)
			if !ok {
				t.Errorf("%s lacks field %s", typ.Name(), name)
				continue
			}
			if got := field.Tag.Get("json"); got != wantTag {
				t.Errorf("%s.%s json tag = %q, want %q", typ.Name(), name, got, wantTag)
			}
		}
	}

	blockedZero, err := json.Marshal(SegmentBlockedPayload{})
	if err != nil {
		t.Fatalf("marshalling zero SegmentBlockedPayload: %v", err)
	}
	blockedFields := wi1Decode(t, blockedZero)
	if got, want := wi1MapKeys(blockedFields), []string{"blocked_by", "detail", "segment_id"}; !slices.Equal(got, want) {
		t.Errorf("zero SegmentBlockedPayload keys = %v, want %v", got, want)
	}
	if blockedFields["segment_id"] != float64(0) || blockedFields["blocked_by"] != "" || blockedFields["detail"] != "" {
		t.Errorf("zero SegmentBlockedPayload = %s", blockedZero)
	}
	blockedFull, err := json.Marshal(SegmentBlockedPayload{Target: "main", SchemaVersion: 1, SegmentID: 42, BlockedBy: "branch_protected", Detail: "rejected"})
	if err != nil {
		t.Fatalf("marshalling SegmentBlockedPayload: %v", err)
	}
	if got, want := wi1MapKeys(wi1Decode(t, blockedFull)), []string{"blocked_by", "detail", "schema_version", "segment_id", "target"}; !slices.Equal(got, want) {
		t.Errorf("SegmentBlockedPayload keys = %v, want %v", got, want)
	}

	capacityZero, err := json.Marshal(TargetCapacityAvailablePayload{})
	if err != nil {
		t.Fatalf("marshalling zero TargetCapacityAvailablePayload: %v", err)
	}
	capacityFields := wi1Decode(t, capacityZero)
	if got, want := wi1MapKeys(capacityFields), []string{"capacity", "open", "target"}; !slices.Equal(got, want) {
		t.Errorf("zero TargetCapacityAvailablePayload keys = %v, want %v", got, want)
	}
	if capacityFields["target"] != "" || capacityFields["open"] != float64(0) || capacityFields["capacity"] != float64(0) {
		t.Errorf("zero TargetCapacityAvailablePayload = %s", capacityZero)
	}
	capacityFull, err := json.Marshal(TargetCapacityAvailablePayload{Target: "main", SchemaVersion: 1, Open: 2, Capacity: 3})
	if err != nil {
		t.Fatalf("marshalling TargetCapacityAvailablePayload: %v", err)
	}
	if got, want := wi1MapKeys(wi1Decode(t, capacityFull)), []string{"capacity", "open", "schema_version", "target"}; !slices.Equal(got, want) {
		t.Errorf("TargetCapacityAvailablePayload keys = %v, want %v", got, want)
	}
}

// TestEventReadRoundTripNonZeroUnionFields checks stored blocked and capacity rows keep their nonzero JSON values through ReadEvents.
func TestEventReadRoundTripNonZeroUnionFields(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	at := env.now
	storeTestAppend(t, env.db, env.svc.store, env.repo, "main",
		EventDraft{
			Type: eventTypeSegmentBlocked,
			At:   at,
			Payload: SegmentBlockedPayload{
				Target: "main", SchemaVersion: 1, SegmentID: 42, BlockedBy: "branch_protected", Detail: "rejected",
			},
		},
		EventDraft{
			Type: eventTypeTargetCapacityAvailable,
			At:   at.Add(time.Second),
			Payload: TargetCapacityAvailablePayload{
				Target: "main", SchemaVersion: 1, Open: 2, Capacity: 3,
			},
		},
	)
	page, err := env.svc.ReadEvents(context.Background(), EventsQuery{Target: "main", Since: readEventsInt64Ptr(0)})
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	if len(page.Events) != 2 {
		t.Fatalf("events = %d, want 2", len(page.Events))
	}
	blockedRaw, err := json.Marshal(page.Events[0])
	if err != nil {
		t.Fatalf("marshalling segment_blocked: %v", err)
	}
	blockedFlat := wi1Decode(t, blockedRaw)
	if blockedFlat["segment_id"] != float64(42) || blockedFlat["blocked_by"] != "branch_protected" || blockedFlat["detail"] != "rejected" {
		t.Errorf("segment_blocked JSON values = %v: %s", blockedFlat, blockedRaw)
	}
	capacityRaw, err := json.Marshal(page.Events[1])
	if err != nil {
		t.Fatalf("marshalling target_capacity_available: %v", err)
	}
	capacityFlat := wi1Decode(t, capacityRaw)
	if capacityFlat["open"] != float64(2) || capacityFlat["capacity"] != float64(3) {
		t.Errorf("target_capacity_available JSON values = %v: %s", capacityFlat, capacityRaw)
	}
}

// TestEventTypeConstants checks the 19 train event type constants have their documented wire values and do not collide.
func TestEventTypeConstants(t *testing.T) {
	cases := []struct {
		name  string
		value string
		want  string
	}{
		{"eventTypeSegmentAccepted", eventTypeSegmentAccepted, "segment_accepted"},
		{"eventTypeSegmentRetryRequested", eventTypeSegmentRetryRequested, "segment_retry_requested"},
		{"eventTypeRunStarted", eventTypeRunStarted, "run_started"},
		{"eventTypeRunFinished", eventTypeRunFinished, "run_finished"},
		{"eventTypeSegmentFailed", eventTypeSegmentFailed, "segment_failed"},
		{"eventTypeSegmentPassed", eventTypeSegmentPassed, "segment_passed"},
		{"eventTypeSegmentVoided", eventTypeSegmentVoided, "segment_voided"},
		{"eventTypeSegmentBlocked", eventTypeSegmentBlocked, "segment_blocked"},
		{"eventTypeSegmentLanded", eventTypeSegmentLanded, "segment_landed"},
		{"eventTypeTargetBreakageOpened", eventTypeTargetBreakageOpened, "target_breakage_opened"},
		{"eventTypeTargetBreakageClosed", eventTypeTargetBreakageClosed, "target_breakage_closed"},
		{"eventTypeTargetPaused", eventTypeTargetPaused, "target_paused"},
		{"eventTypeTargetResumed", eventTypeTargetResumed, "target_resumed"},
		{"eventTypeTargetChangedExternally", eventTypeTargetChangedExternally, "target_changed_externally"},
		{"eventTypeTargetMissing", eventTypeTargetMissing, "target_missing"},
		{"eventTypeTargetCapacityAvailable", eventTypeTargetCapacityAvailable, "target_capacity_available"},
		{"eventTypeSubmitWindowClaimed", eventTypeSubmitWindowClaimed, "submit_window_claimed"},
		{"eventTypeSubmitWindowGranted", eventTypeSubmitWindowGranted, "submit_window_granted"},
		{"eventTypeSubmitWindowEnded", eventTypeSubmitWindowEnded, "submit_window_ended"},
	}
	if len(cases) != 19 {
		t.Fatalf("event type constant count = %d, want 19", len(cases))
	}
	seen := make(map[string]string, len(cases))
	for _, testCase := range cases {
		if testCase.value != testCase.want {
			t.Errorf("%s = %q, want %q", testCase.name, testCase.value, testCase.want)
		}
		if previous, ok := seen[testCase.value]; ok {
			t.Errorf("%s duplicates %s value %q", testCase.name, previous, testCase.value)
		}
		seen[testCase.value] = testCase.name
	}
}

// TestEventBatchMetadataZeroValue checks eventBatch internal metadata fields default to zero and never appear in event JSON.
func TestEventBatchMetadataZeroValue(t *testing.T) {
	var batch eventBatch
	if len(batch.drafts) != 0 {
		t.Errorf("zero eventBatch drafts = %v, want empty", batch.drafts)
	}
	if batch.actorSessionID != 0 {
		t.Errorf("zero eventBatch actorSessionID = %d, want 0", batch.actorSessionID)
	}
	if batch.recheckCapacity {
		t.Error("zero eventBatch recheckCapacity = true, want false")
	}

	typ := reflect.TypeOf(eventBatch{})
	if field, ok := typ.FieldByName("actorSessionID"); !ok || field.Type != reflect.TypeOf(session.SessionID(0)) {
		t.Errorf("eventBatch.actorSessionID field = %#v, want session.SessionID", field)
	}
	if field, ok := typ.FieldByName("recheckCapacity"); !ok || field.Type != reflect.TypeOf(false) {
		t.Errorf("eventBatch.recheckCapacity field = %#v, want bool", field)
	}

	batch.actorSessionID = session.SessionID(7)
	batch.recheckCapacity = true
	at := time.Date(2026, 12, 14, 9, 42, 10, 0, time.UTC)
	encoded, err := json.Marshal(Event{ID: 1, Type: eventTypeSegmentBlocked, At: at, Target: "main", SchemaVersion: 1})
	if err != nil {
		t.Fatalf("marshalling Event: %v", err)
	}
	fields := wi1Decode(t, encoded)
	for _, internal := range []string{"actor_session_id", "recheck_capacity", "segment_branch", "segment_head", "segment_session_id", "window_session_id"} {
		if _, ok := fields[internal]; ok {
			t.Errorf("Event JSON includes internal field %q: %s", internal, encoded)
		}
	}
	for name, value := range map[string]any{
		"SegmentBlockedPayload":          SegmentBlockedPayload{},
		"TargetCapacityAvailablePayload": TargetCapacityAvailablePayload{},
	} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshalling %s: %v", name, err)
		}
		for _, internal := range []string{"actor_session_id", "recheck_capacity"} {
			if _, ok := wi1Decode(t, raw)[internal]; ok {
				t.Errorf("%s JSON includes internal field %q: %s", name, internal, raw)
			}
		}
	}
}
