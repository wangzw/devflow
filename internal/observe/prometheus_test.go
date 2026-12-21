package observe

import (
	"bytes"
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/train"
)

func promTestDefinition(t *testing.T, name string) metrics.MetricDefinition {
	t.Helper()
	def, ok := metrics.LookupMetric(name)
	if !ok {
		t.Fatalf("catalog lacks %s", name)
	}
	return def
}

// TestRenderPrometheusMetricFamiliesHelpAndType checks empty rendering, family
// sorting, catalog HELP/TYPE lines, duplicate series replacement, unknown metric
// skipping and HELP escaping.
func TestRenderPrometheusMetricFamiliesHelpAndType(t *testing.T) {
	for _, samples := range [][]MetricSample{nil, {}} {
		if got := renderPrometheus(samples); len(got) != 0 {
			t.Errorf("renderPrometheus(%v) = %q, want empty", samples, got)
		}
	}

	landed := promTestDefinition(t, "devflow_landed_30d")
	openSegments := promTestDefinition(t, "devflow_open_segments")
	queueDepth := promTestDefinition(t, "devflow_queue_depth")

	samples := []MetricSample{
		{Name: "devflow_queue_depth", Type: metrics.MetricTypeGauge, Labels: map[string]string{"project": "acme/app", "target": "main"}, Value: 0},
		{Name: "devflow_open_segments", Type: metrics.MetricTypeGauge, Labels: map[string]string{"project": "acme/app", "target": "main", "state": "passed"}, Value: 2},
		{Name: "devflow_landed_30d", Type: metrics.MetricTypeGauge, Labels: map[string]string{"project": "acme/app", "target": "main"}, Value: 42},
		{Name: "devflow_open_segments", Type: metrics.MetricTypeGauge, Labels: map[string]string{"project": "acme/app", "target": "main", "state": "accepted"}, Value: 1},
		{Name: "devflow_unknown_metric", Type: metrics.MetricTypeGauge, Labels: map[string]string{"project": "acme/app"}, Value: 9},
		{Name: "devflow_queue_depth", Type: metrics.MetricTypeGauge, Labels: map[string]string{"project": "acme/app", "target": "main"}, Value: 3},
		{Name: "devflow_queue_depth", Type: metrics.MetricTypeGauge, Labels: map[string]string{"project": "acme/app", "target": "main"}, Value: 7},
	}
	want := "# HELP devflow_landed_30d " + landed.Help + "\n" +
		"# TYPE devflow_landed_30d gauge\n" +
		"devflow_landed_30d{project=\"acme/app\",target=\"main\"} 42\n" +
		"# HELP devflow_open_segments " + openSegments.Help + "\n" +
		"# TYPE devflow_open_segments gauge\n" +
		"devflow_open_segments{project=\"acme/app\",state=\"accepted\",target=\"main\"} 1\n" +
		"devflow_open_segments{project=\"acme/app\",state=\"passed\",target=\"main\"} 2\n" +
		"# HELP devflow_queue_depth " + queueDepth.Help + "\n" +
		"# TYPE devflow_queue_depth gauge\n" +
		"devflow_queue_depth{project=\"acme/app\",target=\"main\"} 7\n"
	if got := string(renderPrometheus(samples)); got != want {
		t.Errorf("renderPrometheus output mismatch\n--- got ---\n%s--- want ---\n%s", got, want)
	} else if strings.Contains(got, "devflow_unknown_metric") {
		t.Errorf("output contains unknown metric:\n%s", got)
	}

	lookup := func(name string) (metrics.MetricDefinition, bool) {
		if name == "test_help_metric" {
			return metrics.MetricDefinition{
				Name: name,
				Type: metrics.MetricTypeGauge,
				Help: "line1\\path\nline2 \"quoted\"",
			}, true
		}
		return metrics.MetricDefinition{}, false
	}
	helpSamples := []MetricSample{
		{Name: "test_help_metric", Type: metrics.MetricTypeGauge, Labels: map[string]string{"project": "acme/app"}, Value: 1},
	}
	wantHelp := `# HELP test_help_metric line1\\path\nline2 "quoted"
# TYPE test_help_metric gauge
test_help_metric{project="acme/app"} 1
`
	if got := string(renderPrometheusWithLookup(helpSamples, lookup)); got != wantHelp {
		t.Errorf("HELP escaping output mismatch\n--- got ---\n%s--- want ---\n%s", got, wantHelp)
	}
}

