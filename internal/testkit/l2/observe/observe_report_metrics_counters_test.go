package observe

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	trainsvc "github.com/wangzw/devflow/internal/train"
)

func observeReportMetricsTrainConfig(maxConcurrent int, labels ...string) testkit.Option {
	return testkit.WithTrainConfig(func(c *trainsvc.Config) {
		c.PollInterval = observeL2PollInterval
		c.DefaultTarget = observeL2TargetMain
		c.AllowedTargets = []string{
			observeL2TargetMain,
			observeL2TargetRelease,
			observeL2AllowedPatterns,
		}
		c.MaxConcurrentJobs = &maxConcurrent
		c.SelfHostedLabels = append([]string(nil), labels...)
	})
}

func observeReportMetricsInsertCheckRun(
	t testing.TB,
	h *testkit.Harness,
	project string,
	segmentID, checkRunID int64,
	name, conclusion string,
	started, completed time.Time,
) {
	t.Helper()
	repo := observeL2RepoKey(t, h, project)
	err := h.DB().Exec(`INSERT INTO train_check_runs
		(repo, run_id, segment_id, check_run_id, name, app_id, conclusion, state, started, completed)
		VALUES (?, NULL, ?, ?, ?, 1, ?, 'completed', ?, ?)`,
		repo, segmentID, checkRunID, name, conclusion, started.UTC(), completed.UTC()).Error
	if err != nil {
		t.Fatalf("observe l2: inserting check run %d: %v", checkRunID, err)
	}
}

type observeReportHistogramExpectation struct {
	name   string
	labels map[string]string
	bounds []float64
	count  uint64
	sum    float64
}

func observeReportMetricsHistogramExpectations() []observeReportHistogramExpectation {
	longBounds := []float64{5, 15, 30, 60, 120, 300, 600, 1200, 1800, 3600, 7200}
	shortBounds := []float64{1, 5, 15, 30, 60, 120, 300, 600, 1800}
	breakageBounds := []float64{60, 300, 600, 1800, 3600, 14400, 86400}
	var out []observeReportHistogramExpectation
	for _, result := range []string{"passed", "failed", "other"} {
		out = append(out, observeReportHistogramExpectation{
			name: "devflow_check_run_duration_seconds", labels: map[string]string{"result": result},
			bounds: longBounds, count: map[string]uint64{"passed": 1, "failed": 1, "other": 0}[result],
			sum: map[string]float64{"passed": 5, "failed": 10, "other": 0}[result],
		})
	}
	for _, result := range []string{"passed", "failed", "other"} {
		out = append(out, observeReportHistogramExpectation{
			name: "devflow_check_duration_seconds", labels: map[string]string{"result": result},
			bounds: longBounds, count: map[string]uint64{"passed": 1, "failed": 1, "other": 1}[result],
			sum: map[string]float64{"passed": 7, "failed": 13, "other": 3}[result],
		})
	}
	for _, kind := range []string{"segment", "urgent"} {
		out = append(out, observeReportHistogramExpectation{
			name: "devflow_check_wait_seconds", labels: map[string]string{"kind": kind},
			bounds: shortBounds, count: map[string]uint64{"segment": 1, "urgent": 1}[kind],
			sum: map[string]float64{"segment": 5, "urgent": 21}[kind],
		})
	}
	out = append(out, observeReportHistogramExpectation{
		name: "devflow_land_wait_seconds", labels: map[string]string{},
		bounds: shortBounds, count: 1, sum: 5,
	})
	for _, action := range []string{
		"retry", "accept", "cancel", "timeout", "superseded",
		"urgent_insert", "target_changed", "branch_changed", "target_missing",
	} {
		expectation := observeReportHistogramExpectation{
			name: "devflow_failure_wait_seconds", labels: map[string]string{"action": action},
			bounds: shortBounds,
		}
		if action == "retry" {
			expectation.count = 1
			expectation.sum = 60
		}
		out = append(out, expectation)
	}
	for _, kind := range []string{"segment", "urgent"} {
		for _, outcome := range []string{"landed", "voided"} {
			expectation := observeReportHistogramExpectation{
				name:   "devflow_segment_duration_seconds",
				labels: map[string]string{"kind": kind, "outcome": outcome},
				bounds: longBounds,
			}
			switch kind + "/" + outcome {
			case "segment/landed":
				expectation.count, expectation.sum = 1, 20
			case "urgent/landed":
				expectation.count, expectation.sum = 1, 41
			case "segment/voided":
				expectation.count, expectation.sum = 1, 300
			}
			out = append(out, expectation)
		}
	}
	out = append(out, observeReportHistogramExpectation{
		name: "devflow_breakage_duration_seconds", labels: map[string]string{},
		bounds: breakageBounds, count: 1, sum: 1200,
	})
	return out
}

