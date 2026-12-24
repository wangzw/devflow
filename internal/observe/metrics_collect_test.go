package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/train"
)

type collectTestConfigCall struct {
	project string
}

type collectTestStatusCall struct {
	project string
	target  string
}

type collectTestReportCall struct {
	project string
	request train.ReportRequest
}

type collectTestTrainReader struct {
	mu sync.Mutex

	configFn              func(context.Context, string) (train.ConfigResponse, error)
	statusFn              func(context.Context, string, string) (train.StatusResponse, error)
	statusCursor          int64
	statusCursorFn        func(context.Context, string, string) int64
	reportFn              func(context.Context, string, train.ReportRequest) (train.ReportResponse, error)
	reportWithAggregateFn func(context.Context, string, train.ReportRequest) (train.ReportResponse, train.ReportAggregate, error)
	eventsFn              func(context.Context, string, train.EventsQuery) (train.EventsPage, error)

	configCalls []collectTestConfigCall
	statusCalls []collectTestStatusCall
	reportCalls []collectTestReportCall
	eventsCalls int
}

func (f *collectTestTrainReader) Config(ctx context.Context, project string) (train.ConfigResponse, error) {
	f.mu.Lock()
	f.configCalls = append(f.configCalls, collectTestConfigCall{project: project})
	fn := f.configFn
	f.mu.Unlock()
	if fn == nil {
		return train.ConfigResponse{}, nil
	}
	return fn(ctx, project)
}

func (f *collectTestTrainReader) StatusWithCursor(ctx context.Context, project, target string) (train.StatusResponse, int64, error) {
	f.mu.Lock()
	f.statusCalls = append(f.statusCalls, collectTestStatusCall{project: project, target: target})
	fn := f.statusFn
	cursorFn := f.statusCursorFn
	cursor := f.statusCursor
	f.mu.Unlock()
	var status train.StatusResponse
	if fn == nil {
		status = train.StatusResponse{Target: target}
	} else {
		var err error
		status, err = fn(ctx, project, target)
		if err != nil {
			return train.StatusResponse{}, 0, err
		}
	}
	if cursorFn != nil {
		cursor = cursorFn(ctx, project, target)
	}
	return status, cursor, nil
}

func (f *collectTestTrainReader) Report(ctx context.Context, project string, in train.ReportRequest) (train.ReportResponse, error) {
	f.mu.Lock()
	f.reportCalls = append(f.reportCalls, collectTestReportCall{project: project, request: in})
	fn := f.reportFn
	f.mu.Unlock()
	if fn == nil {
		return train.ReportResponse{Target: in.Target}, nil
	}
	return fn(ctx, project, in)
}

func (f *collectTestTrainReader) ReportWithAggregate(ctx context.Context, project string, in train.ReportRequest) (train.ReportResponse, train.ReportAggregate, error) {
	f.mu.Lock()
	f.reportCalls = append(f.reportCalls, collectTestReportCall{project: project, request: in})
	aggregateFn := f.reportWithAggregateFn
	reportFn := f.reportFn
	f.mu.Unlock()
	if aggregateFn != nil {
		return aggregateFn(ctx, project, in)
	}
	var report train.ReportResponse
	if reportFn == nil {
		report = train.ReportResponse{Target: in.Target}
	} else {
		var err error
		report, err = reportFn(ctx, project, in)
		if err != nil {
			return train.ReportResponse{}, train.ReportAggregate{}, err
		}
	}
	return report, collectTestReportAggregate(report), nil
}

func collectTestReportAggregate(report train.ReportResponse) train.ReportAggregate {
	aggregate := train.ReportAggregate{
		LandedDurations: make([]int64, 0, len(report.Landed)),
		VoidedByReason:  make(map[string]int),
	}
	for _, item := range report.Landed {
		aggregate.LandedDurations = append(aggregate.LandedDurations, item.DurationSeconds)
	}
	for _, item := range report.Voided {
		aggregate.VoidedByReason[item.Reason]++
	}
	for _, item := range report.Breakages {
		if item.ClosedAt == nil {
			aggregate.OpenBreakages++
			continue
		}
		if elapsed := item.ClosedAt.Sub(item.Since); elapsed > 0 {
			aggregate.BreakageSeconds += int64(elapsed / time.Second)
		}
	}
	return aggregate
}

func (f *collectTestTrainReader) ReadEvents(ctx context.Context, project string, q train.EventsQuery) (train.EventsPage, error) {
	f.mu.Lock()
	f.eventsCalls++
	fn := f.eventsFn
	f.mu.Unlock()
	if fn == nil {
		return train.EventsPage{}, errors.New("unexpected events call")
	}
	return fn(ctx, project, q)
}

func (f *collectTestTrainReader) configSnapshot() []collectTestConfigCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.configCalls)
}

func (f *collectTestTrainReader) statusSnapshot() []collectTestStatusCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.statusCalls)
}

func (f *collectTestTrainReader) reportSnapshot() []collectTestReportCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reportCalls)
}

func (f *collectTestTrainReader) eventsCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.eventsCalls
}

type collectTestProjectLister struct {
	mu       sync.Mutex
	projects []external.Project
	err      error
	calls    int
}

func (l *collectTestProjectLister) List(context.Context) ([]external.Project, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	if l.err != nil {
		return nil, l.err
	}
	return slices.Clone(l.projects), nil
}

func (l *collectTestProjectLister) callCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

type collectTestMetricsReader struct {
	mu         sync.Mutex
	histograms []metrics.Histogram
	calls      int
}

func (r *collectTestMetricsReader) Histograms() []metrics.Histogram {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	return slices.Clone(r.histograms)
}

func (r *collectTestMetricsReader) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

const observeTestProblemPrefix = "urn:example:"

func observeTestRequireOnlyDevflowURNs(t *testing.T, label, text string) {
	t.Helper()
	remaining := text
	for {
		index := strings.Index(remaining, "urn:")
		if index < 0 {
			return
		}
		remaining = remaining[index:]
		if !strings.HasPrefix(remaining, apperr.ProblemTypePrefix) {
			t.Errorf("%s contains a non-devflow URN: %s", label, remaining)
			return
		}
		remaining = remaining[len(apperr.ProblemTypePrefix):]
	}
}

type collectTestLegacyProblem struct {
	status      int
	problemType string
	detail      string
}

func (e collectTestLegacyProblem) Error() string {
	if e.detail != "" {
		return e.detail
	}
	return e.problemType
}

func (e collectTestLegacyProblem) StatusCode() int { return e.status }

func (e collectTestLegacyProblem) Problem() speedhttp.Problem {
	return speedhttp.Problem{
		Type:   e.problemType,
		Status: e.status,
		Detail: e.detail,
	}
}

func collectTestIntPtr(value int) *int { return &value }

func collectTestFloatPtr(value float64) *float64 { return &value }

func collectTestLabels(project, target string, pairs ...string) map[string]string {
	labels := map[string]string{"project": project, "target": target}
	for index := 0; index+1 < len(pairs); index += 2 {
		labels[pairs[index]] = pairs[index+1]
	}
	return labels
}

func collectTestNewService(cfg config, trainReader trainReader, projects projectLister,
	reader metrics.Reader, logger *slog.Logger, now time.Time, counters ...*observeCounters,
) *metricsService {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	var counterStore *observeCounters
	if len(counters) > 0 {
		counterStore = counters[0]
	}
	return newMetricsService(cfg, trainReader, projects, reader, logger, func() time.Time { return now }, counterStore)
}

func collectTestDefaultConfig() config {
	cfg := defaultConfig()
	cfg.Enabled = true
	cfg.Metrics = true
	cfg.MetricsTimeout = time.Second
	return cfg
}

func collectTestNewLogCapture() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return logger, &buf
}

func collectTestLogRecords(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	text := strings.TrimSpace(buf.String())
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	records := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

func collectTestLogString(t *testing.T, record map[string]any, key string) string {
	t.Helper()
	value, ok := record[key].(string)
	if !ok {
		t.Fatalf("log field %q = %#v, want string", key, record[key])
	}
	return value
}

func collectTestRequireNoSecrets(t *testing.T, text string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Errorf("text %q leaks %q", text, secret)
		}
	}
}

func collectTestReportHistogram(t *testing.T, name string, labels map[string]string,
	counts []uint64, sum float64,
) train.ReportHistogram {
	t.Helper()
	def, ok := metrics.LookupMetric(name)
	if !ok {
		t.Fatalf("catalog lacks %s", name)
	}
	var count int64
	if len(counts) > 0 {
		count = int64(counts[len(counts)-1])
	}
	return train.ReportHistogram{
		Name:       name,
		Labels:     labels,
		Bounds:     slices.Clone(def.Bounds),
		Counts:     slices.Clone(counts),
		SumSeconds: sum,
		Count:      count,
	}
}

func collectTestProcessHistogram(t *testing.T, name string, labels metrics.Labels,
	counts []uint64, sum float64,
) metrics.Histogram {
	t.Helper()
	def, ok := metrics.LookupMetric(name)
	if !ok {
		t.Fatalf("catalog lacks %s", name)
	}
	var count uint64
	if len(counts) > 0 {
		count = counts[len(counts)-1]
	}
	return metrics.Histogram{
		Name:   name,
		Labels: labels,
		Bounds: slices.Clone(def.Bounds),
		Counts: slices.Clone(counts),
		Sum:    sum,
		Count:  count,
	}
}

func collectTestFlatCounts(t *testing.T, name string, last uint64) []uint64 {
	t.Helper()
	def, ok := metrics.LookupMetric(name)
	if !ok {
		t.Fatalf("catalog lacks %s", name)
	}
	counts := make([]uint64, len(def.Bounds)+1)
	for index := range counts {
		counts[index] = last
	}
	return counts
}

func collectTestValidReportHistogram() train.ReportHistogram {
	def, _ := metrics.LookupMetric("devflow_check_run_duration_seconds")
	return train.ReportHistogram{
		Name:       "devflow_check_run_duration_seconds",
		Labels:     map[string]string{"result": "passed"},
		Bounds:     slices.Clone(def.Bounds),
		Counts:     []uint64{0, 0, 0, 1, 2, 4, 5, 6, 6, 6, 6, 6},
		SumSeconds: 1680,
		Count:      6,
	}
}