// TestRenderPrometheusHistogramBucketsSumCount checks bucket sorting, float
// bound formatting, cumulative +Inf count, sum/count lines, series ordering,
// duplicate replacement and missing histogram skipping.
func TestRenderPrometheusHistogramBucketsSumCount(t *testing.T) {
	t.Run("buckets_and_totals", func(t *testing.T) {
		def := promTestDefinition(t, "devflow_check_wait_seconds")
		samples := []MetricSample{{
			Name:   def.Name,
			Type:   metrics.MetricTypeHistogram,
			Labels: map[string]string{"project": "acme/app", "target": "main", "kind": "urgent"},
			Histogram: &HistogramSample{
				Bounds: []float64{5, 1, 15},
				Counts: []uint64{2, 1, 3, 4},
				Sum:    12.5,
				Count:  4,
			},
		}}
		want := "# HELP " + def.Name + " " + def.Help + "\n" +
			"# TYPE " + def.Name + " histogram\n" +
			def.Name + "_bucket{kind=\"urgent\",project=\"acme/app\",target=\"main\",le=\"1\"} 1\n" +
			def.Name + "_bucket{kind=\"urgent\",project=\"acme/app\",target=\"main\",le=\"5\"} 2\n" +
			def.Name + "_bucket{kind=\"urgent\",project=\"acme/app\",target=\"main\",le=\"15\"} 3\n" +
			def.Name + "_bucket{kind=\"urgent\",project=\"acme/app\",target=\"main\",le=\"+Inf\"} 4\n" +
			def.Name + "_sum{kind=\"urgent\",project=\"acme/app\",target=\"main\"} 12.5\n" +
			def.Name + "_count{kind=\"urgent\",project=\"acme/app\",target=\"main\"} 4\n"
		if got := string(renderPrometheus(samples)); got != want {
			t.Errorf("histogram output mismatch\n--- got ---\n%s--- want ---\n%s", got, want)
		}

		floatDef := promTestDefinition(t, "devflow_land_wait_seconds")
		floatSamples := []MetricSample{{
			Name:   floatDef.Name,
			Type:   metrics.MetricTypeHistogram,
			Labels: map[string]string{"project": "acme/app", "target": "main"},
			Histogram: &HistogramSample{
				Bounds: []float64{0.005, 0.5, 5},
				Counts: []uint64{1, 2, 3, 4},
				Sum:    0.5,
				Count:  4,
			},
		}}
		wantFloat := "# HELP " + floatDef.Name + " " + floatDef.Help + "\n" +
			"# TYPE " + floatDef.Name + " histogram\n" +
			floatDef.Name + "_bucket{project=\"acme/app\",target=\"main\",le=\"0.005\"} 1\n" +
			floatDef.Name + "_bucket{project=\"acme/app\",target=\"main\",le=\"0.5\"} 2\n" +
			floatDef.Name + "_bucket{project=\"acme/app\",target=\"main\",le=\"5\"} 3\n" +
			floatDef.Name + "_bucket{project=\"acme/app\",target=\"main\",le=\"+Inf\"} 4\n" +
			floatDef.Name + "_sum{project=\"acme/app\",target=\"main\"} 0.5\n" +
			floatDef.Name + "_count{project=\"acme/app\",target=\"main\"} 4\n"
		if got := string(renderPrometheus(floatSamples)); got != wantFloat {
			t.Errorf("histogram float bound output mismatch\n--- got ---\n%s--- want ---\n%s", got, wantFloat)
		}
	})

	t.Run("series_order_dedup_and_missing", func(t *testing.T) {
		def := promTestDefinition(t, "devflow_land_wait_seconds")
		samples := []MetricSample{
			{
				Name:   def.Name,
				Type:   metrics.MetricTypeHistogram,
				Labels: map[string]string{"project": "acme/app", "target": "b"},
				Histogram: &HistogramSample{
					Bounds: []float64{1, 5}, Counts: []uint64{1, 1, 2}, Sum: 6, Count: 2,
				},
			},
			{
				Name:   def.Name,
				Type:   metrics.MetricTypeHistogram,
				Labels: map[string]string{"project": "acme/app", "target": "a"},
				Histogram: &HistogramSample{
					Bounds: []float64{1, 5}, Counts: []uint64{1, 1, 1}, Sum: 9, Count: 1,
				},
			},
			{
				Name:   def.Name,
				Type:   metrics.MetricTypeHistogram,
				Labels: map[string]string{"project": "acme/app", "target": "a"},
				Histogram: &HistogramSample{
					Bounds: []float64{1, 5}, Counts: []uint64{0, 1, 2}, Sum: 3, Count: 2,
				},
			},
			{Name: "devflow_tick_duration_seconds", Type: metrics.MetricTypeHistogram, Labels: map[string]string{"project": "acme/app", "target": "main"}},
		}
		want := "# HELP " + def.Name + " " + def.Help + "\n" +
			"# TYPE " + def.Name + " histogram\n" +
			def.Name + "_bucket{project=\"acme/app\",target=\"a\",le=\"1\"} 0\n" +
			def.Name + "_bucket{project=\"acme/app\",target=\"a\",le=\"5\"} 1\n" +
			def.Name + "_bucket{project=\"acme/app\",target=\"a\",le=\"+Inf\"} 2\n" +
			def.Name + "_sum{project=\"acme/app\",target=\"a\"} 3\n" +
			def.Name + "_count{project=\"acme/app\",target=\"a\"} 2\n" +
			def.Name + "_bucket{project=\"acme/app\",target=\"b\",le=\"1\"} 1\n" +
			def.Name + "_bucket{project=\"acme/app\",target=\"b\",le=\"5\"} 1\n" +
			def.Name + "_bucket{project=\"acme/app\",target=\"b\",le=\"+Inf\"} 2\n" +
			def.Name + "_sum{project=\"acme/app\",target=\"b\"} 6\n" +
			def.Name + "_count{project=\"acme/app\",target=\"b\"} 2\n"
		got := string(renderPrometheus(samples))
		if got != want {
			t.Errorf("histogram ordering output mismatch\n--- got ---\n%s--- want ---\n%s", got, want)
		}
		if strings.Contains(got, "devflow_tick_duration_seconds") {
			t.Errorf("missing histogram rendered a family:\n%s", got)
		}
	})
}