// TestObserveReportMetricsGaugesAndHistograms drives a real report through the
// observe metrics endpoint and checks report gauges, all fixed report
// histograms (labels, bounds, counts and sums), vendor names and skipping of an
// invalid report reason label.
func TestObserveReportMetricsGaugesAndHistograms(t *testing.T) {
	f := startObserveMetricsFixture(t, nil)
	now := f.H.Clock().Now().UTC()

	seg1Accepted := now.Add(-10*time.Minute - 20*time.Second)
	seg1Ended := now.Add(-10 * time.Minute)
	seg1 := observeL2InsertSegment(t, f.H, f.A.Name, observeL2SegmentSeed{
		Branch: "train/main/report-first", Kind: "segment", Base: "base-1", Head: "head-1",
		Tag: "report-landed-1", RequestedBy: "metrics-test", State: "landed",
		AcceptedAt: seg1Accepted, Ended: seg1Ended,
	})
	seg2Accepted := now.Add(-5*time.Minute - 41*time.Second)
	seg2Ended := now.Add(-5 * time.Minute)
	seg2 := observeL2InsertSegment(t, f.H, f.A.Name, observeL2SegmentSeed{
		Branch: "train/main/report-second", Kind: "urgent", Base: "base-2", Head: "head-2",
		Tag: "report-landed-2", RequestedBy: "metrics-test", State: "landed",
		AcceptedAt: seg2Accepted, Ended: seg2Ended,
	})
	seg3Accepted := now.Add(-20 * time.Minute)
	seg3Ended := now.Add(-15 * time.Minute)
	seg3 := observeL2InsertSegment(t, f.H, f.A.Name, observeL2SegmentSeed{
		Branch: "train/main/report-voided", Kind: "segment", Base: "base-3", Head: "head-3",
		Tag: "report-voided-1", RequestedBy: "metrics-test", State: "voided",
		AcceptedAt: seg3Accepted, Ended: seg3Ended,
	})
	observeL2InsertRun(t, f.H, f.A.Name, seg1, 7101, "passed", seg1Ended.Add(-15*time.Second), seg1Ended.Add(-10*time.Second))
	observeL2InsertRun(t, f.H, f.A.Name, seg2, 7102, "failed", seg2Ended.Add(-20*time.Second), seg2Ended.Add(-10*time.Second))
	observeReportMetricsInsertCheckRun(t, f.H, f.A.Name, seg1, 8101, "unit", "success",
		now.Add(-2*time.Minute-17*time.Second), now.Add(-2*time.Minute-10*time.Second))
	observeReportMetricsInsertCheckRun(t, f.H, f.A.Name, seg2, 8102, "lint", "failure",
		now.Add(-2*time.Minute-33*time.Second), now.Add(-2*time.Minute-20*time.Second))
	observeReportMetricsInsertCheckRun(t, f.H, f.A.Name, seg2, 8103, "other", "neutral",
		now.Add(-time.Minute-3*time.Second), now.Add(-time.Minute))

	closedSince := now.Add(-40 * time.Minute)
	openSince := now.Add(-30 * time.Minute)
	closedAt := now.Add(-20 * time.Minute)
	observeL2SeedEvents(t, f.H, f.A.Name, observeL2TargetMain, []observeL2EventSeed{
		{
			Type: "target_breakage_opened", At: closedSince,
			Payload: map[string]any{"since": closedSince, "failing": []any{}},
		},
		{
			Type: "target_breakage_opened", At: openSince,
			Payload: map[string]any{"since": openSince, "failing": []any{}},
		},
		{
			Type: "target_breakage_closed", At: closedAt,
			Payload: map[string]any{"since": closedSince, "closed_at": closedAt, "failing": []any{}},
		},
		{
			Type: "segment_failed", At: now.Add(-18 * time.Minute),
			Payload: map[string]any{"segment_id": seg3},
		},
		{
			Type: "segment_retry_requested", At: now.Add(-17 * time.Minute),
			Payload: map[string]any{"segment_id": seg3},
		},
		{
			Type: "segment_voided", At: now.Add(-15 * time.Minute),
			Payload: map[string]any{
				"segment_id": seg3, "reason": "cancelled", "reason_detail": "cancelled by test",
			},
		},
		{
			Type: "segment_voided", At: now.Add(-14 * time.Minute),
			Payload: map[string]any{
				"segment_id": 9901, "reason": "bogus_reason", "reason_detail": "not in catalog",
			},
		},
		{
			Type: "segment_passed", At: seg1Ended.Add(-5 * time.Second),
			Payload: map[string]any{"segment_id": seg1},
		},
		{
			Type: "segment_accepted", At: seg2Accepted,
			Payload: map[string]any{
				"segment_id": seg2, "kind": "urgent", "branch": "train/main/report-second",
				"head": "head-2", "tag": "report-landed-2", "requested_by": "metrics-test",
			},
		},
	})

	resp := observeMetricsGet(t, f.HTTP, observeL2WithProject(f.A.Name))
	doc := requireObserveMetricsSuccess(t, resp)
	requireObserveMetricsCatalogOnly(t, doc)
	requireObserveMetricsSorted(t, doc)

	labels := map[string]string{"project": f.A.Name, "target": observeL2TargetMain}
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_first_pass_ratio", labels), 0.5)
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_time_to_land_seconds", labels), 30)
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_landed_30d", labels), 2)
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_voided_30d", map[string]string{
		"project": f.A.Name, "target": observeL2TargetMain, "reason": "cancelled",
	}), 1)
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_check_runs_30d", map[string]string{
		"project": f.A.Name, "target": observeL2TargetMain, "result": "passed",
	}), 1)
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_check_runs_30d", map[string]string{
		"project": f.A.Name, "target": observeL2TargetMain, "result": "failed",
	}), 1)
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_check_runs_30d", map[string]string{
		"project": f.A.Name, "target": observeL2TargetMain, "result": "other",
	}), 0)
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_retries_30d", labels), 1)
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_urgent_inserts_30d", labels), 1)

	for _, sample := range doc.ByName["devflow_voided_30d"].Samples {
		if sample.Labels["reason"] == "bogus_reason" {
			t.Errorf("observe l2: invalid report reason was emitted: %q", sample.Line)
		}
	}
	releaseLabels := map[string]string{"project": f.A.Name, "target": observeL2TargetRelease}
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_landed_30d", releaseLabels), 0)
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_retries_30d", releaseLabels), 0)

	for _, expectation := range observeReportMetricsHistogramExpectations() {
		base := make(map[string]string, len(expectation.labels)+2)
		for key, value := range expectation.labels {
			base[key] = value
		}
		base["project"] = f.A.Name
		base["target"] = observeL2TargetMain
		histogram := doc.histogram(t, expectation.name, base)
		if !slices.Equal(histogram.Bounds, expectation.bounds) {
			t.Errorf("observe l2: %s%v bounds = %v, want %v",
				expectation.name, expectation.labels, histogram.Bounds, expectation.bounds)
		}
		if histogram.Count != expectation.count || histogram.Sum != expectation.sum {
			t.Errorf("observe l2: %s%v count/sum = %d/%v, want %d/%v",
				expectation.name, expectation.labels, histogram.Count, histogram.Sum,
				expectation.count, expectation.sum)
		}
	}
}

