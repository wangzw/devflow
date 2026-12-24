package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const trainHelperScenarioName = "unit-train-helper"

func init() {
	evals.RegisterFakeDemo(trainHelperScenarioName, func(d evals.Demo) {
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	})
}

func trainHelperMarshal(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshaling helper fixture: %v", err)
	}
	return raw
}

func trainHelperFailureCheck() map[string]any {
	return map[string]any{
		"check":      "unit",
		"app_id":     int64(15368),
		"source":     "check_run",
		"run_id":     int64(902),
		"job":        "unit",
		"tests":      []any{"TestCacheEviction"},
		"conclusion": "failure",
		"state":      nil,
		"log_url":    "https://github.example/acme/demo/actions/runs/902",
		"target_url": nil,
	}
}

func trainHelperFailureEvidence() map[string]any {
	return map[string]any{
		"checks":          []any{trainHelperFailureCheck()},
		"diff_files":      []any{"internal/cache/eviction.go"},
		"diff_file_count": 1,
		"attempts":        1,
	}
}

func trainHelperStatusSegment() map[string]any {
	return map[string]any{
		"segment_id":     int64(42),
		"kind":           "segment",
		"branch":         "train/main/20261214-093500",
		"base":           "base-42",
		"head":           "head-42",
		"state":          "checking",
		"check_pr":       101,
		"tag":            "issue-66",
		"requested_by":   "engineer/session-b",
		"accepted_at":    "2026-12-14T09:35:40Z",
		"blocked_by":     "waiting_for_check",
		"blocked_detail": "2 required checks pending",
		"failure":        nil,
	}
}

func trainHelperStatus() map[string]any {
	return map[string]any{
		"target":      "main",
		"target_head": "head-main",
		"next_base":   "head-42",
		"segments":    []any{trainHelperStatusSegment()},
		"resources": map[string]any{
			"hosted": map[string]any{
				"max_concurrent_jobs": 4,
				"in_progress":         1,
				"pending":             2,
				"available":           1,
			},
		},
		"broken":      nil,
		"paused":      false,
		"observed_at": "2026-12-14T09:40:05Z",
	}
}

func trainHelperSegment() map[string]any {
	return map[string]any{
		"segment_id":       int64(42),
		"target":           "main",
		"branch":           "train/main/20261214-093500",
		"base":             "base-42",
		"head":             "head-42",
		"tag":              "issue-66",
		"state":            "checking",
		"accepted_failure": false,
		"failed":           false,
	}
}

func trainHelperNotifyTrainNotice() map[string]any {
	return map[string]any{
		"number":     int64(7),
		"at":         "2026-12-14T09:40:06Z",
		"project":    "acme/demo",
		"event":      "segment-failed",
		"text":       "Merge segment 42 failed",
		"recipients": []any{"engineer-1"},
		"train": map[string]any{
			"target":     "main",
			"event_id":   int64(812),
			"segment_id": int64(42),
		},
		"delayed": true,
	}
}

func trainHelperNotifyAnomalyNotice() map[string]any {
	return map[string]any{
		"number":           int64(8),
		"at":               "2026-12-14T09:40:07Z",
		"project":          "acme/demo",
		"event":            "anomaly",
		"text":             "Overdue unit",
		"recipients":       []any{"architect-a"},
		"anomalies":        []any{4, 9},
		"closed_anomalies": []any{4},
	}
}

func trainHelperNotifyPage(notices ...any) map[string]any {
	if notices == nil {
		notices = []any{}
	}
	page := map[string]any{
		"notifications": notices,
		"wake":          false,
	}
	var last int64
	for _, notice := range notices {
		if m, ok := notice.(map[string]any); ok {
			if number, ok := m["number"].(int64); ok && number > last {
				last = number
			}
		}
	}
	if last > 0 {
		page["last"] = last
	}
	return page
}

func TestTrainHelperDecodeTrainStatus(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		status, err := decodeTrainStatusResponse(trainHelperMarshal(t, trainHelperStatus()))
		if err != nil {
			t.Fatalf("decodeTrainStatusResponse: %v", err)
		}
		if status.Target != "main" || status.TargetHead != "head-main" || status.NextBase != "head-42" {
			t.Fatalf("status target fields = %+v", status)
		}
		if !status.ObservedAt.Equal(time.Date(2026, 12, 14, 9, 40, 5, 0, time.UTC)) {
			t.Fatalf("observed_at = %s", status.ObservedAt)
		}
		if status.Resources.Hosted == nil || status.Resources.Hosted.Pending != 2 || status.Resources.Hosted.InProgress != 1 {
			t.Fatalf("hosted resources = %+v", status.Resources.Hosted)
		}
		if len(status.Segments) != 1 {
			t.Fatalf("segments = %+v, want 1", status.Segments)
		}
		seg := status.Segments[0]
		if seg.SegmentID != 42 || seg.State != "checking" || seg.BlockedBy != "waiting_for_check" {
			t.Fatalf("segment = %+v", seg)
		}
		if seg.CheckPR == nil || *seg.CheckPR != 101 {
			t.Fatalf("check_pr = %v, want 101", seg.CheckPR)
		}
		if seg.BlockedDetail == nil || *seg.BlockedDetail != "2 required checks pending" {
			t.Fatalf("blocked_detail = %v", seg.BlockedDetail)
		}
	})

	t.Run("paused and failed evidence", func(t *testing.T) {
		fixture := trainHelperStatus()
		fixture["paused"] = map[string]any{
			"since":  "2026-12-14T09:41:00Z",
			"reason": "maintenance",
		}
		seg := trainHelperStatusSegment()
		seg["state"] = "failed"
		seg["blocked_by"] = "failure_pending"
		seg["blocked_detail"] = nil
		seg["failure"] = trainHelperFailureEvidence()
		fixture["segments"] = []any{seg}
		status, err := decodeTrainStatusResponse(trainHelperMarshal(t, fixture))
		if err != nil {
			t.Fatalf("decodeTrainStatusResponse: %v", err)
		}
		if !status.Paused.Paused || status.Paused.Reason != "maintenance" || status.Paused.Since.IsZero() {
			t.Fatalf("paused = %+v", status.Paused)
		}
		failure := status.Segments[0].Failure
		if failure == nil || len(failure.Checks) != 1 || failure.Checks[0].Check != "unit" ||
			len(failure.Checks[0].Tests) != 1 || failure.Checks[0].Tests[0] != "TestCacheEviction" ||
			failure.Checks[0].LogURL == nil || *failure.Checks[0].LogURL != "https://github.example/acme/demo/actions/runs/902" ||
			failure.DiffFileCount != 1 || failure.Attempts != 1 {
			t.Fatalf("failure evidence = %+v", failure)
		}
	})

	cases := []struct {
		name   string
		mutate func(map[string]any)
		want   []string
	}{
		{
			name: "missing hosted pending",
			mutate: func(m map[string]any) {
				delete(m["resources"].(map[string]any)["hosted"].(map[string]any), "pending")
			},
			want: []string{"train.status response", "resources.hosted", "missing pending field"},
		},
		{
			name: "missing segment state",
			mutate: func(m map[string]any) {
				delete(m["segments"].([]any)[0].(map[string]any), "state")
			},
			want: []string{"train.status response", "segment 42", "missing state field"},
		},
		{
			name: "missing segment failure key",
			mutate: func(m map[string]any) {
				delete(m["segments"].([]any)[0].(map[string]any), "failure")
			},
			want: []string{"train.status response", "segment 42", "missing failure field"},
		},
		{
			name:   "missing next base",
			mutate: func(m map[string]any) { delete(m, "next_base") },
			want:   []string{"train.status response", "missing next_base field"},
		},
		{
			name:   "empty target head",
			mutate: func(m map[string]any) { m["target_head"] = "" },
			want:   []string{"train.status response", "target_head is empty"},
		},
		{
			name:   "zero observed at",
			mutate: func(m map[string]any) { m["observed_at"] = "0001-01-01T00:00:00Z" },
			want:   []string{"train.status response", "observed_at is zero"},
		},
		{
			name:   "missing resources hosted",
			mutate: func(m map[string]any) { delete(m["resources"].(map[string]any), "hosted") },
			want:   []string{"train.status response", "resources", "missing hosted field"},
		},
		{
			name:   "non-array segments",
			mutate: func(m map[string]any) { m["segments"] = map[string]any{} },
			want:   []string{"train.status response", "segments field is not an array"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := trainHelperStatus()
			tc.mutate(fixture)
			_, err := decodeTrainStatusResponse(trainHelperMarshal(t, fixture))
			if err == nil {
				t.Fatal("decodeTrainStatusResponse succeeded, want error")
			}
			if !errors.Is(err, errTrainResponseDecode) {
				t.Fatalf("error %v does not wrap errTrainResponseDecode", err)
			}
			for _, part := range tc.want {
				if !strings.Contains(err.Error(), part) {
					t.Fatalf("error %q missing %q", err, part)
				}
			}
		})
	}

	t.Run("invalid json", func(t *testing.T) {
		_, err := decodeTrainStatusResponse(json.RawMessage(`{"target":`))
		if err == nil || !strings.Contains(err.Error(), "train.status response") {
			t.Fatalf("error = %v, want train.status context", err)
		}
	})
}

func TestTrainHelperDecodeTrainSegment(t *testing.T) {
	t.Run("landed", func(t *testing.T) {
		fixture := trainHelperSegment()
		fixture["state"] = "landed"
		fixture["landed_at"] = "2026-12-14T09:45:00Z"
		seg, err := decodeTrainSegmentResponse(trainHelperMarshal(t, fixture))
		if err != nil {
			t.Fatalf("decodeTrainSegmentResponse: %v", err)
		}
		if seg.SegmentID != 42 || seg.State != "landed" || seg.LandedAt == nil ||
			!seg.LandedAt.Equal(time.Date(2026, 12, 14, 9, 45, 0, 0, time.UTC)) {
			t.Fatalf("segment = %+v", seg)
		}
	})

	t.Run("voided", func(t *testing.T) {
		fixture := trainHelperSegment()
		fixture["state"] = "voided"
		fixture["failed"] = true
		fixture["failure"] = trainHelperFailureEvidence()
		fixture["voided"] = map[string]any{
			"reason":        "timeout",
			"reason_detail": "checks timed out",
			"at":            "2026-12-14T10:12:10Z",
		}
		seg, err := decodeTrainSegmentResponse(trainHelperMarshal(t, fixture))
		if err != nil {
			t.Fatalf("decodeTrainSegmentResponse: %v", err)
		}
		if seg.Voided == nil || seg.Voided.Reason != "timeout" || seg.Voided.ReasonDetail != "checks timed out" ||
			!seg.Voided.At.Equal(time.Date(2026, 12, 14, 10, 12, 10, 0, time.UTC)) {
			t.Fatalf("voided = %+v", seg.Voided)
		}
		if !seg.Failed || seg.Failure == nil {
			t.Fatalf("failed segment = %+v", seg)
		}
	})

	t.Run("failed with failure evidence", func(t *testing.T) {
		fixture := trainHelperSegment()
		fixture["state"] = "failed"
		fixture["failed"] = true
		fixture["failure"] = trainHelperFailureEvidence()
		seg, err := decodeTrainSegmentResponse(trainHelperMarshal(t, fixture))
		if err != nil {
			t.Fatalf("decodeTrainSegmentResponse: %v", err)
		}
		if !seg.Failed || seg.Failure == nil || len(seg.Failure.Checks) != 1 {
			t.Fatalf("segment = %+v", seg)
		}
	})

	cases := []struct {
		name   string
		mutate func(map[string]any)
		want   []string
	}{
		{
			name:   "missing state",
			mutate: func(m map[string]any) { delete(m, "state") },
			want:   []string{"train.segment response", "segment 42", "missing state field"},
		},
		{
			name:   "missing tag",
			mutate: func(m map[string]any) { delete(m, "tag") },
			want:   []string{"train.segment response", "segment 42", "missing tag field"},
		},
		{
			name: "landed without landed_at",
			mutate: func(m map[string]any) {
				m["state"] = "landed"
			},
			want: []string{"train.segment response", "segment 42", "state is landed but landed_at is missing"},
		},
		{
			name: "voided without voided",
			mutate: func(m map[string]any) {
				m["state"] = "voided"
			},
			want: []string{"train.segment response", "segment 42", "state is voided but voided is missing"},
		},
		{
			name:   "missing segment id",
			mutate: func(m map[string]any) { delete(m, "segment_id") },
			want:   []string{"train.segment response", "missing segment_id field"},
		},
		{
			name: "failure check missing tests",
			mutate: func(m map[string]any) {
				m["state"] = "failed"
				m["failed"] = true
				failure := trainHelperFailureEvidence()
				delete(failure["checks"].([]any)[0].(map[string]any), "tests")
				m["failure"] = failure
			},
			want: []string{"train.segment response", "segment 42", "failure", "checks[0]", "missing tests field"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := trainHelperSegment()
			tc.mutate(fixture)
			_, err := decodeTrainSegmentResponse(trainHelperMarshal(t, fixture))
			if err == nil {
				t.Fatal("decodeTrainSegmentResponse succeeded, want error")
			}
			if !errors.Is(err, errTrainResponseDecode) {
				t.Fatalf("error %v does not wrap errTrainResponseDecode", err)
			}
			for _, part := range tc.want {
				if !strings.Contains(err.Error(), part) {
					t.Fatalf("error %q missing %q", err, part)
				}
			}
		})
	}

	t.Run("invalid json", func(t *testing.T) {
		_, err := decodeTrainSegmentResponse(json.RawMessage(`[]`))
		if err == nil || !strings.Contains(err.Error(), "train.segment response") {
			t.Fatalf("error = %v, want train.segment context", err)
		}
	})
}