// TestRenderPrometheusLabelEscapingSortingAndProject checks sorted label names,
// value escaping, empty values, project filtering and brace-free empty labels.
func TestRenderPrometheusLabelEscapingSortingAndProject(t *testing.T) {
	def := promTestDefinition(t, "devflow_queue_depth")
	samples := []MetricSample{
		{
			Name: def.Name,
			Type: metrics.MetricTypeGauge,
			Labels: map[string]string{
				"target":  "a\\b\"c\nd",
				"project": "acme/app",
				"alpha":   "v",
			},
			Value: 1,
		},
		{
			Name:   def.Name,
			Type:   metrics.MetricTypeGauge,
			Labels: map[string]string{"target": "missing"},
			Value:  2,
		},
		{
			Name:   def.Name,
			Type:   metrics.MetricTypeGauge,
			Labels: map[string]string{"project": "invalid", "target": "invalid"},
			Value:  3,
		},
		{
			Name:   def.Name,
			Type:   metrics.MetricTypeGauge,
			Labels: map[string]string{"project": "acme/app", "target": ""},
			Value:  0,
		},
	}
	want := "# HELP " + def.Name + " " + def.Help + "\n" +
		"# TYPE " + def.Name + " gauge\n" +
		def.Name + "{alpha=\"v\",project=\"acme/app\",target=\"a\\\\b\\\"c\\nd\"} 1\n" +
		def.Name + "{project=\"acme/app\",target=\"\"} 0\n"
	if got := string(renderPrometheus(samples)); got != want {
		t.Errorf("label output mismatch\n--- got ---\n%s--- want ---\n%s", got, want)
	}

	var buf bytes.Buffer
	promWriteSample(&buf, "no_labels_metric", nil, "1")
	promWriteSample(&buf, "empty_label_metric", []promLabelPair{{name: "k", value: ""}}, "2")
	if got, want := buf.String(), "no_labels_metric 1\nempty_label_metric{k=\"\"} 2\n"; got != want {
		t.Errorf("promWriteSample output = %q, want %q", got, want)
	}
}

