package observe

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/train"
)

func viewsIntPtr(value int) *int          { return &value }
func viewsInt64Ptr(value int64) *int64    { return &value }
func viewsStringPtr(value string) *string { return &value }

func viewsMustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("json.Marshal(%T): %v", value, err)
	}
	return string(encoded)
}

// TestProjectTrainViewMapping checks full and empty train status projection
// into TrainView, including ordering, phases, ages and JSON wire shapes.
func TestProjectTrainViewMapping(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	observed := time.Date(2026, 12, 14, 9, 40, 5, 0, time.UTC)
	brokenSince := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	pausedSince := time.Date(2026, 12, 14, 8, 30, 0, 0, time.UTC)

	failure := &train.FailureEvidence{
		Checks: []train.FailureCheck{{
			Check:      "unit",
			AppID:      15368,
			Source:     "check_run",
			RunID:      viewsInt64Ptr(902),
			Job:        viewsStringPtr("unit"),
			Tests:      []string{"TestCacheEviction"},
			Conclusion: viewsStringPtr("failure"),
			State:      nil,
			LogURL:     nil,
			TargetURL:  nil,
		}},
		DiffFiles:     []string{"internal/cache/eviction.go"},
		DiffFileCount: 1,
		Attempts:      1,
	}
	detail := "pool=hosted demand=1 available=0"
	checkDetail := "2 required checks pending"
	status := train.StatusResponse{
		Target:     "main",
		TargetHead: "target-head",
		NextBase:   "next-base",
		Segments: []train.SegmentStatus{
			{
				SegmentID:     41,
				Kind:          "segment",
				Branch:        "train/main/1",
				Base:          "b1",
				Head:          "h1",
				State:         "passed",
				CheckPR:       viewsIntPtr(101),
				Tag:           "issue-61",
				RequestedBy:   "session-a",
				AcceptedAt:    now.Add(-10 * time.Second),
				BlockedBy:     "none",
				BlockedDetail: nil,
				Failure:       nil,
			},
			{
				SegmentID:     42,
				Kind:          "urgent",
				Branch:        "train/main/2",
				Base:          "b2",
				Head:          "h2",
				State:         "failed",
				Tag:           "issue-66",
				RequestedBy:   "session-b",
				AcceptedAt:    now.Add(-5*time.Second - 900*time.Millisecond),
				BlockedBy:     "failure_pending",
				BlockedDetail: &detail,
				Failure:       failure,
			},
			{
				SegmentID:     43,
				Kind:          "segment",
				Branch:        "train/main/3",
				Base:          "b3",
				Head:          "h3",
				State:         "checking",
				Tag:           "issue-70",
				RequestedBy:   "session-c",
				AcceptedAt:    now.Add(time.Minute),
				BlockedBy:     "waiting_for_check",
				BlockedDetail: &checkDetail,
				Failure:       nil,
			},
		},
		Resources: map[string]train.ResourceStatus{
			"self-hosted-windows": {
				Online: viewsIntPtr(2), Busy: viewsIntPtr(1), Pending: 1,
				MaxConcurrentJobs: viewsIntPtr(9), InProgress: viewsIntPtr(7), Available: viewsIntPtr(1),
			},
			"hosted": {
				Online: viewsIntPtr(5), Busy: viewsIntPtr(4), Pending: 2,
				MaxConcurrentJobs: viewsIntPtr(20), InProgress: viewsIntPtr(6), Available: nil,
			},
			"self-hosted-linux": {
				Online: viewsIntPtr(8), Busy: viewsIntPtr(2), Pending: 1, Available: viewsIntPtr(5),
			},
			"self-hosted-mac": {},
		},
		Broken: &train.BreakageStatus{
			Since: brokenSince,
			Failing: []train.FailureCheck{{
				Check:      "unit",
				Conclusion: viewsStringPtr("failure"),
				Tests:      []string{},
			}},
			LastPassed: "last-passed",
		},
		Paused:     train.PausedStatus{Paused: true, Since: pausedSince, Reason: "maintenance"},
		ObservedAt: observed,
	}

	view := projectTrainView(status, 1842, now)

	if view.Schema != trainViewSchema {
		t.Errorf("Schema = %q, want %q", view.Schema, trainViewSchema)
	}
	if view.Target != "main" || view.Head != "target-head" || view.NextBase != "next-base" {
		t.Errorf("target fields = %q %q %q", view.Target, view.Head, view.NextBase)
	}
	if view.Cursor != 1842 || !view.ObservedAt.Equal(observed) {
		t.Errorf("cursor/observed_at = %d %v", view.Cursor, view.ObservedAt)
	}
	if view.Phase != "paused" {
		t.Errorf("Phase = %q, want paused", view.Phase)
	}
	if len(view.Segments) != 3 {
		t.Fatalf("len(Segments) = %d, want 3", len(view.Segments))
	}
	first := view.Segments[0]
	if first.ID != 41 || first.Position != 1 || first.Kind != "segment" || first.Branch != "train/main/1" ||
		first.Base != "b1" || first.Head != "h1" || first.State != "passed" || first.Phase != "ready" ||
		first.Tag != "issue-61" || first.RequestedBy != "session-a" {
		t.Errorf("segment[0] = %+v", first)
	}
	if first.CheckPR == nil || *first.CheckPR != 101 || status.Segments[0].CheckPR == first.CheckPR {
		t.Errorf("segment[0] CheckPR = %v, want a copy of 101", first.CheckPR)
	}
	if !first.AcceptedAt.Equal(now.Add(-10*time.Second)) || first.AgeSeconds != 10 {
		t.Errorf("segment[0] accepted_at/age = %v/%d", first.AcceptedAt, first.AgeSeconds)
	}
	if first.Blocker.Reason != "none" || string(first.Blocker.Detail) != "null" || string(first.Failure) != "null" {
		t.Errorf("segment[0] blocker/failure = %+v %q", first.Blocker, string(first.Failure))
	}
	second := view.Segments[1]
	if second.ID != 42 || second.Position != 2 || second.Kind != "urgent" || second.State != "failed" || second.Phase != "failed" {
		t.Errorf("segment[1] = %+v", second)
	}
	if second.CheckPR != nil || view.Segments[2].CheckPR != nil {
		t.Errorf("segment[1]/[2] CheckPR = %v/%v, want nil", second.CheckPR, view.Segments[2].CheckPR)
	}
	if second.AgeSeconds != 5 {
		t.Errorf("segment[1] AgeSeconds = %d, want 5", second.AgeSeconds)
	}
	if second.Blocker.Reason != "failure_pending" || string(second.Blocker.Detail) != `"pool=hosted demand=1 available=0"` {
		t.Errorf("segment[1] blocker = %+v detail %q", second.Blocker, string(second.Blocker.Detail))
	}
	if want := viewsMustJSON(t, failure); string(second.Failure) != want {
		t.Errorf("segment[1] failure = %s, want %s", second.Failure, want)
	}
	third := view.Segments[2]
	if third.ID != 43 || third.Position != 3 || third.State != "checking" || third.Phase != "checking" {
		t.Errorf("segment[2] = %+v", third)
	}
	if third.AgeSeconds != 0 {
		t.Errorf("segment[2] AgeSeconds = %d, want 0", third.AgeSeconds)
	}
	if third.Blocker.Reason != "waiting_for_check" || string(third.Blocker.Detail) != `"2 required checks pending"` {
		t.Errorf("segment[2] blocker = %+v detail %q", third.Blocker, string(third.Blocker.Detail))
	}
	if string(third.Failure) != "null" {
		t.Errorf("segment[2] failure = %q, want null", string(third.Failure))
	}

	if view.Breakage == nil {
		t.Fatal("Breakage = nil, want object")
	}
	if !view.Breakage.Since.Equal(brokenSince) {
		t.Errorf("Breakage.Since = %v, want %v", view.Breakage.Since, brokenSince)
	}
	if want := viewsMustJSON(t, status.Broken.Failing); string(view.Breakage.Failing) != want {
		t.Errorf("Breakage.Failing = %s, want %s", view.Breakage.Failing, want)
	}
	if view.Breakage.LastPassed == nil || *view.Breakage.LastPassed != "last-passed" {
		t.Errorf("Breakage.LastPassed = %v, want last-passed", view.Breakage.LastPassed)
	}
	if view.Paused == nil || !view.Paused.Since.Equal(pausedSince) || view.Paused.Reason != "maintenance" {
		t.Errorf("Paused = %+v", view.Paused)
	}

	if len(view.Resources) != 4 {
		t.Fatalf("len(Resources) = %d, want 4: %+v", len(view.Resources), view.Resources)
	}
	hosted := view.Resources[0]
	if hosted.Pool != "hosted" || hosted.Kind != "hosted" || hosted.Online != 0 || hosted.Busy != 0 ||
		hosted.Pending != 2 || hosted.MaxConcurrentJobs == nil || *hosted.MaxConcurrentJobs != 20 ||
		hosted.InProgress != 6 || hosted.Available != nil {
		t.Errorf("hosted resource = %+v", hosted)
	}
	linux := view.Resources[1]
	if linux.Pool != "self-hosted-linux" || linux.Kind != "self-hosted" || linux.Online != 8 || linux.Busy != 2 ||
		linux.Pending != 1 || linux.MaxConcurrentJobs != nil || linux.InProgress != 0 ||
		linux.Available == nil || *linux.Available != 5 {
		t.Errorf("linux resource = %+v", linux)
	}
	mac := view.Resources[2]
	if mac.Pool != "self-hosted-mac" || mac.Kind != "self-hosted" || mac.Online != 0 || mac.Busy != 0 ||
		mac.Pending != 0 || mac.MaxConcurrentJobs != nil || mac.InProgress != 0 || mac.Available != nil {
		t.Errorf("mac resource = %+v", mac)
	}
	windows := view.Resources[3]
	if windows.Pool != "self-hosted-windows" || windows.Kind != "self-hosted" || windows.Online != 2 ||
		windows.Busy != 1 || windows.Pending != 1 || windows.MaxConcurrentJobs != nil ||
		windows.InProgress != 0 || windows.Available == nil || *windows.Available != 1 {
		t.Errorf("windows resource = %+v", windows)
	}

	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal view: %v", err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatalf("unmarshal view document: %v", err)
	}
	var segments []map[string]json.RawMessage
	if err := json.Unmarshal(document["segments"], &segments); err != nil {
		t.Fatalf("unmarshal segments: %v", err)
	}
	if string(segments[0]["failure"]) != "null" {
		t.Errorf("segment[0] JSON failure = %s, want null", segments[0]["failure"])
	}
	if string(segments[2]["failure"]) != "null" {
		t.Errorf("segment[2] JSON failure = %s, want null", segments[2]["failure"])
	}
	for _, field := range []string{"id", "position", "kind", "branch", "base", "head", "state", "phase", "tag", "requested_by", "accepted_at", "age_seconds", "blocker", "failure"} {
		if _, ok := segments[1][field]; !ok {
			t.Errorf("segment JSON missing %q", field)
		}
	}
	var blocker map[string]json.RawMessage
	if err := json.Unmarshal(segments[1]["blocker"], &blocker); err != nil {
		t.Fatalf("unmarshal blocker: %v", err)
	}
	if string(blocker["reason"]) != `"failure_pending"` ||
		string(blocker["detail"]) != `"pool=hosted demand=1 available=0"` {
		t.Errorf("blocker JSON = %s", segments[1]["blocker"])
	}
	if _, ok := document["project"]; ok {
		t.Error("TrainView JSON contains project")
	}
}