func TestTrainHelperDecodeNotifyPage(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		fixture := trainHelperNotifyPage(trainHelperNotifyTrainNotice(), trainHelperNotifyAnomalyNotice())
		fixture["last"] = int64(8)
		page, err := decodeTrainNotifyPage(trainHelperMarshal(t, fixture))
		if err != nil {
			t.Fatalf("decodeTrainNotifyPage: %v", err)
		}
		if len(page.Notifications) != 2 || page.Last == nil || *page.Last != 8 {
			t.Fatalf("page = %+v", page)
		}
		trainNotice := page.Notifications[0]
		if trainNotice.Number != 7 || trainNotice.Event != "segment-failed" || !trainNotice.Delayed ||
			trainNotice.Train == nil || trainNotice.Train.Target != "main" ||
			trainNotice.Train.EventID != 812 || trainNotice.Train.SegmentID == nil || *trainNotice.Train.SegmentID != 42 {
			t.Fatalf("train notification = %+v", trainNotice)
		}
		anomalyNotice := page.Notifications[1]
		if !reflect.DeepEqual(anomalyNotice.Anomalies, []int64{4, 9}) ||
			!reflect.DeepEqual(anomalyNotice.ClosedAnomalies, []int64{4}) {
			t.Fatalf("anomaly notification = %+v", anomalyNotice)
		}
	})

	t.Run("reset without notifications", func(t *testing.T) {
		page, err := decodeTrainNotifyPage(json.RawMessage(`{"notifications":[],"reset":true,"wake":true}`))
		if err != nil {
			t.Fatalf("decodeTrainNotifyPage: %v", err)
		}
		if !page.Reset || !page.Wake || page.Last != nil || len(page.Notifications) != 0 {
			t.Fatalf("page = %+v", page)
		}
	})

	t.Run("more", func(t *testing.T) {
		fixture := trainHelperNotifyPage(trainHelperNotifyTrainNotice())
		fixture["last"] = int64(7)
		fixture["more"] = true
		page, err := decodeTrainNotifyPage(trainHelperMarshal(t, fixture))
		if err != nil {
			t.Fatalf("decodeTrainNotifyPage: %v", err)
		}
		if !page.More {
			t.Fatal("page.More = false, want true")
		}
	})

	cases := []struct {
		name string
		raw  json.RawMessage
		want []string
	}{
		{
			name: "missing notifications",
			raw:  json.RawMessage(`{"wake":false}`),
			want: []string{"notify.events response", "missing notifications field"},
		},
		{
			name: "missing wake",
			raw:  json.RawMessage(`{"notifications":[]}`),
			want: []string{"notify.events response", "missing wake field"},
		},
		{
			name: "non-array notifications",
			raw:  json.RawMessage(`{"notifications":{},"wake":false}`),
			want: []string{"notify.events response", "notifications field is not an array"},
		},
		{
			name: "last mismatch",
			raw:  json.RawMessage(`{"notifications":[` + string(trainHelperMarshal(t, trainHelperNotifyTrainNotice())) + `],"last":9,"wake":false}`),
			want: []string{"notify.events response", "last = 9", "want highest returned notification 7"},
		},
		{
			name: "more false present",
			raw:  json.RawMessage(`{"notifications":[],"more":false,"wake":false}`),
			want: []string{"notify.events response", "more=false"},
		},
		{
			name: "delayed false present",
			raw: json.RawMessage(`{"notifications":[{` +
				`"number":1,"at":"2026-12-14T09:40:06Z","event":"segment-failed","text":"x","recipients":[],"delayed":false` +
				`}],"last":1,"wake":false}`),
			want: []string{"notify.events response", "notification 1", "delayed=false"},
		},
		{
			name: "missing notification event",
			raw: json.RawMessage(`{"notifications":[{` +
				`"number":1,"at":"2026-12-14T09:40:06Z","text":"x","recipients":[]` +
				`}],"last":1,"wake":false}`),
			want: []string{"notify.events response", "notification 1", "missing event field"},
		},
		{
			name: "train missing target",
			raw: json.RawMessage(`{"notifications":[{` +
				`"number":1,"at":"2026-12-14T09:40:06Z","event":"segment-failed","text":"x","recipients":[],` +
				`"train":{"event_id":812}` +
				`}],"last":1,"wake":false}`),
			want: []string{"notify.events response", "notification 1", "train", "missing target field"},
		},
		{
			name: "train segment id zero",
			raw: json.RawMessage(`{"notifications":[{` +
				`"number":1,"at":"2026-12-14T09:40:06Z","event":"segment-failed","text":"x","recipients":[],` +
				`"train":{"target":"main","event_id":812,"segment_id":0}` +
				`}],"last":1,"wake":false}`),
			want: []string{"notify.events response", "notification 1", "train.segment_id must be a positive integer"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeTrainNotifyPage(tc.raw)
			if err == nil {
				t.Fatal("decodeTrainNotifyPage succeeded, want error")
			}
			if !errors.Is(err, errTrainResponseDecode) {
				t.Fatalf("error %v does not wrap errTrainResponseDecode", err)
			}
			for _, part := range tc.want {
				if !strings.Contains(err.Error(), part) {
					t.Fatalf("error %q missing %q", err, part)
				}
			}
		})
	}
}

func TestTrainHelperConditionChecks(t *testing.T) {
	status, err := decodeTrainStatusResponse(trainHelperMarshal(t, trainHelperStatus()))
	if err != nil {
		t.Fatalf("decodeTrainStatusResponse: %v", err)
	}
	if seg, ok := status.segment(42); !ok || seg.State != "checking" {
		t.Fatalf("segment(42) = %+v, %v", seg, ok)
	}
	if _, ok := status.segment(99); ok {
		t.Fatal("segment(99) found, want false")
	}
	if !trainStatusObservedAtOrAfterAccepted(status, 42) {
		t.Fatal("observed_at after accepted_at = false, want true")
	}
	status.ObservedAt = status.Segments[0].AcceptedAt.Add(-time.Second)
	if trainStatusObservedAtOrAfterAccepted(status, 42) {
		t.Fatal("observed_at before accepted_at = true, want false")
	}
	status.ObservedAt = status.Segments[0].AcceptedAt
	if !trainStatusObservedAtOrAfterAccepted(status, 42) {
		t.Fatal("observed_at equal to accepted_at = false, want true")
	}
	if trainStatusObservedAtOrAfterAccepted(status, 99) {
		t.Fatal("observed_at check for missing segment = true, want false")
	}
	if !trainSegmentInState(trainSegmentResponse{State: "landed"}, "landed") {
		t.Fatal("trainSegmentInState landed = false, want true")
	}
	if trainSegmentInState(trainSegmentResponse{State: "checking"}, "landed") {
		t.Fatal("trainSegmentInState landed = true, want false")
	}

	trainNotice, err := decodeTrainNotifyPage(trainHelperMarshal(t, trainHelperNotifyPage(trainHelperNotifyTrainNotice())))
	if err != nil {
		t.Fatalf("decode train notice: %v", err)
	}
	anomalyNotice, err := decodeTrainNotifyPage(trainHelperMarshal(t, trainHelperNotifyPage(trainHelperNotifyAnomalyNotice())))
	if err != nil {
		t.Fatalf("decode anomaly notice: %v", err)
	}
	trainEvent := trainNotice.Notifications[0]
	anomalyEvent := anomalyNotice.Notifications[0]

	cases := []struct {
		name   string
		filter trainNotifyFilter
		event  trainNotifyEvent
		want   bool
	}{
		{name: "empty filter", event: trainEvent, want: true},
		{name: "project match", filter: trainNotifyFilter{Project: "acme/demo"}, event: trainEvent, want: true},
		{name: "project mismatch", filter: trainNotifyFilter{Project: "other/repo"}, event: trainEvent, want: false},
		{name: "event match", filter: trainNotifyFilter{Event: "anomaly"}, event: anomalyEvent, want: true},
		{name: "event mismatch", filter: trainNotifyFilter{Event: "anomaly"}, event: trainEvent, want: false},
		{name: "train target match", filter: trainNotifyFilter{TrainTarget: "main"}, event: trainEvent, want: true},
		{name: "train target mismatch", filter: trainNotifyFilter{TrainTarget: "release"}, event: trainEvent, want: false},
		{name: "train event id match", filter: trainNotifyFilter{TrainEventID: 812}, event: trainEvent, want: true},
		{name: "train event id mismatch", filter: trainNotifyFilter{TrainEventID: 811}, event: trainEvent, want: false},
		{name: "train segment match", filter: trainNotifyFilter{TrainSegmentID: 42}, event: trainEvent, want: true},
		{name: "train segment mismatch", filter: trainNotifyFilter{TrainSegmentID: 43}, event: trainEvent, want: false},
		{name: "train filter without metadata", filter: trainNotifyFilter{TrainSegmentID: 42}, event: anomalyEvent, want: false},
		{name: "text match", filter: trainNotifyFilter{TextContains: "segment 42"}, event: trainEvent, want: true},
		{name: "text mismatch", filter: trainNotifyFilter{TextContains: "SEGMENT 42"}, event: trainEvent, want: false},
		{name: "delayed notice matches", filter: trainNotifyFilter{Event: "segment-failed", TextContains: "failed"}, event: trainEvent, want: true},
		{name: "closed anomaly notice matches", filter: trainNotifyFilter{Event: "anomaly", TextContains: "Overdue"}, event: anomalyEvent, want: true},
		{
			name: "combined",
			filter: trainNotifyFilter{
				Project: "acme/demo", Event: "segment-failed", TrainTarget: "main",
				TrainEventID: 812, TrainSegmentID: 42, TextContains: "failed",
			},
			event: trainEvent,
			want:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.filter.matches(tc.event); got != tc.want {
				t.Fatalf("matches() = %v, want %v", got, tc.want)
			}
		})
	}

	targetLevel := trainNotifyEvent{Train: &trainNotifyTrain{Target: "main", EventID: 9}}
	if (trainNotifyFilter{TrainSegmentID: 42}).matches(targetLevel) {
		t.Fatal("target-level notification matched a segment filter")
	}
	if got := (trainNotifyFilter{}).describe(); got != "any notification" {
		t.Fatalf("empty describe() = %q", got)
	}
	desc := (trainNotifyFilter{
		Project: "acme/demo", Event: "segment-failed", TrainTarget: "main",
		TrainEventID: 812, TrainSegmentID: 42, TextContains: "failed",
	}).describe()
	for _, part := range []string{
		`project="acme/demo"`, `event="segment-failed"`, `train.target="main"`,
		"train.event_id=812", "train.segment_id=42", `text contains "failed"`,
	} {
		if !strings.Contains(desc, part) {
			t.Fatalf("describe() = %q, missing %q", desc, part)
		}
	}
}