// TestRenderPrometheusFloatFormatting checks integer, decimal, scientific and
// non-finite float formatting.
func TestRenderPrometheusFloatFormatting(t *testing.T) {
	cases := []struct {
		value float64
		want  string
	}{
		{value: 0, want: "0"},
		{value: math.Copysign(0, -1), want: "0"},
		{value: 1, want: "1"},
		{value: 42, want: "42"},
		{value: -7, want: "-7"},
		{value: 1765000000, want: "1765000000"},
		{value: 1.5, want: "1.5"},
		{value: 0.005, want: "0.005"},
		{value: 0.1, want: "0.1"},
		{value: 1.0 / 3.0, want: "0.3333333333333333"},
		{value: 12.5, want: "12.5"},
		{value: math.Inf(1), want: "+Inf"},
		{value: math.Inf(-1), want: "-Inf"},
		{value: math.NaN(), want: "NaN"},
	}
	for _, tc := range cases {
		got := promFormatFloat(tc.value)
		if got != tc.want {
			t.Errorf("promFormatFloat(%v) = %q, want %q", tc.value, got, tc.want)
		}
		if math.IsNaN(tc.value) || math.IsInf(tc.value, 0) {
			continue
		}
		parsed, err := strconv.ParseFloat(got, 64)
		if err != nil {
			t.Errorf("promFormatFloat(%v) = %q does not parse: %v", tc.value, got, err)
			continue
		}
		if parsed != tc.value {
			t.Errorf("promFormatFloat(%v) = %q round-trips to %v", tc.value, got, parsed)
		}
		if tc.value == math.Trunc(tc.value) && strings.Contains(got, ".") {
			t.Errorf("promFormatFloat(%v) = %q contains a decimal point", tc.value, got)
		}
	}
}