func collectTestFindSample(t *testing.T, samples []MetricSample, name string, labels map[string]string) MetricSample {
	t.Helper()
	var matches []MetricSample
	for _, sample := range samples {
		if sample.Name == name && maps.Equal(sample.Labels, labels) {
			matches = append(matches, sample)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("samples named %s with labels %v = %d matches, want 1; all samples: %+v",
			name, labels, len(matches), samples)
	}
	return matches[0]
}

func collectTestRequireScalar(t *testing.T, samples []MetricSample, name string, labels map[string]string, want float64) MetricSample {
	t.Helper()
	sample := collectTestFindSample(t, samples, name, labels)
	if sample.Type != metrics.MetricTypeGauge {
		t.Errorf("%s labels %v type = %q, want gauge", name, labels, sample.Type)
	}
	if sample.Histogram != nil {
		t.Errorf("%s labels %v carries a histogram, want scalar", name, labels)
	}
	if sample.Value != want {
		t.Errorf("%s labels %v value = %v, want %v", name, labels, sample.Value, want)
	}
	return sample
}

func collectTestRequireHistogram(t *testing.T, samples []MetricSample, name string, labels map[string]string) MetricSample {
	t.Helper()
	sample := collectTestFindSample(t, samples, name, labels)
	if sample.Type != metrics.MetricTypeHistogram || sample.Histogram == nil {
		t.Errorf("%s labels %v = type %q histogram %+v, want histogram", name, labels, sample.Type, sample.Histogram)
	}
	return sample
}

func collectTestRequireCounter(t *testing.T, samples []MetricSample, name string, labels map[string]string, want float64) MetricSample {
	t.Helper()
	sample := collectTestFindSample(t, samples, name, labels)
	if sample.Type != metrics.MetricTypeCounter {
		t.Errorf("%s labels %v type = %q, want counter", name, labels, sample.Type)
	}
	if sample.Histogram != nil {
		t.Errorf("%s labels %v carries a histogram, want scalar", name, labels)
	}
	if sample.Value != want {
		t.Errorf("%s labels %v value = %v, want %v", name, labels, sample.Value, want)
	}
	return sample
}

func collectTestRequireNoSample(t *testing.T, samples []MetricSample, name string, labels map[string]string) {
	t.Helper()
	for _, sample := range samples {
		if sample.Name == name && maps.Equal(sample.Labels, labels) {
			t.Fatalf("unexpected sample %s labels %v", name, labels)
		}
	}
}

func collectTestRequireNoMetric(t *testing.T, samples []MetricSample, name string) {
	t.Helper()
	for _, sample := range samples {
		if sample.Name == name {
			t.Fatalf("unexpected sample of metric %s: %+v", name, sample)
		}
	}
}

func collectTestCountMetric(samples []MetricSample, name string) int {
	count := 0
	for _, sample := range samples {
		if sample.Name == name {
			count++
		}
	}
	return count
}

func collectTestRequireValidSamples(t *testing.T, samples []MetricSample) {
	t.Helper()
	for _, sample := range samples {
		def, ok := metrics.LookupMetric(sample.Name)
		if !ok {
			t.Errorf("sample %+v names an unknown metric", sample)
			continue
		}
		if sample.Type != def.Type {
			t.Errorf("sample %s type = %q, want %q", sample.Name, sample.Type, def.Type)
		}
		if !metrics.ValidLabels(def, sample.Labels) {
			t.Errorf("sample %s labels are invalid: %v", sample.Name, sample.Labels)
		}
		if sample.Labels["project"] == "" {
			t.Errorf("sample %s lacks a project label", sample.Name)
		}
	}
}

// TestMetricsCollectGaugesFromStatusAndReportWithProjectLabels covers every
// gauge value, fixed enum zero defaults, omission rules, resource null handling,
// clamping and the report request window and limit.
func TestMetricsCollectGaugesFromStatusAndReportWithProjectLabels(t *testing.T) {
	const project = "acme/app"
	const target = "main"
	observedAt := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	now := observedAt.Add(2 * time.Minute)

	t.Run("full_projection", func(t *testing.T) {
		status := train.StatusResponse{
			Target: target,
			Segments: []train.SegmentStatus{
				{State: "accepted", AcceptedAt: now.Add(-10 * time.Second), BlockedBy: "none"},
				{State: "accepted", AcceptedAt: now.Add(-30 * time.Second), BlockedBy: "none"},
				{State: "accepted", AcceptedAt: now.Add(5 * time.Second), BlockedBy: "resources"},
				{State: "checking", AcceptedAt: now.Add(-5 * time.Second), BlockedBy: "waiting_for_check"},
				{State: "checking", AcceptedAt: now.Add(-12 * time.Second), BlockedBy: "breakage"},
				{State: "checking", AcceptedAt: now.Add(-7 * time.Second), BlockedBy: "paused"},
				{State: "passed", AcceptedAt: now.Add(-100 * time.Second), BlockedBy: "predecessor_not_landed"},
				{State: "passed", AcceptedAt: now.Add(-20 * time.Second), BlockedBy: "branch_protected"},
				{State: "failed", AcceptedAt: now.Add(-40 * time.Second), BlockedBy: "failure_pending"},
				{State: "failed", AcceptedAt: now.Add(-5 * time.Second), BlockedBy: "failure_pending"},
			},
			Resources: map[string]train.ResourceStatus{
				"self-hosted-linux": {Available: collectTestIntPtr(5)},
				"hosted":            {Available: nil, MaxConcurrentJobs: collectTestIntPtr(10)},
				"gpu":               {Available: collectTestIntPtr(-2)},
			},
			Broken:     &train.BreakageStatus{Since: observedAt.Add(-time.Hour)},
			Paused:     train.PausedStatus{Paused: true, Since: observedAt.Add(-2 * time.Hour), Reason: "maintenance"},
			ObservedAt: observedAt,
		}
		report := train.ReportResponse{
			Target: target,
			Landed: []train.ReportLanded{{SegmentID: 1}, {SegmentID: 2}},
			Voided: []train.ReportVoided{
				{SegmentID: 3, Reason: "cancelled"},
				{SegmentID: 4, Reason: "timeout"},
				{SegmentID: 5, Reason: "cancelled"},
			},
			Checks: train.ReportChecks{Runs: 8, Passed: 6, Failed: 1},
			Rates: train.ReportRates{
				FirstPass:               collectTestFloatPtr(0.75),
				FirstPassNumerator:      3,
				FirstPassDenominator:    4,
				MedianTimeToLandSeconds: 900,
			},
			Retries:       2,
			UrgentInserts: 1,
		}
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target, Source: "configured"}}}, nil
			},
			statusFn: func(_ context.Context, gotProject, gotTarget string) (train.StatusResponse, error) {
				if gotProject != project || gotTarget != target {
					t.Errorf("Status called with project=%q target=%q", gotProject, gotTarget)
				}
				return status, nil
			},
			reportFn: func(_ context.Context, _ string, _ train.ReportRequest) (train.ReportResponse, error) {
				return report, nil
			},
		}
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, nil, nil, now)
		result := svc.collect(context.Background(), project, target)
		if result.immediateError != nil || result.targetCount != 1 || result.succeeded != 1 || result.allFailed {
			t.Fatalf("collect result = %+v, want one successful target", result)
		}
		if result.failureError() != nil {
			t.Fatalf("failureError = %v, want nil", result.failureError())
		}

		configCalls := trainReader.configSnapshot()
		if len(configCalls) != 1 || configCalls[0].project != project {
			t.Errorf("Config calls = %+v, want one for %s", configCalls, project)
		}
		statusCalls := trainReader.statusSnapshot()
		if len(statusCalls) != 1 || statusCalls[0].project != project || statusCalls[0].target != target {
			t.Errorf("Status calls = %+v, want one for %s/%s", statusCalls, project, target)
		}
		reportCalls := trainReader.reportSnapshot()
		if len(reportCalls) != 1 || reportCalls[0].project != project {
			t.Fatalf("Report calls = %+v, want one for %s", reportCalls, project)
		}
		reportReq := reportCalls[0].request
		if reportReq.Target != target || reportReq.Since != "" || reportReq.Limit != "1000" || reportReq.Project != "" {
			t.Errorf("Report request = %+v, want target=%s default since limit=1000 project empty", reportReq, target)
		}
		if trainReader.eventsCallCount() != 0 {
			t.Errorf("Events calls = %d, want 0", trainReader.eventsCallCount())
		}

		collectTestRequireValidSamples(t, result.samples)
		for _, sample := range result.samples {
			if sample.Labels["project"] != project {
				t.Errorf("sample %s labels project = %q, want %s", sample.Name, sample.Labels["project"], project)
			}
		}

		for state, want := range map[string]float64{"accepted": 3, "checking": 3, "passed": 2, "failed": 2} {
			collectTestRequireScalar(t, result.samples, metricsNameOpenSegments,
				collectTestLabels(project, target, "state", state), want)
		}
		collectTestRequireScalar(t, result.samples, metricsNameQueueDepth,
			collectTestLabels(project, target), 10)
		for reason, want := range map[string]float64{
			"failure_pending": 2, "branch_protected": 1, "breakage": 1, "paused": 1,
			"resources": 1, "predecessor_not_landed": 1, "waiting_for_check": 1, "none": 2,
		} {
			collectTestRequireScalar(t, result.samples, metricsNameBlockedSegments,
				collectTestLabels(project, target, "reason", reason), want)
		}
		collectTestRequireScalar(t, result.samples, metricsNameTargetBroken, collectTestLabels(project, target), 1)
		collectTestRequireScalar(t, result.samples, metricsNameTargetPaused, collectTestLabels(project, target), 1)
		for state, want := range map[string]float64{"accepted": 30, "checking": 12, "passed": 100, "failed": 40} {
			collectTestRequireScalar(t, result.samples, metricsNameOldestSegmentAge,
				collectTestLabels(project, target, "state", state), want)
		}
		collectTestRequireScalar(t, result.samples, metricsNameResourcesAvailable,
			collectTestLabels(project, target, "pool", "self-hosted-linux"), 5)
		collectTestRequireScalar(t, result.samples, metricsNameResourcesAvailable,
			collectTestLabels(project, target, "pool", "gpu"), 0)
		collectTestRequireNoSample(t, result.samples, metricsNameResourcesAvailable,
			collectTestLabels(project, target, "pool", "hosted"))

		collectTestRequireScalar(t, result.samples, metricsNameFirstPassRatio, collectTestLabels(project, target), 0.75)
		collectTestRequireScalar(t, result.samples, metricsNameTimeToLandSeconds, collectTestLabels(project, target), 900)
		collectTestRequireScalar(t, result.samples, metricsNameLastObserved,
			collectTestLabels(project, target), float64(observedAt.Unix()))
		collectTestRequireScalar(t, result.samples, metricsNameLanded30d, collectTestLabels(project, target), 2)
		if got := collectTestCountMetric(result.samples, metricsNameVoided30d); got != 2 {
			t.Errorf("voided_30d sample count = %d, want 2 observed reasons", got)
		}
		collectTestRequireScalar(t, result.samples, metricsNameVoided30d,
			collectTestLabels(project, target, "reason", "cancelled"), 2)
		collectTestRequireScalar(t, result.samples, metricsNameVoided30d,
			collectTestLabels(project, target, "reason", "timeout"), 1)
		collectTestRequireNoSample(t, result.samples, metricsNameVoided30d,
			collectTestLabels(project, target, "reason", "superseded"))
		for resultValue, want := range map[string]float64{"passed": 6, "failed": 1, "other": 1} {
			collectTestRequireScalar(t, result.samples, metricsNameCheckRuns30d,
				collectTestLabels(project, target, "result", resultValue), want)
		}
		collectTestRequireScalar(t, result.samples, metricsNameRetries30d, collectTestLabels(project, target), 2)
		collectTestRequireScalar(t, result.samples, metricsNameUrgentInserts30d, collectTestLabels(project, target), 1)
	})

	t.Run("zero_defaults", func(t *testing.T) {
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
			},
			statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: gotTarget, ObservedAt: observedAt}, nil
			},
			reportFn: func(context.Context, string, train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{Target: target}, nil
			},
		}
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, nil, nil, now)
		result := svc.collect(context.Background(), project, target)
		if result.immediateError != nil || result.succeeded != 1 {
			t.Fatalf("collect result = %+v, want one successful target", result)
		}
		for _, state := range []string{"accepted", "checking", "passed", "failed"} {
			collectTestRequireScalar(t, result.samples, metricsNameOpenSegments,
				collectTestLabels(project, target, "state", state), 0)
			collectTestRequireScalar(t, result.samples, metricsNameOldestSegmentAge,
				collectTestLabels(project, target, "state", state), 0)
		}
		collectTestRequireScalar(t, result.samples, metricsNameQueueDepth, collectTestLabels(project, target), 0)
		for _, reason := range metricEnumValues(metricsNameBlockedSegments, "reason") {
			collectTestRequireScalar(t, result.samples, metricsNameBlockedSegments,
				collectTestLabels(project, target, "reason", reason), 0)
		}
		collectTestRequireScalar(t, result.samples, metricsNameTargetBroken, collectTestLabels(project, target), 0)
		collectTestRequireScalar(t, result.samples, metricsNameTargetPaused, collectTestLabels(project, target), 0)
		collectTestRequireNoMetric(t, result.samples, metricsNameResourcesAvailable)
		collectTestRequireNoMetric(t, result.samples, metricsNameFirstPassRatio)
		collectTestRequireNoMetric(t, result.samples, metricsNameTimeToLandSeconds)
		collectTestRequireScalar(t, result.samples, metricsNameLastObserved,
			collectTestLabels(project, target), float64(observedAt.Unix()))
		collectTestRequireScalar(t, result.samples, metricsNameLanded30d, collectTestLabels(project, target), 0)
		collectTestRequireNoMetric(t, result.samples, metricsNameVoided30d)
		for _, resultValue := range []string{"passed", "failed", "other"} {
			collectTestRequireScalar(t, result.samples, metricsNameCheckRuns30d,
				collectTestLabels(project, target, "result", resultValue), 0)
		}
		collectTestRequireScalar(t, result.samples, metricsNameRetries30d, collectTestLabels(project, target), 0)
		collectTestRequireScalar(t, result.samples, metricsNameUrgentInserts30d, collectTestLabels(project, target), 0)
	})

	t.Run("clamping", func(t *testing.T) {
		statusSamples := metricsStatusGaugeSamples(project, target, train.StatusResponse{
			Target: target,
			Segments: []train.SegmentStatus{
				{State: "accepted", AcceptedAt: now.Add(5 * time.Second), BlockedBy: "none"},
			},
			Resources: map[string]train.ResourceStatus{
				"gpu": {Available: collectTestIntPtr(-2)},
			},
		}, now)
		collectTestRequireScalar(t, statusSamples, metricsNameOldestSegmentAge,
			collectTestLabels(project, target, "state", "accepted"), 0)
		collectTestRequireScalar(t, statusSamples, metricsNameResourcesAvailable,
			collectTestLabels(project, target, "pool", "gpu"), 0)

		reportSamples := metricsReportGaugeSamples(project, target, train.ReportResponse{
			Target: target,
			Landed: []train.ReportLanded{{SegmentID: 1}},
			Checks: train.ReportChecks{Runs: 2, Passed: -1, Failed: 3},
			Rates: train.ReportRates{
				FirstPass:               collectTestFloatPtr(1.5),
				FirstPassDenominator:    2,
				MedianTimeToLandSeconds: -10,
			},
			Retries:       -4,
			UrgentInserts: -1,
		})
		collectTestRequireScalar(t, reportSamples, metricsNameFirstPassRatio, collectTestLabels(project, target), 1)
		collectTestRequireScalar(t, reportSamples, metricsNameTimeToLandSeconds, collectTestLabels(project, target), 0)
		collectTestRequireScalar(t, reportSamples, metricsNameCheckRuns30d,
			collectTestLabels(project, target, "result", "passed"), 0)
		collectTestRequireScalar(t, reportSamples, metricsNameCheckRuns30d,
			collectTestLabels(project, target, "result", "failed"), 3)
		collectTestRequireScalar(t, reportSamples, metricsNameCheckRuns30d,
			collectTestLabels(project, target, "result", "other"), 0)
		collectTestRequireScalar(t, reportSamples, metricsNameRetries30d, collectTestLabels(project, target), 0)
		collectTestRequireScalar(t, reportSamples, metricsNameUrgentInserts30d, collectTestLabels(project, target), 0)

		lower := metricsReportGaugeSamples(project, target, train.ReportResponse{
			Target: target,
			Landed: []train.ReportLanded{{SegmentID: 1}},
			Rates: train.ReportRates{
				FirstPass:               collectTestFloatPtr(-0.5),
				FirstPassDenominator:    1,
				MedianTimeToLandSeconds: 5,
			},
		})
		collectTestRequireScalar(t, lower, metricsNameFirstPassRatio, collectTestLabels(project, target), 0)
		nonNumeric := metricsReportGaugeSamples(project, target, train.ReportResponse{
			Target: target,
			Landed: []train.ReportLanded{{SegmentID: 1}},
			Rates: train.ReportRates{
				FirstPass:            collectTestFloatPtr(math.NaN()),
				FirstPassDenominator: 1,
			},
		})
		collectTestRequireScalar(t, nonNumeric, metricsNameFirstPassRatio, collectTestLabels(project, target), 0)
	})
}