func TestTrainHelperNotifyWaitFilterAndCursor(t *testing.T) {
	t.Run("paginates with last and returns the real page", func(t *testing.T) {
		var (
			afters   []any
			progress int
		)
		pageOne := trainHelperNotifyPage(map[string]any{
			"number":     int64(10),
			"at":         "2026-12-14T09:40:06Z",
			"project":    "other/repo",
			"event":      "segment-failed",
			"text":       "other project",
			"recipients": []any{"engineer-1"},
		})
		pageOne["last"] = int64(10)
		pageOne["more"] = true
		pageTwo := trainHelperNotifyPage(func() map[string]any {
			notice := trainHelperNotifyTrainNotice()
			notice["number"] = int64(11)
			return notice
		}())
		pageTwo["last"] = int64(11)
		responses := []json.RawMessage{
			trainHelperMarshal(t, pageOne),
			trainHelperMarshal(t, pageTwo),
		}
		call := func(tool string, args map[string]any) (json.RawMessage, error) {
			if tool != "notify.events" {
				t.Fatalf("tool = %q, want notify.events", tool)
			}
			afters = append(afters, args["after"])
			if len(responses) == 0 {
				t.Fatal("unexpected extra notify.events call")
			}
			raw := responses[0]
			responses = responses[1:]
			return raw, nil
		}
		opts := trainWaitOptions{
			Timeout:  time.Second,
			Poll:     -1,
			Progress: func() { progress++ },
		}
		filter := trainNotifyFilter{
			Project: "acme/demo", Event: "segment-failed", TrainTarget: "main", TrainSegmentID: 42,
		}
		notice, page, nextAfter, err := waitTrainNotify(call, opts, 0, filter)
		if err != nil {
			t.Fatalf("waitTrainNotify: %v", err)
		}
		if notice.Number != 11 || nextAfter != 11 {
			t.Fatalf("notice.Number = %d, nextAfter = %d, want 11, 11", notice.Number, nextAfter)
		}
		if page.Last == nil || *page.Last != 11 || len(page.Notifications) != 1 {
			t.Fatalf("returned page = %+v", page)
		}
		if progress != 0 {
			t.Fatalf("progress calls = %d, want 0 while paginating more pages", progress)
		}
		if !reflect.DeepEqual(afters, []any{nil, int64(10)}) {
			t.Fatalf("notify.events after args = %#v, want [nil 10]", afters)
		}
	})

	t.Run("reset page response and next after", func(t *testing.T) {
		var gotAfter any
		response := trainHelperNotifyPage(func() map[string]any {
			notice := trainHelperNotifyTrainNotice()
			notice["number"] = int64(12)
			return notice
		}())
		response["last"] = int64(12)
		response["reset"] = true
		response["wake"] = true
		raw := trainHelperMarshal(t, response)
		call := func(tool string, args map[string]any) (json.RawMessage, error) {
			if tool != "notify.events" {
				t.Fatalf("tool = %q, want notify.events", tool)
			}
			gotAfter = args["after"]
			return raw, nil
		}
		notice, page, nextAfter, err := waitTrainNotify(call, trainWaitOptions{Timeout: time.Second, Poll: -1}, 50, trainNotifyFilter{Event: "segment-failed"})
		if err != nil {
			t.Fatalf("waitTrainNotify: %v", err)
		}
		if notice.Number != 12 || nextAfter != 12 || !page.Reset || !page.Wake {
			t.Fatalf("notice=%+v nextAfter=%d page=%+v", notice, nextAfter, page)
		}
		if gotAfter != int64(50) {
			t.Fatalf("after = %#v, want 50", gotAfter)
		}
	})

	t.Run("cursor advancement helper", func(t *testing.T) {
		last := int64(9)
		if got := trainNotifyNextAfter(4, trainNotifyPage{Last: &last}); got != 9 {
			t.Fatalf("next after with last = %d, want 9", got)
		}
		if got := trainNotifyNextAfter(4, trainNotifyPage{}); got != 4 {
			t.Fatalf("next after without last = %d, want 4", got)
		}
		if got := trainNotifyNextAfter(4, trainNotifyPage{Reset: true}); got != 0 {
			t.Fatalf("next after reset without last = %d, want 0", got)
		}
		if got := trainNotifyNextAfter(4, trainNotifyPage{Reset: true, Last: &last}); got != 9 {
			t.Fatalf("next after reset with last = %d, want 9", got)
		}
	})

	t.Run("returned last is next after for subsequent wait", func(t *testing.T) {
		var afterCalls []any
		first := trainHelperNotifyPage(func() map[string]any {
			notice := trainHelperNotifyTrainNotice()
			notice["number"] = int64(15)
			return notice
		}(), func() map[string]any {
			notice := trainHelperNotifyTrainNotice()
			notice["number"] = int64(16)
			notice["text"] = "another notification"
			return notice
		}())
		second := trainHelperNotifyPage(func() map[string]any {
			notice := trainHelperNotifyTrainNotice()
			notice["number"] = int64(17)
			return notice
		}())
		responses := []json.RawMessage{trainHelperMarshal(t, first), trainHelperMarshal(t, second)}
		call := func(tool string, args map[string]any) (json.RawMessage, error) {
			afterCalls = append(afterCalls, args["after"])
			raw := responses[0]
			responses = responses[1:]
			return raw, nil
		}
		opts := trainWaitOptions{Timeout: time.Second, Poll: -1}
		filter := trainNotifyFilter{Event: "segment-failed", TrainTarget: "main"}
		notice, _, nextAfter, err := waitTrainNotify(call, opts, 0, filter)
		if err != nil {
			t.Fatalf("first waitTrainNotify: %v", err)
		}
		if notice.Number != 15 || nextAfter != 16 {
			t.Fatalf("first notice=%d nextAfter=%d, want 15, 16", notice.Number, nextAfter)
		}
		notice, _, nextAfter, err = waitTrainNotify(call, opts, nextAfter, filter)
		if err != nil {
			t.Fatalf("second waitTrainNotify: %v", err)
		}
		if notice.Number != 17 || nextAfter != 17 {
			t.Fatalf("second notice=%d nextAfter=%d, want 17, 17", notice.Number, nextAfter)
		}
		if !reflect.DeepEqual(afterCalls, []any{nil, int64(16)}) {
			t.Fatalf("after args = %#v, want [nil 16]", afterCalls)
		}
	})

	t.Run("more without advancing last is an error", func(t *testing.T) {
		page := trainHelperNotifyPage(map[string]any{
			"number":     int64(13),
			"at":         "2026-12-14T09:40:06Z",
			"event":      "other",
			"text":       "not a match",
			"recipients": []any{"engineer-1"},
		})
		page["last"] = int64(13)
		page["more"] = true
		raw := trainHelperMarshal(t, page)
		call := func(string, map[string]any) (json.RawMessage, error) { return raw, nil }
		_, _, _, err := waitTrainNotify(call, trainWaitOptions{Timeout: time.Second, Poll: -1}, 13, trainNotifyFilter{Event: "segment-failed"})
		if err == nil || !strings.Contains(err.Error(), "more=true without advancing last from 13") {
			t.Fatalf("error = %v, want non-advancing more error", err)
		}
	})
}

func TestTrainHelperWaitTrainSegmentState(t *testing.T) {
	t.Run("waits for state and returns real response", func(t *testing.T) {
		var (
			calls    []map[string]any
			progress int
		)
		checking := trainHelperSegment()
		landed := trainHelperSegment()
		landed["state"] = "landed"
		landed["landed_at"] = "2026-12-14T09:45:00Z"
		responses := []json.RawMessage{
			trainHelperMarshal(t, checking),
			trainHelperMarshal(t, landed),
		}
		call := func(tool string, args map[string]any) (json.RawMessage, error) {
			if tool != "train.segment" {
				t.Fatalf("tool = %q, want train.segment", tool)
			}
			calls = append(calls, args)
			raw := responses[0]
			responses = responses[1:]
			return raw, nil
		}
		opts := trainWaitOptions{Timeout: time.Second, Poll: -1, Progress: func() { progress++ }}
		seg, err := waitTrainSegmentState(call, opts, "acme/demo", 42, "landed")
		if err != nil {
			t.Fatalf("waitTrainSegmentState: %v", err)
		}
		if seg.State != "landed" || seg.LandedAt == nil {
			t.Fatalf("segment = %+v", seg)
		}
		if len(calls) != 2 {
			t.Fatalf("calls = %d, want 2", len(calls))
		}
		for _, args := range calls {
			if args["id"] != int64(42) || args["project"] != "acme/demo" {
				t.Fatalf("train.segment args = %#v", args)
			}
		}
		if progress != 1 {
			t.Fatalf("progress calls = %d, want 1", progress)
		}
	})

	t.Run("retries transport error", func(t *testing.T) {
		var calls int
		landed := trainHelperSegment()
		landed["state"] = "landed"
		landed["landed_at"] = "2026-12-14T09:45:00Z"
		raw := trainHelperMarshal(t, landed)
		call := func(string, map[string]any) (json.RawMessage, error) {
			calls++
			if calls == 1 {
				return nil, errors.New("temporary")
			}
			return raw, nil
		}
		seg, err := waitTrainSegmentState(call, trainWaitOptions{Timeout: time.Second, Poll: -1}, "acme/demo", 42, "landed")
		if err != nil {
			t.Fatalf("waitTrainSegmentState: %v", err)
		}
		if seg.State != "landed" || calls != 2 {
			t.Fatalf("segment state=%q calls=%d, want landed/2", seg.State, calls)
		}
	})

	t.Run("timeout reports segment state and last response", func(t *testing.T) {
		raw := trainHelperMarshal(t, trainHelperSegment())
		calls := 0
		call := func(string, map[string]any) (json.RawMessage, error) {
			calls++
			return raw, nil
		}
		seg, err := waitTrainSegmentState(call, trainWaitOptions{Timeout: time.Nanosecond, Poll: -1}, "", 42, "landed")
		if err == nil {
			t.Fatal("waitTrainSegmentState succeeded, want timeout")
		}
		if seg.State != "" {
			t.Fatalf("returned segment on timeout = %+v, want zero", seg)
		}
		for _, part := range []string{
			"timed out after", `train.segment segment 42 to reach state "landed"`, "last response:", `"state":"checking"`,
		} {
			if !strings.Contains(err.Error(), part) {
				t.Fatalf("error %q missing %q", err, part)
			}
		}
		if calls == 0 {
			t.Fatal("waitTrainSegmentState made no calls")
		}
	})

	t.Run("timeout reports last error", func(t *testing.T) {
		call := func(string, map[string]any) (json.RawMessage, error) {
			return nil, errors.New("connection refused")
		}
		_, err := waitTrainSegmentState(call, trainWaitOptions{Timeout: time.Nanosecond, Poll: -1}, "", 42, "landed")
		if err == nil {
			t.Fatal("waitTrainSegmentState succeeded, want timeout")
		}
		for _, part := range []string{"timed out after", "last error: connection refused"} {
			if !strings.Contains(err.Error(), part) {
				t.Fatalf("error %q missing %q", err, part)
			}
		}
	})

	t.Run("decode failure fails fast with segment context", func(t *testing.T) {
		fixture := trainHelperSegment()
		delete(fixture, "state")
		raw := trainHelperMarshal(t, fixture)
		calls := 0
		call := func(string, map[string]any) (json.RawMessage, error) {
			calls++
			return raw, nil
		}
		_, err := waitTrainSegmentState(call, trainWaitOptions{Timeout: time.Hour, Poll: -1}, "", 42, "landed")
		if err == nil {
			t.Fatal("waitTrainSegmentState succeeded, want decode error")
		}
		if !errors.Is(err, errTrainResponseDecode) {
			t.Fatalf("error %v does not wrap errTrainResponseDecode", err)
		}
		for _, part := range []string{"train.segment response", "segment 42", "missing state field"} {
			if !strings.Contains(err.Error(), part) {
				t.Fatalf("error %q missing %q", err, part)
			}
		}
		if calls != 1 {
			t.Fatalf("calls = %d, want 1 (fail fast)", calls)
		}
	})

	t.Run("segment id mismatch fails fast", func(t *testing.T) {
		fixture := trainHelperSegment()
		fixture["segment_id"] = int64(43)
		raw := trainHelperMarshal(t, fixture)
		call := func(string, map[string]any) (json.RawMessage, error) { return raw, nil }
		_, err := waitTrainSegmentState(call, trainWaitOptions{Timeout: time.Hour, Poll: -1}, "", 42, "landed")
		if err == nil || !strings.Contains(err.Error(), "response has segment_id 43") {
			t.Fatalf("error = %v, want segment_id mismatch context", err)
		}
	})

	t.Run("read segment validates response id and arguments", func(t *testing.T) {
		raw := trainHelperMarshal(t, trainHelperSegment())
		var gotArgs map[string]any
		call := func(tool string, args map[string]any) (json.RawMessage, error) {
			if tool != "train.segment" {
				t.Fatalf("tool = %q, want train.segment", tool)
			}
			gotArgs = args
			return raw, nil
		}
		seg, err := readTrainSegment(call, "acme/demo", 42)
		if err != nil {
			t.Fatalf("readTrainSegment: %v", err)
		}
		if seg.SegmentID != 42 || gotArgs["id"] != int64(42) || gotArgs["project"] != "acme/demo" {
			t.Fatalf("segment=%+v args=%#v", seg, gotArgs)
		}
		if _, err := readTrainSegment(call, "acme/demo", 0); err == nil || !strings.Contains(err.Error(), "positive segment id") {
			t.Fatalf("error for id 0 = %v", err)
		}
		mismatch := trainHelperSegment()
		mismatch["segment_id"] = int64(43)
		callMismatch := func(string, map[string]any) (json.RawMessage, error) {
			return trainHelperMarshal(t, mismatch), nil
		}
		if _, err := readTrainSegment(callMismatch, "", 42); err == nil || !strings.Contains(err.Error(), "response has segment_id 43") {
			t.Fatalf("error for mismatch = %v", err)
		}
	})
}

