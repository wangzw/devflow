package observe

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/train"
)

const (
	metricsNameOpenSegments       = "devflow_open_segments"
	metricsNameQueueDepth         = "devflow_queue_depth"
	metricsNameBlockedSegments    = "devflow_blocked_segments"
	metricsNameTargetBroken       = "devflow_target_broken"
	metricsNameTargetPaused       = "devflow_target_paused"
	metricsNameOldestSegmentAge   = "devflow_oldest_segment_age_seconds"
	metricsNameResourcesAvailable = "devflow_resources_available"
	metricsNameFirstPassRatio     = "devflow_first_pass_ratio" //nolint:gosec // G101: catalog metric name, not a credential.
	metricsNameTimeToLandSeconds  = "devflow_time_to_land_seconds"
	metricsNameLastObserved       = "devflow_last_observed_timestamp_seconds"
	metricsNameLanded30d          = "devflow_landed_30d"
	metricsNameVoided30d          = "devflow_voided_30d"
	metricsNameCheckRuns30d       = "devflow_check_runs_30d"
	metricsNameRetries30d         = "devflow_retries_30d"
	metricsNameUrgentInserts30d   = "devflow_urgent_inserts_30d"

	metricsNameOperationDuration = "devflow_operation_duration_seconds"
	metricsNameEventsWait        = "devflow_events_wait_seconds"
	metricsNameGitHubRequest     = "devflow_github_request_duration_seconds"
	metricsNameTickDuration      = "devflow_tick_duration_seconds"

	metricsNameNotificationDelivery = "devflow_notification_delivery_seconds"

	metricsReportHistogramLimit    = "1000"
	metricsCollectFailedLogMessage = "observe.metrics_collect_failed"
)

// MetricSample is one collected metric sample with its catalog type and labels.
type MetricSample struct {
	Name      string
	Type      metrics.MetricType
	Labels    map[string]string
	Value     float64
	Histogram *HistogramSample
}

// HistogramSample is the cumulative histogram state carried by a metric sample.
type HistogramSample struct {
	Bounds []float64
	Counts []uint64
	Sum    float64
	Count  uint64
}

type timeoutContextFunc func(context.Context, time.Duration) (context.Context, context.CancelFunc)

func realTimeoutContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, timeout)
}

type metricsService struct {
	cfg            config
	train          trainReader
	projects       projectLister
	reader         metrics.Reader
	counters       *observeCounters
	logger         *slog.Logger
	now            func() time.Time
	timeoutContext timeoutContextFunc
}

func newMetricsService(cfg config, train trainReader, projects projectLister,
	reader metrics.Reader, logger *slog.Logger, now func() time.Time,
	counters *observeCounters,
) *metricsService {
	if cfg.MetricsTimeout <= 0 {
		cfg.MetricsTimeout = defaultMetricsTimeout
	}
	if now == nil {
		now = clock.Real().Now
	}
	return &metricsService{
		cfg:            cfg,
		train:          train,
		projects:       projects,
		reader:         reader,
		counters:       counters,
		logger:         logger,
		now:            now,
		timeoutContext: realTimeoutContext,
	}
}

func (s *metricsService) dispatchContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := s.timeoutContext
	if timeout == nil {
		timeout = realTimeoutContext
	}
	return timeout(ctx, s.cfg.MetricsTimeout)
}

func (s *metricsService) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return clock.Real().Now()
}

type metricsCollectionResult struct {
	samples        []MetricSample
	targetCount    int
	succeeded      int
	immediateError *apperr.Error
	allFailed      bool
}

func (r metricsCollectionResult) failureError() *apperr.Error {
	if r.immediateError != nil {
		return r.immediateError
	}
	if r.allFailed || (r.targetCount > 0 && r.succeeded == 0) {
		return errExternalUnavailable("metrics collection failed for all targets")
	}
	return nil
}

type metricsProjectTargets struct {
	project string
	targets []string
}