// TestObserveReportMetricsSnapshotGauges checks phase 1 snapshot gauges emitted
// through the metrics endpoint from real train status: open segments, queue
// depth, blocked segments, broken/paused flags, oldest segment age, resource
// availability and last observed timestamp.
func TestObserveReportMetricsSnapshotGauges(t *testing.T) {
	f := startObserveMetricsFixture(t, nil, observeReportMetricsTrainConfig(2, "self-hosted"))
	now := f.H.Clock().Now().UTC()

	branch := "train/main/metrics-snapshot"
	head, base := f.CreateSegmentBranch(f.A.Name, observeL2TargetMain, branch, map[string]string{"snapshot.txt": "v1\n"})
	submit := f.Post(f.A.Name, "/api/v1/trains/submit", map[string]any{
		"target":       observeL2TargetMain,
		"branch":       branch,
		"head":         head,
		"base":         base,
		"tag":          "metrics-snapshot",
		"requested_by": "observe-l2",
	}, observeL2WithContentType("application/json"))
	submit.RequireOK(t)
	f.H.WaitTrainIdle()
	f.Advance(7 * time.Second)
	pause := f.Post(f.A.Name, observeL2TrainTargetAPIPath(observeL2TargetMain, "/pause"),
		map[string]any{"reason": "metrics snapshot", "requested_by": "observe-l2"},
		observeL2WithContentType("application/json"))
	pause.RequireOK(t)
	f.H.WaitTrainIdle()

	repo := observeL2RepoKey(t, f.H, f.A.Name)
	brokenAt := f.H.Clock().Now().UTC()
	observeL2Exec(t, f.H, `UPDATE train_targets SET broken_at = ?, updated = ? WHERE repo = ? AND target = ?`,
		brokenAt, brokenAt, repo, observeL2TargetRelease)

	observed := make(map[string]time.Time, 2)
	var mainState string
	for _, target := range []string{observeL2TargetMain, observeL2TargetRelease} {
		trainResp := f.Get(f.A.Name, observeL2TrainTargetPath(target))
		trainDoc := requireObserveSuccessHeaders(t, trainResp, observeL2TrainSchema)
		observed[target] = observeViewsTime(t, trainDoc, "observed_at")
		if target == observeL2TargetMain {
			segments := observeViewsArray(t, trainDoc, "segments")
			if len(segments) != 1 {
				t.Fatalf("observe l2: main train segments = %d, want 1", len(segments))
			}
			mainState = observeViewsString(t, observeViewsArrayObject(t, segments, 0, "segments[0]"), "state")
		}
	}

	resp := observeMetricsGet(t, f.HTTP, observeL2WithProject(f.A.Name))
	doc := requireObserveMetricsSuccess(t, resp)
	requireObserveMetricsCatalogOnly(t, doc)
	requireObserveMetricsSorted(t, doc)

	mainLabels := map[string]string{"project": f.A.Name, "target": observeL2TargetMain}
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_queue_depth", mainLabels), 1)
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_target_broken", mainLabels), 0)
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_target_paused", mainLabels), 1)
	for _, state := range []string{"accepted", "checking", "passed", "failed"} {
		want := 0.0
		if state == mainState {
			want = 1
		}
		labels := map[string]string{"project": f.A.Name, "target": observeL2TargetMain, "state": state}
		requireObserveMetricsFloat(t, doc.scalar(t, "devflow_open_segments", labels), want)
		oldest := doc.scalar(t, "devflow_oldest_segment_age_seconds", labels)
		if state == mainState {
			if oldest.Value < 7 {
				t.Errorf("observe l2: oldest %s segment age = %v, want >= 7", state, oldest.Value)
			}
		} else if oldest.Value != 0 {
			t.Errorf("observe l2: oldest %s segment age = %v, want 0", state, oldest.Value)
		}
	}
	for _, reason := range []string{
		"failure_pending", "branch_protected", "breakage", "paused",
		"resources", "predecessor_not_landed", "waiting_for_check", "none",
	} {
		want := 0.0
		if reason == "paused" {
			want = 1
		}
		labels := map[string]string{"project": f.A.Name, "target": observeL2TargetMain, "reason": reason}
		requireObserveMetricsFloat(t, doc.scalar(t, "devflow_blocked_segments", labels), want)
	}
	lastMain := doc.scalar(t, "devflow_last_observed_timestamp_seconds", mainLabels)
	requireObserveMetricsFloat(t, lastMain, float64(observed[observeL2TargetMain].Unix()))

	releaseLabels := map[string]string{"project": f.A.Name, "target": observeL2TargetRelease}
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_queue_depth", releaseLabels), 0)
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_target_broken", releaseLabels), 1)
	requireObserveMetricsFloat(t, doc.scalar(t, "devflow_target_paused", releaseLabels), 0)
	lastRelease := doc.scalar(t, "devflow_last_observed_timestamp_seconds", releaseLabels)
	requireObserveMetricsFloat(t, lastRelease, float64(observed[observeL2TargetRelease].Unix()))

	hosted := doc.scalar(t, "devflow_resources_available", map[string]string{
		"project": f.A.Name, "target": observeL2TargetMain, "pool": "hosted",
	})
	requireObserveMetricsLabels(t, hosted, map[string]string{
		"project": f.A.Name, "target": observeL2TargetMain, "pool": "hosted",
	})
	if hosted.Value < 0 {
		t.Errorf("observe l2: hosted resource availability = %v, want >= 0", hosted.Value)
	}
	selfHosted := doc.scalar(t, "devflow_resources_available", map[string]string{
		"project": f.A.Name, "target": observeL2TargetMain, "pool": "self-hosted",
	})
	if selfHosted.Value < 0 {
		t.Errorf("observe l2: self-hosted resource availability = %v, want >= 0", selfHosted.Value)
	}
	if !now.IsZero() && observed[observeL2TargetRelease].Before(now) {
		t.Errorf("observe l2: release observed_at = %v, want not before fixture time %v",
			observed[observeL2TargetRelease], now)
	}
}

