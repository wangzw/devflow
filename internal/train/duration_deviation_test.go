package train

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"
)

// TestLandingNegativeDurationClampsToZero locks the deliberate deviation from
// the reference implementation: when AcceptedAt is after the landing clock,
// the segment_landed duration is clamped to 0 instead of flooring negative.
func TestLandingNegativeDurationClampsToZero(t *testing.T) {
	env := newTickTestEnv(t)
	observed := tickTestBase.Add(-time.Hour)
	env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(observed), nil)
	seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
	seg.AcceptedAt = tickTestBase.Add(5 * time.Second)
	if err := env.svc.store.updateSegment(env.db, seg); err != nil {
		t.Fatalf("updating accepted_at: %v", err)
	}
	actor := env.ensureActor("main")
	gh := newLandingTestGitHub(env.gh)
	env.svc.githubClient = gh
	act := &landingTestActionRuntime{svc: env.svc}
	env.svc.act = act
	arb := &tickTestArbiter{}
	env.svc.arb = arb

	if err := landingStageWithLock(t, env, actor, arb, act, &tickState{}); err != nil {
		t.Fatalf("stageLanding: %v", err)
	}

	landed := env.loadSegment(seg.ID)
	if landed.State != "landed" || landed.Ended == nil || !landed.Ended.Equal(tickTestBase) {
		t.Fatalf("segment after landing = %+v, want landed at %v", landed, tickTestBase)
	}
	target := env.loadTarget("main")
	if target.TargetHead != seg.Head || target.LastLandedHead != seg.Head || target.NextBase != seg.Head {
		t.Fatalf("target heads = %q/%q/%q, want %q", target.TargetHead, target.LastLandedHead, target.NextBase, seg.Head)
	}

	events := env.events("main")
	if len(events) != 1 || events[0].Type != "segment_landed" || events[0].SegmentID != seg.ID {
		t.Fatalf("events = %+v, want one segment_landed for segment %d", events, seg.ID)
	}
	if events[0].DurationSeconds != 0 {
		t.Errorf("segment_landed duration_seconds = %d, want 0", events[0].DurationSeconds)
	}
	if !events[0].At.Equal(tickTestBase) || !events[0].LandedAt.Equal(tickTestBase) {
		t.Errorf("segment_landed times = at %v landed_at %v, want %v", events[0].At, events[0].LandedAt, tickTestBase)
	}

	var row eventRow
	if err := env.db.Table("train_events").
		Where("repo = ? AND target = ? AND type = ?", env.repo, "main", "segment_landed").
		Take(&row).Error; err != nil {
		t.Fatalf("loading stored segment_landed event: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(row.Payload), &payload); err != nil {
		t.Fatalf("decoding stored segment_landed payload %q: %v", row.Payload, err)
	}
	duration, ok := payload["duration_seconds"].(float64)
	if !ok || duration != 0 || duration < 0 {
		t.Errorf("stored payload duration_seconds = %#v, want 0", payload["duration_seconds"])
	}

	encoded, err := json.Marshal(events[0])
	if err != nil {
		t.Fatalf("marshalling segment_landed event: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatalf("decoding segment_landed JSON %s: %v", encoded, err)
	}
	jsonDuration, ok := wire["duration_seconds"].(float64)
	if !ok || jsonDuration != 0 || jsonDuration < 0 {
		t.Errorf("segment_landed JSON duration_seconds = %#v in %s, want 0", wire["duration_seconds"], encoded)
	}
}

// TestReportNegativeDurationClampsToZero locks the report side of the same
// deviation: a landed segment accepted after it landed reports 0 seconds and
// keeps its histogram and median non-negative.
func TestReportNegativeDurationClampsToZero(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	from := reportTestNow.Add(-time.Hour)
	landedAt := reportTestNow.Add(-2 * time.Minute)
	seg := reportTestInsertSegment(t, svc, db, segmentRow{
		State:      "landed",
		AcceptedAt: landedAt.Add(30 * time.Second),
		Ended:      reportTestTimePtr(landedAt),
	})

	response, err := svc.Report(context.Background(), ReportRequest{
		Target: "main",
		Since:  from.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	if len(response.Landed) != 1 || response.Landed[0].SegmentID != seg.ID {
		t.Fatalf("landed = %+v, want one entry for segment %d", response.Landed, seg.ID)
	}
	if got := response.Landed[0].DurationSeconds; got != 0 {
		t.Errorf("landed duration_seconds = %d, want 0", got)
	}
	if got := response.Rates.MedianTimeToLandSeconds; got != 0 {
		t.Errorf("median_time_to_land_seconds = %d, want 0", got)
	}

	segmentDuration := reportFindHistogram(t, response.Performance.Histograms,
		"merge_train_segment_duration_seconds",
		map[string]string{"kind": "segment", "outcome": "landed"})
	wantCounts := make([]uint64, len(segmentDuration.Bounds)+1)
	for i := range wantCounts {
		wantCounts[i] = 1
	}
	if !slices.Equal(segmentDuration.Counts, wantCounts) {
		t.Errorf("segment duration histogram counts = %v, want %v", segmentDuration.Counts, wantCounts)
	}
	if segmentDuration.Count != 1 || segmentDuration.SumSeconds != 0 {
		t.Errorf("segment duration histogram count=%d sum=%v, want 1 and 0", segmentDuration.Count, segmentDuration.SumSeconds)
	}
	if segmentDuration.P50Seconds < 0 || segmentDuration.P90Seconds < 0 || segmentDuration.P99Seconds < 0 {
		t.Errorf("segment duration histogram quantiles = (%v, %v, %v), want non-negative",
			segmentDuration.P50Seconds, segmentDuration.P90Seconds, segmentDuration.P99Seconds)
	}

	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshalling report: %v", err)
	}
	var wire struct {
		Landed []struct {
			DurationSeconds int64 `json:"duration_seconds"`
		} `json:"landed"`
		Rates struct {
			MedianTimeToLandSeconds int64 `json:"median_time_to_land_seconds"`
		} `json:"rates"`
	}
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatalf("decoding report JSON: %v", err)
	}
	if len(wire.Landed) != 1 || wire.Landed[0].DurationSeconds != 0 || wire.Rates.MedianTimeToLandSeconds != 0 {
		t.Errorf("report JSON landed=%+v median=%d, want duration 0", wire.Landed, wire.Rates.MedianTimeToLandSeconds)
	}
}