// TestMetricsCollectReportHistogramsValidatedAgainstCatalog covers report
// histogram conversion, catalog validation, dropped invalid entries and logs.
func TestMetricsCollectReportHistogramsValidatedAgainstCatalog(t *testing.T) {
	const project = "acme/app"
	const target = "main"
	now := time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC)

	newService := func(logger *slog.Logger, histograms ...train.ReportHistogram) (*metricsService, *collectTestTrainReader) {
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
			},
			statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: gotTarget, ObservedAt: now}, nil
			},
			reportFn: func(context.Context, string, train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{
					Target:      target,
					Performance: train.ReportPerformance{Histograms: histograms},
				}, nil
			},
		}
		return collectTestNewService(collectTestDefaultConfig(), trainReader, nil, nil, logger, now), trainReader
	}

	t.Run("valid_histograms", func(t *testing.T) {
		runHist := collectTestValidReportHistogram()
		waitCounts := []uint64{0, 0, 1, 1, 1, 1, 1, 1, 1, 1}
		waitHist := collectTestReportHistogram(t, "devflow_check_wait_seconds",
			map[string]string{"kind": "urgent"}, waitCounts, 10.5)
		svc, _ := newService(nil, runHist, waitHist)
		result := svc.collect(context.Background(), project, target)
		if result.immediateError != nil || result.succeeded != 1 {
			t.Fatalf("collect result = %+v, want success", result)
		}
		if len(runHist.Labels) != 1 {
			t.Errorf("input report histogram labels mutated: %v", runHist.Labels)
		}

		runSample := collectTestRequireHistogram(t, result.samples, "devflow_check_run_duration_seconds",
			collectTestLabels(project, target, "result", "passed"))
		def, _ := metrics.LookupMetric("devflow_check_run_duration_seconds")
		if !slices.Equal(runSample.Histogram.Bounds, def.Bounds) {
			t.Errorf("run histogram bounds = %v, want %v", runSample.Histogram.Bounds, def.Bounds)
		}
		if !slices.Equal(runSample.Histogram.Counts, runHist.Counts) {
			t.Errorf("run histogram counts = %v, want %v", runSample.Histogram.Counts, runHist.Counts)
		}
		if runSample.Histogram.Sum != 1680 || runSample.Histogram.Count != 6 {
			t.Errorf("run histogram sum=%v count=%d, want 1680 and 6", runSample.Histogram.Sum, runSample.Histogram.Count)
		}
		waitSample := collectTestRequireHistogram(t, result.samples, "devflow_check_wait_seconds",
			collectTestLabels(project, target, "kind", "urgent"))
		if waitSample.Histogram == nil || waitSample.Histogram.Sum != 10.5 || waitSample.Histogram.Count != 1 {
			t.Errorf("wait histogram = %+v, want sum 10.5 count 1", waitSample.Histogram)
		}
		if !slices.Equal(waitSample.Histogram.Counts, waitCounts) {
			t.Errorf("wait histogram counts = %v, want %v", waitSample.Histogram.Counts, waitCounts)
		}
		collectTestRequireValidSamples(t, result.samples)
	})

	t.Run("empty_histograms", func(t *testing.T) {
		logger, buf := collectTestNewLogCapture()
		svc, _ := newService(logger)
		result := svc.collect(context.Background(), project, target)
		if result.immediateError != nil || result.succeeded != 1 {
			t.Fatalf("collect result = %+v, want success", result)
		}
		collectTestRequireScalar(t, result.samples, metricsNameQueueDepth, collectTestLabels(project, target), 0)
		for _, sample := range result.samples {
			if sample.Type == metrics.MetricTypeHistogram {
				t.Errorf("unexpected histogram sample %+v", sample)
			}
		}
		if records := collectTestLogRecords(t, buf); len(records) != 0 {
			t.Errorf("log records = %v, want none", records)
		}
	})

	invalidCases := []struct {
		name      string
		mutate    func(train.ReportHistogram) train.ReportHistogram
		causePart string
	}{
		{
			name: "unknown metric",
			mutate: func(h train.ReportHistogram) train.ReportHistogram {
				h.Name = "devflow_unknown_histogram"
				return h
			},
			causePart: "not a report histogram metric",
		},
		{
			name: "process histogram",
			mutate: func(h train.ReportHistogram) train.ReportHistogram {
				h.Name = metricsNameOperationDuration
				h.Labels = map[string]string{"operation": "observe.train", "status": "200"}
				return h
			},
			causePart: "not a report histogram metric",
		},
		{
			name: "extra label",
			mutate: func(h train.ReportHistogram) train.ReportHistogram {
				h.Labels = map[string]string{"result": "passed", "extra": "x"}
				return h
			},
			causePart: "labels do not match the catalog",
		},
		{
			name: "missing label",
			mutate: func(h train.ReportHistogram) train.ReportHistogram {
				h.Labels = map[string]string{}
				return h
			},
			causePart: "labels do not match the catalog",
		},
		{
			name: "invalid enum value",
			mutate: func(h train.ReportHistogram) train.ReportHistogram {
				h.Labels = map[string]string{"result": "weird"}
				return h
			},
			causePart: "not in the catalog",
		},
		{
			name: "kind label uses outcome value",
			mutate: func(h train.ReportHistogram) train.ReportHistogram {
				h.Name = "devflow_segment_duration_seconds"
				h.Labels = map[string]string{"kind": "landed", "outcome": "landed"}
				return h
			},
			causePart: "not in the catalog",
		},
		{
			name: "wrong bounds",
			mutate: func(h train.ReportHistogram) train.ReportHistogram {
				bounds := slices.Clone(h.Bounds)
				bounds[len(bounds)-1] = 7000
				h.Bounds = bounds
				return h
			},
			causePart: "bounds do not match the catalog",
		},
		{
			name: "wrong counts length",
			mutate: func(h train.ReportHistogram) train.ReportHistogram {
				h.Counts = []uint64{0, 1}
				return h
			},
			causePart: "counts length does not match bounds",
		},
		{
			name: "non cumulative counts",
			mutate: func(h train.ReportHistogram) train.ReportHistogram {
				h.Counts = []uint64{0, 0, 0, 3, 2, 1, 1, 1, 1, 1, 1, 1}
				return h
			},
			causePart: "counts are not cumulative",
		},
		{
			name: "count mismatch",
			mutate: func(h train.ReportHistogram) train.ReportHistogram {
				h.Count = 5
				return h
			},
			causePart: "count does not match the +Inf bucket",
		},
		{
			name: "negative count",
			mutate: func(h train.ReportHistogram) train.ReportHistogram {
				h.Count = -1
				return h
			},
			causePart: "count does not match the +Inf bucket",
		},
		{
			name: "negative sum",
			mutate: func(h train.ReportHistogram) train.ReportHistogram {
				h.SumSeconds = -1
				return h
			},
			causePart: "sum_seconds is invalid",
		},
		{
			name: "nan sum",
			mutate: func(h train.ReportHistogram) train.ReportHistogram {
				h.SumSeconds = math.NaN()
				return h
			},
			causePart: "sum_seconds is invalid",
		},
		{
			name: "inf sum",
			mutate: func(h train.ReportHistogram) train.ReportHistogram {
				h.SumSeconds = math.Inf(1)
				return h
			},
			causePart: "sum_seconds is invalid",
		},
	}
	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			histogram := tc.mutate(collectTestValidReportHistogram())
			logger, buf := collectTestNewLogCapture()
			svc, _ := newService(logger, histogram)
			result := svc.collect(context.Background(), project, target)
			if result.immediateError != nil || result.succeeded != 1 {
				t.Fatalf("collect result = %+v, want one successful target", result)
			}
			for _, sample := range result.samples {
				if sample.Type == metrics.MetricTypeHistogram {
					t.Errorf("invalid histogram emitted sample %+v", sample)
				}
			}
			records := collectTestLogRecords(t, buf)
			if len(records) != 1 || collectTestLogString(t, records[0], "msg") != metricsCollectFailedLogMessage {
				t.Fatalf("logs = %v, want one %s record", records, metricsCollectFailedLogMessage)
			}
			if collectTestLogString(t, records[0], "project") != project ||
				collectTestLogString(t, records[0], "target") != target {
				t.Errorf("log fields = %v, want project %s and target %s", records[0], project, target)
			}
			cause := collectTestLogString(t, records[0], "cause")
			if !strings.Contains(cause, "histogram[0]") || !strings.Contains(cause, tc.causePart) {
				t.Errorf("log cause = %q, want histogram[0] and %q", cause, tc.causePart)
			}
		})
	}

	t.Run("valid_and_invalid_entries_together", func(t *testing.T) {
		invalid := collectTestValidReportHistogram()
		invalid.Name = "devflow_unknown_histogram"
		logger, buf := collectTestNewLogCapture()
		svc, _ := newService(logger, collectTestValidReportHistogram(), invalid)
		result := svc.collect(context.Background(), project, target)
		collectTestRequireHistogram(t, result.samples, "devflow_check_run_duration_seconds",
			collectTestLabels(project, target, "result", "passed"))
		records := collectTestLogRecords(t, buf)
		if len(records) != 1 || !strings.Contains(collectTestLogString(t, records[0], "cause"), "histogram[1]") {
			t.Errorf("logs = %v, want one warning for histogram[1]", records)
		}
	})

	t.Run("log_cause_is_sanitized", func(t *testing.T) {
		invalid := collectTestValidReportHistogram()
		invalid.Name = "Bearer abc.def"
		logger, buf := collectTestNewLogCapture()
		svc, _ := newService(logger, invalid)
		_ = svc.collect(context.Background(), project, target)
		records := collectTestLogRecords(t, buf)
		if len(records) != 1 {
			t.Fatalf("logs = %v, want one record", records)
		}
		cause := collectTestLogString(t, records[0], "cause")
		collectTestRequireNoSecrets(t, cause, "abc.def")
		if !strings.Contains(cause, "Bearer [redacted]") {
			t.Errorf("log cause = %q, want redacted Bearer token", cause)
		}
	})
}

// TestMetricsCollectProcessHistogramsFromReader covers the five in-process
// histograms, validation, filtering, empty readers and phase-1 counter absence.
func TestMetricsCollectProcessHistogramsFromReader(t *testing.T) {
	const project = "acme/app"
	const target = "main"
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	operationLabels := metrics.Labels{"operation": "observe.train", "status": "200", "project": project}
	eventsLabels := metrics.Labels{"operation": "observe.changes", "project": project}
	githubLabels := metrics.Labels{"method": "BranchHead", "outcome": "ok", "project": project}
	tickLabels := metrics.Labels{"target": target, "project": project}
	deliveryLabels := metrics.Labels{"channel": "poll", "project": project}

	operationHist := collectTestProcessHistogram(t, metricsNameOperationDuration,
		maps.Clone(operationLabels), collectTestFlatCounts(t, metricsNameOperationDuration, 4), 2.5)
	eventsHist := collectTestProcessHistogram(t, metricsNameEventsWait,
		maps.Clone(eventsLabels), collectTestFlatCounts(t, metricsNameEventsWait, 3), 12)
	githubHist := collectTestProcessHistogram(t, metricsNameGitHubRequest,
		maps.Clone(githubLabels), collectTestFlatCounts(t, metricsNameGitHubRequest, 7), 4.2)
	tickHist := collectTestProcessHistogram(t, metricsNameTickDuration,
		maps.Clone(tickLabels), collectTestFlatCounts(t, metricsNameTickDuration, 4), 0.3)
	deliveryHist := collectTestProcessHistogram(t, metricsNameNotificationDelivery,
		maps.Clone(deliveryLabels), collectTestFlatCounts(t, metricsNameNotificationDelivery, 5), 42.5)

	invalidOperation := collectTestProcessHistogram(t, metricsNameOperationDuration,
		metrics.Labels{"operation": "observe.train", "status": "999", "project": project},
		collectTestFlatCounts(t, metricsNameOperationDuration, 1), 0.5)
	invalidDelivery := collectTestProcessHistogram(t, metricsNameNotificationDelivery,
		metrics.Labels{"channel": "invalid_channel", "project": project},
		collectTestFlatCounts(t, metricsNameNotificationDelivery, 1), 0.5)
	missingProject := collectTestProcessHistogram(t, metricsNameTickDuration,
		metrics.Labels{"target": target}, collectTestFlatCounts(t, metricsNameTickDuration, 1), 0.5)
	reportHist := collectTestProcessHistogram(t, "devflow_check_run_duration_seconds",
		metrics.Labels{"target": target, "result": "passed", "project": project},
		[]uint64{0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1}, 12)
	unknownHist := metrics.Histogram{Name: "devflow_unknown_metric", Labels: metrics.Labels{"project": project}}

	reader := &collectTestMetricsReader{histograms: []metrics.Histogram{
		invalidOperation,
		tickHist,
		reportHist,
		eventsHist,
		invalidDelivery,
		missingProject,
		unknownHist,
		githubHist,
		operationHist,
		deliveryHist,
	}}
	trainReader := &collectTestTrainReader{
		configFn: func(context.Context, string) (train.ConfigResponse, error) {
			return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
		},
		statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
			return train.StatusResponse{Target: gotTarget, ObservedAt: now}, nil
		},
		reportFn: func(context.Context, string, train.ReportRequest) (train.ReportResponse, error) {
			return train.ReportResponse{Target: target}, nil
		},
	}
	logger, buf := collectTestNewLogCapture()
	lister := &collectTestProjectLister{projects: []external.Project{{ID: 1, Name: project}}}
	svc := collectTestNewService(collectTestDefaultConfig(), trainReader, lister, reader, logger, now)
	result := svc.collect(context.Background(), "", "")
	if result.immediateError != nil || result.targetCount != 1 || result.succeeded != 1 || result.allFailed {
		t.Fatalf("collect result = %+v, want one successful target", result)
	}
	if reader.callCount() != 1 {
		t.Errorf("reader calls = %d, want 1", reader.callCount())
	}

	wantHistograms := []struct {
		name   string
		labels map[string]string
		sum    float64
		count  uint64
	}{
		{metricsNameOperationDuration, map[string]string(operationLabels), 2.5, 4},
		{metricsNameEventsWait, map[string]string(eventsLabels), 12, 3},
		{metricsNameGitHubRequest, map[string]string(githubLabels), 4.2, 7},
		{metricsNameTickDuration, map[string]string(tickLabels), 0.3, 4},
		{metricsNameNotificationDelivery, map[string]string(deliveryLabels), 42.5, 5},
	}
	for _, want := range wantHistograms {
		sample := collectTestRequireHistogram(t, result.samples, want.name, want.labels)
		def, _ := metrics.LookupMetric(want.name)
		if !slices.Equal(sample.Histogram.Bounds, def.Bounds) {
			t.Errorf("%s bounds = %v, want %v", want.name, sample.Histogram.Bounds, def.Bounds)
		}
		if !slices.Equal(sample.Histogram.Counts, collectTestFlatCounts(t, want.name, want.count)) {
			t.Errorf("%s counts = %v, want flat %d", want.name, sample.Histogram.Counts, want.count)
		}
		if sample.Histogram.Sum != want.sum || sample.Histogram.Count != want.count {
			t.Errorf("%s sum=%v count=%d, want %v and %d", want.name, sample.Histogram.Sum, sample.Histogram.Count, want.sum, want.count)
		}
	}
	collectTestRequireNoMetric(t, result.samples, "devflow_check_run_duration_seconds")
	collectTestRequireNoMetric(t, result.samples, "devflow_unknown_metric")
	for _, sample := range result.samples {
		if sample.Type == metrics.MetricTypeHistogram {
			if sample.Name == metricsNameOperationDuration && sample.Labels["status"] == "999" {
				t.Errorf("invalid process histogram emitted: %+v", sample)
			}
			if sample.Name == metricsNameNotificationDelivery && sample.Labels["channel"] == "invalid_channel" {
				t.Errorf("invalid delivery channel histogram emitted: %+v", sample)
			}
		}
		if sample.Type == metrics.MetricTypeCounter {
			t.Errorf("phase 1 emitted a counter sample: %+v", sample)
		}
	}
	records := collectTestLogRecords(t, buf)
	if len(records) < 1 {
		t.Fatalf("logs = %v, want validation warnings", records)
	}
	for _, record := range records {
		if collectTestLogString(t, record, "msg") != metricsCollectFailedLogMessage {
			t.Errorf("unexpected log message: %v", record)
		}
	}

	t.Run("empty_reader", func(t *testing.T) {
		for _, reader := range []metrics.Reader{
			nil,
			&collectTestMetricsReader{},
			&collectTestMetricsReader{histograms: []metrics.Histogram{reportHist, unknownHist}},
		} {
			svc := collectTestNewService(collectTestDefaultConfig(), &collectTestTrainReader{
				configFn: func(context.Context, string) (train.ConfigResponse, error) {
					return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
				},
			}, nil, reader, nil, now)
			result := svc.collect(context.Background(), project, target)
			if result.immediateError != nil || result.succeeded != 1 {
				t.Fatalf("collect result = %+v, want success", result)
			}
			for _, sample := range result.samples {
				if sample.Type == metrics.MetricTypeHistogram || sample.Type == metrics.MetricTypeCounter {
					t.Errorf("unexpected histogram/counter sample %+v", sample)
				}
			}
		}
	})
}