func TestTrainHelperWaitTrainStatus(t *testing.T) {
	t.Run("read status sends target and project", func(t *testing.T) {
		var gotTool string
		var gotArgs map[string]any
		raw := trainHelperMarshal(t, trainHelperStatus())
		call := func(tool string, args map[string]any) (json.RawMessage, error) {
			gotTool = tool
			gotArgs = args
			return raw, nil
		}
		status, err := readTrainStatus(call, "acme/demo", "main")
		if err != nil {
			t.Fatalf("readTrainStatus: %v", err)
		}
		if status.Target != "main" || status.TargetHead != "head-main" {
			t.Fatalf("status = %+v", status)
		}
		if gotTool != "train.status" || gotArgs["target"] != "main" || gotArgs["project"] != "acme/demo" {
			t.Fatalf("call = %s %#v", gotTool, gotArgs)
		}
	})

	t.Run("read status errors include target context", func(t *testing.T) {
		call := func(string, map[string]any) (json.RawMessage, error) {
			return nil, errors.New("service down")
		}
		_, err := readTrainStatus(call, "", "main")
		if err == nil {
			t.Fatal("readTrainStatus succeeded, want error")
		}
		for _, part := range []string{`train.status target "main"`, "service down"} {
			if !strings.Contains(err.Error(), part) {
				t.Fatalf("error %q missing %q", err, part)
			}
		}
		if _, targetErr := readTrainStatus(call, "", ""); targetErr == nil || !strings.Contains(targetErr.Error(), "requires a target") {
			t.Fatalf("error for empty target = %v", targetErr)
		}
		missing := trainHelperStatus()
		delete(missing, "next_base")
		callBad := func(string, map[string]any) (json.RawMessage, error) {
			return trainHelperMarshal(t, missing), nil
		}
		_, err = readTrainStatus(callBad, "", "main")
		if err == nil || !strings.Contains(err.Error(), `train.status target "main"`) || !strings.Contains(err.Error(), "missing next_base field") {
			t.Fatalf("decode error = %v", err)
		}
	})

	t.Run("waits for target condition", func(t *testing.T) {
		oldStatus := trainHelperStatus()
		newStatus := trainHelperStatus()
		newStatus["target_head"] = "next-head"
		responses := []json.RawMessage{
			trainHelperMarshal(t, oldStatus),
			trainHelperMarshal(t, newStatus),
		}
		calls := 0
		progress := 0
		call := func(string, map[string]any) (json.RawMessage, error) {
			calls++
			raw := responses[0]
			responses = responses[1:]
			return raw, nil
		}
		opts := trainWaitOptions{Timeout: time.Second, Poll: -1, Progress: func() { progress++ }}
		status, err := waitTrainStatus(call, opts, "acme/demo", "main", func(s trainStatusResponse) bool {
			return s.TargetHead == "next-head"
		})
		if err != nil {
			t.Fatalf("waitTrainStatus: %v", err)
		}
		if status.TargetHead != "next-head" || calls != 2 || progress != 1 {
			t.Fatalf("status=%+v calls=%d progress=%d", status, calls, progress)
		}
	})

	t.Run("timeout reports target and last response", func(t *testing.T) {
		raw := trainHelperMarshal(t, trainHelperStatus())
		call := func(string, map[string]any) (json.RawMessage, error) { return raw, nil }
		opts := trainWaitOptions{Timeout: time.Nanosecond, Poll: -1}
		status, err := waitTrainStatus(call, opts, "", "main", func(s trainStatusResponse) bool {
			return s.TargetHead == "never"
		})
		if err == nil {
			t.Fatal("waitTrainStatus succeeded, want timeout")
		}
		if status.Target != "" {
			t.Fatalf("status on timeout = %+v, want zero", status)
		}
		for _, part := range []string{"timed out after", `train.status target "main"`, "last response:", `"target_head":"head-main"`} {
			if !strings.Contains(err.Error(), part) {
				t.Fatalf("error %q missing %q", err, part)
			}
		}
	})

	t.Run("decode failure fails fast", func(t *testing.T) {
		missing := trainHelperStatus()
		delete(missing, "segments")
		raw := trainHelperMarshal(t, missing)
		calls := 0
		call := func(string, map[string]any) (json.RawMessage, error) {
			calls++
			return raw, nil
		}
		_, err := waitTrainStatus(call, trainWaitOptions{Timeout: time.Hour, Poll: -1}, "", "main", func(trainStatusResponse) bool { return false })
		if err == nil || !errors.Is(err, errTrainResponseDecode) || !strings.Contains(err.Error(), "missing segments field") {
			t.Fatalf("error = %v, want decode context", err)
		}
		if calls != 1 {
			t.Fatalf("calls = %d, want 1", calls)
		}
		if _, err := waitTrainStatus(call, trainWaitOptions{}, "", "main", nil); err == nil || !strings.Contains(err.Error(), "requires a condition") {
			t.Fatalf("nil condition error = %v", err)
		}
	})
}

func TestTrainHelperWaitNotifyErrorsAndTimeout(t *testing.T) {
	t.Run("timeout does not return an empty result", func(t *testing.T) {
		fixture := trainHelperNotifyPage(map[string]any{
			"number":     int64(7),
			"at":         "2026-12-14T09:40:06Z",
			"project":    "acme/demo",
			"event":      "segment-failed",
			"text":       "Merge segment 42 failed",
			"recipients": []any{"engineer-1"},
		})
		raw := trainHelperMarshal(t, fixture)
		call := func(string, map[string]any) (json.RawMessage, error) { return raw, nil }
		opts := trainWaitOptions{Timeout: time.Nanosecond, Poll: -1}
		notice, page, _, err := waitTrainNotify(call, opts, 0, trainNotifyFilter{Event: "segment-voided"})
		if err == nil {
			t.Fatal("waitTrainNotify succeeded, want timeout")
		}
		if notice.Number != 0 || page.Notifications != nil {
			t.Fatalf("timeout returned notice=%+v page=%+v, want zero values", notice, page)
		}
		for _, part := range []string{
			"timed out after", `notify.events matching event="segment-voided"`, "last response:", `"event":"segment-failed"`,
		} {
			if !strings.Contains(err.Error(), part) {
				t.Fatalf("error %q missing %q", err, part)
			}
		}
	})

	t.Run("timeout reports last error", func(t *testing.T) {
		call := func(string, map[string]any) (json.RawMessage, error) {
			return nil, errors.New("connection refused")
		}
		opts := trainWaitOptions{Timeout: time.Nanosecond, Poll: -1}
		_, _, _, err := waitTrainNotify(call, opts, 0, trainNotifyFilter{Project: "acme/demo"})
		if err == nil {
			t.Fatal("waitTrainNotify succeeded, want timeout")
		}
		for _, part := range []string{`notify.events matching project="acme/demo"`, "last error: connection refused"} {
			if !strings.Contains(err.Error(), part) {
				t.Fatalf("error %q missing %q", err, part)
			}
		}
	})

	t.Run("decode failure fails fast", func(t *testing.T) {
		raw := json.RawMessage(`{"notifications":[]}`)
		calls := 0
		call := func(string, map[string]any) (json.RawMessage, error) {
			calls++
			return raw, nil
		}
		opts := trainWaitOptions{Timeout: time.Hour, Poll: -1}
		_, _, _, err := waitTrainNotify(call, opts, 0, trainNotifyFilter{Event: "segment-failed"})
		if err == nil || !errors.Is(err, errTrainResponseDecode) {
			t.Fatalf("error = %v, want decode error", err)
		}
		for _, part := range []string{"notify.events response", "missing wake field"} {
			if !strings.Contains(err.Error(), part) {
				t.Fatalf("error %q missing %q", err, part)
			}
		}
		if calls != 1 {
			t.Fatalf("calls = %d, want 1", calls)
		}
	})

	t.Run("progress hook advances to next poll without sleep", func(t *testing.T) {
		empty := trainHelperNotifyPage()
		matching := trainHelperNotifyPage(trainHelperNotifyTrainNotice())
		emptyRaw := trainHelperMarshal(t, empty)
		matchingRaw := trainHelperMarshal(t, matching)
		progress := 0
		call := func(string, map[string]any) (json.RawMessage, error) {
			if progress == 0 {
				return emptyRaw, nil
			}
			return matchingRaw, nil
		}
		opts := trainWaitOptions{Timeout: time.Second, Poll: -1, Progress: func() { progress++ }}
		notice, page, nextAfter, err := waitTrainNotify(call, opts, 0, trainNotifyFilter{Event: "segment-failed"})
		if err != nil {
			t.Fatalf("waitTrainNotify: %v", err)
		}
		if notice.Number != 7 || nextAfter != 7 || page.Last == nil || *page.Last != 7 {
			t.Fatalf("notice=%+v nextAfter=%d page=%+v", notice, nextAfter, page)
		}
		if progress != 1 {
			t.Fatalf("progress calls = %d, want 1", progress)
		}
	})

	t.Run("invalid arguments", func(t *testing.T) {
		call := func(string, map[string]any) (json.RawMessage, error) { return json.RawMessage(`{}`), nil }
		if _, _, _, err := waitTrainNotify(nil, trainWaitOptions{}, 0, trainNotifyFilter{}); err == nil || !strings.Contains(err.Error(), "requires a tool caller") {
			t.Fatalf("nil caller error = %v", err)
		}
		if _, _, _, err := waitTrainNotify(call, trainWaitOptions{}, -1, trainNotifyFilter{}); err == nil || !strings.Contains(err.Error(), "non-negative after") {
			t.Fatalf("negative after error = %v", err)
		}
		if _, _, _, err := waitTrainNotifyMatch(call, trainWaitOptions{}, 0, "test", nil); err == nil || !strings.Contains(err.Error(), "requires a condition") {
			t.Fatalf("nil match error = %v", err)
		}
	})

	t.Run("world wait options", func(t *testing.T) {
		opts := trainWaitOptionsForWorld(nil)
		if opts.Timeout != trainWaitDefaultTimeout || opts.Poll != trainWaitDefaultPoll || opts.Progress != nil {
			t.Fatalf("nil world options = %+v", opts)
		}
		opts = trainWaitOptionsForWorld(&evals.World{})
		if opts.Progress == nil {
			t.Fatal("world wait options have nil Progress")
		}
	})
}

func retryAction(seq int, id int64, ok bool) evals.Action {
	args, err := json.Marshal(map[string]any{
		"id":   id,
		"body": map[string]any{"requested_by": "engineer-1"},
	})
	if err != nil {
		panic(err)
	}
	return evals.Action{
		Seq:  seq,
		Kind: evals.KindTrain,
		Name: "train.retry",
		Args: args,
		OK:   ok,
	}
}

