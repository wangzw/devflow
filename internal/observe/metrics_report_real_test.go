package observe

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/train"
)

// TestMetricsCollectRealReportHistogramsAccepted feeds a report built by the
// real train report path through observe collection and Prometheus rendering,
// checking that every emitted histogram is accepted with project and target
// labels and keeps its values.
func TestMetricsCollectRealReportHistogramsAccepted(t *testing.T) {
	const project = "acme/app"
	const target = "main"
	now := time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC)

	db := dbtest.Open(t, train.Module(train.ModuleOptions{}))
	report := metricsReportRealTestReport(t, db, project, target, now)

	logger, buf := collectTestNewLogCapture()
	trainReader := &collectTestTrainReader{
		configFn: func(context.Context, string) (train.ConfigResponse, error) {
			return train.ConfigResponse{
				DefaultTarget:  target,
				AllowedTargets: []string{target},
				Targets:        []train.TargetConfig{{Name: target, Source: "configured"}},
			}, nil
		},
		statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
			return train.StatusResponse{Target: gotTarget, ObservedAt: now}, nil
		},
		reportFn: func(ctx context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
			if in.Target != target {
				t.Errorf("Report target = %q, want %q", in.Target, target)
			}
			return report, nil
		},
	}
	svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, nil, logger, now)
	result := svc.collect(context.Background(), project, target)
	if result.immediateError != nil || result.succeeded != 1 {
		t.Fatalf("collect result = %+v, want one successful target", result)
	}
	if records := collectTestLogRecords(t, buf); len(records) != 0 {
		t.Fatalf("collect logs = %v, want none", records)
	}

	if len(report.Performance.Histograms) != 23 {
		t.Fatalf("report histograms = %d, want 23", len(report.Performance.Histograms))
	}
	histogramSamples := 0
	for _, sample := range result.samples {
		if sample.Type == metrics.MetricTypeHistogram {
			histogramSamples++
		}
	}
	if histogramSamples != len(report.Performance.Histograms) {
		t.Fatalf("emitted histogram samples = %d, want %d", histogramSamples, len(report.Performance.Histograms))
	}
	for _, histogram := range report.Performance.Histograms {
		if !strings.HasPrefix(histogram.Name, "devflow_") {
			t.Errorf("report histogram %q does not use a devflow_ name", histogram.Name)
		}
		labels := map[string]string{"project": project, "target": target}
		maps.Copy(labels, histogram.Labels)
		sample := collectTestRequireHistogram(t, result.samples, histogram.Name, labels)
		if sample.Histogram == nil {
			t.Fatalf("%s labels %v carries no histogram", histogram.Name, labels)
		}
		if !slices.Equal(sample.Histogram.Bounds, histogram.Bounds) {
			t.Errorf("%s bounds = %v, want %v", histogram.Name, sample.Histogram.Bounds, histogram.Bounds)
		}
		if !slices.Equal(sample.Histogram.Counts, histogram.Counts) {
			t.Errorf("%s counts = %v, want %v", histogram.Name, sample.Histogram.Counts, histogram.Counts)
		}
		if sample.Histogram.Sum != histogram.SumSeconds {
			t.Errorf("%s sum = %v, want %v", histogram.Name, sample.Histogram.Sum, histogram.SumSeconds)
		}
		if sample.Histogram.Count != uint64(histogram.Count) {
			t.Errorf("%s count = %d, want %d", histogram.Name, sample.Histogram.Count, histogram.Count)
		}
	}

	nonZero := []struct {
		name   string
		labels map[string]string
		count  uint64
	}{
		{"devflow_check_run_duration_seconds", map[string]string{"result": "passed"}, 2},
		{"devflow_check_duration_seconds", map[string]string{"result": "passed"}, 1},
		{"devflow_check_wait_seconds", map[string]string{"kind": "segment"}, 1},
		{"devflow_check_wait_seconds", map[string]string{"kind": "urgent"}, 1},
		{"devflow_land_wait_seconds", map[string]string{}, 1},
		{"devflow_failure_wait_seconds", map[string]string{"action": "retry"}, 1},
		{"devflow_segment_duration_seconds", map[string]string{"kind": "segment", "outcome": "landed"}, 1},
		{"devflow_segment_duration_seconds", map[string]string{"kind": "segment", "outcome": "voided"}, 1},
		{"devflow_breakage_duration_seconds", map[string]string{}, 1},
	}
	for _, want := range nonZero {
		labels := map[string]string{"project": project, "target": target}
		maps.Copy(labels, want.labels)
		sample := collectTestRequireHistogram(t, result.samples, want.name, labels)
		if sample.Histogram == nil || sample.Histogram.Count != want.count {
			t.Errorf("%s labels %v count = %+v, want %d", want.name, labels, sample.Histogram, want.count)
		}
	}

	body := string(renderPrometheus(result.samples))
	for _, name := range []string{
		"devflow_check_run_duration_seconds",
		"devflow_check_duration_seconds",
		"devflow_check_wait_seconds",
		"devflow_land_wait_seconds",
		"devflow_failure_wait_seconds",
		"devflow_segment_duration_seconds",
		"devflow_breakage_duration_seconds",
	} {
		if !strings.Contains(body, "# TYPE "+name+" histogram\n") {
			t.Errorf("rendered metrics lack histogram type for %s\n%s", name, body)
		}
	}
	for _, want := range []string{
		`devflow_check_run_duration_seconds_count{project="acme/app",result="passed",target="main"} 2`,
		`devflow_land_wait_seconds_count{project="acme/app",target="main"} 1`,
		`devflow_breakage_duration_seconds_count{project="acme/app",target="main"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("rendered metrics lack %q\n%s", want, body)
		}
	}
}

func metricsReportRealTestReport(t *testing.T, db *gorm.DB, project, target string, now time.Time) train.ReportResponse {
	t.Helper()
	const projectID = 1
	repo := fmt.Sprintf("project:%d", projectID)
	exec := func(query string, args ...any) {
		t.Helper()
		if err := db.Exec(query, args...).Error; err != nil {
			t.Fatalf("exec %q: %v", query, err)
		}
	}

	exec(`INSERT INTO train_targets (repo, target, target_head, next_base, last_landed_head, observed_at, updated)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		repo, target, "target-head", "target-head", "target-head", now, now)
	exec(`INSERT INTO train_segments
		(id, repo, target, branch, kind, base, head, requested_by, state, accepted_at, ended)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		1, repo, target, "train/main/seg-1", "segment", "base-1", "head-1", "tester", "landed",
		now.Add(-10*time.Minute), now.Add(-5*time.Minute))
	exec(`INSERT INTO train_segments
		(id, repo, target, branch, kind, base, head, requested_by, state, accepted_at, ended)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		2, repo, target, "train/main/seg-2", "segment", "base-2", "head-2", "tester", "voided",
		now.Add(-9*time.Minute), now.Add(-4*time.Minute))
	exec(`INSERT INTO train_segments
		(id, repo, target, branch, kind, base, head, requested_by, state, accepted_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		3, repo, target, "train/main/seg-3", "urgent", "base-3", "head-3", "tester", "passed",
		now.Add(-3*time.Minute))
	exec(`INSERT INTO train_runs
		(id, repo, segment_id, github_run_id, run_attempt, started, ended, verdict, conclusion)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		1, repo, 1, 101, 1, now.Add(-9*time.Minute), now.Add(-6*time.Minute), "passed", "success")
	exec(`INSERT INTO train_runs
		(id, repo, segment_id, github_run_id, run_attempt, started, ended, verdict, conclusion)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		2, repo, 3, 102, 1, now.Add(-2*time.Minute), now.Add(-1*time.Minute), "passed", "success")
	exec(`INSERT INTO train_check_runs
		(id, repo, run_id, segment_id, check_run_id, name, conclusion, state, started, completed)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		1, repo, 1, 1, 201, "ci", "success", "completed", now.Add(-8*time.Minute), now.Add(-7*time.Minute))

	insertEvent := func(at time.Time, eventType string, payload map[string]any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal %s payload: %v", eventType, err)
		}
		exec(`INSERT INTO train_events (repo, target, at, type, payload) VALUES (?, ?, ?, ?, ?)`,
			repo, target, at, eventType, string(raw))
	}
	breakageSince := now.Add(-20 * time.Minute)
	insertEvent(now.Add(-20*time.Minute), "target_breakage_opened", map[string]any{"since": breakageSince})
	insertEvent(now.Add(-10*time.Minute), "target_breakage_closed", map[string]any{
		"since":     breakageSince,
		"closed_at": now.Add(-10 * time.Minute),
	})
	insertEvent(now.Add(-8*time.Minute), "segment_failed", map[string]any{"segment_id": int64(1)})
	insertEvent(now.Add(-7*time.Minute), "segment_retry_requested", map[string]any{"segment_id": int64(1)})
	insertEvent(now.Add(-5*time.Minute-30*time.Second), "segment_passed", map[string]any{"segment_id": int64(1)})
	insertEvent(now.Add(-4*time.Minute), "segment_voided", map[string]any{
		"segment_id": int64(2),
		"reason":     "cancelled",
	})

	cfg := train.DefaultConfig()
	cfg.DefaultTarget = target
	svc, err := train.New(train.Options{
		Project: external.Project{ID: projectID, Name: project, Target: target},
		Config:  cfg,
		DB:      db,
		Clock:   testclock.New(now),
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("train.New: %v", err)
	}
	report, err := svc.Report(context.Background(), train.ReportRequest{Target: target})
	if err != nil {
		t.Fatalf("train Report: %v", err)
	}
	return report
}