// TestMetricsCollectAllProjectsAndProjectFilter covers sorted multi-project
// collection, project isolation, explicit project filtering and project errors.
func TestMetricsCollectAllProjectsAndProjectFilter(t *testing.T) {
	const target = "main"
	now := time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC)
	acceptedAt := now.Add(-5 * time.Second)

	newFixtures := func() (*collectTestTrainReader, *collectTestProjectLister, *collectTestMetricsReader) {
		projects := []external.Project{
			{ID: 2, Name: "zeta/two"},
			{ID: 1, Name: "acme/app"},
		}
		lister := &collectTestProjectLister{projects: projects}
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
			},
			statusFn: func(_ context.Context, project, gotTarget string) (train.StatusResponse, error) {
				segments := 1
				if project == "zeta/two" {
					segments = 2
				}
				statusSegments := make([]train.SegmentStatus, 0, segments)
				for index := 0; index < segments; index++ {
					statusSegments = append(statusSegments, train.SegmentStatus{
						State: "accepted", AcceptedAt: acceptedAt, BlockedBy: "none",
					})
				}
				return train.StatusResponse{
					Target: gotTarget, Segments: statusSegments, ObservedAt: now,
				}, nil
			},
			reportFn: func(_ context.Context, project string, in train.ReportRequest) (train.ReportResponse, error) {
				landed := 1
				if project == "zeta/two" {
					landed = 3
				}
				landedItems := make([]train.ReportLanded, 0, landed)
				for index := 0; index < landed; index++ {
					landedItems = append(landedItems, train.ReportLanded{SegmentID: int64(index + 1)})
				}
				return train.ReportResponse{Target: in.Target, Landed: landedItems}, nil
			},
		}
		reader := &collectTestMetricsReader{histograms: []metrics.Histogram{
			collectTestProcessHistogram(t, metricsNameTickDuration,
				metrics.Labels{"target": target, "project": "zeta/two"},
				collectTestFlatCounts(t, metricsNameTickDuration, 2), 0.2),
			collectTestProcessHistogram(t, metricsNameTickDuration,
				metrics.Labels{"target": target, "project": "acme/app"},
				collectTestFlatCounts(t, metricsNameTickDuration, 1), 0.1),
			collectTestProcessHistogram(t, metricsNameOperationDuration,
				metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app"},
				collectTestFlatCounts(t, metricsNameOperationDuration, 1), 0.3),
			collectTestProcessHistogram(t, metricsNameOperationDuration,
				metrics.Labels{"operation": "observe.train", "status": "200", "project": "zeta/two"},
				collectTestFlatCounts(t, metricsNameOperationDuration, 2), 0.6),
			collectTestProcessHistogram(t, metricsNameNotificationDelivery,
				metrics.Labels{"channel": "poll", "project": "zeta/two"},
				collectTestFlatCounts(t, metricsNameNotificationDelivery, 2), 4),
			collectTestProcessHistogram(t, metricsNameNotificationDelivery,
				metrics.Labels{"channel": "poll_after_wake", "project": "acme/app"},
				collectTestFlatCounts(t, metricsNameNotificationDelivery, 1), 0.5),
		}}
		return trainReader, lister, reader
	}

	t.Run("all_projects_sorted_and_isolated", func(t *testing.T) {
		trainReader, lister, reader := newFixtures()
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, lister, reader, nil, now)
		result := svc.collect(context.Background(), "", "")
		if result.immediateError != nil || result.targetCount != 2 || result.succeeded != 2 {
			t.Fatalf("collect result = %+v, want two successful targets", result)
		}
		if lister.callCount() != 1 {
			t.Errorf("lister calls = %d, want 1", lister.callCount())
		}
		configCalls := trainReader.configSnapshot()
		if len(configCalls) != 2 || configCalls[0].project != "acme/app" || configCalls[1].project != "zeta/two" {
			t.Errorf("Config calls = %+v, want sorted projects acme/app then zeta/two", configCalls)
		}
		statusCalls := trainReader.statusSnapshot()
		if len(statusCalls) != 2 || statusCalls[0].project != "acme/app" || statusCalls[1].project != "zeta/two" {
			t.Errorf("Status calls = %+v, want sorted projects", statusCalls)
		}
		reportCalls := trainReader.reportSnapshot()
		if len(reportCalls) != 2 || reportCalls[0].project != "acme/app" || reportCalls[1].project != "zeta/two" {
			t.Errorf("Report calls = %+v, want sorted projects", reportCalls)
		}

		collectTestRequireValidSamples(t, result.samples)
		collectTestRequireScalar(t, result.samples, metricsNameQueueDepth,
			collectTestLabels("acme/app", target), 1)
		collectTestRequireScalar(t, result.samples, metricsNameQueueDepth,
			collectTestLabels("zeta/two", target), 2)
		collectTestRequireScalar(t, result.samples, metricsNameLanded30d,
			collectTestLabels("acme/app", target), 1)
		collectTestRequireScalar(t, result.samples, metricsNameLanded30d,
			collectTestLabels("zeta/two", target), 3)
		for _, project := range []string{"acme/app", "zeta/two"} {
			collectTestRequireHistogram(t, result.samples, metricsNameTickDuration,
				collectTestLabels(project, target))
			collectTestRequireHistogram(t, result.samples, metricsNameOperationDuration,
				map[string]string{"project": project, "operation": "observe.train", "status": "200"})
		}
		collectTestRequireHistogram(t, result.samples, metricsNameNotificationDelivery,
			map[string]string{"project": "zeta/two", "channel": "poll"})
		collectTestRequireHistogram(t, result.samples, metricsNameNotificationDelivery,
			map[string]string{"project": "acme/app", "channel": "poll_after_wake"})
		var queueProjects []string
		for _, sample := range result.samples {
			if sample.Labels["project"] != "acme/app" && sample.Labels["project"] != "zeta/two" {
				t.Errorf("sample has unexpected project: %+v", sample)
			}
			if sample.Name == metricsNameQueueDepth {
				queueProjects = append(queueProjects, sample.Labels["project"])
			}
		}
		if !slices.Equal(queueProjects, []string{"acme/app", "zeta/two"}) {
			t.Errorf("queue_depth sample order = %v, want [acme/app zeta/two]", queueProjects)
		}
	})

	t.Run("project_filter", func(t *testing.T) {
		trainReader, lister, reader := newFixtures()
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, lister, reader, nil, now)
		result := svc.collect(context.Background(), "zeta/two", "")
		if result.immediateError != nil || result.targetCount != 1 || result.succeeded != 1 {
			t.Fatalf("collect result = %+v, want one successful target", result)
		}
		if lister.callCount() != 0 {
			t.Errorf("lister calls = %d, want 0 for explicit project", lister.callCount())
		}
		configCalls := trainReader.configSnapshot()
		if len(configCalls) != 1 || configCalls[0].project != "zeta/two" {
			t.Errorf("Config calls = %+v, want only zeta/two", configCalls)
		}
		statusCalls := trainReader.statusSnapshot()
		if len(statusCalls) != 1 || statusCalls[0].project != "zeta/two" {
			t.Errorf("Status calls = %+v, want only zeta/two", statusCalls)
		}
		reportCalls := trainReader.reportSnapshot()
		if len(reportCalls) != 1 || reportCalls[0].project != "zeta/two" {
			t.Errorf("Report calls = %+v, want only zeta/two", reportCalls)
		}
		for _, sample := range result.samples {
			if sample.Labels["project"] != "zeta/two" {
				t.Errorf("sample leaked another project: %+v", sample)
			}
		}
		collectTestRequireScalar(t, result.samples, metricsNameQueueDepth,
			collectTestLabels("zeta/two", target), 2)
		collectTestRequireHistogram(t, result.samples, metricsNameTickDuration,
			collectTestLabels("zeta/two", target))
		collectTestRequireNoSample(t, result.samples, metricsNameTickDuration,
			collectTestLabels("acme/app", target))
		collectTestRequireHistogram(t, result.samples, metricsNameNotificationDelivery,
			map[string]string{"project": "zeta/two", "channel": "poll"})
		collectTestRequireNoSample(t, result.samples, metricsNameNotificationDelivery,
			map[string]string{"project": "acme/app", "channel": "poll_after_wake"})
	})

	t.Run("invalid_project_filter", func(t *testing.T) {
		for _, project := range []string{"bad", "acme//app", "/app", "acme/"} {
			trainReader, lister, reader := newFixtures()
			svc := collectTestNewService(collectTestDefaultConfig(), trainReader, lister, reader, nil, now)
			result := svc.collect(context.Background(), project, "")
			if result.immediateError == nil {
				t.Fatalf("collect(%q) immediateError = nil, want InvalidArgument", project)
			}
			assertObserveError(t, result.immediateError, apperr.InvalidArgument, http.StatusBadRequest)
			if result.failureError() != result.immediateError {
				t.Errorf("collect(%q) failureError = %v, want immediateError", project, result.failureError())
			}
			if lister.callCount() != 0 || len(trainReader.configSnapshot()) != 0 ||
				len(trainReader.statusSnapshot()) != 0 || len(trainReader.reportSnapshot()) != 0 {
				t.Errorf("collect(%q) called dependencies before project validation", project)
			}
		}
	})

	t.Run("unknown_explicit_project", func(t *testing.T) {
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{}, apperr.New(apperr.UnknownProject, "project acme/missing is not registered")
			},
		}
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, nil, nil, now)
		result := svc.collect(context.Background(), "acme/missing", "")
		if result.immediateError == nil {
			t.Fatal("immediateError = nil, want UnknownProject")
		}
		assertObserveError(t, result.immediateError, apperr.UnknownProject, http.StatusNotFound)
		if result.immediateError.Detail != "project acme/missing is not registered" {
			t.Errorf("detail = %q", result.immediateError.Detail)
		}
		if len(trainReader.configSnapshot()) != 1 || len(trainReader.statusSnapshot()) != 0 ||
			len(trainReader.reportSnapshot()) != 0 {
			t.Errorf("unexpected dependency calls after Config failure")
		}
	})
}

// TestMetricsCollectTargetFilter covers target filtering for status, report and
// process histograms, sorted Config targets and target validation errors.
func TestMetricsCollectTargetFilter(t *testing.T) {
	const project = "acme/app"
	now := time.Date(2026, 12, 14, 14, 0, 0, 0, time.UTC)

	newFixtures := func(allowed []string) (*collectTestTrainReader, *collectTestMetricsReader) {
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{
					AllowedTargets: allowed,
					Targets: []train.TargetConfig{
						{Name: "other", Source: "configured"},
						{Name: "main", Source: "configured"},
					},
				}, nil
			},
			statusFn: func(_ context.Context, _, target string) (train.StatusResponse, error) {
				segments := 1
				if target == "other" {
					segments = 2
				}
				statusSegments := make([]train.SegmentStatus, 0, segments)
				for index := 0; index < segments; index++ {
					statusSegments = append(statusSegments, train.SegmentStatus{
						State: "accepted", AcceptedAt: now.Add(-time.Second), BlockedBy: "none",
					})
				}
				return train.StatusResponse{Target: target, Segments: statusSegments, ObservedAt: now}, nil
			},
			reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
				landed := 1
				if in.Target == "other" {
					landed = 2
				}
				landedItems := make([]train.ReportLanded, 0, landed)
				for index := 0; index < landed; index++ {
					landedItems = append(landedItems, train.ReportLanded{SegmentID: int64(index + 1)})
				}
				histogram := collectTestValidReportHistogram()
				return train.ReportResponse{
					Target:      in.Target,
					Landed:      landedItems,
					Performance: train.ReportPerformance{Histograms: []train.ReportHistogram{histogram}},
				}, nil
			},
		}
		reader := &collectTestMetricsReader{histograms: []metrics.Histogram{
			collectTestProcessHistogram(t, metricsNameTickDuration,
				metrics.Labels{"target": "main", "project": project},
				collectTestFlatCounts(t, metricsNameTickDuration, 1), 0.1),
			collectTestProcessHistogram(t, metricsNameTickDuration,
				metrics.Labels{"target": "other", "project": project},
				collectTestFlatCounts(t, metricsNameTickDuration, 2), 0.2),
			collectTestProcessHistogram(t, metricsNameOperationDuration,
				metrics.Labels{"operation": "observe.train", "status": "200", "project": project},
				collectTestFlatCounts(t, metricsNameOperationDuration, 1), 0.3),
			collectTestProcessHistogram(t, metricsNameEventsWait,
				metrics.Labels{"operation": "observe.changes", "project": project},
				collectTestFlatCounts(t, metricsNameEventsWait, 1), 0.4),
			collectTestProcessHistogram(t, metricsNameGitHubRequest,
				metrics.Labels{"method": "BranchHead", "outcome": "ok", "project": project},
				collectTestFlatCounts(t, metricsNameGitHubRequest, 1), 0.5),
		}}
		return trainReader, reader
	}

	t.Run("all_targets_sorted", func(t *testing.T) {
		trainReader, reader := newFixtures([]string{"main", "other"})
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, reader, nil, now)
		result := svc.collect(context.Background(), project, "")
		if result.immediateError != nil || result.targetCount != 2 || result.succeeded != 2 {
			t.Fatalf("collect result = %+v, want two successful targets", result)
		}
		statusCalls := trainReader.statusSnapshot()
		if len(statusCalls) != 2 || statusCalls[0].target != "main" || statusCalls[1].target != "other" {
			t.Errorf("Status calls = %+v, want targets sorted main then other", statusCalls)
		}
		reportCalls := trainReader.reportSnapshot()
		if len(reportCalls) != 2 || reportCalls[0].request.Target != "main" || reportCalls[1].request.Target != "other" {
			t.Errorf("Report calls = %+v, want targets sorted main then other", reportCalls)
		}
		collectTestRequireScalar(t, result.samples, metricsNameQueueDepth,
			collectTestLabels(project, "main"), 1)
		collectTestRequireScalar(t, result.samples, metricsNameQueueDepth,
			collectTestLabels(project, "other"), 2)
		collectTestRequireHistogram(t, result.samples, metricsNameTickDuration,
			collectTestLabels(project, "main"))
		collectTestRequireHistogram(t, result.samples, metricsNameTickDuration,
			collectTestLabels(project, "other"))
		collectTestRequireHistogram(t, result.samples, "devflow_check_run_duration_seconds",
			collectTestLabels(project, "main", "result", "passed"))
		collectTestRequireHistogram(t, result.samples, "devflow_check_run_duration_seconds",
			collectTestLabels(project, "other", "result", "passed"))
		for _, name := range []string{metricsNameOperationDuration, metricsNameEventsWait, metricsNameGitHubRequest} {
			collectTestRequireNoSample(t, result.samples, name, collectTestLabels(project, "main"))
			collectTestRequireNoSample(t, result.samples, name, collectTestLabels(project, "other"))
		}
		if got := collectTestCountMetric(result.samples, metricsNameOperationDuration); got != 1 {
			t.Errorf("operation duration process histograms = %d, want 1", got)
		}
		if got := collectTestCountMetric(result.samples, metricsNameEventsWait); got != 1 {
			t.Errorf("events wait process histograms = %d, want 1", got)
		}
		if got := collectTestCountMetric(result.samples, metricsNameGitHubRequest); got != 1 {
			t.Errorf("github request process histograms = %d, want 1", got)
		}
	})

	t.Run("target_filter_main", func(t *testing.T) {
		trainReader, reader := newFixtures([]string{"main", "other"})
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, reader, nil, now)
		result := svc.collect(context.Background(), project, "main")
		if result.immediateError != nil || result.targetCount != 1 || result.succeeded != 1 {
			t.Fatalf("collect result = %+v, want one successful target", result)
		}
		if len(trainReader.configSnapshot()) != 1 {
			t.Errorf("Config calls = %d, want 1 for target validation", len(trainReader.configSnapshot()))
		}
		statusCalls := trainReader.statusSnapshot()
		if len(statusCalls) != 1 || statusCalls[0].target != "main" {
			t.Errorf("Status calls = %+v, want only main", statusCalls)
		}
		reportCalls := trainReader.reportSnapshot()
		if len(reportCalls) != 1 || reportCalls[0].request.Target != "main" {
			t.Errorf("Report calls = %+v, want only main", reportCalls)
		}
		for _, sample := range result.samples {
			if sampleTarget, hasTarget := sample.Labels["target"]; hasTarget && sampleTarget != "main" {
				t.Errorf("sample after target filter has target %q: %+v", sampleTarget, sample)
			}
		}
		collectTestRequireScalar(t, result.samples, metricsNameQueueDepth,
			collectTestLabels(project, "main"), 1)
		collectTestRequireNoSample(t, result.samples, metricsNameQueueDepth,
			collectTestLabels(project, "other"))
		collectTestRequireHistogram(t, result.samples, metricsNameTickDuration,
			collectTestLabels(project, "main"))
		collectTestRequireNoSample(t, result.samples, metricsNameTickDuration,
			collectTestLabels(project, "other"))
		collectTestRequireHistogram(t, result.samples, "devflow_check_run_duration_seconds",
			collectTestLabels(project, "main", "result", "passed"))
		collectTestRequireNoSample(t, result.samples, "devflow_check_run_duration_seconds",
			collectTestLabels(project, "other", "result", "passed"))
		untargeted := []struct {
			name   string
			labels map[string]string
		}{
			{metricsNameOperationDuration, map[string]string{"operation": "observe.train", "status": "200", "project": project}},
			{metricsNameEventsWait, map[string]string{"operation": "observe.changes", "project": project}},
			{metricsNameGitHubRequest, map[string]string{"method": "BranchHead", "outcome": "ok", "project": project}},
		}
		for _, want := range untargeted {
			sample := collectTestRequireHistogram(t, result.samples, want.name, want.labels)
			if _, hasTarget := sample.Labels["target"]; hasTarget {
				t.Errorf("%s retained sample carries a target label: %+v", want.name, sample)
			}
		}
	})

	t.Run("invalid_and_unknown_target_filter", func(t *testing.T) {
		cases := []struct {
			target     string
			wantCode   apperr.Code
			wantStatus int
			wantDetail string
		}{
			{target: "feature/x", wantCode: apperr.InvalidArgument, wantStatus: http.StatusBadRequest, wantDetail: "target is not allowed"},
			{target: "release/v1", wantCode: apperr.NotFound, wantStatus: http.StatusNotFound, wantDetail: "target is not registered"},
		}
		for _, tc := range cases {
			trainReader, reader := newFixtures([]string{"release/*", "main", "other"})
			svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, reader, nil, now)
			result := svc.collect(context.Background(), project, tc.target)
			if result.immediateError == nil {
				t.Fatalf("collect(%q) immediateError = nil, want %s", tc.target, tc.wantCode)
			}
			assertObserveError(t, result.immediateError, tc.wantCode, tc.wantStatus)
			if result.immediateError.Detail != tc.wantDetail {
				t.Errorf("detail = %q, want %q", result.immediateError.Detail, tc.wantDetail)
			}
			if len(trainReader.statusSnapshot()) != 0 || len(trainReader.reportSnapshot()) != 0 {
				t.Errorf("collect(%q) called Status/Report for an invalid target", tc.target)
			}
		}
	})

	t.Run("all_projects_skip_unmatched_target", func(t *testing.T) {
		lister := &collectTestProjectLister{projects: []external.Project{
			{ID: 1, Name: "acme/app"},
			{ID: 2, Name: "zeta/two"},
		}}
		trainReader := &collectTestTrainReader{
			configFn: func(_ context.Context, project string) (train.ConfigResponse, error) {
				if project == "acme/app" {
					return train.ConfigResponse{AllowedTargets: []string{"main"}, Targets: []train.TargetConfig{{Name: "main"}}}, nil
				}
				return train.ConfigResponse{AllowedTargets: []string{"other"}, Targets: []train.TargetConfig{{Name: "other"}}}, nil
			},
			statusFn: func(_ context.Context, project, target string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: target, ObservedAt: now}, nil
			},
			reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{Target: in.Target}, nil
			},
		}
		logger, buf := collectTestNewLogCapture()
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, lister, nil, logger, now)
		result := svc.collect(context.Background(), "", "main")
		if result.immediateError != nil || result.targetCount != 1 || result.succeeded != 1 {
			t.Fatalf("collect result = %+v, want one successful target", result)
		}
		for _, sample := range result.samples {
			if sample.Labels["project"] != "acme/app" || sample.Labels["target"] != "main" {
				t.Errorf("unexpected sample after all-project target filter: %+v", sample)
			}
		}
		records := collectTestLogRecords(t, buf)
		if len(records) != 1 || collectTestLogString(t, records[0], "project") != "zeta/two" ||
			collectTestLogString(t, records[0], "target") != "main" {
			t.Fatalf("logs = %v, want one warning for zeta/two target main", records)
		}
		if cause := collectTestLogString(t, records[0], "cause"); !strings.Contains(cause, "not allowed") {
			t.Errorf("log cause = %q, want target not allowed", cause)
		}
	})
}