// TestObserveMetricsCounterPrometheusAndOTel checks the three observe counters
// render as Prometheus counter families with escaping and sorted samples, and
// are observed through OTel with project-bearing sorted attributes under the
// devflow scope.
func TestObserveMetricsCounterPrometheusAndOTel(t *testing.T) {
	const (
		project    = "acme/app"
		target     = "main"
		eventType  = "future\"v2\\type"
		observedAt = "2026-12-21T12:00:00Z"
	)
	now, err := time.Parse(time.RFC3339, observedAt)
	if err != nil {
		t.Fatalf("parse observedAt: %v", err)
	}

	newCounters := func() *observeCounters {
		counters := newObserveCounters()
		counters.addRequest(project, "observe.trains", 200)
		counters.addRequest(project, "observe.trains", 200)
		counters.addDelivered(project, "segment_landed")
		counters.addIncompatible(project, target, eventType)
		return counters
	}

	t.Run("prometheus", func(t *testing.T) {
		if got := renderPrometheus(newObserveCounters().samples()); len(got) != 0 {
			t.Errorf("empty counters rendered %q, want empty", got)
		}
		samples := newCounters().samples()
		countersTestRequireValid(t, samples)
		requestsDef := promTestDefinition(t, metricsNameObserveRequestsTotal)
		deliveredDef := promTestDefinition(t, metricsNameObserveEventsDeliveredTotal)
		incompatibleDef := promTestDefinition(t, metricsNameObserveSchemaIncompatibleTotal)
		want := "# HELP " + deliveredDef.Name + " " + deliveredDef.Help + "\n" +
			"# TYPE " + deliveredDef.Name + " counter\n" +
			deliveredDef.Name + `{project="acme/app",type="segment_landed"} 1` + "\n" +
			"# HELP " + requestsDef.Name + " " + requestsDef.Help + "\n" +
			"# TYPE " + requestsDef.Name + " counter\n" +
			requestsDef.Name + `{operation="observe.trains",project="acme/app",status="200"} 2` + "\n" +
			"# HELP " + incompatibleDef.Name + " " + incompatibleDef.Help + "\n" +
			"# TYPE " + incompatibleDef.Name + " counter\n" +
			incompatibleDef.Name + `{event_type="future\"v2\\type",project="acme/app",target="main"} 1` + "\n"
		if got := string(renderPrometheus(samples)); got != want {
			t.Errorf("counter Prometheus output mismatch\n--- got ---\n%s--- want ---\n%s", got, want)
		}
	})

	t.Run("otel", func(t *testing.T) {
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{
					AllowedTargets: []string{"*"},
					Targets:        []train.TargetConfig{{Name: target, Source: "configured"}},
				}, nil
			},
			statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: gotTarget, ObservedAt: now}, nil
			},
			reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{Target: in.Target}, nil
			},
		}
		projects := &collectTestProjectLister{projects: []external.Project{{ID: 1, Name: project}}}
		counters := newCounters()
		svc := collectTestNewService(collectTestDefaultConfig(), trainReader, projects, nil, nil, now, counters)
		provider := &observeOTelTestProvider{}
		otel := newOTelMetrics(svc, provider)
		if err := otel.registerOTel(); err != nil {
			t.Fatalf("registerOTel() = %v", err)
		}
		provider.mu.Lock()
		meterNames := slices.Clone(provider.meterNames)
		provider.mu.Unlock()
		if !slices.Equal(meterNames, []string{metrics.MeterScopeName}) {
			t.Errorf("meter names = %v, want [%s]", meterNames, metrics.MeterScopeName)
		}

		observer := &observeOTelTestObserver{}
		if err := observeOTelTestCallback(t, provider)(context.Background(), observer); err != nil {
			t.Fatalf("callback() = %v", err)
		}
		observations := observeOTelTestObservations(t, observer)
		type wantedObservation struct {
			name   string
			labels map[string]string
			value  int64
		}
		want := []wantedObservation{
			{
				name:   metricsNameObserveEventsDeliveredTotal,
				labels: map[string]string{"project": project, "type": "segment_landed"},
				value:  1,
			},
			{
				name:   metricsNameObserveRequestsTotal,
				labels: map[string]string{"project": project, "operation": "observe.trains", "status": "200"},
				value:  2,
			},
			{
				name:   metricsNameObserveSchemaIncompatibleTotal,
				labels: map[string]string{"project": project, "target": target, "event_type": eventType},
				value:  1,
			},
		}
		seenCounters := 0
		for _, observation := range observations {
			if strings.HasPrefix(observation.name, "devflow_observe_") {
				seenCounters++
			}
		}
		if seenCounters != len(want) {
			t.Errorf("counter observations = %d, want %d", seenCounters, len(want))
		}
		for _, wanted := range want {
			var matches []observeOTelTestObserved
			for _, observation := range observations {
				if observation.name == wanted.name && observation.kind == metrics.MetricTypeCounter &&
					mapsEqualLabels(observation.labels, wanted.labels) {
					matches = append(matches, observation)
				}
			}
			if len(matches) != 1 {
				t.Errorf("observations for %s %v = %d, want 1", wanted.name, wanted.labels, len(matches))
				continue
			}
			if matches[0].intValue != wanted.value {
				t.Errorf("%s %v = %d, want %d", wanted.name, wanted.labels, matches[0].intValue, wanted.value)
			}
			if matches[0].labels["project"] != project {
				t.Errorf("%s lacks project label: %v", wanted.name, matches[0].labels)
			}
			if !slices.IsSorted(matches[0].labelKeys) {
				t.Errorf("%s label keys = %v, want sorted", wanted.name, matches[0].labelKeys)
			}
		}

		disabledCfg := collectTestDefaultConfig()
		disabledCfg.Metrics = false
		disabledSvc := collectTestNewService(disabledCfg, trainReader, projects, nil, nil, now, counters)
		disabledProvider := &observeOTelTestProvider{}
		disabledOtel := newOTelMetrics(disabledSvc, disabledProvider)
		if err := disabledOtel.registerOTel(); err != nil {
			t.Fatalf("disabled registerOTel() = %v", err)
		}
		disabledProvider.mu.Lock()
		disabledMeters := len(disabledProvider.meterNames)
		disabledRegisters := disabledProvider.registerCalls
		disabledProvider.mu.Unlock()
		if disabledMeters != 0 || disabledRegisters != 0 {
			t.Errorf("disabled metrics registered OTel: meters=%d register=%d", disabledMeters, disabledRegisters)
		}
	})
}

func mapsEqualLabels(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}