// TestProjectTrainViewEmptyCollections checks empty train view arrays are empty slices and nullable fields null.
func TestProjectTrainViewEmptyCollections(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	observed := time.Date(2026, 12, 14, 9, 40, 5, 0, time.UTC)
	view := projectTrainView(train.StatusResponse{
		Target:     "empty",
		ObservedAt: observed,
	}, 3, now)
	if view.Phase != "idle" {
		t.Errorf("Phase = %q, want idle", view.Phase)
	}
	if view.Segments == nil || len(view.Segments) != 0 {
		t.Errorf("Segments = %#v, want non-nil empty slice", view.Segments)
	}
	if view.Resources == nil || len(view.Resources) != 0 {
		t.Errorf("Resources = %#v, want non-nil empty slice", view.Resources)
	}
	if view.Breakage != nil || view.Paused != nil {
		t.Errorf("Breakage/Paused = %v/%v, want nil", view.Breakage, view.Paused)
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal view: %v", err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatalf("unmarshal view document: %v", err)
	}
	for field, want := range map[string]string{
		"segments":  "[]",
		"resources": "[]",
		"breakage":  "null",
		"paused":    "null",
	} {
		if got := string(document[field]); got != want {
			t.Errorf("%s = %s, want %s", field, got, want)
		}
	}
}