// TestMetricsCollectPartialAndTotalFailure covers empty targets, partial and
// total failures, config failures, list failures and sanitized logs.
func TestMetricsCollectPartialAndTotalFailure(t *testing.T) {
	const project = "acme/app"
	const target = "main"
	now := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)

	t.Run("no_targets", func(t *testing.T) {
		lister := &collectTestProjectLister{}
		reader := &collectTestMetricsReader{}
		trainReader := &collectTestTrainReader{}
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, lister, reader, nil, now)
		result := svc.collect(context.Background(), "", "")
		if result.immediateError != nil || result.targetCount != 0 || result.succeeded != 0 ||
			result.allFailed || result.failureError() != nil || len(result.samples) != 0 {
			t.Fatalf("collect empty projects = %+v, want empty success", result)
		}
		if len(trainReader.configSnapshot()) != 0 || reader.callCount() != 0 {
			t.Errorf("dependencies called without projects")
		}

		trainReader = &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: nil}, nil
			},
		}
		reader = &collectTestMetricsReader{}
		svc = collectTestNewService(collectTestDefaultConfig(), trainReader, nil, reader, nil, now)
		result = svc.collect(context.Background(), project, "")
		if result.immediateError != nil || result.targetCount != 0 || result.succeeded != 0 ||
			result.allFailed || result.failureError() != nil || len(result.samples) != 0 {
			t.Fatalf("collect empty targets = %+v, want empty success", result)
		}
		if len(trainReader.configSnapshot()) != 1 || len(trainReader.statusSnapshot()) != 0 ||
			len(trainReader.reportSnapshot()) != 0 || reader.callCount() != 0 {
			t.Errorf("dependencies called for empty target list")
		}
	})

	t.Run("partial_failure_skips_and_logs_sanitized", func(t *testing.T) {
		logger, buf := collectTestNewLogCapture()
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: "good"}, {Name: "bad"}}}, nil
			},
			statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
				if gotTarget == "bad" {
					return train.StatusResponse{}, errors.New("dispatch https://alice:hunter2@example.test/path?token=topsecret Bearer abc.def")
				}
				return train.StatusResponse{
					Target:     gotTarget,
					Segments:   []train.SegmentStatus{{State: "accepted", AcceptedAt: now, BlockedBy: "none"}},
					ObservedAt: now,
				}, nil
			},
			reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{Target: in.Target}, nil
			},
		}
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, nil, logger, now)
		result := svc.collect(context.Background(), project, "")
		if result.immediateError != nil || result.targetCount != 2 || result.succeeded != 1 || result.allFailed {
			t.Fatalf("collect partial failure = %+v, want one of two successful", result)
		}
		collectTestRequireScalar(t, result.samples, metricsNameQueueDepth,
			collectTestLabels(project, "good"), 1)
		collectTestRequireNoSample(t, result.samples, metricsNameQueueDepth,
			collectTestLabels(project, "bad"))
		reportCalls := trainReader.reportSnapshot()
		if len(reportCalls) != 1 || reportCalls[0].request.Target != "good" {
			t.Errorf("Report calls = %+v, want only good", reportCalls)
		}
		records := collectTestLogRecords(t, buf)
		if len(records) != 1 {
			t.Fatalf("log records = %d, want 1: %v", len(records), records)
		}
		record := records[0]
		if collectTestLogString(t, record, "msg") != metricsCollectFailedLogMessage ||
			collectTestLogString(t, record, "level") != "WARN" ||
			collectTestLogString(t, record, "project") != project ||
			collectTestLogString(t, record, "target") != "bad" {
			t.Errorf("log record fields = %v", record)
		}
		cause := collectTestLogString(t, record, "cause")
		collectTestRequireNoSecrets(t, cause, "hunter2", "topsecret", "abc.def")
		if !strings.Contains(cause, "dispatch") {
			t.Errorf("log cause = %q, want dispatch context", cause)
		}
	})

	t.Run("report_failure_skips_target", func(t *testing.T) {
		logger, buf := collectTestNewLogCapture()
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
			},
			statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
				return train.StatusResponse{
					Target:     gotTarget,
					Segments:   []train.SegmentStatus{{State: "accepted", AcceptedAt: now, BlockedBy: "none"}},
					ObservedAt: now,
				}, nil
			},
			reportFn: func(context.Context, string, train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{}, errors.New("report dispatch failed token=secret")
			},
		}
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, nil, logger, now)
		result := svc.collect(context.Background(), project, target)
		if result.immediateError != nil || result.targetCount != 1 || result.succeeded != 0 || !result.allFailed {
			t.Fatalf("collect report failure = %+v, want one failed target", result)
		}
		failure := result.failureError()
		if failure == nil {
			t.Fatal("failureError = nil, want ExternalUnavailable")
		}
		assertObserveError(t, failure, apperr.ExternalUnavailable, http.StatusBadGateway)
		if len(result.samples) != 0 {
			t.Errorf("report failure emitted samples: %+v", result.samples)
		}
		if len(trainReader.statusSnapshot()) != 1 {
			t.Errorf("Status calls = %d, want 1", len(trainReader.statusSnapshot()))
		}
		records := collectTestLogRecords(t, buf)
		if len(records) != 1 || collectTestLogString(t, records[0], "target") != target {
			t.Fatalf("log records = %v, want one for %s", records, target)
		}
		cause := collectTestLogString(t, records[0], "cause")
		collectTestRequireNoSecrets(t, cause, "secret")
		if !strings.Contains(cause, "report dispatch failed") {
			t.Errorf("log cause = %q, want report dispatch failed", cause)
		}
	})

	t.Run("explicit_config_failure_is_immediate", func(t *testing.T) {
		legacyErr := collectTestLegacyProblem{
			status:      http.StatusServiceUnavailable,
			problemType: observeTestProblemPrefix + "dependency-unavailable",
			detail:      "train unavailable",
		}
		logger, buf := collectTestNewLogCapture()
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{}, legacyErr
			},
		}
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, nil, logger, now)
		result := svc.collect(context.Background(), project, "")
		if result.immediateError == nil {
			t.Fatal("immediateError = nil, want ExternalUnavailable")
		}
		problem := assertObserveError(t, result.immediateError, apperr.ExternalUnavailable, http.StatusBadGateway)
		collectTestRequireNoSecrets(t, result.immediateError.Error()+problem.Detail+problem.Type, observeTestProblemPrefix, "dependency-unavailable")
		if len(trainReader.statusSnapshot()) != 0 || len(trainReader.reportSnapshot()) != 0 {
			t.Errorf("Status/Report called after explicit Config failure")
		}
		if records := collectTestLogRecords(t, buf); len(records) != 0 {
			t.Errorf("log records = %v, want none for immediate error", records)
		}
	})

	t.Run("all_projects_config_failure_skipped_and_logged", func(t *testing.T) {
		lister := &collectTestProjectLister{projects: []external.Project{
			{ID: 1, Name: "acme/app"},
			{ID: 2, Name: "zeta/two"},
		}}
		logger, buf := collectTestNewLogCapture()
		trainReader := &collectTestTrainReader{
			configFn: func(_ context.Context, proj string) (train.ConfigResponse, error) {
				if proj == "acme/app" {
					return train.ConfigResponse{}, errors.New("config down token=secret")
				}
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
			},
			statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: gotTarget, ObservedAt: now}, nil
			},
			reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{Target: in.Target}, nil
			},
		}
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, lister, nil, logger, now)
		result := svc.collect(context.Background(), "", "")
		if result.immediateError != nil || result.targetCount != 1 || result.succeeded != 1 {
			t.Fatalf("collect result = %+v, want one successful target", result)
		}
		for _, sample := range result.samples {
			if sample.Labels["project"] != "zeta/two" {
				t.Errorf("unexpected project sample after skip: %+v", sample)
			}
		}
		if len(trainReader.configSnapshot()) != 2 || len(trainReader.statusSnapshot()) != 1 {
			t.Errorf("calls config=%d status=%d, want 2 and 1", len(trainReader.configSnapshot()), len(trainReader.statusSnapshot()))
		}
		records := collectTestLogRecords(t, buf)
		if len(records) != 1 || collectTestLogString(t, records[0], "project") != "acme/app" ||
			collectTestLogString(t, records[0], "target") != "" {
			t.Fatalf("logs = %v, want one warning for acme/app", records)
		}
		cause := collectTestLogString(t, records[0], "cause")
		collectTestRequireNoSecrets(t, cause, "secret")
		if !strings.Contains(cause, "config down") {
			t.Errorf("log cause = %q, want config down", cause)
		}

		logger, buf = collectTestNewLogCapture()
		allFail := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{}, errors.New("config down")
			},
		}
		svc = collectTestNewService(collectTestDefaultConfig(), allFail, lister, nil, logger, now)
		empty := svc.collect(context.Background(), "", "")
		if empty.immediateError != nil || empty.targetCount != 0 || empty.succeeded != 0 ||
			empty.allFailed || empty.failureError() != nil || len(empty.samples) != 0 {
			t.Fatalf("collect all config failures = %+v, want empty success", empty)
		}
		if records := collectTestLogRecords(t, buf); len(records) != 2 {
			t.Errorf("log records = %v, want two config warnings", records)
		}
	})

	t.Run("total_failure_marker", func(t *testing.T) {
		logger, buf := collectTestNewLogCapture()
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: "a"}, {Name: "b"}}}, nil
			},
			statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
				return train.StatusResponse{}, errors.New("train unavailable token=topsecret")
			},
		}
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, nil, logger, now)
		result := svc.collect(context.Background(), project, "")
		if result.immediateError != nil || result.targetCount != 2 || result.succeeded != 0 || !result.allFailed {
			t.Fatalf("collect all failed = %+v, want two failed targets", result)
		}
		failure := result.failureError()
		if failure == nil {
			t.Fatal("failureError = nil, want ExternalUnavailable")
		}
		problem := assertObserveError(t, failure, apperr.ExternalUnavailable, http.StatusBadGateway)
		if problem.Type != apperr.ProblemTypePrefix+"external-unavailable" {
			t.Errorf("problem type = %q", problem.Type)
		}
		if len(trainReader.reportSnapshot()) != 0 {
			t.Errorf("Report calls = %d, want 0 when status fails", len(trainReader.reportSnapshot()))
		}
		records := collectTestLogRecords(t, buf)
		if len(records) != 2 {
			t.Fatalf("log records = %d, want 2", len(records))
		}
		targets := []string{collectTestLogString(t, records[0], "target"), collectTestLogString(t, records[1], "target")}
		slices.Sort(targets)
		if !slices.Equal(targets, []string{"a", "b"}) {
			t.Errorf("logged targets = %v, want [a b]", targets)
		}
		for _, record := range records {
			collectTestRequireNoSecrets(t, collectTestLogString(t, record, "cause"), "topsecret")
		}
	})

	t.Run("project_list_failure", func(t *testing.T) {
		lister := &collectTestProjectLister{err: errors.New("list failed token=secret")}
		trainReader := &collectTestTrainReader{}
		reader := &collectTestMetricsReader{}
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, lister, reader, nil, now)
		result := svc.collect(context.Background(), "", "")
		if result.immediateError == nil {
			t.Fatal("immediateError = nil, want ExternalUnavailable")
		}
		assertObserveError(t, result.immediateError, apperr.ExternalUnavailable, http.StatusBadGateway)
		if result.immediateError.Detail != "listing registered projects is unavailable" {
			t.Errorf("detail = %q", result.immediateError.Detail)
		}
		if result.failureError() != result.immediateError {
			t.Errorf("failureError = %v, want immediateError", result.failureError())
		}
		if len(trainReader.configSnapshot()) != 0 || reader.callCount() != 0 {
			t.Errorf("dependencies called after list failure")
		}
	})
}