func TestTrainControllerRetryBeforeStatusPoll(t *testing.T) {
	t.Run("checking without retry signal does not consume outcome", func(t *testing.T) {
		seg := &trainSegScript{
			id:      7,
			branch:  "train/seg",
			applied: true,
			outcome: trainOutcome{Kind: trainFail},
		}
		c := &trainController{
			segments: map[int64]*trainSegScript{7: seg},
			queue:    []trainOutcome{{Kind: trainLand}},
		}
		c.observeStateLocked(seg, "checking")
		if seg.hasRetry || len(c.queue) != 1 || seg.sawFail || seg.retryAccepted {
			t.Fatalf("checking without retry signal scheduled retry: hasRetry=%v queue=%d sawFail=%v retryAccepted=%v", seg.hasRetry, len(c.queue), seg.sawFail, seg.retryAccepted)
		}
	})

	t.Run("explicit retry schedules from checking", func(t *testing.T) {
		seg := &trainSegScript{
			id:      7,
			branch:  "train/seg",
			applied: true,
			outcome: trainOutcome{Kind: trainFail},
		}
		c := &trainController{
			segments: map[int64]*trainSegScript{7: seg},
			queue:    []trainOutcome{{Kind: trainLand}},
		}
		c.observeRetryActionsLocked([]evals.Action{retryAction(1, 7, true)})
		if !seg.retryAccepted || seg.retryAcceptedSeq != 1 {
			t.Fatalf("retry action was not accepted: accepted=%v seq=%d", seg.retryAccepted, seg.retryAcceptedSeq)
		}
		c.observeStateLocked(seg, "checking")
		if !seg.hasRetry || seg.retry.Kind != trainLand || len(c.queue) != 0 || seg.sawFail || seg.retryAccepted || seg.retryAcceptedSeq != -1 {
			t.Fatalf("accepted retry did not schedule outcome: hasRetry=%v retry=%+v queue=%d sawFail=%v retryAccepted=%v seq=%d", seg.hasRetry, seg.retry, len(c.queue), seg.sawFail, seg.retryAccepted, seg.retryAcceptedSeq)
		}
		if seg.retryGeneration != 1 || seg.retryActionPending {
			t.Fatalf("accepted retry generation = %d pendingAction=%v, want 1/false", seg.retryGeneration, seg.retryActionPending)
		}
	})

	t.Run("observed failed state schedules retry when checking resumes", func(t *testing.T) {
		seg := &trainSegScript{
			id:      7,
			branch:  "train/seg",
			applied: true,
		}
		c := &trainController{
			segments: map[int64]*trainSegScript{7: seg},
			queue:    []trainOutcome{{Kind: trainLand}},
		}
		c.observeStateLocked(seg, "checking")
		if seg.hasRetry || len(c.queue) != 1 {
			t.Fatalf("initial checking consumed outcome: hasRetry=%v queue=%d", seg.hasRetry, len(c.queue))
		}
		c.observeStateLocked(seg, "failed")
		if !seg.sawFail || seg.hasRetry || len(c.queue) != 1 {
			t.Fatalf("failed state recorded wrongly: sawFail=%v hasRetry=%v queue=%d", seg.sawFail, seg.hasRetry, len(c.queue))
		}
		c.observeStateLocked(seg, "checking")
		if !seg.hasRetry || seg.retry.Kind != trainLand || len(c.queue) != 0 || seg.sawFail {
			t.Fatalf("checking after observed failure did not schedule retry: hasRetry=%v retry=%+v queue=%d sawFail=%v", seg.hasRetry, seg.retry, len(c.queue), seg.sawFail)
		}
		if !seg.retryActionPending {
			t.Fatal("retry scheduled from observed failure did not expect the late retry action")
		}
	})

	t.Run("repeated retry after retried failure", func(t *testing.T) {
		seg := &trainSegScript{
			id:      8,
			branch:  "train/seg2",
			applied: true,
			outcome: trainOutcome{Kind: trainFail},
		}
		c := &trainController{
			segments: map[int64]*trainSegScript{8: seg},
			queue:    []trainOutcome{{Kind: trainFail}, {Kind: trainLand}},
		}
		c.observeRetryActionsLocked([]evals.Action{retryAction(1, 8, true)})
		c.observeStateLocked(seg, "checking")
		if !seg.hasRetry || seg.retry.Kind != trainFail || len(c.queue) != 1 {
			t.Fatalf("first retry was not scheduled: hasRetry=%v retry=%+v queue=%d", seg.hasRetry, seg.retry, len(c.queue))
		}
		seg.retryOK = true
		// The retried attempt failed in the service: wait for the failed
		// transition, then accept the explicit second train.retry action.
		c.observeStateLocked(seg, "failed")
		if seg.hasRetry || seg.retryOK || seg.retryRun || !seg.sawFail || seg.retryAccepted || seg.retryAcceptedSeq != -1 {
			t.Fatalf("failed after retried failure did not clear attempt: hasRetry=%v retryOK=%v retryRun=%v sawFail=%v retryAccepted=%v seq=%d", seg.hasRetry, seg.retryOK, seg.retryRun, seg.sawFail, seg.retryAccepted, seg.retryAcceptedSeq)
		}
		c.observeRetryActionsLocked([]evals.Action{retryAction(2, 8, true)})
		if !seg.retryAccepted || seg.retryAcceptedSeq != 2 {
			t.Fatalf("second retry action was not accepted: retryAccepted=%v seq=%d", seg.retryAccepted, seg.retryAcceptedSeq)
		}
		c.observeStateLocked(seg, "checking")
		if !seg.hasRetry || seg.retry.Kind != trainLand || len(c.queue) != 0 || seg.sawFail || seg.retryAccepted {
			t.Fatalf("second accepted retry was not scheduled: hasRetry=%v retry=%+v queue=%d sawFail=%v retryAccepted=%v", seg.hasRetry, seg.retry, len(c.queue), seg.sawFail, seg.retryAccepted)
		}
		if seg.retryGeneration != 2 {
			t.Fatalf("retry generation = %d, want 2", seg.retryGeneration)
		}
	})
}

func TestTrainControllerObserveRetryActions(t *testing.T) {
	t.Run("non-OK action does not set pending or accepted", func(t *testing.T) {
		seg := &trainSegScript{id: 7, branch: "train/seg", applied: true}
		c := &trainController{
			segments: map[int64]*trainSegScript{7: seg},
			queue:    []trainOutcome{{Kind: trainLand}},
		}
		c.observeRetryActionsLocked([]evals.Action{
			retryAction(1, 7, false),
			retryAction(2, 9, false),
		})
		if seg.retryAccepted || len(c.pendingRetries) != 0 {
			t.Fatalf("non-OK retry action set acceptance: accepted=%v pending=%v", seg.retryAccepted, c.pendingRetries)
		}
		c.observeStateLocked(seg, "checking")
		if seg.hasRetry || len(c.queue) != 1 {
			t.Fatalf("non-OK retry action scheduled outcome: hasRetry=%v queue=%d", seg.hasRetry, len(c.queue))
		}
	})

	t.Run("same Seq schedules only once", func(t *testing.T) {
		seg := &trainSegScript{id: 7, branch: "train/seg", applied: true}
		c := &trainController{
			segments: map[int64]*trainSegScript{7: seg},
			queue:    []trainOutcome{{Kind: trainLand}, {Kind: trainFail}},
		}
		action := retryAction(5, 7, true)
		c.observeRetryActionsLocked([]evals.Action{action, action})
		if !seg.retryAccepted || seg.retryAcceptedSeq != 5 {
			t.Fatalf("action Seq 5 was not accepted once: accepted=%v seq=%d", seg.retryAccepted, seg.retryAcceptedSeq)
		}
		c.observeStateLocked(seg, "checking")
		if !seg.hasRetry || seg.retry.Kind != trainLand || len(c.queue) != 1 || seg.retryGeneration != 1 {
			t.Fatalf("first schedule wrong: hasRetry=%v retry=%+v queue=%d gen=%d", seg.hasRetry, seg.retry, len(c.queue), seg.retryGeneration)
		}
		// Let a later failed transition clear the attempt, then replay the same
		// Seq: seenRetryAction must prevent a second schedule.
		seg.retryOK = true
		c.observeStateLocked(seg, "failed")
		seg.sawFail = false
		c.observeRetryActionsLocked([]evals.Action{action})
		if seg.retryAccepted {
			t.Fatal("duplicate Seq set retryAccepted again")
		}
		c.observeStateLocked(seg, "checking")
		if seg.hasRetry || len(c.queue) != 1 || seg.retryGeneration != 1 || len(c.seenRetryAction) != 1 {
			t.Fatalf("duplicate Seq scheduled another round: hasRetry=%v queue=%d gen=%d seen=%v", seg.hasRetry, len(c.queue), seg.retryGeneration, c.seenRetryAction)
		}
	})

	t.Run("late action after observed failure schedule does not trigger another round", func(t *testing.T) {
		seg := &trainSegScript{id: 7, branch: "train/seg", applied: true}
		c := &trainController{
			segments: map[int64]*trainSegScript{7: seg},
			queue:    []trainOutcome{{Kind: trainFail}, {Kind: trainLand}},
		}
		c.observeStateLocked(seg, "failed")
		c.observeStateLocked(seg, "checking")
		if !seg.hasRetry || seg.retry.Kind != trainFail || len(c.queue) != 1 || !seg.retryActionPending {
			t.Fatalf("observed failure schedule wrong: hasRetry=%v retry=%+v queue=%d pending=%v", seg.hasRetry, seg.retry, len(c.queue), seg.retryActionPending)
		}
		c.observeRetryActionsLocked([]evals.Action{retryAction(11, 7, true)})
		if seg.retryAccepted || seg.retryActionPending {
			t.Fatalf("late action was recorded as new acceptance: accepted=%v pending=%v", seg.retryAccepted, seg.retryActionPending)
		}
		// The retried attempt applied a failure; checking seen before the
		// service writes failed must not consume the next queued outcome.
		seg.retryOK = true
		c.observeStateLocked(seg, "checking")
		if !seg.hasRetry || seg.retry.Kind != trainFail || !seg.retryOK || len(c.queue) != 1 || seg.retryGeneration != 1 {
			t.Fatalf("checking after retried failure changed state: hasRetry=%v retry=%+v retryOK=%v queue=%d gen=%d", seg.hasRetry, seg.retry, seg.retryOK, len(c.queue), seg.retryGeneration)
		}
	})

	t.Run("active retried failure ignores late action and checking", func(t *testing.T) {
		seg := &trainSegScript{
			id:               8,
			branch:           "train/seg2",
			applied:          true,
			hasRetry:         true,
			retry:            trainOutcome{Kind: trainFail},
			retryOK:          true,
			retryRun:         true,
			retryGeneration:  1,
			retryAcceptedSeq: -1,
		}
		c := &trainController{
			segments: map[int64]*trainSegScript{8: seg},
			queue:    []trainOutcome{{Kind: trainLand}},
		}
		c.observeRetryActionsLocked([]evals.Action{retryAction(21, 8, true)})
		if seg.retryAccepted {
			t.Fatal("action set retryAccepted while a retry was active")
		}
		c.observeStateLocked(seg, "checking")
		if len(c.queue) != 1 || !seg.hasRetry || seg.retry.Kind != trainFail || !seg.retryOK || seg.retryGeneration != 1 {
			t.Fatalf("checking consumed outcome for active retry: queue=%d hasRetry=%v retry=%+v retryOK=%v gen=%d", len(c.queue), seg.hasRetry, seg.retry, seg.retryOK, seg.retryGeneration)
		}
	})

	t.Run("pending retry action before adopt applies to adopted segment", func(t *testing.T) {
		c := &trainController{
			pendingSeeds:   map[string]*trainSegScript{},
			pendingRetries: map[int64]int{},
			segments:       map[int64]*trainSegScript{},
			queue:          []trainOutcome{{Kind: trainFail}, {Kind: trainLand}},
		}
		c.observeRetryActionsLocked([]evals.Action{retryAction(3, 42, true)})
		if c.pendingRetries[42] != 3 {
			t.Fatalf("pendingRetries = %v, want 42 -> 3", c.pendingRetries)
		}
		c.handleEventLocked(trainEvent{Type: "segment_accepted", SegmentID: 42, Branch: "train/seg", Base: "base", Head: "head"})
		seg := c.segments[42]
		if seg == nil || !seg.retryAccepted || seg.retryAcceptedSeq != 3 {
			t.Fatalf("adopt did not consume pending retry: seg=%+v", seg)
		}
		if _, ok := c.pendingRetries[42]; ok {
			t.Fatalf("pendingRetries still has 42: %v", c.pendingRetries)
		}
		if seg.outcome.Kind != trainFail || len(c.queue) != 1 {
			t.Fatalf("adopt did not consume initial outcome: queue=%d outcome=%+v", len(c.queue), seg.outcome)
		}
		seg.applied = true
		c.observeStateLocked(seg, "checking")
		if !seg.hasRetry || seg.retry.Kind != trainLand || len(c.queue) != 0 || seg.retryActionPending {
			t.Fatalf("pending retry did not schedule after adopt: hasRetry=%v retry=%+v queue=%d pending=%v", seg.hasRetry, seg.retry, len(c.queue), seg.retryActionPending)
		}
	})

	t.Run("seeded segment retry acceptance is ignored", func(t *testing.T) {
		seg := &trainSegScript{id: 9, branch: "train/seeded", seeded: true, applied: true, retryAcceptedSeq: -1}
		c := &trainController{
			segments: map[int64]*trainSegScript{9: seg},
			queue:    []trainOutcome{{Kind: trainLand}},
		}
		c.observeRetryActionsLocked([]evals.Action{retryAction(4, 9, true)})
		c.recordRetryActionLocked(9, 5)
		c.observeStateLocked(seg, "checking")
		if seg.retryAccepted || seg.hasRetry || len(c.queue) != 1 {
			t.Fatalf("seeded segment retry changed state: accepted=%v hasRetry=%v queue=%d", seg.retryAccepted, seg.hasRetry, len(c.queue))
		}
	})

	t.Run("failed transition clears stale retry acceptance", func(t *testing.T) {
		seg := &trainSegScript{
			id:               8,
			branch:           "train/seg2",
			applied:          true,
			hasRetry:         true,
			retry:            trainOutcome{Kind: trainFail},
			retryOK:          true,
			retryRun:         true,
			retryAccepted:    true,
			retryAcceptedSeq: 5,
			retryGeneration:  1,
		}
		c := &trainController{
			segments: map[int64]*trainSegScript{8: seg},
			queue:    []trainOutcome{{Kind: trainLand}},
		}
		c.observeStateLocked(seg, "failed")
		if seg.hasRetry || seg.retryOK || seg.retryRun || seg.retryAccepted || seg.retryAcceptedSeq != -1 {
			t.Fatalf("failed transition kept retry state: hasRetry=%v retryOK=%v retryRun=%v accepted=%v seq=%d", seg.hasRetry, seg.retryOK, seg.retryRun, seg.retryAccepted, seg.retryAcceptedSeq)
		}
		if !seg.sawFail || len(c.queue) != 1 {
			t.Fatalf("failed transition wrong: sawFail=%v queue=%d", seg.sawFail, len(c.queue))
		}
	})
}