// TestSegmentPhaseMapping checks every segment state and blocked reason maps to its display phase.
func TestSegmentPhaseMapping(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		state     string
		blockedBy string
		want      string
	}{
		{name: "accepted", state: "accepted", blockedBy: "resources", want: "queued"},
		{name: "accepted with none", state: "accepted", blockedBy: "none", want: "queued"},
		{name: "checking", state: "checking", blockedBy: "waiting_for_check", want: "checking"},
		{name: "failed", state: "failed", blockedBy: "failure_pending", want: "failed"},
		{name: "passed predecessor not landed", state: "passed", blockedBy: "predecessor_not_landed", want: "waiting"},
		{name: "passed none", state: "passed", blockedBy: "none", want: "ready"},
		{name: "passed branch protected", state: "passed", blockedBy: "branch_protected", want: "blocked"},
		{name: "passed breakage", state: "passed", blockedBy: "breakage", want: "blocked"},
		{name: "passed paused", state: "passed", blockedBy: "paused", want: "blocked"},
		{name: "passed resources", state: "passed", blockedBy: "resources", want: "blocked"},
		{name: "passed waiting for check", state: "passed", blockedBy: "waiting_for_check", want: "blocked"},
		{name: "passed failure pending", state: "passed", blockedBy: "failure_pending", want: "blocked"},
		{name: "passed missing blocked_by", state: "passed", blockedBy: "", want: "blocked"},
		{name: "missing state", state: "", blockedBy: "none", want: "blocked"},
		{name: "unknown state", state: "landed", blockedBy: "none", want: "blocked"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status := train.StatusResponse{
				Target: "main",
				Segments: []train.SegmentStatus{{
					SegmentID:  1,
					State:      tc.state,
					BlockedBy:  tc.blockedBy,
					AcceptedAt: now,
				}},
			}
			view := projectTrainView(status, 0, now)
			if len(view.Segments) != 1 {
				t.Fatalf("len(Segments) = %d, want 1", len(view.Segments))
			}
			if got := view.Segments[0].Phase; got != tc.want {
				t.Errorf("phase = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestTargetPhasePriority checks target phase precedence across paused, broken, failed, running and idle.
func TestTargetPhasePriority(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	paused := train.PausedStatus{Paused: true, Since: now.Add(-time.Hour), Reason: "maintenance"}
	broken := &train.BreakageStatus{Since: now.Add(-time.Hour), Failing: []train.FailureCheck{}}
	failedSegment := train.SegmentStatus{SegmentID: 1, State: "failed", BlockedBy: "failure_pending", AcceptedAt: now}
	passedSegment := train.SegmentStatus{SegmentID: 2, State: "passed", BlockedBy: "none", AcceptedAt: now}
	acceptedSegment := train.SegmentStatus{SegmentID: 3, State: "accepted", BlockedBy: "resources", AcceptedAt: now}
	cases := []struct {
		name   string
		status train.StatusResponse
		want   string
	}{
		{
			name: "paused wins over broken and failed",
			status: train.StatusResponse{
				Paused:   paused,
				Broken:   broken,
				Segments: []train.SegmentStatus{failedSegment},
			},
			want: "paused",
		},
		{
			name:   "paused only",
			status: train.StatusResponse{Paused: paused},
			want:   "paused",
		},
		{
			name: "broken wins over failed",
			status: train.StatusResponse{
				Broken:   broken,
				Segments: []train.SegmentStatus{passedSegment, failedSegment},
			},
			want: "broken",
		},
		{
			name: "failed segment",
			status: train.StatusResponse{
				Segments: []train.SegmentStatus{passedSegment, failedSegment},
			},
			want: "failed",
		},
		{
			name: "running with unlanded segments",
			status: train.StatusResponse{
				Segments: []train.SegmentStatus{acceptedSegment, passedSegment},
			},
			want: "running",
		},
		{
			name:   "idle with no segments",
			status: train.StatusResponse{},
			want:   "idle",
		},
		{
			name:   "idle with empty segment slice",
			status: train.StatusResponse{Segments: []train.SegmentStatus{}},
			want:   "idle",
		},
		{
			name: "unpaused status ignores zero paused",
			status: train.StatusResponse{
				Paused:   train.PausedStatus{Paused: false, Reason: "stale"},
				Segments: []train.SegmentStatus{failedSegment},
			},
			want: "failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.status.Target = "main"
			if got := targetPhase(tc.status); got != tc.want {
				t.Errorf("targetPhase = %q, want %q", got, tc.want)
			}
			view := projectTrainView(tc.status, 0, now)
			if view.Phase != tc.want {
				t.Errorf("Phase = %q, want %q", view.Phase, tc.want)
			}
		})
	}
}

// TestProjectBreakagePausedResources checks breakage, paused and resource projections,
// pointer copies, nullable fields and sorting.
func TestProjectBreakagePausedResources(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

	t.Run("breakage nil and fields", func(t *testing.T) {
		if view := projectBreakage(nil); view != nil {
			t.Errorf("projectBreakage(nil) = %+v, want nil", view)
		}
		broken := &train.BreakageStatus{
			Since:      now,
			Failing:    []train.FailureCheck{{Check: "unit", Conclusion: viewsStringPtr("failure")}},
			LastPassed: "last-head",
		}
		view := projectBreakage(broken)
		if view == nil || !view.Since.Equal(now) {
			t.Fatalf("projectBreakage = %+v", view)
		}
		if view.LastPassed == nil || *view.LastPassed != "last-head" {
			t.Errorf("LastPassed = %v, want last-head", view.LastPassed)
		}
		if view.LastPassed == &broken.LastPassed {
			t.Error("LastPassed aliases input pointer")
		}
		if got, want := string(view.Failing), viewsMustJSON(t, broken.Failing); got != want {
			t.Errorf("Failing = %s, want %s", got, want)
		}
		empty := projectBreakage(&train.BreakageStatus{Since: now})
		if empty.LastPassed != nil {
			t.Errorf("empty LastPassed = %v, want nil", *empty.LastPassed)
		}
		if string(empty.Failing) != "null" {
			t.Errorf("nil Failing = %s, want null", empty.Failing)
		}
	})

	t.Run("paused nil false and true", func(t *testing.T) {
		if view := projectPaused(nil); view != nil {
			t.Errorf("projectPaused(nil) = %+v, want nil", view)
		}
		if view := projectPaused(&train.PausedStatus{}); view != nil {
			t.Errorf("projectPaused(false) = %+v, want nil", view)
		}
		view := projectPaused(&train.PausedStatus{Paused: true, Since: now, Reason: "maintenance"})
		if view == nil || !view.Since.Equal(now) || view.Reason != "maintenance" {
			t.Errorf("projectPaused(true) = %+v", view)
		}
	})

	t.Run("self hosted ignores hosted fields and copies pointers", func(t *testing.T) {
		available := 5
		maxConcurrent := 99
		online := 8
		busy := 2
		inProgress := 4
		resources := projectResources(map[string]train.ResourceStatus{
			"linux": {
				Online:            &online,
				Busy:              &busy,
				Pending:           1,
				Available:         &available,
				MaxConcurrentJobs: &maxConcurrent,
				InProgress:        &inProgress,
			},
		})
		if len(resources) != 1 {
			t.Fatalf("len(resources) = %d, want 1", len(resources))
		}
		got := resources[0]
		if got.Pool != "linux" || got.Kind != "self-hosted" || got.Online != 8 || got.Busy != 2 ||
			got.Pending != 1 || got.MaxConcurrentJobs != nil || got.InProgress != 0 ||
			got.Available == nil || *got.Available != 5 {
			t.Errorf("resource = %+v", got)
		}
		available = 100
		online = 100
		if *got.Available != 5 || got.Online != 8 {
			t.Errorf("projected resource aliases input pointers: %+v", got)
		}
	})

	t.Run("hosted bounded and unbounded", func(t *testing.T) {
		available := 12
		maxConcurrent := 20
		inProgress := 6
		online := 3
		busy := 2
		resources := projectResources(map[string]train.ResourceStatus{
			"hosted": {
				Online:            &online,
				Busy:              &busy,
				Pending:           2,
				Available:         &available,
				MaxConcurrentJobs: &maxConcurrent,
				InProgress:        &inProgress,
			},
		})
		if len(resources) != 1 {
			t.Fatalf("len(resources) = %d, want 1", len(resources))
		}
		got := resources[0]
		if got.Pool != "hosted" || got.Kind != "hosted" || got.Online != 0 || got.Busy != 0 ||
			got.Pending != 2 || got.MaxConcurrentJobs == nil || *got.MaxConcurrentJobs != 20 ||
			got.InProgress != 6 || got.Available == nil || *got.Available != 12 {
			t.Errorf("bounded hosted = %+v", got)
		}
		available = 100
		maxConcurrent = 100
		if *got.Available != 12 || *got.MaxConcurrentJobs != 20 {
			t.Errorf("projected hosted aliases input pointers: %+v", got)
		}
		unbounded := projectResources(map[string]train.ResourceStatus{
			"hosted": {MaxConcurrentJobs: nil, Available: nil, InProgress: viewsIntPtr(1), Pending: 3},
		})
		if len(unbounded) != 1 {
			t.Fatalf("len(unbounded) = %d, want 1", len(unbounded))
		}
		got = unbounded[0]
		if got.Kind != "hosted" || got.Pool != "hosted" || got.MaxConcurrentJobs != nil ||
			got.Available != nil || got.InProgress != 1 || got.Pending != 3 {
			t.Errorf("unbounded hosted = %+v", got)
		}
		encoded := viewsMustJSON(t, got)
		if !strings.Contains(encoded, `"max_concurrent_jobs":null`) ||
			!strings.Contains(encoded, `"available":null`) {
			t.Errorf("hosted JSON = %s, want null concurrency and availability", encoded)
		}
	})

	t.Run("sorted by kind then pool", func(t *testing.T) {
		resources := projectResources(map[string]train.ResourceStatus{
			"zeta":        {Online: viewsIntPtr(1)},
			"hosted":      {InProgress: viewsIntPtr(1)},
			"alpha":       {Online: viewsIntPtr(1)},
			"self-hosted": {Online: viewsIntPtr(1)},
		})
		var got []string
		for _, resource := range resources {
			got = append(got, resource.Kind+"/"+resource.Pool)
		}
		want := []string{
			"hosted/hosted",
			"self-hosted/alpha",
			"self-hosted/self-hosted",
			"self-hosted/zeta",
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("resource order = %v, want %v", got, want)
		}
	})

	t.Run("empty resources is non nil", func(t *testing.T) {
		if resources := projectResources(nil); resources == nil || len(resources) != 0 {
			t.Errorf("projectResources(nil) = %#v, want non-nil empty slice", resources)
		}
		if resources := projectResources(map[string]train.ResourceStatus{}); resources == nil || len(resources) != 0 {
			t.Errorf("projectResources(empty) = %#v, want non-nil empty slice", resources)
		}
	})

	t.Run("raw helpers", func(t *testing.T) {
		if got := rawOrNull(nil); got != nil {
			t.Errorf("rawOrNull(nil) = %q, want nil", got)
		}
		if got := rawOrNull(json.RawMessage{}); got != nil {
			t.Errorf("rawOrNull(empty) = %q, want nil", got)
		}
		raw := json.RawMessage(`{"a":1}`)
		if got := rawOrNull(raw); !bytes.Equal(got, raw) {
			t.Errorf("rawOrNull(raw) = %q, want %q", got, raw)
		}
		if got := rawJSON(nil); string(got) != "null" {
			t.Errorf("rawJSON(nil) = %q, want null", got)
		}
		if got := rawJSON(viewsStringPtr("safe")); string(got) != `"safe"` {
			t.Errorf("rawJSON(ptr) = %q, want quoted string", got)
		}
		if got := rawJSON(func() {}); got != nil {
			t.Errorf("rawJSON(unmarshalable) = %q, want nil", got)
		}
	})
}

// TestFleetEntryFromStatus checks fleet entries summarize status fields and failed segments.
func TestFleetEntryFromStatus(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 40, 5, 0, time.UTC)
	target := train.TargetConfig{Name: "integ/release-1", Source: "configured"}
	status := train.StatusResponse{
		Target:     "integ/release-1",
		TargetHead: "head-integ",
		NextBase:   "base-integ",
		ObservedAt: now,
		Segments: []train.SegmentStatus{
			{State: "passed"},
			{State: "failed"},
			{State: "checking"},
			{State: "failed"},
		},
	}
	entry := fleetEntryFromStatus(target, status, 30)
	want := FleetEntry{
		Target:         "integ/release-1",
		Source:         "configured",
		Phase:          "failed",
		Cursor:         30,
		Head:           "head-integ",
		NextBase:       "base-integ",
		OpenSegments:   4,
		FailedSegments: 2,
		Broken:         false,
		Paused:         false,
		ObservedAt:     now,
	}
	if !reflect.DeepEqual(entry, want) {
		t.Errorf("fleetEntryFromStatus = %+v, want %+v", entry, want)
	}

	implicit := train.TargetConfig{Name: "side", Source: "implicit"}
	idle := fleetEntryFromStatus(implicit, train.StatusResponse{Target: "side", ObservedAt: now}, 7)
	if idle.Target != "side" || idle.Source != "implicit" || idle.Phase != "idle" ||
		idle.OpenSegments != 0 || idle.FailedSegments != 0 || idle.Broken || idle.Paused || idle.Cursor != 7 {
		t.Errorf("idle fleet entry = %+v", idle)
	}

	pausedStatus := status
	pausedStatus.Paused = train.PausedStatus{Paused: true, Since: now, Reason: "maintenance"}
	paused := fleetEntryFromStatus(target, pausedStatus, 30)
	if paused.Phase != "paused" || !paused.Paused || paused.FailedSegments != 2 {
		t.Errorf("paused fleet entry = %+v", paused)
	}

	brokenStatus := status
	brokenStatus.Broken = &train.BreakageStatus{Since: now}
	broken := fleetEntryFromStatus(target, brokenStatus, 30)
	if broken.Phase != "broken" || !broken.Broken || broken.Paused {
		t.Errorf("broken fleet entry = %+v", broken)
	}

	unknown := unknownFleetEntry(implicit)
	wantUnknown := FleetEntry{Target: "side", Source: "implicit", Phase: fleetPhaseUnknown}
	if !reflect.DeepEqual(unknown, wantUnknown) {
		t.Errorf("unknownFleetEntry = %+v, want %+v", unknown, wantUnknown)
	}
	document := decodeJSONObject(t, unknown)
	assertJSONKeys(t, "FleetEntry", document, []string{
		"target", "source", "phase", "cursor", "head", "next_base", "open_segments",
		"failed_segments", "broken", "paused", "observed_at",
	})
	if document["observed_at"] != "0001-01-01T00:00:00Z" {
		t.Errorf("unknown observed_at = %v, want zero time", document["observed_at"])
	}

	emptyView := projectTrainView(train.StatusResponse{Target: "side", ObservedAt: now}, 7, now)
	if emptyView.Phase != "idle" || emptyView.Target != "side" || emptyView.Cursor != 7 {
		t.Errorf("empty train view = %+v", emptyView)
	}
}