// TestObserveReportMetricsProcessHistograms checks the operation duration and
// events wait process histograms over real observe flows, their project and
// operation labels, fixed buckets, and that long-poll wait is excluded from the
// operation duration.
func TestObserveReportMetricsProcessHistograms(t *testing.T) {
	f := startObserveMetricsFixture(t, nil)
	f.Get(f.A.Name, observeL2ReportPath).RequireOK(t)

	baseline := observeL2ClockWaiters(f.H.Clock(), 2*time.Second)
	results := observeL2AsyncGet(f.HTTP, f.A.Name, observeL2ChangesTargetPath(observeL2TargetMain),
		observeL2WithQuery("cursor", "0"),
		observeL2WithQuery("wait", "2"),
		observeL2WithAccept(observeL2AcceptMediaType))
	observeL2WaitForClockWaiter(t, f.H.Clock(), baseline)
	select {
	case result := <-results:
		t.Fatalf("observe l2: changes long poll returned before clock advance: resp=%+v err=%v", result.Resp, result.Err)
	default:
	}
	f.H.Clock().Advance(2 * time.Second)
	result := observeL2AwaitResult(t, results, "metrics long poll")
	if result.Err != nil {
		t.Fatalf("observe l2: changes long poll GET: %v", result.Err)
	}
	requireObserveSuccessHeaders(t, result.Resp, observeL2ChangesSchema)

	resp := observeMetricsGet(t, f.HTTP, observeL2WithProject(f.A.Name))
	doc := requireObserveMetricsSuccess(t, resp)
	requireObserveMetricsCatalogOnly(t, doc)
	requireObserveMetricsSorted(t, doc)

	operationBounds := []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}
	waitBounds := []float64{0.1, 0.5, 1, 2.5, 5, 10, 20, 30}
	changesDuration := doc.histogram(t, "devflow_operation_duration_seconds", map[string]string{
		"project": f.A.Name, "operation": "observe.changes", "status": "200",
	})
	if !slices.Equal(changesDuration.Bounds, operationBounds) {
		t.Errorf("observe l2: operation duration bounds = %v, want %v", changesDuration.Bounds, operationBounds)
	}
	if changesDuration.Count != 1 || changesDuration.Sum != 0 {
		t.Errorf("observe l2: observe.changes duration count/sum = %d/%v, want 1/0 (wait excluded)",
			changesDuration.Count, changesDuration.Sum)
	}
	changesWait := doc.histogram(t, "devflow_events_wait_seconds", map[string]string{
		"project": f.A.Name, "operation": "observe.changes",
	})
	if !slices.Equal(changesWait.Bounds, waitBounds) {
		t.Errorf("observe l2: events wait bounds = %v, want %v", changesWait.Bounds, waitBounds)
	}
	if changesWait.Count != 1 || changesWait.Sum != 2 {
		t.Errorf("observe l2: observe.changes wait count/sum = %d/%v, want 1/2",
			changesWait.Count, changesWait.Sum)
	}
	wantWaitCounts := []uint64{0, 0, 0, 1, 1, 1, 1, 1}
	if !slices.Equal(changesWait.Counts, wantWaitCounts) {
		t.Errorf("observe l2: observe.changes wait finite cumulative counts = %v, want %v",
			changesWait.Counts, wantWaitCounts)
	}
	waitFamily, ok := doc.ByName["devflow_events_wait_seconds"]
	if !ok {
		t.Fatal("observe l2: metrics output lacks devflow_events_wait_seconds")
	}
	waitBase := map[string]string{"project": f.A.Name, "operation": "observe.changes"}
	var waitInf, waitCount float64
	var waitInfSeen, waitCountSeen bool
	for _, sample := range waitFamily.Samples {
		if !observeMetricsSameLabels(observeMetricsLabelsWithout(sample.Labels, "le"), waitBase) {
			continue
		}
		switch sample.Name {
		case "devflow_events_wait_seconds_bucket":
			if sample.Labels["le"] == "+Inf" {
				waitInf = sample.Value
				waitInfSeen = true
			}
		case "devflow_events_wait_seconds_count":
			waitCount = sample.Value
			waitCountSeen = true
		}
	}
	if !waitInfSeen || !waitCountSeen || waitInf != waitCount {
		t.Errorf("observe l2: observe.changes wait +Inf bucket = %v (seen=%v), _count = %v (seen=%v), want equal",
			waitInf, waitInfSeen, waitCount, waitCountSeen)
	}
	reportDuration := doc.histogram(t, "devflow_operation_duration_seconds", map[string]string{
		"project": f.A.Name, "operation": "observe.report", "status": "200",
	})
	if reportDuration.Count != 1 || reportDuration.Sum != 0 {
		t.Errorf("observe l2: observe.report duration count/sum = %d/%v, want 1/0",
			reportDuration.Count, reportDuration.Sum)
	}
	if _, ok := doc.ByName["devflow_events_wait_seconds"]; !ok {
		t.Fatal("observe l2: metrics output lacks devflow_events_wait_seconds")
	}
}