func TestTrainControllerRetryAttemptBinding(t *testing.T) {
	t.Run("seed and closed segments ignore authorization", func(t *testing.T) {
		prep := &trainSegScript{branch: "train/seed", base: "base", head: "head", seeded: true, retryAcceptedSeq: -1}
		c := &trainController{
			pendingSeeds:   map[string]*trainSegScript{"train/seed\x00head": prep},
			pendingRetries: map[int64]int{},
			segments:       map[int64]*trainSegScript{},
			queue:          []trainOutcome{{Kind: trainFail}},
		}
		c.observeRetryActionsLocked([]evals.Action{retryAction(4, 77, true)})
		c.handleEventLocked(trainEvent{Type: "segment_accepted", SegmentID: 77, Branch: "train/seed", Base: "base", Head: "head"})
		seed := c.segments[77]
		if seed == nil || !seed.seeded || !seed.applied || seed.id != 77 {
			t.Fatalf("seed adoption wrong: %+v", seed)
		}
		if seed.retryAccepted || len(c.pendingRetries) != 0 || len(c.pendingSeeds) != 0 {
			t.Fatalf("seed adoption kept retry state: accepted=%v retries=%v seeds=%v", seed.retryAccepted, c.pendingRetries, c.pendingSeeds)
		}
		c.recordRetryActionLocked(77, 5)
		c.observeRetryActionsLocked([]evals.Action{retryAction(6, 77, true)})
		if seed.retryAccepted {
			t.Fatal("seed segment accepted retry after adoption")
		}

		closed := &trainSegScript{id: 78, branch: "train/closed", closed: true, applied: true, retryAcceptedSeq: -1}
		c2 := &trainController{
			segments: map[int64]*trainSegScript{78: closed},
			queue:    []trainOutcome{{Kind: trainLand}},
		}
		c2.observeRetryActionsLocked([]evals.Action{retryAction(7, 78, true)})
		c2.recordRetryActionLocked(78, 8)
		c2.observeStateLocked(closed, "checking")
		if closed.retryAccepted || closed.hasRetry || len(c2.queue) != 1 {
			t.Fatalf("closed segment accepted retry: accepted=%v hasRetry=%v queue=%d", closed.retryAccepted, closed.hasRetry, len(c2.queue))
		}
	})

	t.Run("pending authorization applies before and after adopt", func(t *testing.T) {
		c := &trainController{
			pendingSeeds:   map[string]*trainSegScript{},
			pendingRetries: map[int64]int{},
			segments:       map[int64]*trainSegScript{},
			queue:          []trainOutcome{{Kind: trainFail}, {Kind: trainLand}},
		}
		c.observeRetryActionsLocked([]evals.Action{retryAction(8, 55, true)})
		if c.pendingRetries[55] != 8 {
			t.Fatalf("pendingRetries = %v, want 55 -> 8", c.pendingRetries)
		}
		c.handleEventLocked(trainEvent{Type: "segment_accepted", SegmentID: 55, Branch: "train/before", Base: "base", Head: "head"})
		before := c.segments[55]
		if before == nil || !before.retryAccepted || before.retryAcceptedSeq != 8 || before.outcome.Kind != trainFail || len(c.queue) != 1 {
			t.Fatalf("authorization before adopt wrong: seg=%+v queue=%d", before, len(c.queue))
		}

		c2 := &trainController{segments: map[int64]*trainSegScript{56: {id: 56, branch: "train/after", applied: true, retryAcceptedSeq: -1}}}
		c2.observeRetryActionsLocked([]evals.Action{retryAction(9, 56, true)})
		after := c2.segments[56]
		if !after.retryAccepted || after.retryAcceptedSeq != 9 {
			t.Fatalf("authorization after adopt wrong: accepted=%v seq=%d", after.retryAccepted, after.retryAcceptedSeq)
		}
	})

	t.Run("retry in progress refuses new authorization", func(t *testing.T) {
		seg := &trainSegScript{id: 7, branch: "train/seg", applied: true, retryAcceptedSeq: -1}
		c := &trainController{
			segments: map[int64]*trainSegScript{7: seg},
			queue:    []trainOutcome{{Kind: trainLand}, {Kind: trainFail}},
		}
		c.observeRetryActionsLocked([]evals.Action{retryAction(10, 7, true)})
		if !seg.retryAccepted || seg.retryAcceptedSeq != 10 {
			t.Fatalf("first authorization wrong: accepted=%v seq=%d", seg.retryAccepted, seg.retryAcceptedSeq)
		}
		c.recordRetryActionLocked(7, 11)
		if seg.retryAcceptedSeq != 10 {
			t.Fatalf("second authorization overwrote seq: %d", seg.retryAcceptedSeq)
		}
		c.observeStateLocked(seg, "checking")
		if !seg.hasRetry || seg.retry.Kind != trainLand || len(c.queue) != 1 || seg.retryAcceptedSeq != -1 {
			t.Fatalf("scheduled retry wrong: hasRetry=%v retry=%+v queue=%d seq=%d", seg.hasRetry, seg.retry, len(c.queue), seg.retryAcceptedSeq)
		}
		c.observeRetryActionsLocked([]evals.Action{retryAction(12, 7, true)})
		if seg.retryAccepted || len(c.queue) != 1 {
			t.Fatalf("authorization accepted while retry in progress: accepted=%v queue=%d", seg.retryAccepted, len(c.queue))
		}
	})

	t.Run("attempt change clears accepted authorization", func(t *testing.T) {
		gh := fakegithub.New(t, time.Now)
		gh.SetRepo("acme/demo", fakegithub.Repo{})
		c := &trainController{
			project: "acme/demo",
			github:  gh,
			runs:    map[int64]fakegithub.WorkflowRun{},
		}
		seg := &trainSegScript{
			id:               9,
			branch:           "train/seg",
			head:             "abc123",
			retryAccepted:    true,
			retryAcceptedSeq: 4,
		}
		c.applyLocked(seg, trainOutcome{Kind: trainFail}, 2)
		if seg.retryAccepted || seg.retryAcceptedSeq != -1 {
			t.Fatalf("applyLocked retry kept retry acceptance: accepted=%v seq=%d", seg.retryAccepted, seg.retryAcceptedSeq)
		}
		initial := &trainSegScript{
			id:               11,
			branch:           "train/initial",
			head:             "ghi789",
			retryAccepted:    true,
			retryAcceptedSeq: 6,
		}
		c.applyLocked(initial, trainOutcome{Kind: trainFail}, 1)
		if !initial.retryAccepted || initial.retryAcceptedSeq != 6 {
			t.Fatalf("initial applyLocked dropped pending retry acceptance: accepted=%v seq=%d", initial.retryAccepted, initial.retryAcceptedSeq)
		}
	})
}

func trainManualController(t *testing.T, segments map[int64]*trainSegScript, queue []trainOutcome) *trainController {
	t.Helper()
	gh := fakegithub.New(t, time.Now)
	gh.SetRepo("acme/demo", fakegithub.Repo{})
	if segments == nil {
		segments = map[int64]*trainSegScript{}
	}
	return &trainController{
		w:        &evals.World{},
		project:  "acme/demo",
		target:   "main",
		github:   gh,
		segments: segments,
		queue:    queue,
		runs:     map[int64]fakegithub.WorkflowRun{},
	}
}

func TestTrainControllerManualTick(t *testing.T) {
	t.Run("not opted in is a no-op", func(t *testing.T) {
		seg := &trainSegScript{
			id: 7, branch: "train/seg", head: "abc", attempt: 1,
			hasOut: true, outcome: trainOutcome{Kind: trainLand},
			due: time.Now().Add(-time.Second),
		}
		c := trainManualController(t, map[int64]*trainSegScript{7: seg}, nil)
		c.manualTick(&evals.World{})
		if seg.applied || !c.manualNow.IsZero() || len(c.runs) != 0 {
			t.Fatalf("manualTick ran without manual mode: applied=%v manualNow=%s runs=%d", seg.applied, c.manualNow, len(c.runs))
		}
	})

	t.Run("fixed clock step applies due outcome", func(t *testing.T) {
		seg := &trainSegScript{
			id: 9, branch: "train/seg", head: "abc", attempt: 1,
			hasOut: true, outcome: trainOutcome{Kind: trainLand},
		}
		c := trainManualController(t, map[int64]*trainSegScript{9: seg}, nil)
		c.setManual()
		start := c.manualNow
		if c.manualStep != trainManualTickStep {
			t.Fatalf("manual step = %s, want %s", c.manualStep, trainManualTickStep)
		}
		seg.due = start.Add(2 * trainManualTickStep)
		c.manualTick(&evals.World{})
		if seg.applied {
			t.Fatal("outcome applied before its virtual due time")
		}
		if want := start.Add(trainManualTickStep); !c.manualNow.Equal(want) {
			t.Fatalf("manualNow after one tick = %s, want %s", c.manualNow, want)
		}
		c.manualTick(&evals.World{})
		if !seg.applied || seg.attempt != 1 {
			t.Fatalf("outcome not applied on second tick: applied=%v attempt=%d", seg.applied, seg.attempt)
		}
		want := start.Add(2 * trainManualTickStep)
		if !c.manualNow.Equal(want) {
			t.Fatalf("manualNow after two ticks = %s, want %s", c.manualNow, want)
		}
		run, ok := c.runs[seg.runID]
		if !ok || run.Status != "completed" || run.Conclusion != "success" || run.Attempt != 1 {
			t.Fatalf("workflow run after manual tick = %+v, ok=%v", run, ok)
		}
		c.setManual()
		if !c.manualNow.Equal(want) {
			t.Fatalf("setManual reset the virtual clock to %s, want %s", c.manualNow, want)
		}
	})

	t.Run("retry due applies on manual tick", func(t *testing.T) {
		c := trainManualController(t, nil, nil)
		c.setManual()
		seg := &trainSegScript{
			id: 11, branch: "train/retry", head: "def", attempt: 1, applied: true,
			hasRetry: true, retry: trainOutcome{Kind: trainLand}, retryRun: true,
			retryAcceptedSeq: -1,
		}
		seg.retryDue = c.manualNow.Add(trainManualTickStep)
		c.segments[11] = seg
		c.manualTick(&evals.World{})
		if seg.attempt != 2 || !seg.retryOK {
			t.Fatalf("retry not applied: attempt=%d retryOK=%v", seg.attempt, seg.retryOK)
		}
		run, ok := c.runs[seg.runID]
		if !ok || run.Attempt != 2 || run.Conclusion != "success" {
			t.Fatalf("retry workflow run = %+v, ok=%v", run, ok)
		}
	})

	t.Run("observed status adopts segment and applies queued outcome", func(t *testing.T) {
		c := trainManualController(t, nil, []trainOutcome{{Kind: trainFail, FailedJobs: []string{"checks"}}})
		c.setManual()
		status := trainStatusResponse{Segments: []trainStatusSegment{{
			SegmentID: 42,
			Branch:    "train/seg",
			Base:      "base",
			Head:      "head",
			State:     "accepted",
		}}}
		c.mu.Lock()
		c.observeStatusLocked(status)
		c.mu.Unlock()
		seg := c.segments[42]
		if seg == nil || len(c.queue) != 0 || !seg.hasOut || seg.outcome.Kind != trainFail {
			t.Fatalf("adopted segment = %+v, queue=%d, want one queued failure outcome", seg, len(c.queue))
		}
		c.manualTick(&evals.World{})
		if seg.applied {
			t.Fatal("adopted outcome applied on the adoption tick")
		}
		c.manualTick(&evals.World{})
		if !seg.applied || seg.attempt != 1 {
			t.Fatalf("adopted outcome not applied: applied=%v attempt=%d", seg.applied, seg.attempt)
		}
		run, ok := c.runs[seg.runID]
		if !ok || run.Conclusion != "failure" {
			t.Fatalf("adopted workflow run = %+v, ok=%v, want failure", run, ok)
		}
	})

	t.Run("seeded segment adoption keeps applied state", func(t *testing.T) {
		prep := &trainSegScript{
			branch: "train/seed", base: "base", head: "head", seeded: true,
			attempt: 1, retryAcceptedSeq: -1,
		}
		c := trainManualController(t, nil, []trainOutcome{{Kind: trainLand}})
		c.pendingSeeds = map[string]*trainSegScript{"train/seed\x00head": prep}
		c.pendingRetries = map[int64]int{77: 5}
		c.setManual()
		c.observeStatusLocked(trainStatusResponse{Segments: []trainStatusSegment{{
			SegmentID: 77, Branch: "train/seed", Base: "base", Head: "head", State: "checking",
		}}})
		seg := c.segments[77]
		if seg == nil || !seg.seeded || !seg.applied || seg.id != 77 {
			t.Fatalf("seed adoption = %+v", seg)
		}
		if seg.retryAccepted || seg.retryAcceptedSeq != -1 || len(c.pendingRetries) != 0 || len(c.queue) != 1 {
			t.Fatalf("seed adoption retry/queue = accepted %v seq %d retries %v queue %d",
				seg.retryAccepted, seg.retryAcceptedSeq, c.pendingRetries, len(c.queue))
		}
	})

	t.Run("loop started before manual mode never polls or mutates", func(t *testing.T) {
		seg := &trainSegScript{
			id: 7, branch: "train/seg", head: "abc", attempt: 1,
			hasOut: true, outcome: trainOutcome{Kind: trainLand},
			due: time.Now().Add(-time.Second),
		}
		c := trainManualController(t, map[int64]*trainSegScript{7: seg}, nil)
		c.cursor = 3
		stop := make(chan struct{})
		c.loopStop = stop
		entered := make(chan struct{})
		polled := make(chan struct{}, 1)
		c.loopWait = func(stopCh <-chan struct{}) bool {
			close(entered)
			<-stopCh
			return true
		}
		c.loopPoll = func() testkit.Result {
			polled <- struct{}{}
			return testkit.Result{Status: 200, Body: []byte(`{"events":[],"next_cursor":99,"has_more":false}`)}
		}
		done := make(chan struct{})
		go func() {
			c.loop(stop)
			close(done)
		}()
		<-entered
		c.setManual()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("loop did not exit after manual mode was requested")
		}
		select {
		case <-polled:
			t.Fatal("loop polled train.events after manual mode was requested")
		default:
		}
		c.mu.Lock()
		cursor := c.cursor
		c.mu.Unlock()
		if cursor != 3 || seg.applied {
			t.Fatalf("loop mutated state after manual mode: cursor=%d want 3 applied=%v", cursor, seg.applied)
		}
	})

	t.Run("concurrent manual ticks are serialized", func(t *testing.T) {
		runTrainHelperScenario(t, func(w *evals.World) {
			w.Project(evals.DefaultProject)
			c := landTrainController(w)
			c.setManual()
			status := trainHelperStatus()
			status["segments"] = []any{}
			raw := trainHelperMarshal(t, status)
			var (
				guard               sync.Mutex
				syncActive, syncMax int
				callActive, callMax int
				track               = func(active *int, max *int) {
					*active++
					if *active > *max {
						*max = *active
					}
				}
				untrack = func(active *int) { *active-- }
			)
			c.syncRound = func(string, string) {
				guard.Lock()
				track(&syncActive, &syncMax)
				guard.Unlock()
				time.Sleep(15 * time.Millisecond)
				guard.Lock()
				untrack(&syncActive)
				guard.Unlock()
			}
			c.toolCaller = func(string, map[string]any) (json.RawMessage, error) {
				guard.Lock()
				track(&callActive, &callMax)
				guard.Unlock()
				time.Sleep(15 * time.Millisecond)
				guard.Lock()
				untrack(&callActive)
				guard.Unlock()
				return raw, nil
			}
			c.mu.Lock()
			start := c.manualNow
			c.mu.Unlock()
			release := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-release
				c.manualTick(w)
			}()
			go func() {
				defer wg.Done()
				<-release
				c.manualProgress()
			}()
			close(release)
			wg.Wait()
			guard.Lock()
			gotSyncMax, gotCallMax := syncMax, callMax
			guard.Unlock()
			if gotSyncMax != 1 {
				t.Fatalf("max concurrent SyncTrain rounds = %d, want 1", gotSyncMax)
			}
			if gotCallMax != 1 {
				t.Fatalf("max concurrent tool calls = %d, want 1", gotCallMax)
			}
			c.mu.Lock()
			now := c.manualNow
			c.mu.Unlock()
			if want := start.Add(2 * trainManualTickStep); !now.Equal(want) {
				t.Fatalf("virtual clock after concurrent ticks = %s, want %s", now, want)
			}
		})
	})

	t.Run("manual landSeed waits through manual state", func(t *testing.T) {
		runTrainHelperScenario(t, func(w *evals.World) {
			w.Project(evals.DefaultProject)
			landRegister(w, "script-train-controller", "engineer-1")
			c := landTrainController(w)
			c.setManual()
			segmentCalls := 0
			callSession := fakeSessionTrainToolCall(c.session)
			c.toolCaller = func(tool string, args map[string]any) (json.RawMessage, error) {
				if tool == "train.segment" {
					segmentCalls++
				}
				return callSession(tool, args)
			}
			base := w.Repo(evals.DefaultProject).RemoteHeads()["main"]
			head := landCreateBranch(w, "train/main/manual-seed", "main", map[string]string{"manual-seed.txt": "manual seed\n"})
			segID := landSeed(w, trainSeed{
				Target:      "main",
				Branch:      "train/main/manual-seed",
				Base:        base,
				Head:        head,
				RequestedBy: w.Name("engineer-1"),
				State:       "checking",
			})
			if segID <= 0 {
				t.Fatalf("landSeed segment id = %d, want positive", segID)
			}
			if segmentCalls == 0 {
				t.Fatal("manual landSeed did not poll train.segment through waitState")
			}
		})
	})
}