func (s *metricsService) collect(ctx context.Context, projectFilter, targetFilter string) (result metricsCollectionResult) {
	defer func() {
		result.samples = metricsFilterSamplesByProject(
			metricsFilterSamplesByTarget(result.samples, targetFilter),
			projectFilter,
		)
		metricsSortSamples(result.samples)
		if result.immediateError == nil && result.targetCount > 0 && result.succeeded == 0 {
			result.allFailed = true
		}
	}()
	if s == nil {
		result.immediateError = errInternal(errors.New("observe: metrics service is nil"))
		return result
	}
	now := s.currentTime()
	explicitProject := projectFilter != ""
	var projectNames []string
	if explicitProject {
		if !metrics.ValidProject(projectFilter) {
			result.immediateError = errInvalidArgument("project must be owner/repo")
			return result
		}
		projectNames = []string{projectFilter}
	} else {
		listed, listErr := s.listProjectNames(ctx)
		if listErr != nil {
			result.immediateError = listErr
			return result
		}
		if len(listed) == 0 {
			return result
		}
		projectNames = listed
	}
	if s.train == nil {
		result.immediateError = errExternalUnavailable("train dependency is unavailable")
		return result
	}

	plans := make([]metricsProjectTargets, 0, len(projectNames))
	for _, project := range projectNames {
		cfgResp, mapErr, readErr := readMetricsWithTimeout(s, ctx, mapResolveError,
			func(callCtx context.Context) (train.ConfigResponse, error) {
				return s.train.Config(callCtx, project)
			})
		if mapErr != nil {
			if explicitProject {
				result.immediateError = mapErr
				return result
			}
			s.logCollectFailed(ctx, project, targetFilter, metricsFailureCause(readErr, mapErr))
			continue
		}
		targets := make([]string, 0, len(cfgResp.Targets))
		for _, target := range cfgResp.Targets {
			targets = append(targets, target.Name)
		}
		slices.Sort(targets)
		targets = slices.Compact(targets)
		if targetFilter != "" {
			if !slices.Contains(targets, targetFilter) {
				targetErr := metricsTargetFilterError(cfgResp.AllowedTargets, targetFilter)
				if explicitProject {
					result.immediateError = targetErr
					return result
				}
				s.logCollectFailed(ctx, project, targetFilter, targetErr)
				continue
			}
			targets = []string{targetFilter}
		}
		if len(targets) == 0 {
			continue
		}
		plans = append(plans, metricsProjectTargets{project: project, targets: targets})
		result.targetCount += len(targets)
	}
	if result.targetCount == 0 {
		return result
	}
	if s.counters != nil && s.cfg.Enabled && s.cfg.Metrics {
		for _, sample := range s.counters.samples() {
			result.samples = append(result.samples, MetricSample{
				Name:   sample.Name,
				Type:   sample.Type,
				Labels: maps.Clone(sample.Labels),
				Value:  sample.Value,
			})
		}
	}
	result.samples = append(result.samples, s.processHistogramSamples(ctx, projectFilter, targetFilter)...)

	explicitTarget := targetFilter != ""
	for _, plan := range plans {
		for _, target := range plan.targets {
			status, mapErr, readErr := readMetricsWithTimeout(s, ctx, mapReadError,
				func(callCtx context.Context) (train.StatusResponse, error) {
					status, _, err := s.train.StatusWithCursor(callCtx, plan.project, target)
					return status, err
				})
			if mapErr != nil {
				if explicitTarget {
					result.immediateError = mapErr
					return result
				}
				s.logCollectFailed(ctx, plan.project, target, metricsFailureCause(readErr, mapErr))
				continue
			}
			// Leave Since empty so train.Report applies its default 30-day
			// window at one timestamp instead of comparing a precomputed bound
			// against a later clock read.
			reportReq := train.ReportRequest{
				Target: target,
				Limit:  metricsReportHistogramLimit,
			}
			report, mapErr, readErr := readMetricsWithTimeout(s, ctx, mapReadError,
				func(callCtx context.Context) (train.ReportResponse, error) {
					return s.train.Report(callCtx, plan.project, reportReq)
				})
			if mapErr != nil {
				s.logCollectFailed(ctx, plan.project, target, metricsFailureCause(readErr, mapErr))
				continue
			}
			result.succeeded++
			for _, sample := range metricsStatusGaugeSamples(plan.project, target, status, now) {
				result.samples = s.appendScalarSample(ctx, result.samples, sample)
			}
			for _, sample := range metricsReportGaugeSamples(plan.project, target, report) {
				result.samples = s.appendScalarSample(ctx, result.samples, sample)
			}
			histogramSamples, histogramErr := metricsReportHistogramSamples(plan.project, target, report.Performance.Histograms)
			if histogramErr != nil {
				s.logCollectFailed(ctx, plan.project, target, histogramErr)
			}
			result.samples = append(result.samples, histogramSamples...)
		}
	}
	return result
}