// TestMetricsCollectTimeoutAndAppErrMapping covers per-call timeouts and
// downstream error mapping to final-catalog apperr values without legacy leaks.
func TestMetricsCollectTimeoutAndAppErrMapping(t *testing.T) {
	const project = "acme/app"
	const target = "main"
	now := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)

	immediateTimeout := func(requested *[]time.Duration) timeoutContextFunc {
		return func(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
			*requested = append(*requested, timeout)
			child, cancel := context.WithCancel(ctx)
			cancel()
			return child, func() {}
		}
	}
	recordOnlyTimeout := func(requested *[]time.Duration) timeoutContextFunc {
		return func(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
			*requested = append(*requested, timeout)
			return context.WithCancel(ctx)
		}
	}

	t.Run("fresh_timeout_for_each_dispatch", func(t *testing.T) {
		cfg := collectTestDefaultConfig()
		cfg.MetricsTimeout = 300 * time.Millisecond
		var requested []time.Duration
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
			},
		}
		svc := collectTestNewService(cfg, trainReader, nil, nil, nil, now)
		svc.timeoutContext = recordOnlyTimeout(&requested)
		result := svc.collect(context.Background(), project, target)
		if result.immediateError != nil || result.succeeded != 1 {
			t.Fatalf("collect result = %+v, want success", result)
		}
		if len(requested) != 3 {
			t.Fatalf("timeout requests = %v, want 3 (Config, Status, Report)", requested)
		}
		for index, got := range requested {
			if got != cfg.MetricsTimeout {
				t.Errorf("timeout[%d] = %v, want %v", index, got, cfg.MetricsTimeout)
			}
		}
	})

	t.Run("status_timeout_immediate_for_explicit_target", func(t *testing.T) {
		cfg := collectTestDefaultConfig()
		cfg.MetricsTimeout = 250 * time.Millisecond
		var requested []time.Duration
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
			},
			statusFn: func(ctx context.Context, _, _ string) (train.StatusResponse, error) {
				<-ctx.Done()
				return train.StatusResponse{}, context.DeadlineExceeded
			},
		}
		logger, buf := collectTestNewLogCapture()
		svc := collectTestNewService(cfg, trainReader, nil, nil, logger, now)
		svc.timeoutContext = immediateTimeout(&requested)
		result := svc.collect(context.Background(), project, target)
		if result.immediateError == nil {
			t.Fatal("immediateError = nil, want ExternalUnavailable")
		}
		assertObserveError(t, result.immediateError, apperr.ExternalUnavailable, http.StatusBadGateway)
		if result.immediateError.Detail != "request timed out" {
			t.Errorf("detail = %q, want request timed out", result.immediateError.Detail)
		}
		if len(requested) != 2 || requested[0] != cfg.MetricsTimeout || requested[1] != cfg.MetricsTimeout {
			t.Errorf("timeout requests = %v, want two of %v", requested, cfg.MetricsTimeout)
		}
		if len(trainReader.reportSnapshot()) != 0 {
			t.Errorf("Report calls = %d, want 0 after status timeout", len(trainReader.reportSnapshot()))
		}
		if records := collectTestLogRecords(t, buf); len(records) != 0 {
			t.Errorf("log records = %v, want none for explicit timeout", records)
		}
	})

	t.Run("report_timeout", func(t *testing.T) {
		cfg := collectTestDefaultConfig()
		cfg.MetricsTimeout = 250 * time.Millisecond
		var requested []time.Duration
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
			},
			statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: gotTarget, ObservedAt: now}, nil
			},
			reportFn: func(context.Context, string, train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{}, context.DeadlineExceeded
			},
		}
		logger, buf := collectTestNewLogCapture()
		svc := collectTestNewService(cfg, trainReader, nil, nil, logger, now)
		svc.timeoutContext = immediateTimeout(&requested)
		result := svc.collect(context.Background(), project, target)
		if result.immediateError != nil || result.targetCount != 1 || result.succeeded != 0 || !result.allFailed {
			t.Fatalf("collect report timeout = %+v, want failed target", result)
		}
		failure := result.failureError()
		if failure == nil {
			t.Fatal("failureError = nil, want ExternalUnavailable")
		}
		assertObserveError(t, failure, apperr.ExternalUnavailable, http.StatusBadGateway)
		if len(requested) != 3 {
			t.Errorf("timeout requests = %v, want three", requested)
		}
		if len(trainReader.statusSnapshot()) != 1 || len(trainReader.reportSnapshot()) != 1 {
			t.Errorf("status/report calls = %d/%d, want 1/1", len(trainReader.statusSnapshot()), len(trainReader.reportSnapshot()))
		}
		records := collectTestLogRecords(t, buf)
		if len(records) != 1 || collectTestLogString(t, records[0], "target") != target ||
			!strings.Contains(collectTestLogString(t, records[0], "cause"), "deadline exceeded") {
			t.Fatalf("logs = %v, want one report timeout warning", records)
		}
	})

	t.Run("config_timeout", func(t *testing.T) {
		cfg := collectTestDefaultConfig()
		cfg.MetricsTimeout = 400 * time.Millisecond
		var requested []time.Duration
		lister := &collectTestProjectLister{projects: []external.Project{{ID: 1, Name: project}}}
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{}, context.DeadlineExceeded
			},
		}
		logger, buf := collectTestNewLogCapture()
		svc := collectTestNewService(cfg, trainReader, lister, nil, logger, now)
		svc.timeoutContext = immediateTimeout(&requested)
		result := svc.collect(context.Background(), "", "")
		if result.immediateError != nil || result.targetCount != 0 || result.succeeded != 0 ||
			result.allFailed || result.failureError() != nil {
			t.Fatalf("collect all-project config timeout = %+v, want skipped project", result)
		}
		if len(requested) != 1 || requested[0] != cfg.MetricsTimeout {
			t.Errorf("timeout requests = %v, want [%v]", requested, cfg.MetricsTimeout)
		}
		if len(trainReader.statusSnapshot()) != 0 || len(trainReader.reportSnapshot()) != 0 {
			t.Errorf("Status/Report called after config timeout")
		}
		records := collectTestLogRecords(t, buf)
		if len(records) != 1 || collectTestLogString(t, records[0], "project") != project ||
			collectTestLogString(t, records[0], "target") != "" {
			t.Fatalf("logs = %v, want one config timeout warning", records)
		}
		if cause := collectTestLogString(t, records[0], "cause"); !strings.Contains(cause, "deadline exceeded") {
			t.Errorf("cause = %q, want deadline exceeded", cause)
		}

		logger, buf = collectTestNewLogCapture()
		requested = nil
		trainReader = &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{}, context.DeadlineExceeded
			},
		}
		svc = collectTestNewService(cfg, trainReader, nil, nil, logger, now)
		svc.timeoutContext = immediateTimeout(&requested)
		explicitResult := svc.collect(context.Background(), project, "")
		if explicitResult.immediateError == nil {
			t.Fatal("explicit project config timeout immediateError = nil")
		}
		assertObserveError(t, explicitResult.immediateError, apperr.ExternalUnavailable, http.StatusBadGateway)
		if explicitResult.immediateError.Detail != "request timed out" {
			t.Errorf("explicit timeout detail = %q", explicitResult.immediateError.Detail)
		}
		if len(requested) != 1 || len(trainReader.statusSnapshot()) != 0 || len(trainReader.reportSnapshot()) != 0 {
			t.Errorf("unexpected calls after explicit config timeout")
		}
		if records := collectTestLogRecords(t, buf); len(records) != 0 {
			t.Errorf("log records = %v, want none for immediate explicit timeout", records)
		}
	})

	t.Run("config_error_mapping", func(t *testing.T) {
		cases := []struct {
			name       string
			err        error
			wantCode   apperr.Code
			wantStatus int
			wantDetail string
			secrets    []string
		}{
			{
				name:     "apperr preserved",
				err:      apperr.New(apperr.UnknownProject, "project acme/missing is not registered"),
				wantCode: apperr.UnknownProject, wantStatus: http.StatusNotFound,
				wantDetail: "project acme/missing is not registered",
			},
			{
				name: "legacy not found",
				err: collectTestLegacyProblem{
					status: http.StatusNotFound, problemType: observeTestProblemPrefix + "not-found",
					detail: "project acme/missing not found",
				},
				wantCode: apperr.UnknownProject, wantStatus: http.StatusNotFound,
				wantDetail: "project acme/missing not found",
				secrets:    []string{observeTestProblemPrefix, "not-found"},
			},
			{
				name: "legacy dependency unavailable",
				err: collectTestLegacyProblem{
					status: http.StatusServiceUnavailable, problemType: observeTestProblemPrefix + "dependency-unavailable",
					detail: "train unavailable",
				},
				wantCode: apperr.ExternalUnavailable, wantStatus: http.StatusBadGateway,
				wantDetail: "train unavailable",
				secrets:    []string{observeTestProblemPrefix, "dependency-unavailable"},
			},
			{
				name: "legacy invalid request",
				err: collectTestLegacyProblem{
					status: http.StatusBadRequest, problemType: observeTestProblemPrefix + "invalid-request",
					detail: "bad project",
				},
				wantCode: apperr.InvalidArgument, wantStatus: http.StatusBadRequest,
				wantDetail: "bad project",
				secrets:    []string{observeTestProblemPrefix, "invalid-request"},
			},
			{
				name: "legacy stopping",
				err: collectTestLegacyProblem{
					status: http.StatusServiceUnavailable, problemType: observeTestProblemPrefix + "stopping",
					detail: "service stopping",
				},
				wantCode: apperr.Stopping, wantStatus: http.StatusServiceUnavailable,
				wantDetail: "service stopping",
				secrets:    []string{observeTestProblemPrefix},
			},
			{
				name:     "apperr external unavailable preserved",
				err:      apperr.New(apperr.ExternalUnavailable, "upstream down"),
				wantCode: apperr.ExternalUnavailable, wantStatus: http.StatusBadGateway,
				wantDetail: "upstream down",
			},
			{
				name:     "plain error redacted",
				err:      errors.New("boom Authorization: Bearer abc.def token=topsecret password=hunter2"),
				wantCode: apperr.Internal, wantStatus: http.StatusInternalServerError,
				secrets: []string{"abc.def", "topsecret", "hunter2"},
			},
			{
				name: "unknown legacy code redacted",
				err: collectTestLegacyProblem{
					status: http.StatusInternalServerError, problemType: observeTestProblemPrefix + "mystery",
					detail: "old internal detail",
				},
				wantCode: apperr.Internal, wantStatus: http.StatusInternalServerError,
				secrets: []string{observeTestProblemPrefix, "mystery", "old internal detail"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				trainReader := &collectTestTrainReader{
					configFn: func(context.Context, string) (train.ConfigResponse, error) {
						return train.ConfigResponse{}, tc.err
					},
				}
				svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, nil, nil, now)
				result := svc.collect(context.Background(), project, "")
				if result.immediateError == nil {
					t.Fatal("immediateError = nil")
				}
				problem := assertObserveError(t, result.immediateError, tc.wantCode, tc.wantStatus)
				if tc.wantDetail != "" && result.immediateError.Detail != tc.wantDetail {
					t.Errorf("detail = %q, want %q", result.immediateError.Detail, tc.wantDetail)
				}
				secrets := append([]string{}, tc.secrets...)
				secrets = append(secrets, "abc.def", "topsecret", "hunter2")
				collectTestRequireNoSecrets(t, result.immediateError.Error()+"|"+problem.Detail+"|"+problem.Type, secrets...)
				if len(trainReader.statusSnapshot()) != 0 || len(trainReader.reportSnapshot()) != 0 {
					t.Errorf("Status/Report called after Config error")
				}
			})
		}
	})

	t.Run("status_error_mapping", func(t *testing.T) {
		cases := []struct {
			name       string
			err        error
			wantCode   apperr.Code
			wantStatus int
			wantDetail string
			secrets    []string
		}{
			{
				name: "legacy not found",
				err: collectTestLegacyProblem{
					status: http.StatusNotFound, problemType: observeTestProblemPrefix + "not-found",
					detail: "target main not found",
				},
				wantCode: apperr.NotFound, wantStatus: http.StatusNotFound,
				wantDetail: "target main not found",
				secrets:    []string{observeTestProblemPrefix},
			},
			{
				name: "legacy invalid request",
				err: collectTestLegacyProblem{
					status: http.StatusBadRequest, problemType: observeTestProblemPrefix + "invalid-request",
					detail: "target is not allowed",
				},
				wantCode: apperr.InvalidArgument, wantStatus: http.StatusBadRequest,
				wantDetail: "target is not allowed",
				secrets:    []string{observeTestProblemPrefix, "invalid-request"},
			},
			{
				name: "legacy dependency unavailable",
				err: collectTestLegacyProblem{
					status: http.StatusServiceUnavailable, problemType: observeTestProblemPrefix + "dependency-unavailable",
					detail: "train unavailable",
				},
				wantCode: apperr.ExternalUnavailable, wantStatus: http.StatusBadGateway,
				wantDetail: "train unavailable",
				secrets:    []string{observeTestProblemPrefix, "dependency-unavailable"},
			},
			{
				name: "legacy stopping",
				err: collectTestLegacyProblem{
					status: http.StatusServiceUnavailable, problemType: observeTestProblemPrefix + "stopping",
					detail: "service stopping",
				},
				wantCode: apperr.Stopping, wantStatus: http.StatusServiceUnavailable,
				wantDetail: "service stopping",
				secrets:    []string{observeTestProblemPrefix},
			},
			{
				name:     "apperr stopping",
				err:      apperr.New(apperr.Stopping, "train is stopping"),
				wantCode: apperr.Stopping, wantStatus: http.StatusServiceUnavailable,
				wantDetail: "train is stopping",
			},
			{
				name:     "context deadline",
				err:      context.DeadlineExceeded,
				wantCode: apperr.ExternalUnavailable, wantStatus: http.StatusBadGateway,
				wantDetail: "request timed out",
			},
			{
				name:     "context canceled",
				err:      context.Canceled,
				wantCode: apperr.ExternalUnavailable, wantStatus: http.StatusBadGateway,
				wantDetail: "request canceled",
			},
			{
				name:     "plain error redacted",
				err:      errors.New("boom Authorization: Bearer abc.def token=topsecret"),
				wantCode: apperr.Internal, wantStatus: http.StatusInternalServerError,
				secrets: []string{"abc.def", "topsecret"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				trainReader := &collectTestTrainReader{
					configFn: func(context.Context, string) (train.ConfigResponse, error) {
						return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
					},
					statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
						return train.StatusResponse{}, tc.err
					},
				}
				svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, nil, nil, now)
				result := svc.collect(context.Background(), project, target)
				if result.immediateError == nil {
					t.Fatal("immediateError = nil")
				}
				problem := assertObserveError(t, result.immediateError, tc.wantCode, tc.wantStatus)
				if tc.wantDetail != "" && result.immediateError.Detail != tc.wantDetail {
					t.Errorf("detail = %q, want %q", result.immediateError.Detail, tc.wantDetail)
				}
				secrets := append([]string{}, tc.secrets...)
				secrets = append(secrets, "abc.def", "topsecret")
				collectTestRequireNoSecrets(t, result.immediateError.Error()+"|"+problem.Detail+"|"+problem.Type, secrets...)
				if len(trainReader.reportSnapshot()) != 0 {
					t.Errorf("Report calls = %d, want 0 after Status error", len(trainReader.reportSnapshot()))
				}
				if result.failureError() != result.immediateError {
					t.Errorf("failureError = %v, want immediateError", result.failureError())
				}
			})
		}
	})

	t.Run("status_error_skipped_without_explicit_target", func(t *testing.T) {
		logger, buf := collectTestNewLogCapture()
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
			},
			statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
				return train.StatusResponse{}, collectTestLegacyProblem{
					status: http.StatusBadRequest, problemType: observeTestProblemPrefix + "invalid-request",
					detail: "target rejected",
				}
			},
		}
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, nil, logger, now)
		result := svc.collect(context.Background(), project, "")
		if result.immediateError != nil || result.targetCount != 1 || result.succeeded != 0 || !result.allFailed {
			t.Fatalf("collect result = %+v, want failed target marker", result)
		}
		failure := result.failureError()
		if failure == nil {
			t.Fatal("failureError = nil")
		}
		assertObserveError(t, failure, apperr.ExternalUnavailable, http.StatusBadGateway)
		records := collectTestLogRecords(t, buf)
		if len(records) != 1 {
			t.Fatalf("logs = %v, want one warning", records)
		}
		cause := collectTestLogString(t, records[0], "cause")
		if !strings.Contains(cause, "target rejected") {
			t.Errorf("log cause = %q, want target rejected", cause)
		}
	})
}