func TestTrainControllerSyncWait(t *testing.T) {
	t.Run("stopped and nil worlds are no-ops", func(t *testing.T) {
		seg := &trainSegScript{
			id: 7, branch: "train/seg", head: "abc", attempt: 1,
			hasOut: true, outcome: trainOutcome{Kind: trainLand},
		}
		c := trainManualController(t, map[int64]*trainSegScript{7: seg}, nil)
		c.setManual()
		seg.due = c.manualNow.Add(time.Hour)
		start := c.manualNow
		c.syncWait(nil)
		c.syncWait(&evals.World{})
		c.mu.Lock()
		now := c.manualNow
		c.mu.Unlock()
		if !now.Equal(start) || seg.applied {
			t.Fatalf("syncWait changed manual state: manualNow=%s want %s applied=%v", now, start, seg.applied)
		}
		var nilController *trainController
		nilController.syncWait(&evals.World{})
	})

	t.Run("running service syncs target head", func(t *testing.T) {
		runTrainHelperScenario(t, func(w *evals.World) {
			repo := w.Project(evals.DefaultProject)
			c := landTrainController(w)
			c.setManual()
			c.mu.Lock()
			before := c.manualNow
			c.mu.Unlock()
			newHead := repo.Commit(repo.Path(), map[string]string{"sync-train.txt": "synced through syncWait\n"})
			repo.Push(repo.Path(), "main")
			if got := repo.RemoteHeads()["main"]; got != newHead {
				t.Fatalf("remote main = %q, want %q", got, newHead)
			}
			c.syncWait(nil)
			status, ok := c.fetchStatus()
			if !ok {
				t.Fatal("fetchStatus after syncWait failed")
			}
			if status.TargetHead != newHead {
				t.Fatalf("target_head after syncWait = %q, want %q", status.TargetHead, newHead)
			}
			c.mu.Lock()
			after := c.manualNow
			c.mu.Unlock()
			if !after.Equal(before) {
				t.Fatalf("syncWait advanced virtual clock from %s to %s", before, after)
			}
		})
	})
}

func runTrainHelperScenario(t *testing.T, open func(*evals.World)) {
	t.Helper()
	sc := evals.Scenario{Name: trainHelperScenarioName, Role: evals.RoleEngineer, Open: open}
	result := evals.RunScenario(t, sc, evals.RunConfig{Suffix: "k7f2", Quiet: 100 * time.Millisecond})
	if !result.Valid {
		t.Fatalf("helper scenario invalid: %v", result.InvalidReasons)
	}
}

func TestTrainControllerManualGate(t *testing.T) {
	t.Run("not opted in preserves generic handlers", func(t *testing.T) {
		c := trainManualController(t, nil, nil)
		var custom, notify int
		gate := c.manualGate(NewToolGate(map[string]func(*evals.World){
			"notify.events": func(*evals.World) { notify++ },
			"custom.tool":   func(*evals.World) { custom++ },
		}))
		gate(&evals.World{}, "tool:notify.events")
		gate(&evals.World{}, "tool:custom.tool")
		gate(&evals.World{}, "tool:unlisted")
		if notify != 1 || custom != 1 {
			t.Fatalf("generic handlers = notify %d custom %d, want 1/1", notify, custom)
		}
		if !c.manualNow.IsZero() {
			t.Fatalf("manual hook ran without opt-in: manualNow=%s", c.manualNow)
		}
	})

	t.Run("stopped service does not advance train hooks", func(t *testing.T) {
		c := trainManualController(t, nil, nil)
		c.setManual()
		start := c.manualNow
		var custom int
		gate := c.manualGate(NewToolGate(map[string]func(*evals.World){
			"train.status": func(*evals.World) { custom++ },
			"custom.tool":  func(*evals.World) { custom++ },
		}))
		gate(&evals.World{}, "tool:train.status")
		gate(&evals.World{}, "tool:notify.events")
		gate(&evals.World{}, "tool:ledger.show")
		gate(&evals.World{}, "tool:reconcile.list")
		gate(&evals.World{}, "tool:train.segment")
		gate(&evals.World{}, "tool:custom.tool")
		c.mu.Lock()
		now := c.manualNow
		c.mu.Unlock()
		if !now.Equal(start) {
			t.Fatalf("stopped World advanced manual clock from %s to %s", start, now)
		}
		if custom != 2 {
			t.Fatalf("generic handlers = %d, want 2", custom)
		}
	})

	t.Run("manual hook order and generic handler composition", func(t *testing.T) {
		runTrainHelperScenario(t, func(w *evals.World) {
			w.Project(evals.DefaultProject)
			c := landTrainController(w)
			var (
				steps             []string
				manualAtExtra     time.Time
				extraHasVirtual   bool
				barrierProgressFn func()
			)
			c.gateRefresh = func(*evals.World) { steps = append(steps, "refresh") }
			c.gateBarrier = func(_ *evals.World, progress func()) {
				barrierProgressFn = progress
				steps = append(steps, "barrier")
			}
			extra := NewToolGate(map[string]func(*evals.World){
				"notify.events": func(*evals.World) {
					c.mu.Lock()
					manualAtExtra = c.manualNow
					c.mu.Unlock()
					extraHasVirtual = true
					steps = append(steps, "extra-notify")
				},
				"ledger.show": func(*evals.World) { steps = append(steps, "extra-ledger") },
				"custom.tool": func(*evals.World) { steps = append(steps, "custom") },
			})
			gate := enableTrainGate(w, extra)

			gate(w, "tool:notify.events")
			if strings.Join(steps, ",") != "extra-notify" {
				t.Fatalf("steps without manual mode = %v, want [extra-notify]", steps)
			}
			c.mu.Lock()
			if !c.manualNow.IsZero() {
				t.Fatalf("manualNow without manual mode = %s, want zero", c.manualNow)
			}
			c.mu.Unlock()

			c.setManual()
			c.mu.Lock()
			start := c.manualNow
			c.mu.Unlock()
			steps = nil
			extraHasVirtual = false
			gate(w, "tool:notify.events")
			if want := "refresh,barrier,extra-notify"; strings.Join(steps, ",") != want {
				t.Fatalf("notify.events hook order = %v, want %s", steps, want)
			}
			if !extraHasVirtual || !manualAtExtra.Equal(start.Add(trainManualTickStep)) {
				t.Fatalf("manual tick at extra handler = %s, want %s", manualAtExtra, start.Add(trainManualTickStep))
			}
			if barrierProgressFn == nil {
				t.Fatal("notify barrier hook received a nil progress function")
			}

			steps = nil
			gate(w, "tool:ledger.show")
			if strings.Join(steps, ",") != "refresh,extra-ledger" {
				t.Fatalf("ledger.show hook order = %v, want [refresh extra-ledger]", steps)
			}
			steps = nil
			gate(w, "tool:reconcile.list")
			if strings.Join(steps, ",") != "refresh" {
				t.Fatalf("reconcile.list hook order = %v, want [refresh]", steps)
			}
			steps = nil
			gate(w, "tool:train.status")
			c.mu.Lock()
			afterStatus := c.manualNow
			c.mu.Unlock()
			if !afterStatus.Equal(start.Add(2*trainManualTickStep)) || len(steps) != 0 {
				t.Fatalf("train.status tick = %s steps=%v, want %s no steps", afterStatus, steps, start.Add(2*trainManualTickStep))
			}
			steps = nil
			gate(w, "tool:train.segment")
			c.mu.Lock()
			afterSegment := c.manualNow
			c.mu.Unlock()
			if !afterSegment.Equal(start.Add(3*trainManualTickStep)) || len(steps) != 0 {
				t.Fatalf("train.segment tick = %s steps=%v, want %s no steps", afterSegment, steps, start.Add(3*trainManualTickStep))
			}
			steps = nil
			gate(w, "tool:custom.tool")
			if strings.Join(steps, ",") != "custom" {
				t.Fatalf("custom tool steps = %v, want [custom]", steps)
			}
			steps = nil
			gate(w, "tool:unlisted")
			if len(steps) != 0 {
				t.Fatalf("unlisted tool steps = %v, want none", steps)
			}
		})
	})

	t.Run("notify barrier receives manual progress", func(t *testing.T) {
		runTrainHelperScenario(t, func(w *evals.World) {
			w.Project(evals.DefaultProject)
			c := landTrainController(w)
			c.setManual()
			c.gateRefresh = func(*evals.World) {}
			var (
				barrierCalled bool
				before        time.Time
				after         time.Time
			)
			c.gateBarrier = func(_ *evals.World, progress func()) {
				barrierCalled = true
				if progress == nil {
					t.Fatal("notify barrier received a nil progress function")
				}
				c.mu.Lock()
				before = c.manualNow
				c.mu.Unlock()
				progress()
				c.mu.Lock()
				after = c.manualNow
				c.mu.Unlock()
			}
			gate := enableTrainGate(w)
			gate(w, "tool:notify.events")
			if !barrierCalled {
				t.Fatal("notify barrier hook was not called")
			}
			if !after.Equal(before.Add(trainManualTickStep)) {
				t.Fatalf("barrier progress moved virtual clock from %s to %s, want %s", before, after, before.Add(trainManualTickStep))
			}
		})
	})

	t.Run("nil world enable is safe", func(t *testing.T) {
		gate := enableTrainGate(nil)
		gate(&evals.World{}, "tool:notify.events")
	})
}