func readMetricsWithTimeout[T any](s *metricsService, ctx context.Context,
	mapper func(error) *apperr.Error, read func(context.Context) (T, error),
) (T, *apperr.Error, error) {
	callCtx, cancel := s.dispatchContext(ctx)
	defer cancel()
	value, err := read(callCtx)
	if err != nil {
		return value, mapCallError(callCtx, err, mapper), err
	}
	return value, nil, nil
}

func metricsFailureCause(readErr error, mapped *apperr.Error) error {
	if readErr != nil {
		return readErr
	}
	return mapped
}

func (s *metricsService) listProjectNames(ctx context.Context) ([]string, *apperr.Error) {
	if s.projects == nil {
		return nil, errExternalUnavailable("listing registered projects is unavailable")
	}
	listed, err := s.projects.List(ctx)
	if err != nil {
		mapped := mapCallError(ctx, err, mapReadError)
		if mapped == nil || mapped.Code != apperr.ExternalUnavailable {
			return nil, errExternalUnavailable("listing registered projects is unavailable")
		}
		return nil, mapped
	}
	names := make([]string, 0, len(listed))
	for _, project := range listed {
		names = append(names, project.Name)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

func metricsTargetAllowed(patterns []string, target string) bool {
	for _, pattern := range patterns {
		if pattern == "*" {
			return true
		}
		if matched, err := path.Match(pattern, target); err == nil && matched {
			return true
		}
	}
	return false
}

func metricsTargetFilterError(allowedPatterns []string, target string) *apperr.Error {
	if metricsTargetAllowed(allowedPatterns, target) {
		return errNotFound("target is not registered")
	}
	return errInvalidArgument("target is not allowed")
}

func (s *metricsService) appendScalarSample(ctx context.Context, samples []MetricSample, sample MetricSample) []MetricSample {
	if sample.Histogram != nil || !metricsScalarSampleValid(sample) {
		s.logCollectFailed(ctx, sample.Labels["project"], sample.Labels["target"],
			fmt.Errorf("metric %q has invalid labels or type", sample.Name))
		return samples
	}
	return append(samples, sample)
}

func metricsScalarSampleValid(sample MetricSample) bool {
	def, ok := metrics.LookupMetric(sample.Name)
	if !ok || def.Type != sample.Type {
		return false
	}
	if def.Type != metrics.MetricTypeGauge && def.Type != metrics.MetricTypeCounter {
		return false
	}
	return metrics.ValidLabels(def, sample.Labels)
}

func (s *metricsService) logCollectFailed(ctx context.Context, project, target string, err error) {
	if err == nil {
		return
	}
	logger := s.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Warn(metricsCollectFailedLogMessage,
		"project", sanitizedValue(project),
		"target", sanitizedValue(target),
		"cause", causeText(err),
	)
}

func metricEnumValues(metricName, labelName string) []string {
	def, ok := metrics.LookupMetric(metricName)
	if !ok {
		return nil
	}
	for _, label := range def.Labels {
		if label.Name == labelName {
			return label.Values
		}
	}
	return nil
}

func metricsStatusGaugeSamples(project, target string, status train.StatusResponse, now time.Time) []MetricSample {
	states := metricEnumValues(metricsNameOpenSegments, "state")
	blockedReasons := metricEnumValues(metricsNameBlockedSegments, "reason")
	stateSet := make(map[string]struct{}, len(states))
	for _, state := range states {
		stateSet[state] = struct{}{}
	}
	blockedSet := make(map[string]struct{}, len(blockedReasons))
	for _, reason := range blockedReasons {
		blockedSet[reason] = struct{}{}
	}

	stateCounts := make(map[string]int, len(states))
	oldestAge := make(map[string]int64, len(states))
	blockedCounts := make(map[string]int, len(blockedReasons))
	for _, segment := range status.Segments {
		if _, ok := stateSet[segment.State]; ok {
			stateCounts[segment.State]++
			age := int64(now.Sub(segment.AcceptedAt) / time.Second)
			if age < 0 {
				age = 0
			}
			if current, seen := oldestAge[segment.State]; !seen || age > current {
				oldestAge[segment.State] = age
			}
		}
		if _, ok := blockedSet[segment.BlockedBy]; ok {
			blockedCounts[segment.BlockedBy]++
		}
	}

	samples := make([]MetricSample, 0, len(states)*2+len(blockedReasons)+8)
	for _, state := range states {
		samples = append(samples, MetricSample{
			Name:   metricsNameOpenSegments,
			Type:   metrics.MetricTypeGauge,
			Labels: map[string]string{"project": project, "target": target, "state": state},
			Value:  float64(stateCounts[state]),
		})
	}
	samples = append(samples, MetricSample{
		Name:   metricsNameQueueDepth,
		Type:   metrics.MetricTypeGauge,
		Labels: map[string]string{"project": project, "target": target},
		Value:  float64(len(status.Segments)),
	})
	for _, reason := range blockedReasons {
		samples = append(samples, MetricSample{
			Name:   metricsNameBlockedSegments,
			Type:   metrics.MetricTypeGauge,
			Labels: map[string]string{"project": project, "target": target, "reason": reason},
			Value:  float64(blockedCounts[reason]),
		})
	}
	broken := 0.0
	if status.Broken != nil {
		broken = 1
	}
	samples = append(samples, MetricSample{
		Name:   metricsNameTargetBroken,
		Type:   metrics.MetricTypeGauge,
		Labels: map[string]string{"project": project, "target": target},
		Value:  broken,
	})
	paused := 0.0
	if status.Paused.Paused {
		paused = 1
	}
	samples = append(samples, MetricSample{
		Name:   metricsNameTargetPaused,
		Type:   metrics.MetricTypeGauge,
		Labels: map[string]string{"project": project, "target": target},
		Value:  paused,
	})
	for _, state := range states {
		samples = append(samples, MetricSample{
			Name:   metricsNameOldestSegmentAge,
			Type:   metrics.MetricTypeGauge,
			Labels: map[string]string{"project": project, "target": target, "state": state},
			Value:  float64(oldestAge[state]),
		})
	}
	if len(status.Resources) > 0 {
		pools := make([]string, 0, len(status.Resources))
		for pool := range status.Resources {
			pools = append(pools, pool)
		}
		slices.Sort(pools)
		for _, pool := range pools {
			resource := status.Resources[pool]
			if resource.Available == nil {
				continue
			}
			available := *resource.Available
			if available < 0 {
				available = 0
			}
			samples = append(samples, MetricSample{
				Name:   metricsNameResourcesAvailable,
				Type:   metrics.MetricTypeGauge,
				Labels: map[string]string{"project": project, "target": target, "pool": pool},
				Value:  float64(available),
			})
		}
	}
	samples = append(samples, MetricSample{
		Name:   metricsNameLastObserved,
		Type:   metrics.MetricTypeGauge,
		Labels: map[string]string{"project": project, "target": target},
		Value:  float64(status.ObservedAt.Unix()),
	})
	return samples
}

func metricsReportGaugeSamples(project, target string, report train.ReportResponse) []MetricSample {
	var samples []MetricSample
	firstPass := 0.0
	if report.Rates.FirstPass != nil {
		firstPass = *report.Rates.FirstPass
	}
	hasLanded := len(report.Landed) > 0 || report.Rates.FirstPassDenominator > 0 ||
		firstPass != 0 || report.Rates.MedianTimeToLandSeconds != 0
	if hasLanded {
		samples = append(samples, MetricSample{
			Name:   metricsNameFirstPassRatio,
			Type:   metrics.MetricTypeGauge,
			Labels: map[string]string{"project": project, "target": target},
			Value:  metricsClampRatio(firstPass),
		})
		median := report.Rates.MedianTimeToLandSeconds
		if median < 0 {
			median = 0
		}
		samples = append(samples, MetricSample{
			Name:   metricsNameTimeToLandSeconds,
			Type:   metrics.MetricTypeGauge,
			Labels: map[string]string{"project": project, "target": target},
			Value:  float64(median),
		})
	}
	samples = append(samples, MetricSample{
		Name:   metricsNameLanded30d,
		Type:   metrics.MetricTypeGauge,
		Labels: map[string]string{"project": project, "target": target},
		Value:  float64(len(report.Landed)),
	})

	voidedCounts := make(map[string]int)
	for _, voided := range report.Voided {
		voidedCounts[voided.Reason]++
	}
	voidedReasons := make([]string, 0, len(voidedCounts))
	for reason := range voidedCounts {
		voidedReasons = append(voidedReasons, reason)
	}
	slices.Sort(voidedReasons)
	for _, reason := range voidedReasons {
		value := voidedCounts[reason]
		if value < 0 {
			value = 0
		}
		samples = append(samples, MetricSample{
			Name:   metricsNameVoided30d,
			Type:   metrics.MetricTypeGauge,
			Labels: map[string]string{"project": project, "target": target, "reason": reason},
			Value:  float64(value),
		})
	}

	runs := metricsNonNegative(report.Checks.Runs)
	passed := metricsNonNegative(report.Checks.Passed)
	failed := metricsNonNegative(report.Checks.Failed)
	other := runs - passed - failed
	if other < 0 {
		other = 0
	}
	checkValues := map[string]int{
		"passed": passed,
		"failed": failed,
		"other":  other,
	}
	for _, result := range metricEnumValues(metricsNameCheckRuns30d, "result") {
		samples = append(samples, MetricSample{
			Name:   metricsNameCheckRuns30d,
			Type:   metrics.MetricTypeGauge,
			Labels: map[string]string{"project": project, "target": target, "result": result},
			Value:  float64(checkValues[result]),
		})
	}
	samples = append(samples, MetricSample{
		Name:   metricsNameRetries30d,
		Type:   metrics.MetricTypeGauge,
		Labels: map[string]string{"project": project, "target": target},
		Value:  float64(metricsNonNegative(report.Retries)),
	})
	samples = append(samples, MetricSample{
		Name:   metricsNameUrgentInserts30d,
		Type:   metrics.MetricTypeGauge,
		Labels: map[string]string{"project": project, "target": target},
		Value:  float64(metricsNonNegative(report.UrgentInserts)),
	})
	return samples
}

func metricsNonNegative(value int) int {
	if value < 0 {
		return 0
	}
	return value
}

func metricsClampRatio(value float64) float64 {
	if math.IsNaN(value) || value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

func metricsReportHistogramSamples(project, target string, histograms []train.ReportHistogram) ([]MetricSample, error) {
	samples := make([]MetricSample, 0, len(histograms))
	var failures []error
	for index, histogram := range histograms {
		sample, err := metricsValidateReportHistogram(project, target, histogram)
		if err != nil {
			failures = append(failures, fmt.Errorf("histogram[%d] %q: %w", index, histogram.Name, err))
			continue
		}
		samples = append(samples, sample)
	}
	return samples, errors.Join(failures...)
}

func metricsValidateReportHistogram(project, target string, histogram train.ReportHistogram) (MetricSample, error) {
	def, ok := metrics.LookupMetric(histogram.Name)
	if !ok || def.Type != metrics.MetricTypeHistogram || metricsIsProcessHistogram(histogram.Name) {
		return MetricSample{}, errors.New("not a report histogram metric")
	}
	expectedLabels := make(map[string]struct{}, len(def.Labels))
	for _, label := range def.Labels {
		if label.Name == "target" || label.Name == "project" {
			continue
		}
		expectedLabels[label.Name] = struct{}{}
	}
	if len(histogram.Labels) != len(expectedLabels) {
		return MetricSample{}, errors.New("labels do not match the catalog")
	}
	labels := make(map[string]string, len(histogram.Labels)+2)
	for key, value := range histogram.Labels {
		if _, ok := expectedLabels[key]; !ok {
			return MetricSample{}, fmt.Errorf("unexpected label %q", key)
		}
		labels[key] = value
	}
	for _, label := range def.Labels {
		if label.Name == "target" || label.Name == "project" {
			continue
		}
		value, present := labels[label.Name]
		if !present {
			return MetricSample{}, fmt.Errorf("missing label %q", label.Name)
		}
		switch label.Kind {
		case metrics.LabelKindEnum:
			if !slices.Contains(label.Values, value) {
				return MetricSample{}, fmt.Errorf("label %q value %q is not in the catalog", label.Name, value)
			}
		case metrics.LabelKindAny:
			if strings.TrimSpace(value) == "" {
				return MetricSample{}, fmt.Errorf("label %q is empty", label.Name)
			}
		}
	}
	labels["target"] = target
	labels["project"] = project
	if !metrics.ValidLabels(def, labels) {
		return MetricSample{}, errors.New("labels do not match the catalog")
	}
	if len(histogram.Bounds) != len(def.Bounds) || !slices.Equal(histogram.Bounds, def.Bounds) {
		return MetricSample{}, errors.New("bounds do not match the catalog")
	}
	if len(histogram.Counts) != len(def.Bounds)+1 {
		return MetricSample{}, errors.New("counts length does not match bounds")
	}
	for index := 1; index < len(histogram.Counts); index++ {
		if histogram.Counts[index] < histogram.Counts[index-1] {
			return MetricSample{}, errors.New("counts are not cumulative")
		}
	}
	if histogram.Count < 0 || uint64(histogram.Count) != histogram.Counts[len(histogram.Counts)-1] {
		return MetricSample{}, errors.New("count does not match the +Inf bucket")
	}
	if metricsInvalidHistogramSum(histogram.SumSeconds) {
		return MetricSample{}, errors.New("sum_seconds is invalid")
	}
	return MetricSample{
		Name:   histogram.Name,
		Type:   metrics.MetricTypeHistogram,
		Labels: labels,
		Histogram: &HistogramSample{
			Bounds: slices.Clone(def.Bounds),
			Counts: slices.Clone(histogram.Counts),
			Sum:    histogram.SumSeconds,
			Count:  uint64(histogram.Count),
		},
	}, nil
}

func metricsInvalidHistogramSum(value float64) bool {
	return math.IsNaN(value) || math.IsInf(value, 0) || value < 0
}

func (s *metricsService) processHistogramSamples(ctx context.Context, projectFilter, targetFilter string) []MetricSample {
	if s.reader == nil {
		return nil
	}
	histograms := s.reader.Histograms()
	samples := make([]MetricSample, 0, len(histograms))
	for _, histogram := range histograms {
		if !metricsIsProcessHistogram(histogram.Name) {
			continue
		}
		def, ok := metrics.LookupMetric(histogram.Name)
		if !ok || def.Type != metrics.MetricTypeHistogram {
			continue
		}
		labels := make(map[string]string, len(histogram.Labels))
		for key, value := range histogram.Labels {
			labels[key] = value
		}
		project := labels["project"]
		target := labels["target"]
		if projectFilter != "" && project != projectFilter {
			continue
		}
		if targetFilter != "" {
			if labelTarget, hasTarget := labels["target"]; hasTarget && labelTarget != targetFilter {
				continue
			}
		}
		if err := metricsValidateProcessHistogram(def, labels, histogram); err != nil {
			s.logCollectFailed(ctx, project, target, fmt.Errorf("histogram %q: %w", histogram.Name, err))
			continue
		}
		samples = append(samples, MetricSample{
			Name:   histogram.Name,
			Type:   metrics.MetricTypeHistogram,
			Labels: labels,
			Histogram: &HistogramSample{
				Bounds: slices.Clone(histogram.Bounds),
				Counts: slices.Clone(histogram.Counts),
				Sum:    histogram.Sum,
				Count:  histogram.Count,
			},
		})
	}
	return samples
}

func metricsValidateProcessHistogram(def metrics.MetricDefinition, labels map[string]string, histogram metrics.Histogram) error {
	if !metrics.ValidLabels(def, labels) {
		return errors.New("labels do not match the catalog")
	}
	if len(histogram.Counts) != len(histogram.Bounds)+1 {
		return errors.New("counts length does not match bounds")
	}
	for index := 1; index < len(histogram.Counts); index++ {
		if histogram.Counts[index] < histogram.Counts[index-1] {
			return errors.New("counts are not cumulative")
		}
	}
	if histogram.Count != histogram.Counts[len(histogram.Counts)-1] {
		return errors.New("count does not match the +Inf bucket")
	}
	if metricsInvalidHistogramSum(histogram.Sum) {
		return errors.New("sum is invalid")
	}
	return nil
}

func metricsIsProcessHistogram(name string) bool {
	switch name {
	case metricsNameOperationDuration, metricsNameEventsWait, metricsNameGitHubRequest,
		metricsNameTickDuration, metricsNameNotificationDelivery:
		return true
	default:
		return false
	}
}

func metricsFilterSamplesByTarget(samples []MetricSample, target string) []MetricSample {
	if target == "" {
		return samples
	}
	filtered := make([]MetricSample, 0, len(samples))
	for _, sample := range samples {
		sampleTarget, hasTarget := sample.Labels["target"]
		if hasTarget && sampleTarget != target {
			continue
		}
		filtered = append(filtered, sample)
	}
	return filtered
}

func metricsFilterSamplesByProject(samples []MetricSample, project string) []MetricSample {
	if project == "" {
		return samples
	}
	filtered := make([]MetricSample, 0, len(samples))
	for _, sample := range samples {
		if sample.Labels["project"] == project {
			filtered = append(filtered, sample)
		}
	}
	return filtered
}

func metricsSortSamples(samples []MetricSample) {
	slices.SortStableFunc(samples, func(a, b MetricSample) int {
		if c := cmp.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return metricsCompareLabels(a.Labels, b.Labels)
	})
}

func metricsCompareLabels(a, b map[string]string) int {
	aKeys := sortedMetricsLabelKeys(a)
	bKeys := sortedMetricsLabelKeys(b)
	for index := 0; index < len(aKeys) && index < len(bKeys); index++ {
		if c := cmp.Compare(aKeys[index], bKeys[index]); c != 0 {
			return c
		}
		if c := cmp.Compare(a[aKeys[index]], b[bKeys[index]]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(aKeys), len(bKeys))
}

func sortedMetricsLabelKeys(labels map[string]string) []string {
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