// TestObserveCountersFlows checks the three devflow_observe_* counters through
// real observe flows: changes pages with compatible, unknown and incompatible
// events, request operation/status labels, invalid event-type skips and
// per-project isolation.
func TestObserveCountersFlows(t *testing.T) {
	f := startObserveMetricsTwoProjectFixture(t, nil)

	f.Get(f.A.Name, observeL2TrainsPath).RequireOK(t)
	f.Get(f.A.Name, observeL2TrainsPath,
		observeL2WithAccept(observeL2AcceptMediaType+"; version=2")).RequireStatus(t, http.StatusBadRequest)
	f.Get(f.A.Name, observeL2ReportPath).RequireOK(t)
	f.Get(f.A.Name, observeL2TrainTargetPath(observeL2TargetMain)).RequireOK(t)

	now := f.H.Clock().Now().UTC()
	observeL2SeedEvents(t, f.H, f.A.Name, observeL2TargetMain, []observeL2EventSeed{
		{
			Type: "segment_accepted", At: now.Add(-3 * time.Minute),
			Payload: map[string]any{"schema_version": 1, "segment_id": 501, "kind": "segment"},
		},
		{
			Type: "segment_passed", At: now.Add(-2 * time.Minute),
			Payload: map[string]any{"schema_version": 1, "segment_id": 501},
		},
		{
			Type: "segment_landed", At: now.Add(-time.Minute),
			Payload: map[string]any{"schema_version": 1, "segment_id": 501},
		},
		{
			Type: "bogus_event", At: now.Add(-30 * time.Second),
			Payload: map[string]any{"schema_version": 1, "segment_id": 501},
		},
		{
			Type: "run_finished", At: now,
			Payload: map[string]any{"schema_version": 2, "segment_id": 501},
		},
	})
	observeL2SeedEvents(t, f.H, f.B.Name, observeL2TargetMain, []observeL2EventSeed{
		{
			Type: "segment_accepted", At: now.Add(-time.Minute),
			Payload: map[string]any{"schema_version": 1, "segment_id": 601, "kind": "segment"},
		},
		{
			Type: "target_paused", At: now,
			Payload: map[string]any{"schema_version": 2, "reason": "incompatible"},
		},
	})

	changesA := f.Get(f.A.Name, observeL2ChangesTargetPath(observeL2TargetMain),
		observeL2WithQuery("cursor", "0"), observeL2WithQuery("wait", "0"))
	requireObserveSuccessHeaders(t, changesA, observeL2ChangesSchema)
	pageA := observeL2DecodeChangePage(t, changesA)
	if len(pageA.Events) != 4 || pageA.UnsupportedEventID == nil {
		t.Fatalf("observe l2: project A changes page = %+v, want 4 compatible events then incompatible", pageA)
	}
	changesB := f.Get(f.B.Name, observeL2ChangesTargetPath(observeL2TargetMain),
		observeL2WithQuery("cursor", "0"), observeL2WithQuery("wait", "0"))
	requireObserveSuccessHeaders(t, changesB, observeL2ChangesSchema)
	pageB := observeL2DecodeChangePage(t, changesB)
	if len(pageB.Events) != 1 || pageB.UnsupportedEventID == nil {
		t.Fatalf("observe l2: project B changes page = %+v, want 1 compatible event then incompatible", pageB)
	}

	firstA := observeMetricsGet(t, f.HTTP, observeL2WithProject(f.A.Name))
	docA := requireObserveMetricsSuccess(t, firstA)
	requireObserveMetricsCatalogOnly(t, docA)
	requireObserveMetricsSorted(t, docA)
	if projects := observeMetricsProjectLabels(docA); len(projects) != 1 {
		t.Errorf("observe l2: project A scrape labels = %v, want only %q", projects, f.A.Name)
	}
	for _, expectation := range []struct {
		operation string
		status    string
		count     float64
	}{
		{operation: "observe.trains", status: "200", count: 1},
		{operation: "observe.trains", status: "400", count: 1},
		{operation: "observe.report", status: "200", count: 1},
		{operation: "observe.train", status: "200", count: 1},
		{operation: "observe.changes", status: "200", count: 1},
	} {
		sample := docA.scalar(t, "devflow_observe_requests_total", map[string]string{
			"project": f.A.Name, "operation": expectation.operation, "status": expectation.status,
		})
		requireObserveMetricsFloat(t, sample, expectation.count)
	}
	for _, eventType := range []string{"segment_accepted", "segment_passed", "segment_landed"} {
		sample := docA.scalar(t, "devflow_observe_events_delivered_total", map[string]string{
			"project": f.A.Name, "type": eventType,
		})
		requireObserveMetricsFloat(t, sample, 1)
	}
	for _, sample := range docA.ByName["devflow_observe_events_delivered_total"].Samples {
		if sample.Labels["type"] == "bogus_event" {
			t.Errorf("observe l2: invalid delivered event type was emitted: %q", sample.Line)
		}
	}
	incompatibleA := docA.scalar(t, "devflow_observe_schema_incompatible_total", map[string]string{
		"project": f.A.Name, "target": observeL2TargetMain, "event_type": "run_finished",
	})
	requireObserveMetricsFloat(t, incompatibleA, 1)

	secondA := observeMetricsGet(t, f.HTTP, observeL2WithProject(f.A.Name))
	docA2 := requireObserveMetricsSuccess(t, secondA)
	requireObserveMetricsCatalogOnly(t, docA2)
	metricsRequest := docA2.scalar(t, "devflow_observe_requests_total", map[string]string{
		"project": f.A.Name, "operation": "observe.metrics", "status": "200",
	})
	requireObserveMetricsFloat(t, metricsRequest, 1)

	docB := requireObserveMetricsSuccess(t, observeMetricsGet(t, f.HTTP, observeL2WithProject(f.B.Name)))
	requireObserveMetricsCatalogOnly(t, docB)
	requireObserveMetricsSorted(t, docB)
	if projects := observeMetricsProjectLabels(docB); len(projects) != 1 {
		t.Errorf("observe l2: project B scrape labels = %v, want only %q", projects, f.B.Name)
	}
	deliveredB := docB.scalar(t, "devflow_observe_events_delivered_total", map[string]string{
		"project": f.B.Name, "type": "segment_accepted",
	})
	requireObserveMetricsFloat(t, deliveredB, 1)
	incompatibleB := docB.scalar(t, "devflow_observe_schema_incompatible_total", map[string]string{
		"project": f.B.Name, "target": observeL2TargetMain, "event_type": "target_paused",
	})
	requireObserveMetricsFloat(t, incompatibleB, 1)
	for _, sample := range docB.findScalars("devflow_observe_schema_incompatible_total", nil) {
		if sample.Labels["project"] != f.B.Name {
			t.Errorf("observe l2: project B incompatible counter leaked %q: %q", sample.Labels["project"], sample.Line)
		}
	}

	allDoc := requireObserveMetricsSuccess(t, observeMetricsGet(t, f.HTTP, observeL2WithoutProject()))
	requireObserveMetricsCatalogOnly(t, allDoc)
	requireObserveMetricsSorted(t, allDoc)
	allProjects := observeMetricsProjectLabels(allDoc)
	for _, project := range []string{f.A.Name, f.B.Name} {
		if _, ok := allProjects[project]; !ok {
			t.Errorf("observe l2: all-project counters lack project %q: %v", project, allProjects)
		}
	}
	for _, labels := range []map[string]string{
		{"project": f.A.Name, "type": "segment_accepted"},
		{"project": f.B.Name, "type": "segment_accepted"},
	} {
		sample := allDoc.scalar(t, "devflow_observe_events_delivered_total", labels)
		if sample.Value < 1 {
			t.Errorf("observe l2: all-project delivered %v = %v, want >= 1", labels, sample.Value)
		}
	}
	if len(allDoc.findScalars("devflow_observe_events_delivered_total", map[string]string{"type": "bogus_event"})) != 0 {
		t.Error("observe l2: all-project output emitted invalid event type bogus_event")
	}
	for _, sample := range allDoc.findScalars("devflow_observe_schema_incompatible_total", nil) {
		if sample.Labels["project"] != f.A.Name && sample.Labels["project"] != f.B.Name {
			t.Errorf("observe l2: incompatible counter has invalid project label: %q", sample.Line)
		}
	}
}