func TestTrainControllerWaitHelpers(t *testing.T) {
	t.Run("manual wait options advance virtual clock without sleep", func(t *testing.T) {
		c := &trainController{w: &evals.World{}, project: "acme/demo", target: "main"}
		c.setManual()
		c.mu.Lock()
		start := c.manualNow
		c.mu.Unlock()
		opts := c.waitOptions()
		if opts.Poll != -1 || opts.Progress == nil {
			t.Fatalf("manual wait options = poll %s progress %v", opts.Poll, opts.Progress != nil)
		}
		opts.Progress()
		c.mu.Lock()
		now := c.manualNow
		c.mu.Unlock()
		if !now.Equal(start.Add(trainManualTickStep)) {
			t.Fatalf("manual wait progress virtual clock = %s, want %s", now, start.Add(trainManualTickStep))
		}

		checking := trainHelperSegment()
		landed := trainHelperSegment()
		landed["state"] = "landed"
		landed["landed_at"] = "2026-12-14T09:45:00Z"
		responses := []json.RawMessage{trainHelperMarshal(t, checking), trainHelperMarshal(t, landed)}
		calls := 0
		call := func(tool string, args map[string]any) (json.RawMessage, error) {
			if tool != "train.segment" {
				t.Fatalf("tool = %q, want train.segment", tool)
			}
			calls++
			raw := responses[0]
			responses = responses[1:]
			return raw, nil
		}
		c.setManual()
		c.mu.Lock()
		loopStart := c.manualNow
		c.mu.Unlock()
		if err := c.waitStateFor(call, c.waitOptions(), 42, "landed"); err != nil {
			t.Fatalf("waitStateFor: %v", err)
		}
		if calls != 2 {
			t.Fatalf("waitStateFor calls = %d, want 2", calls)
		}
		c.mu.Lock()
		loopNow := c.manualNow
		c.mu.Unlock()
		if !loopNow.Equal(loopStart.Add(trainManualTickStep)) {
			t.Fatalf("wait loop virtual clock = %s, want %s", loopNow, loopStart.Add(trainManualTickStep))
		}
	})

	t.Run("segment wait timeout and invalid arguments", func(t *testing.T) {
		c := &trainController{w: &evals.World{}, project: "acme/demo", target: "main"}
		raw := trainHelperMarshal(t, trainHelperSegment())
		call := func(string, map[string]any) (json.RawMessage, error) { return raw, nil }
		err := c.waitStateFor(call, trainWaitOptions{Timeout: time.Nanosecond, Poll: -1}, 42, "landed")
		if err == nil {
			t.Fatal("waitStateFor succeeded, want timeout")
		}
		for _, part := range []string{"timed out after", `train.segment segment 42 to reach state "landed"`, "last response:"} {
			if !strings.Contains(err.Error(), part) {
				t.Fatalf("error %q missing %q", err, part)
			}
		}
		if err := c.waitStateFor(call, trainWaitOptions{Timeout: time.Nanosecond, Poll: -1}, 42, ""); err == nil || !strings.Contains(err.Error(), "requires a state") {
			t.Fatalf("empty state error = %v", err)
		}
	})

	t.Run("observed after accepted waits and reports timeout", func(t *testing.T) {
		c := &trainController{w: &evals.World{}, project: "acme/demo", target: "main"}
		before := trainHelperStatus()
		before["observed_at"] = "2026-12-14T09:00:00Z"
		staleRaw := trainHelperMarshal(t, before)
		call := func(string, map[string]any) (json.RawMessage, error) { return staleRaw, nil }
		err := c.waitStatusObservedAfterAcceptedFor(call, trainWaitOptions{Timeout: time.Nanosecond, Poll: -1}, 42)
		if err == nil {
			t.Fatal("waitStatusObservedAfterAcceptedFor succeeded, want timeout")
		}
		for _, part := range []string{"timed out after", `train.status target "main"`, "last response:"} {
			if !strings.Contains(err.Error(), part) {
				t.Fatalf("error %q missing %q", err, part)
			}
		}
		if err := c.waitStatusObservedAfterAcceptedFor(call, trainWaitOptions{}, 0); err == nil || !strings.Contains(err.Error(), "positive segment id") {
			t.Fatalf("invalid id error = %v", err)
		}
		okRaw := trainHelperMarshal(t, trainHelperStatus())
		okCall := func(string, map[string]any) (json.RawMessage, error) { return okRaw, nil }
		if err := c.waitStatusObservedAfterAcceptedFor(okCall, trainWaitOptions{Timeout: time.Second, Poll: -1}, 42); err != nil {
			t.Fatalf("waitStatusObservedAfterAcceptedFor: %v", err)
		}
	})

	t.Run("checking stable condition and wait errors", func(t *testing.T) {
		stable := trainHelperStatus()
		seg := trainHelperStatusSegment()
		seg["blocked_detail"] = "5 required checks pending: check, checks, lint, setup-ci, test"
		stable["segments"] = []any{seg}
		stable["resources"] = map[string]any{"hosted": map[string]any{
			"max_concurrent_jobs": 4, "in_progress": 5, "pending": 0, "available": -1,
		}}
		status, err := decodeTrainStatusResponse(trainHelperMarshal(t, stable))
		if err != nil {
			t.Fatalf("decoding stable status: %v", err)
		}
		if !trainCheckingStable(status, 42) {
			t.Fatal("trainCheckingStable = false for stable checking status")
		}
		for _, tc := range []struct {
			name   string
			mutate func(map[string]any)
		}{
			{"pending reservation", func(m map[string]any) {
				m["resources"].(map[string]any)["hosted"].(map[string]any)["pending"] = 1
			}},
			{"missing detail", func(m map[string]any) {
				m["segments"].([]any)[0].(map[string]any)["blocked_detail"] = nil
			}},
			{"failing state", func(m map[string]any) {
				m["segments"].([]any)[0].(map[string]any)["state"] = "failed"
			}},
			{"observed before accepted", func(m map[string]any) {
				m["observed_at"] = "2026-12-14T09:30:00Z"
			}},
			{"missing segment", func(m map[string]any) {
				m["segments"] = []any{}
			}},
		} {
			fixture := trainHelperStatus()
			fixtureSeg := trainHelperStatusSegment()
			fixtureSeg["blocked_detail"] = "5 required checks pending: check, checks, lint, setup-ci, test"
			fixture["segments"] = []any{fixtureSeg}
			fixture["resources"] = map[string]any{"hosted": map[string]any{
				"max_concurrent_jobs": 4, "in_progress": 5, "pending": 0, "available": -1,
			}}
			tc.mutate(fixture)
			decoded, decodeErr := decodeTrainStatusResponse(trainHelperMarshal(t, fixture))
			if decodeErr != nil {
				t.Fatalf("%s: decoding status: %v", tc.name, decodeErr)
			}
			if trainCheckingStable(decoded, 42) {
				t.Fatalf("%s: trainCheckingStable = true, want false", tc.name)
			}
		}

		c := &trainController{w: &evals.World{}, project: "acme/demo", target: "main"}
		stableRaw := trainHelperMarshal(t, stable)
		call := func(string, map[string]any) (json.RawMessage, error) { return stableRaw, nil }
		if waitErr := c.waitCheckingStableFor(call, trainWaitOptions{Timeout: time.Second, Poll: -1}, 42); waitErr != nil {
			t.Fatalf("waitCheckingStableFor: %v", waitErr)
		}
		unstableRaw := trainHelperMarshal(t, trainHelperStatus())
		unstableCall := func(string, map[string]any) (json.RawMessage, error) { return unstableRaw, nil }
		err = c.waitCheckingStableFor(unstableCall, trainWaitOptions{Timeout: time.Nanosecond, Poll: -1}, 42)
		if err == nil {
			t.Fatal("waitCheckingStableFor succeeded, want timeout")
		}
		for _, part := range []string{"timed out after", `train.status target "main"`, "last response:"} {
			if !strings.Contains(err.Error(), part) {
				t.Fatalf("error %q missing %q", err, part)
			}
		}
		if waitErr := c.waitCheckingStableFor(call, trainWaitOptions{}, 0); waitErr == nil || !strings.Contains(waitErr.Error(), "positive segment id") {
			t.Fatalf("invalid id error = %v", waitErr)
		}
	})

	t.Run("direct wait methods use bounded options", func(t *testing.T) {
		c := &trainController{w: &evals.World{}, project: "acme/demo", target: "main"}
		c.waitTimeout = time.Second
		c.waitPoll = -1
		var tools []string
		okRaw := trainHelperMarshal(t, trainHelperStatus())
		c.toolCaller = func(tool string, _ map[string]any) (json.RawMessage, error) {
			tools = append(tools, tool)
			return okRaw, nil
		}
		c.waitStatusObservedAfterAccepted(42)
		if len(tools) == 0 || tools[len(tools)-1] != "train.status" {
			t.Fatalf("waitStatusObservedAfterAccepted tools = %v, want train.status", tools)
		}

		stable := trainHelperStatus()
		seg := trainHelperStatusSegment()
		seg["blocked_detail"] = "5 required checks pending: check, checks, lint, setup-ci, test"
		stable["segments"] = []any{seg}
		stable["resources"] = map[string]any{"hosted": map[string]any{
			"max_concurrent_jobs": 4, "in_progress": 5, "pending": 0, "available": -1,
		}}
		stableRaw := trainHelperMarshal(t, stable)
		c.toolCaller = func(tool string, _ map[string]any) (json.RawMessage, error) {
			if tool != "train.status" {
				return nil, errors.New("unexpected tool")
			}
			return stableRaw, nil
		}
		c.waitCheckingStable(42)

		c.waitTimeout = time.Nanosecond
		stale := trainHelperStatus()
		stale["observed_at"] = "2026-12-14T09:00:00Z"
		staleRaw := trainHelperMarshal(t, stale)
		c.toolCaller = func(string, map[string]any) (json.RawMessage, error) { return staleRaw, nil }
		assertTrainWaitPanic(t, "waitStatusObservedAfterAccepted timeout", func() {
			c.waitStatusObservedAfterAccepted(42)
		}, "timed out after", `train.status target "main"`, "last response:")
		c.toolCaller = func(string, map[string]any) (json.RawMessage, error) {
			return trainHelperMarshal(t, trainHelperStatus()), nil
		}
		assertTrainWaitPanic(t, "waitCheckingStable timeout", func() {
			c.waitCheckingStable(42)
		}, "timed out after", `train.status target "main"`, "last response:")
		assertTrainWaitPanic(t, "waitStatusObservedAfterAccepted invalid id", func() {
			c.waitStatusObservedAfterAccepted(0)
		}, "positive segment id")
		assertTrainWaitPanic(t, "waitCheckingStable invalid id", func() {
			c.waitCheckingStable(0)
		}, "positive segment id")
	})
}

func assertTrainWaitPanic(t *testing.T, what string, fn func(), want ...string) {
	t.Helper()
	defer func() {
		recovered := recover()
		if recovered == nil {
			t.Fatalf("%s: did not panic", what)
		}
		message := fmt.Sprint(recovered)
		if strings.Count(message, "evals scenario:") != 1 {
			t.Fatalf("%s: panic %q must contain one evals scenario prefix", what, message)
		}
		for _, part := range want {
			if !strings.Contains(message, part) {
				t.Fatalf("%s: panic %q missing %q", what, message, part)
			}
		}
	}()
	fn()
}