// TestMetricsCollectSortsAndCopiesSamples checks deterministic sample ordering
// and that samples never share mutable label maps or histogram slices with inputs.
func TestMetricsCollectSortsAndCopiesSamples(t *testing.T) {
	const project = "acme/app"
	const target = "main"
	now := time.Date(2026, 12, 14, 17, 0, 0, 0, time.UTC)

	t.Run("sorts_samples", func(t *testing.T) {
		readerHistograms := []metrics.Histogram{
			collectTestProcessHistogram(t, metricsNameTickDuration,
				metrics.Labels{"target": target, "project": project},
				collectTestFlatCounts(t, metricsNameTickDuration, 2), 0.2),
			collectTestProcessHistogram(t, metricsNameOperationDuration,
				metrics.Labels{"operation": "observe.train", "status": "201", "project": project},
				collectTestFlatCounts(t, metricsNameOperationDuration, 1), 0.1),
			collectTestProcessHistogram(t, metricsNameOperationDuration,
				metrics.Labels{"operation": "observe.train", "status": "200", "project": project},
				collectTestFlatCounts(t, metricsNameOperationDuration, 1), 0.1),
			collectTestProcessHistogram(t, metricsNameEventsWait,
				metrics.Labels{"operation": "observe.changes", "project": project},
				collectTestFlatCounts(t, metricsNameEventsWait, 1), 0.1),
			collectTestProcessHistogram(t, metricsNameGitHubRequest,
				metrics.Labels{"method": "BranchHead", "outcome": "ok", "project": project},
				collectTestFlatCounts(t, metricsNameGitHubRequest, 1), 0.1),
		}
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
			},
			statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
				return train.StatusResponse{
					Target: gotTarget,
					Segments: []train.SegmentStatus{
						{State: "accepted", AcceptedAt: now, BlockedBy: "none"},
					},
					ObservedAt: now,
				}, nil
			},
			reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{
					Target: in.Target,
					Performance: train.ReportPerformance{Histograms: []train.ReportHistogram{
						collectTestValidReportHistogram(),
					}},
				}, nil
			},
		}
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil,
			&collectTestMetricsReader{histograms: readerHistograms}, nil, now)
		result := svc.collect(context.Background(), project, "")
		if result.immediateError != nil || result.succeeded != 1 {
			t.Fatalf("collect result = %+v, want success", result)
		}
		for index := 1; index < len(result.samples); index++ {
			prev := result.samples[index-1]
			curr := result.samples[index]
			if cmp := collectTestCompareSamples(prev, curr); cmp > 0 {
				t.Errorf("samples out of order at %d: %+v then %+v", index, prev, curr)
			}
		}
		if len(result.samples) < 2 {
			t.Fatalf("samples = %d, want multiple samples", len(result.samples))
		}
		operationSamples := make([]MetricSample, 0, 2)
		for _, sample := range result.samples {
			if sample.Name == metricsNameOperationDuration {
				operationSamples = append(operationSamples, sample)
			}
		}
		if len(operationSamples) != 2 || operationSamples[0].Labels["status"] != "200" ||
			operationSamples[1].Labels["status"] != "201" {
			t.Errorf("operation samples order = %+v, want status 200 then 201", operationSamples)
		}
	})

	t.Run("copies_inputs_and_samples", func(t *testing.T) {
		readerLabels := metrics.Labels{"target": target, "project": project}
		readerHist := collectTestProcessHistogram(t, metricsNameTickDuration,
			readerLabels, collectTestFlatCounts(t, metricsNameTickDuration, 4), 0.3)
		reader := &collectTestMetricsReader{histograms: []metrics.Histogram{readerHist}}
		reportLabels := map[string]string{"result": "passed"}
		reportHist := collectTestReportHistogram(t, "devflow_check_run_duration_seconds",
			reportLabels, []uint64{0, 0, 0, 1, 2, 4, 5, 6, 6, 6, 6, 6}, 1680)
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
			},
			statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
				return train.StatusResponse{
					Target: gotTarget,
					Segments: []train.SegmentStatus{
						{State: "accepted", AcceptedAt: now, BlockedBy: "none"},
					},
					ObservedAt: now,
				}, nil
			},
			reportFn: func(context.Context, string, train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{
					Target:      target,
					Performance: train.ReportPerformance{Histograms: []train.ReportHistogram{reportHist}},
				}, nil
			},
		}
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, reader, nil, now)
		result := svc.collect(context.Background(), project, target)
		if result.immediateError != nil || result.succeeded != 1 {
			t.Fatalf("collect result = %+v, want success", result)
		}
		if len(reportLabels) != 1 {
			t.Errorf("report input labels mutated: %v", reportLabels)
		}

		processSample := collectTestRequireHistogram(t, result.samples, metricsNameTickDuration,
			collectTestLabels(project, target))
		reportSample := collectTestRequireHistogram(t, result.samples, "devflow_check_run_duration_seconds",
			collectTestLabels(project, target, "result", "passed"))
		originalProcessBounds := slices.Clone(processSample.Histogram.Bounds)
		originalProcessCounts := slices.Clone(processSample.Histogram.Counts)
		originalReportLabels := maps.Clone(reportSample.Labels)
		originalReportCounts := slices.Clone(reportSample.Histogram.Counts)

		reader.histograms[0].Labels["project"] = "mutated/project"
		reader.histograms[0].Bounds[0] = 111
		reader.histograms[0].Counts[0] = 111
		reportHist.Labels["result"] = "failed"
		reportHist.Counts[0] = 111

		afterProcess := collectTestFindSample(t, result.samples, metricsNameTickDuration,
			collectTestLabels(project, target))
		if afterProcess.Labels["project"] != project ||
			!slices.Equal(afterProcess.Histogram.Bounds, originalProcessBounds) ||
			!slices.Equal(afterProcess.Histogram.Counts, originalProcessCounts) {
			t.Errorf("process sample shares mutable input state: %+v", afterProcess)
		}
		afterReport := collectTestFindSample(t, result.samples, "devflow_check_run_duration_seconds",
			collectTestLabels(project, target, "result", "passed"))
		if !maps.Equal(afterReport.Labels, originalReportLabels) ||
			!slices.Equal(afterReport.Histogram.Counts, originalReportCounts) {
			t.Errorf("report sample shares mutable input state: %+v", afterReport)
		}

		afterProcess.Labels["project"] = "mutated/result"
		afterProcess.Histogram.Bounds[0] = 999
		afterProcess.Histogram.Counts[0] = 999
		other := collectTestFindSample(t, result.samples, metricsNameQueueDepth,
			collectTestLabels(project, target))
		if other.Labels["project"] != project {
			t.Errorf("samples share label maps: %+v", other.Labels)
		}
		stillReport := collectTestFindSample(t, result.samples, "devflow_check_run_duration_seconds",
			collectTestLabels(project, target, "result", "passed"))
		if stillReport.Labels["project"] != project || stillReport.Labels["result"] != "passed" {
			t.Errorf("samples share maps across metrics: %+v", stillReport.Labels)
		}
	})
}

func collectTestCompareSamples(a, b MetricSample) int {
	if c := strings.Compare(a.Name, b.Name); c != 0 {
		return c
	}
	return collectTestCompareLabels(a.Labels, b.Labels)
}

func collectTestCompareLabels(a, b map[string]string) int {
	aKeys := make([]string, 0, len(a))
	for key := range a {
		aKeys = append(aKeys, key)
	}
	slices.Sort(aKeys)
	bKeys := make([]string, 0, len(b))
	for key := range b {
		bKeys = append(bKeys, key)
	}
	slices.Sort(bKeys)
	for index := 0; index < len(aKeys) && index < len(bKeys); index++ {
		if c := strings.Compare(aKeys[index], bKeys[index]); c != 0 {
			return c
		}
		if c := strings.Compare(a[aKeys[index]], b[bKeys[index]]); c != 0 {
			return c
		}
	}
	switch {
	case len(aKeys) < len(bKeys):
		return -1
	case len(aKeys) > len(bKeys):
		return 1
	default:
		return 0
	}
}

// TestMetricsCollectReportGaugesAndGate checks report gauge values, the
// hasLanded gate, ratio/median clamping, sorted voided reasons, project and
// target labels, absence of observe counters and the disabled metrics gate.
func TestMetricsCollectReportGaugesAndGate(t *testing.T) {
	const project = "acme/app"
	const target = "main"
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)

	collectReport := func(t *testing.T, report train.ReportResponse) []MetricSample {
		t.Helper()
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
			},
			statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: gotTarget, ObservedAt: now}, nil
			},
			reportFn: func(context.Context, string, train.ReportRequest) (train.ReportResponse, error) {
				return report, nil
			},
		}
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, nil, nil, nil, now)
		result := svc.collect(context.Background(), project, target)
		if result.immediateError != nil || result.targetCount != 1 || result.succeeded != 1 || result.allFailed {
			t.Fatalf("collect result = %+v, want one successful target", result)
		}
		collectTestRequireValidSamples(t, result.samples)
		for _, sample := range result.samples {
			if sample.Labels["target"] != target {
				t.Errorf("sample %s target = %q, want %s", sample.Name, sample.Labels["target"], target)
			}
			if sample.Type == metrics.MetricTypeCounter || strings.HasPrefix(sample.Name, "devflow_observe_") {
				t.Errorf("unexpected counter sample: %+v", sample)
			}
		}
		return result.samples
	}

	t.Run("full_report_gauges", func(t *testing.T) {
		samples := collectReport(t, train.ReportResponse{
			Target: target,
			Landed: []train.ReportLanded{{SegmentID: 1}, {SegmentID: 2}},
			Voided: []train.ReportVoided{
				{SegmentID: 3, Reason: "timeout"},
				{SegmentID: 4, Reason: "cancelled"},
				{SegmentID: 5, Reason: "cancelled"},
			},
			Checks: train.ReportChecks{Runs: 8, Passed: 6, Failed: 1},
			Rates: train.ReportRates{
				FirstPass:               collectTestFloatPtr(0.75),
				FirstPassNumerator:      3,
				FirstPassDenominator:    4,
				MedianTimeToLandSeconds: 900,
			},
			Retries:       2,
			UrgentInserts: 1,
		})
		collectTestRequireScalar(t, samples, metricsNameFirstPassRatio, collectTestLabels(project, target), 0.75)
		collectTestRequireScalar(t, samples, metricsNameTimeToLandSeconds, collectTestLabels(project, target), 900)
		collectTestRequireScalar(t, samples, metricsNameLanded30d, collectTestLabels(project, target), 2)
		collectTestRequireScalar(t, samples, metricsNameVoided30d,
			collectTestLabels(project, target, "reason", "cancelled"), 2)
		collectTestRequireScalar(t, samples, metricsNameVoided30d,
			collectTestLabels(project, target, "reason", "timeout"), 1)
		collectTestRequireNoSample(t, samples, metricsNameVoided30d,
			collectTestLabels(project, target, "reason", "superseded"))
		for resultValue, want := range map[string]float64{"passed": 6, "failed": 1, "other": 1} {
			collectTestRequireScalar(t, samples, metricsNameCheckRuns30d,
				collectTestLabels(project, target, "result", resultValue), want)
		}
		collectTestRequireScalar(t, samples, metricsNameRetries30d, collectTestLabels(project, target), 2)
		collectTestRequireScalar(t, samples, metricsNameUrgentInserts30d, collectTestLabels(project, target), 1)

		var voidedReasons []string
		for _, sample := range samples {
			if sample.Name == metricsNameVoided30d {
				voidedReasons = append(voidedReasons, sample.Labels["reason"])
			}
		}
		if !slices.Equal(voidedReasons, []string{"cancelled", "timeout"}) {
			t.Errorf("voided sample order = %v, want [cancelled timeout]", voidedReasons)
		}
	})

	t.Run("has_landed_gate", func(t *testing.T) {
		cases := []struct {
			name       string
			landed     []train.ReportLanded
			rates      train.ReportRates
			wantGauges bool
			wantRatio  float64
			wantMedian float64
		}{
			{name: "all_zero", rates: train.ReportRates{}, wantGauges: false},
			{name: "landed_list", landed: []train.ReportLanded{{SegmentID: 1}}, wantGauges: true},
			{name: "denominator", rates: train.ReportRates{FirstPassDenominator: 1}, wantGauges: true},
			{name: "first_pass_nonzero", rates: train.ReportRates{FirstPass: collectTestFloatPtr(0.5)}, wantGauges: true, wantRatio: 0.5},
			{name: "median_nonzero", rates: train.ReportRates{MedianTimeToLandSeconds: 12}, wantGauges: true, wantMedian: 12},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				samples := collectReport(t, train.ReportResponse{
					Target: target,
					Landed: tc.landed,
					Rates:  tc.rates,
				})
				if !tc.wantGauges {
					collectTestRequireNoMetric(t, samples, metricsNameFirstPassRatio)
					collectTestRequireNoMetric(t, samples, metricsNameTimeToLandSeconds)
					return
				}
				collectTestRequireScalar(t, samples, metricsNameFirstPassRatio,
					collectTestLabels(project, target), tc.wantRatio)
				collectTestRequireScalar(t, samples, metricsNameTimeToLandSeconds,
					collectTestLabels(project, target), tc.wantMedian)
			})
		}
	})

	t.Run("normalization", func(t *testing.T) {
		samples := collectReport(t, train.ReportResponse{
			Target: target,
			Landed: []train.ReportLanded{{SegmentID: 1}},
			Checks: train.ReportChecks{Runs: 2, Passed: -3, Failed: 4},
			Rates: train.ReportRates{
				FirstPass:               collectTestFloatPtr(1.5),
				FirstPassDenominator:    2,
				MedianTimeToLandSeconds: -10,
			},
			Retries:       -1,
			UrgentInserts: -2,
		})
		collectTestRequireScalar(t, samples, metricsNameFirstPassRatio, collectTestLabels(project, target), 1)
		collectTestRequireScalar(t, samples, metricsNameTimeToLandSeconds, collectTestLabels(project, target), 0)
		collectTestRequireScalar(t, samples, metricsNameCheckRuns30d,
			collectTestLabels(project, target, "result", "passed"), 0)
		collectTestRequireScalar(t, samples, metricsNameCheckRuns30d,
			collectTestLabels(project, target, "result", "failed"), 4)
		collectTestRequireScalar(t, samples, metricsNameCheckRuns30d,
			collectTestLabels(project, target, "result", "other"), 0)
		collectTestRequireScalar(t, samples, metricsNameRetries30d, collectTestLabels(project, target), 0)
		collectTestRequireScalar(t, samples, metricsNameUrgentInserts30d, collectTestLabels(project, target), 0)

		lower := metricsReportGaugeSamples(project, target, train.ReportResponse{
			Target: target,
			Landed: []train.ReportLanded{{SegmentID: 1}},
			Rates: train.ReportRates{
				FirstPass:            collectTestFloatPtr(-0.5),
				FirstPassDenominator: 1,
			},
		})
		collectTestRequireScalar(t, lower, metricsNameFirstPassRatio, collectTestLabels(project, target), 0)
		nonNumeric := metricsReportGaugeSamples(project, target, train.ReportResponse{
			Target: target,
			Landed: []train.ReportLanded{{SegmentID: 1}},
			Rates: train.ReportRates{
				FirstPass:            collectTestFloatPtr(math.NaN()),
				FirstPassDenominator: 1,
			},
		})
		collectTestRequireScalar(t, nonNumeric, metricsNameFirstPassRatio, collectTestLabels(project, target), 0)
	})

	t.Run("metrics_gate", func(t *testing.T) {
		enabledWithoutMetrics := collectTestDefaultConfig()
		enabledWithoutMetrics.Metrics = false
		cases := []struct {
			name string
			cfg  config
		}{
			{name: "default_disabled", cfg: defaultConfig()},
			{name: "enabled_without_metrics", cfg: enabledWithoutMetrics},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				trainReader := &collectTestTrainReader{}
				svc := collectTestNewService(tc.cfg, trainReader, nil, nil, nil, now)
				recorder := metricsEndpointTestRequest(t, svc, nil, "")
				metricsEndpointTestAssertProblem(t, recorder, apperr.NotFound, http.StatusNotFound)
				if len(trainReader.configSnapshot()) != 0 || len(trainReader.statusSnapshot()) != 0 ||
					len(trainReader.reportSnapshot()) != 0 {
					t.Errorf("disabled metrics endpoint called train reader")
				}
			})
		}
	})
}

// TestMetricsCollectReportHistogramsValidated checks every report histogram
// name and label rule, catalog bounds/count/sum validation, skipped invalid
// entries with sanitized logs and preservation of valid entries in the batch.
func TestMetricsCollectReportHistogramsValidated(t *testing.T) {
	const project = "acme/app"
	const target = "main"
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	newService := func(logger *slog.Logger, histograms ...train.ReportHistogram) *metricsService {
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{Targets: []train.TargetConfig{{Name: target}}}, nil
			},
			statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: gotTarget, ObservedAt: now}, nil
			},
			reportFn: func(context.Context, string, train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{
					Target:      target,
					Performance: train.ReportPerformance{Histograms: histograms},
				}, nil
			},
		}
		return collectTestNewService(collectTestDefaultConfig(), trainReader, nil, nil, logger, now)
	}
	newValid := func(name string, labels map[string]string) train.ReportHistogram {
		return collectTestReportHistogram(t, name, labels,
			collectTestFlatCounts(t, name, 1), 1)
	}

	t.Run("valid_all_report_histograms", func(t *testing.T) {
		cases := []struct {
			name   string
			labels map[string]string
			sum    float64
		}{
			{name: "devflow_check_run_duration_seconds", labels: map[string]string{"result": "passed"}, sum: 12},
			{name: "devflow_check_duration_seconds", labels: map[string]string{"result": "failed"}, sum: 13},
			{name: "devflow_check_wait_seconds", labels: map[string]string{"kind": "urgent"}, sum: 14},
			{name: "devflow_land_wait_seconds", labels: map[string]string{}, sum: 15},
			{name: "devflow_failure_wait_seconds", labels: map[string]string{"action": "retry"}, sum: 16},
			{
				name:   "devflow_segment_duration_seconds",
				labels: map[string]string{"kind": "segment", "outcome": "landed"},
				sum:    17,
			},
			{name: "devflow_breakage_duration_seconds", labels: map[string]string{}, sum: 18},
		}
		histograms := make([]train.ReportHistogram, 0, len(cases))
		for _, tc := range cases {
			counts := collectTestFlatCounts(t, tc.name, 2)
			histograms = append(histograms, collectTestReportHistogram(t, tc.name, tc.labels, counts, tc.sum))
		}
		originalLabels := maps.Clone(histograms[0].Labels)
		logger, buf := collectTestNewLogCapture()
		svc := newService(logger, histograms...)
		result := svc.collect(context.Background(), project, target)
		if result.immediateError != nil || result.targetCount != 1 || result.succeeded != 1 || result.allFailed {
			t.Fatalf("collect result = %+v, want one successful target", result)
		}
		if records := collectTestLogRecords(t, buf); len(records) != 0 {
			t.Errorf("logs = %v, want none", records)
		}
		collectTestRequireValidSamples(t, result.samples)
		if !maps.Equal(histograms[0].Labels, originalLabels) || len(histograms[0].Labels) != 1 {
			t.Errorf("input report histogram labels mutated: %v", histograms[0].Labels)
		}
		for _, tc := range cases {
			labels := collectTestLabels(project, target)
			for key, value := range tc.labels {
				labels[key] = value
			}
			sample := collectTestRequireHistogram(t, result.samples, tc.name, labels)
			def, _ := metrics.LookupMetric(tc.name)
			if !slices.Equal(sample.Histogram.Bounds, def.Bounds) {
				t.Errorf("%s bounds = %v, want %v", tc.name, sample.Histogram.Bounds, def.Bounds)
			}
			if !slices.Equal(sample.Histogram.Counts, collectTestFlatCounts(t, tc.name, 2)) {
				t.Errorf("%s counts = %v, want flat 2", tc.name, sample.Histogram.Counts)
			}
			if sample.Histogram.Sum != tc.sum || sample.Histogram.Count != 2 {
				t.Errorf("%s sum=%v count=%d, want %v and 2", tc.name, sample.Histogram.Sum, sample.Histogram.Count, tc.sum)
			}
		}
		for _, sample := range result.samples {
			if sample.Type == metrics.MetricTypeCounter || strings.HasPrefix(sample.Name, "devflow_observe_") {
				t.Errorf("unexpected counter sample: %+v", sample)
			}
		}
	})

	invalidCases := []struct {
		name      string
		build     func() train.ReportHistogram
		causePart string
		secrets   []string
	}{
		{
			name: "unknown metric",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.Name = "devflow_unknown_histogram"
				return h
			},
			causePart: "not a report histogram metric",
		},
		{
			name: "unknown metric with bearer secret",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.Name = "unknown-Bearer abc.def"
				return h
			},
			causePart: "not a report histogram metric",
			secrets:   []string{"abc.def"},
		},
		{
			name: "gauge metric name",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.Name = metricsNameLanded30d
				h.Labels = map[string]string{}
				return h
			},
			causePart: "not a report histogram metric",
		},
		{
			name: "counter metric name",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.Name = "devflow_observe_requests_total"
				h.Labels = map[string]string{}
				return h
			},
			causePart: "not a report histogram metric",
		},
		{
			name: "process histogram name",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.Name = metricsNameOperationDuration
				h.Labels = map[string]string{"operation": "observe.train", "status": "200"}
				return h
			},
			causePart: "not a report histogram metric",
		},
		{
			name: "missing label",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.Labels = map[string]string{}
				return h
			},
			causePart: "labels do not match the catalog",
		},
		{
			name: "extra label",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.Labels = map[string]string{"result": "passed", "extra": "x"}
				return h
			},
			causePart: "labels do not match the catalog",
		},
		{
			name: "target label supplied by report",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.Labels = map[string]string{"result": "passed", "target": target}
				return h
			},
			causePart: "labels do not match the catalog",
		},
		{
			name: "invalid result enum",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.Labels = map[string]string{"result": "weird"}
				return h
			},
			causePart: "not in the catalog",
		},
		{
			name: "invalid kind enum",
			build: func() train.ReportHistogram {
				return newValid("devflow_check_wait_seconds", map[string]string{"kind": "landed"})
			},
			causePart: "not in the catalog",
		},
		{
			name: "invalid action enum",
			build: func() train.ReportHistogram {
				return newValid("devflow_failure_wait_seconds", map[string]string{"action": "pause"})
			},
			causePart: "not in the catalog",
		},
		{
			name: "invalid outcome enum",
			build: func() train.ReportHistogram {
				return newValid("devflow_segment_duration_seconds",
					map[string]string{"kind": "segment", "outcome": "passed"})
			},
			causePart: "not in the catalog",
		},
		{
			name: "wrong bounds",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.Bounds[0] = 6
				return h
			},
			causePart: "bounds do not match the catalog",
		},
		{
			name: "extra bound",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.Bounds = append(h.Bounds, 9999)
				return h
			},
			causePart: "bounds do not match the catalog",
		},
		{
			name: "wrong counts length",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.Counts = []uint64{0, 1}
				return h
			},
			causePart: "counts length does not match bounds",
		},
		{
			name: "non cumulative counts",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.Counts = collectTestFlatCounts(t, h.Name, 3)
				h.Counts[3] = 2
				h.Count = int64(h.Counts[len(h.Counts)-1])
				return h
			},
			causePart: "counts are not cumulative",
		},
		{
			name: "count mismatch",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.Count = 7
				return h
			},
			causePart: "count does not match the +Inf bucket",
		},
		{
			name: "negative count",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.Count = -1
				return h
			},
			causePart: "count does not match the +Inf bucket",
		},
		{
			name: "negative sum",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.SumSeconds = -1
				return h
			},
			causePart: "sum_seconds is invalid",
		},
		{
			name: "nan sum",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.SumSeconds = math.NaN()
				return h
			},
			causePart: "sum_seconds is invalid",
		},
		{
			name: "positive inf sum",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.SumSeconds = math.Inf(1)
				return h
			},
			causePart: "sum_seconds is invalid",
		},
		{
			name: "negative inf sum",
			build: func() train.ReportHistogram {
				h := collectTestValidReportHistogram()
				h.SumSeconds = math.Inf(-1)
				return h
			},
			causePart: "sum_seconds is invalid",
		},
	}
	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			logger, buf := collectTestNewLogCapture()
			svc := newService(logger, tc.build())
			result := svc.collect(context.Background(), project, target)
			if result.immediateError != nil || result.targetCount != 1 || result.succeeded != 1 || result.allFailed {
				t.Fatalf("collect result = %+v, want one successful target", result)
			}
			for _, sample := range result.samples {
				if sample.Type == metrics.MetricTypeHistogram {
					t.Errorf("invalid histogram emitted sample %+v", sample)
				}
			}
			records := collectTestLogRecords(t, buf)
			if len(records) != 1 || collectTestLogString(t, records[0], "msg") != metricsCollectFailedLogMessage {
				t.Fatalf("logs = %v, want one %s record", records, metricsCollectFailedLogMessage)
			}
			if collectTestLogString(t, records[0], "project") != project ||
				collectTestLogString(t, records[0], "target") != target {
				t.Errorf("log fields = %v, want project %s and target %s", records[0], project, target)
			}
			cause := collectTestLogString(t, records[0], "cause")
			if !strings.Contains(cause, "histogram[0]") || !strings.Contains(cause, tc.causePart) {
				t.Errorf("log cause = %q, want histogram[0] and %q", cause, tc.causePart)
			}
			collectTestRequireNoSecrets(t, cause, tc.secrets...)
		})
	}

	t.Run("mixed_valid_and_invalid_entries", func(t *testing.T) {
		validFirst := collectTestValidReportHistogram()
		validLast := newValid("devflow_land_wait_seconds", map[string]string{})
		invalidName := collectTestValidReportHistogram()
		invalidName.Name = "devflow_unknown_histogram"
		invalidLabel := newValid("devflow_check_wait_seconds", map[string]string{"kind": "bad"})
		logger, buf := collectTestNewLogCapture()
		svc := newService(logger, validFirst, invalidName, invalidLabel, validLast)
		result := svc.collect(context.Background(), project, target)
		if result.immediateError != nil || result.succeeded != 1 || result.allFailed {
			t.Fatalf("collect result = %+v, want success with invalid histograms skipped", result)
		}
		collectTestRequireHistogram(t, result.samples, "devflow_check_run_duration_seconds",
			collectTestLabels(project, target, "result", "passed"))
		collectTestRequireHistogram(t, result.samples, "devflow_land_wait_seconds",
			collectTestLabels(project, target))
		records := collectTestLogRecords(t, buf)
		if len(records) != 1 || collectTestLogString(t, records[0], "msg") != metricsCollectFailedLogMessage {
			t.Fatalf("logs = %v, want one %s record", records, metricsCollectFailedLogMessage)
		}
		cause := collectTestLogString(t, records[0], "cause")
		for _, part := range []string{"histogram[1]", "histogram[2]", "not a report histogram metric", "not in the catalog"} {
			if !strings.Contains(cause, part) {
				t.Errorf("log cause = %q, want %q", cause, part)
			}
		}
	})
}

// TestMetricsCollectObserveCountersFilters checks observe counter samples are
// merged and sorted with gauge/report/process samples, isolated by project,
// filtered by target with untargeted samples retained, and hidden when metrics
// are disabled.
func TestMetricsCollectObserveCountersFilters(t *testing.T) {
	const (
		projectA = "acme/app"
		projectB = "beta/repo"
	)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	newFixtures := func(t *testing.T) (*metricsService, *observeCounters) {
		t.Helper()
		trainReader := &collectTestTrainReader{
			configFn: func(_ context.Context, project string) (train.ConfigResponse, error) {
				if project != projectA && project != projectB {
					return train.ConfigResponse{}, apperr.New(apperr.UnknownProject, "project %s not registered", project)
				}
				return train.ConfigResponse{
					AllowedTargets: []string{"*"},
					Targets: []train.TargetConfig{
						{Name: "side", Source: "configured"},
						{Name: "main", Source: "configured"},
					},
				}, nil
			},
			statusFn: func(_ context.Context, _, target string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: target, ObservedAt: now}, nil
			},
			reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{Target: in.Target}, nil
			},
		}
		projects := &collectTestProjectLister{projects: []external.Project{
			{ID: 2, Name: projectB},
			{ID: 1, Name: projectA},
		}}
		counters := newObserveCounters()
		for _, project := range []string{projectA, projectB} {
			counters.addRequest(project, "observe.trains", 200)
			counters.addRequest(project, "observe.changes", 200)
			counters.addDelivered(project, "run_started")
			counters.addIncompatible(project, "main", "segment_landed")
			counters.addIncompatible(project, "side", "target_paused")
		}
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, projects, nil, nil, now, counters)
		return svc, counters
	}

	t.Run("all_projects_merged_and_sorted", func(t *testing.T) {
		svc, _ := newFixtures(t)
		result := svc.collect(context.Background(), "", "")
		if result.immediateError != nil || result.targetCount != 4 || result.succeeded != 4 {
			t.Fatalf("collect result = %+v, want four successful targets", result)
		}
		collectTestRequireValidSamples(t, result.samples)
		if !slices.IsSortedFunc(result.samples, func(a, b MetricSample) int {
			if a.Name != b.Name {
				if a.Name < b.Name {
					return -1
				}
				return 1
			}
			return metricsCompareLabels(a.Labels, b.Labels)
		}) {
			t.Errorf("collected samples are not sorted by name and labels: %+v", result.samples)
		}
		collectTestRequireScalar(t, result.samples, metricsNameQueueDepth,
			collectTestLabels(projectA, "main"), 0)
		for _, project := range []string{projectA, projectB} {
			collectTestRequireCounter(t, result.samples, metricsNameObserveRequestsTotal,
				map[string]string{"project": project, "operation": "observe.trains", "status": "200"}, 1)
			collectTestRequireCounter(t, result.samples, metricsNameObserveEventsDeliveredTotal,
				map[string]string{"project": project, "type": "run_started"}, 1)
			collectTestRequireCounter(t, result.samples, metricsNameObserveSchemaIncompatibleTotal,
				map[string]string{"project": project, "target": "main", "event_type": "segment_landed"}, 1)
			collectTestRequireCounter(t, result.samples, metricsNameObserveSchemaIncompatibleTotal,
				map[string]string{"project": project, "target": "side", "event_type": "target_paused"}, 1)
		}
	})

	t.Run("project_filter", func(t *testing.T) {
		svc, _ := newFixtures(t)
		result := svc.collect(context.Background(), projectA, "")
		if result.immediateError != nil || result.targetCount != 2 || result.succeeded != 2 {
			t.Fatalf("collect result = %+v, want two successful targets", result)
		}
		for _, sample := range result.samples {
			if sample.Labels["project"] != projectA {
				t.Errorf("project filter leaked sample: %+v", sample)
			}
		}
		collectTestRequireCounter(t, result.samples, metricsNameObserveRequestsTotal,
			map[string]string{"project": projectA, "operation": "observe.changes", "status": "200"}, 1)
		collectTestRequireNoSample(t, result.samples, metricsNameObserveRequestsTotal,
			map[string]string{"project": projectB, "operation": "observe.changes", "status": "200"})
	})

	t.Run("target_filter_retains_untargeted", func(t *testing.T) {
		svc, _ := newFixtures(t)
		result := svc.collect(context.Background(), "", "main")
		if result.immediateError != nil || result.targetCount != 2 || result.succeeded != 2 {
			t.Fatalf("collect result = %+v, want two successful targets", result)
		}
		for _, project := range []string{projectA, projectB} {
			collectTestRequireCounter(t, result.samples, metricsNameObserveRequestsTotal,
				map[string]string{"project": project, "operation": "observe.trains", "status": "200"}, 1)
			collectTestRequireCounter(t, result.samples, metricsNameObserveEventsDeliveredTotal,
				map[string]string{"project": project, "type": "run_started"}, 1)
			collectTestRequireCounter(t, result.samples, metricsNameObserveSchemaIncompatibleTotal,
				map[string]string{"project": project, "target": "main", "event_type": "segment_landed"}, 1)
			collectTestRequireNoSample(t, result.samples, metricsNameObserveSchemaIncompatibleTotal,
				map[string]string{"project": project, "target": "side", "event_type": "target_paused"})
		}
		collectTestRequireNoSample(t, result.samples, metricsNameQueueDepth,
			collectTestLabels(projectA, "side"))
	})

	t.Run("project_and_target_filter", func(t *testing.T) {
		svc, _ := newFixtures(t)
		result := svc.collect(context.Background(), projectA, "main")
		if result.immediateError != nil || result.targetCount != 1 || result.succeeded != 1 {
			t.Fatalf("collect result = %+v, want one successful target", result)
		}
		for _, sample := range result.samples {
			if sample.Labels["project"] != projectA || sample.Labels["target"] == "side" {
				t.Errorf("project/target filter leaked sample: %+v", sample)
			}
		}
		collectTestRequireCounter(t, result.samples, metricsNameObserveRequestsTotal,
			map[string]string{"project": projectA, "operation": "observe.trains", "status": "200"}, 1)
		collectTestRequireCounter(t, result.samples, metricsNameObserveSchemaIncompatibleTotal,
			map[string]string{"project": projectA, "target": "main", "event_type": "segment_landed"}, 1)
	})

	t.Run("metrics_disabled_hides_counters", func(t *testing.T) {
		svc, _ := newFixtures(t)
		for _, mutate := range []func(*config){
			func(cfg *config) { cfg.Metrics = false },
			func(cfg *config) { cfg.Enabled = false },
		} {
			cfg := collectTestDefaultConfig()
			mutate(&cfg)
			disabled := collectTestNewService(cfg, svc.train, svc.projects, nil, nil, now, svc.counters)
			result := disabled.collect(context.Background(), projectA, "")
			if result.immediateError != nil || result.succeeded != 2 {
				t.Fatalf("collect result = %+v, want success", result)
			}
			for _, sample := range result.samples {
				if sample.Type == metrics.MetricTypeCounter {
					t.Errorf("disabled metrics emitted counter sample: %+v", sample)
				}
			}
		}
	})
}
