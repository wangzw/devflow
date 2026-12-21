package observe

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/train"
)

type observeOTelTestGauge struct {
	metric.Float64ObservableGauge
	name        string
	unit        string
	description string
}

type observeOTelTestCounter struct {
	metric.Int64ObservableCounter
	name        string
	unit        string
	description string
}

type observeOTelTestRegistration struct {
	metric.Registration
	mu              sync.Mutex
	unregisterCalls int
	err             error
}

func (r *observeOTelTestRegistration) Unregister() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unregisterCalls++
	return r.err
}

func (r *observeOTelTestRegistration) calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.unregisterCalls
}

type observeOTelTestProvider struct {
	metric.MeterProvider
	mu               sync.Mutex
	meterNames       []string
	createdGauges    []*observeOTelTestGauge
	createdCounters  []*observeOTelTestCounter
	histogramCalls   int
	instrumentErrs   map[string]error
	registerCalls    int
	registerErr      error
	unregisterErr    error
	callback         metric.Callback
	registeredInstrs []metric.Observable
	registration     *observeOTelTestRegistration
}

func (p *observeOTelTestProvider) Meter(name string, _ ...metric.MeterOption) metric.Meter {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.meterNames = append(p.meterNames, name)
	return &observeOTelTestMeter{provider: p}
}

type observeOTelTestMeter struct {
	metric.Meter
	provider *observeOTelTestProvider
}

func (m *observeOTelTestMeter) Float64ObservableGauge(name string, opts ...metric.Float64ObservableGaugeOption) (metric.Float64ObservableGauge, error) {
	cfg := metric.NewFloat64ObservableGaugeConfig(opts...)
	m.provider.mu.Lock()
	defer m.provider.mu.Unlock()
	if err := m.provider.instrumentErrs[name]; err != nil {
		return nil, err
	}
	gauge := &observeOTelTestGauge{
		name:        name,
		unit:        cfg.Unit(),
		description: cfg.Description(),
	}
	m.provider.createdGauges = append(m.provider.createdGauges, gauge)
	return gauge, nil
}

func (m *observeOTelTestMeter) Int64ObservableCounter(name string, opts ...metric.Int64ObservableCounterOption) (metric.Int64ObservableCounter, error) {
	cfg := metric.NewInt64ObservableCounterConfig(opts...)
	m.provider.mu.Lock()
	defer m.provider.mu.Unlock()
	if err := m.provider.instrumentErrs[name]; err != nil {
		return nil, err
	}
	counter := &observeOTelTestCounter{
		name:        name,
		unit:        cfg.Unit(),
		description: cfg.Description(),
	}
	m.provider.createdCounters = append(m.provider.createdCounters, counter)
	return counter, nil
}

func (m *observeOTelTestMeter) Float64Histogram(string, ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	m.provider.mu.Lock()
	defer m.provider.mu.Unlock()
	m.provider.histogramCalls++
	return nil, nil
}

func (m *observeOTelTestMeter) RegisterCallback(callback metric.Callback, instruments ...metric.Observable) (metric.Registration, error) {
	p := m.provider
	p.mu.Lock()
	defer p.mu.Unlock()
	p.registerCalls++
	if p.registerErr != nil {
		return nil, p.registerErr
	}
	p.callback = callback
	p.registeredInstrs = slices.Clone(instruments)
	registration := &observeOTelTestRegistration{err: p.unregisterErr}
	p.registration = registration
	return registration, nil
}

type observeOTelTestObserved struct {
	kind       metrics.MetricType
	name       string
	floatValue float64
	intValue   int64
	labels     map[string]string
	labelKeys  []string
}

type observeOTelTestObserver struct {
	metric.Observer
	mu           sync.Mutex
	observations []observeOTelTestObserved
}

func (o *observeOTelTestObserver) ObserveFloat64(observable metric.Float64Observable, value float64, opts ...metric.ObserveOption) {
	name := ""
	if gauge, ok := observable.(*observeOTelTestGauge); ok {
		name = gauge.name
	}
	labels, keys := observeOTelTestObserveLabels(opts)
	o.mu.Lock()
	o.observations = append(o.observations, observeOTelTestObserved{
		kind:       metrics.MetricTypeGauge,
		name:       name,
		floatValue: value,
		labels:     labels,
		labelKeys:  keys,
	})
	o.mu.Unlock()
}

func (o *observeOTelTestObserver) ObserveInt64(observable metric.Int64Observable, value int64, opts ...metric.ObserveOption) {
	name := ""
	if counter, ok := observable.(*observeOTelTestCounter); ok {
		name = counter.name
	}
	labels, keys := observeOTelTestObserveLabels(opts)
	o.mu.Lock()
	o.observations = append(o.observations, observeOTelTestObserved{
		kind:      metrics.MetricTypeCounter,
		name:      name,
		intValue:  value,
		labels:    labels,
		labelKeys: keys,
	})
	o.mu.Unlock()
}

func observeOTelTestObserveLabels(opts []metric.ObserveOption) (map[string]string, []string) {
	cfg := metric.NewObserveConfig(opts)
	labels := make(map[string]string)
	keys := make([]string, 0)
	attributes := cfg.Attributes()
	for _, kv := range attributes.ToSlice() {
		key := string(kv.Key)
		keys = append(keys, key)
		labels[key] = kv.Value.AsString()
	}
	return labels, keys
}

func observeOTelTestObservations(t *testing.T, observer *observeOTelTestObserver) []observeOTelTestObserved {
	t.Helper()
	observer.mu.Lock()
	defer observer.mu.Unlock()
	return slices.Clone(observer.observations)
}

func observeOTelTestCallback(t *testing.T, provider *observeOTelTestProvider) metric.Callback {
	t.Helper()
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if provider.callback == nil {
		t.Fatal("provider has no registered callback")
	}
	return provider.callback
}

func observeOTelTestNewService(cfg config, reader trainReader, projects projectLister, metricsReader metrics.Reader, now time.Time) *metricsService {
	return collectTestNewService(cfg, reader, projects, metricsReader, nil, now)
}

// TestObserveOTelCallbackScopeAndInstrumentDefinitions checks the meter scope,
// gauge/counter instrument set, units and descriptions, callback instrument
// registration, idempotent registration and creation errors.
func TestObserveOTelCallbackScopeAndInstrumentDefinitions(t *testing.T) {
	if metrics.MeterScopeName != "devflow" {
		t.Fatalf("MeterScopeName = %q, want devflow", metrics.MeterScopeName)
	}
	svc := observeOTelTestNewService(collectTestDefaultConfig(), &collectTestTrainReader{}, nil, nil, time.Unix(0, 0).UTC())
	provider := &observeOTelTestProvider{}
	otel := newOTelMetrics(svc, provider)
	if err := otel.registerOTel(); err != nil {
		t.Fatalf("registerOTel() = %v, want nil", err)
	}
	if err := otel.registerOTel(); err != nil {
		t.Fatalf("second registerOTel() = %v, want nil", err)
	}

	provider.mu.Lock()
	meterNames := slices.Clone(provider.meterNames)
	gauges := slices.Clone(provider.createdGauges)
	counters := slices.Clone(provider.createdCounters)
	histogramCalls := provider.histogramCalls
	registerCalls := provider.registerCalls
	registeredInstrs := slices.Clone(provider.registeredInstrs)
	provider.mu.Unlock()

	if !slices.Equal(meterNames, []string{metrics.MeterScopeName}) {
		t.Errorf("meter names = %v, want [%s]", meterNames, metrics.MeterScopeName)
	}
	if registerCalls != 1 {
		t.Errorf("RegisterCallback calls = %d, want 1", registerCalls)
	}
	if histogramCalls != 0 {
		t.Errorf("Float64Histogram calls = %d, want 0", histogramCalls)
	}

	var wantGauges, wantCounters []metrics.MetricDefinition
	histogramNames := make(map[string]bool)
	for _, def := range metrics.Catalog() {
		switch def.Type {
		case metrics.MetricTypeGauge:
			wantGauges = append(wantGauges, def)
		case metrics.MetricTypeCounter:
			wantCounters = append(wantCounters, def)
		case metrics.MetricTypeHistogram:
			histogramNames[def.Name] = true
		}
	}
	if len(gauges) != len(wantGauges) {
		t.Fatalf("created %d gauges, want %d", len(gauges), len(wantGauges))
	}
	byGaugeName := make(map[string]*observeOTelTestGauge, len(gauges))
	for _, gauge := range gauges {
		if histogramNames[gauge.name] {
			t.Errorf("created observable gauge for histogram metric %s", gauge.name)
		}
		byGaugeName[gauge.name] = gauge
	}
	for _, def := range wantGauges {
		gauge := byGaugeName[def.Name]
		if gauge == nil {
			t.Errorf("missing gauge instrument %s", def.Name)
			continue
		}
		if gauge.unit != def.Unit || gauge.description != def.Help {
			t.Errorf("gauge %s unit=%q description=%q, want %q and %q", def.Name, gauge.unit, gauge.description, def.Unit, def.Help)
		}
	}
	if len(counters) != len(wantCounters) {
		t.Fatalf("created %d counters, want %d", len(counters), len(wantCounters))
	}
	byCounterName := make(map[string]*observeOTelTestCounter, len(counters))
	for _, counter := range counters {
		if histogramNames[counter.name] {
			t.Errorf("created observable counter for histogram metric %s", counter.name)
		}
		byCounterName[counter.name] = counter
	}
	for _, def := range wantCounters {
		counter := byCounterName[def.Name]
		if counter == nil {
			t.Errorf("missing counter instrument %s", def.Name)
			continue
		}
		if counter.unit != def.Unit || counter.description != def.Help {
			t.Errorf("counter %s unit=%q description=%q, want %q and %q", def.Name, counter.unit, counter.description, def.Unit, def.Help)
		}
	}
	if len(registeredInstrs) != len(wantGauges)+len(wantCounters) {
		t.Errorf("registered instruments = %d, want %d", len(registeredInstrs), len(wantGauges)+len(wantCounters))
	}
	registeredSet := make(map[any]bool, len(registeredInstrs))
	for _, instrument := range registeredInstrs {
		registeredSet[instrument] = true
	}
	for _, gauge := range gauges {
		if !registeredSet[gauge] {
			t.Errorf("gauge %s is not registered with the callback", gauge.name)
		}
	}
	for _, counter := range counters {
		if !registeredSet[counter] {
			t.Errorf("counter %s is not registered with the callback", counter.name)
		}
	}

	t.Run("instrument_error", func(t *testing.T) {
		instrumentErr := errors.New("instrument failed")
		failingProvider := &observeOTelTestProvider{instrumentErrs: map[string]error{"devflow_observe_requests_total": instrumentErr}}
		failingOtel := newOTelMetrics(svc, failingProvider)
		err := failingOtel.registerOTel()
		if !errors.Is(err, instrumentErr) {
			t.Fatalf("registerOTel() = %v, want %v", err, instrumentErr)
		}
		failingProvider.mu.Lock()
		registerCalls := failingProvider.registerCalls
		histogramCalls := failingProvider.histogramCalls
		failingProvider.mu.Unlock()
		if registerCalls != 0 {
			t.Errorf("RegisterCallback calls = %d, want 0 after instrument error", registerCalls)
		}
		if histogramCalls != 0 {
			t.Errorf("Float64Histogram calls = %d, want 0", histogramCalls)
		}
		if err := failingOtel.unregisterOTel(); err != nil {
			t.Errorf("unregisterOTel() = %v, want nil", err)
		}
	})

	t.Run("callback_error", func(t *testing.T) {
		registerErr := errors.New("callback failed")
		failingProvider := &observeOTelTestProvider{registerErr: registerErr}
		failingOtel := newOTelMetrics(svc, failingProvider)
		err := failingOtel.registerOTel()
		if !errors.Is(err, registerErr) {
			t.Fatalf("registerOTel() = %v, want %v", err, registerErr)
		}
		if err := failingOtel.unregisterOTel(); err != nil {
			t.Errorf("unregisterOTel() = %v, want nil", err)
		}
	})
}

// TestObserveOTelCallbackObservesProjectLabeledSamples checks the callback
// collects all projects, observes only gauges/counters with project labels and
// sorted attributes, skips histograms and handles collection failures.
func TestObserveOTelCallbackObservesProjectLabeledSamples(t *testing.T) {
	const (
		projectA = "acme/app"
		projectB = "beta/repo"
		target   = "main"
	)
	observedAt := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)
	reportHistogram := collectTestValidReportHistogram()
	trainReader := &collectTestTrainReader{
		configFn: func(_ context.Context, project string) (train.ConfigResponse, error) {
			return train.ConfigResponse{
				AllowedTargets: []string{"*"},
				Targets:        []train.TargetConfig{{Name: target, Source: "configured"}},
			}, nil
		},
		statusFn: func(_ context.Context, project, gotTarget string) (train.StatusResponse, error) {
			return train.StatusResponse{
				Target: gotTarget,
				Segments: []train.SegmentStatus{
					{State: "accepted", AcceptedAt: observedAt.Add(-10 * time.Second), BlockedBy: "none"},
					{State: "checking", AcceptedAt: observedAt.Add(-5 * time.Second), BlockedBy: "waiting_for_check"},
				},
				Resources: map[string]train.ResourceStatus{
					"hosted": {Available: collectTestIntPtr(3)},
				},
				ObservedAt: observedAt,
			}, nil
		},
		reportFn: func(_ context.Context, project string, in train.ReportRequest) (train.ReportResponse, error) {
			return train.ReportResponse{
				Target:      in.Target,
				Landed:      []train.ReportLanded{{SegmentID: 1}},
				Voided:      []train.ReportVoided{{SegmentID: 2, Reason: "cancelled"}},
				Checks:      train.ReportChecks{Runs: 2, Passed: 1, Failed: 1},
				Rates:       train.ReportRates{FirstPass: collectTestFloatPtr(0.5), FirstPassDenominator: 2, MedianTimeToLandSeconds: 60},
				Retries:     1,
				Performance: train.ReportPerformance{Histograms: []train.ReportHistogram{reportHistogram}},
			}, nil
		},
	}
	projects := &collectTestProjectLister{
		projects: []external.Project{
			{ID: 1, Name: projectB},
			{ID: 2, Name: projectA},
		},
	}
	metricsReader := &collectTestMetricsReader{histograms: []metrics.Histogram{
		collectTestProcessHistogram(t, metricsNameTickDuration, collectTestLabels(projectA, target), []uint64{1, 2, 3}, 0.3),
		collectTestProcessHistogram(t, metricsNameTickDuration, collectTestLabels(projectB, target), []uint64{1, 1, 1}, 0.1),
		collectTestProcessHistogram(t, metricsNameOperationDuration,
			metrics.Labels{"project": projectA, "operation": "observe.metrics", "status": "200"},
			[]uint64{1, 1}, 0.2),
	}}
	svc := observeOTelTestNewService(collectTestDefaultConfig(), trainReader, projects, metricsReader, observedAt)
	provider := &observeOTelTestProvider{}
	otel := newOTelMetrics(svc, provider)
	if err := otel.registerOTel(); err != nil {
		t.Fatalf("registerOTel() = %v, want nil", err)
	}
	callback := observeOTelTestCallback(t, provider)
	observer := &observeOTelTestObserver{}
	if err := callback(context.Background(), observer); err != nil {
		t.Fatalf("callback returned %v, want nil", err)
	}
	observations := observeOTelTestObservations(t, observer)

	expected := svc.collect(context.Background(), "", "")
	var wantSamples []MetricSample
	for _, sample := range expected.samples {
		if sample.Type == metrics.MetricTypeGauge || sample.Type == metrics.MetricTypeCounter {
			wantSamples = append(wantSamples, sample)
		}
	}
	if len(observations) != len(wantSamples) {
		t.Fatalf("observations = %d, want %d gauge/counter samples", len(observations), len(wantSamples))
	}
	seenProjects := make(map[string]bool)
	histogramNames := make(map[string]bool)
	for _, def := range metrics.Catalog() {
		if def.Type == metrics.MetricTypeHistogram {
			histogramNames[def.Name] = true
		}
	}
	for _, observation := range observations {
		if histogramNames[observation.name] {
			t.Errorf("callback observed histogram metric %s", observation.name)
		}
		if observation.labels["project"] == "" {
			t.Errorf("observation %s lacks project label: %v", observation.name, observation.labels)
		}
		seenProjects[observation.labels["project"]] = true
		if !slices.IsSorted(observation.labelKeys) {
			t.Errorf("observation %s label keys = %v, want sorted", observation.name, observation.labelKeys)
		}
	}
	for _, project := range []string{projectA, projectB} {
		if !seenProjects[project] {
			t.Errorf("observations lack project %q; projects present: %v", project, seenProjects)
		}
	}
	for _, sample := range wantSamples {
		var matches []observeOTelTestObserved
		for _, observation := range observations {
			if observation.kind == sample.Type && observation.name == sample.Name && maps.Equal(observation.labels, sample.Labels) {
				matches = append(matches, observation)
			}
		}
		if len(matches) != 1 {
			t.Errorf("observations for %s %v = %d, want 1", sample.Name, sample.Labels, len(matches))
			continue
		}
		if sample.Type == metrics.MetricTypeGauge {
			if matches[0].floatValue != sample.Value {
				t.Errorf("%s %v = %v, want %v", sample.Name, sample.Labels, matches[0].floatValue, sample.Value)
			}
		} else if matches[0].intValue != int64(sample.Value) {
			t.Errorf("%s %v = %d, want %d", sample.Name, sample.Labels, matches[0].intValue, int64(sample.Value))
		}
	}

	t.Run("immediate_error_skips_observations", func(t *testing.T) {
		failingProjects := &collectTestProjectLister{err: errors.New("list projects down")}
		failingSvc := observeOTelTestNewService(collectTestDefaultConfig(), trainReader, failingProjects, metricsReader, observedAt)
		failingProvider := &observeOTelTestProvider{}
		failingOtel := newOTelMetrics(failingSvc, failingProvider)
		if err := failingOtel.registerOTel(); err != nil {
			t.Fatalf("registerOTel() = %v, want nil", err)
		}
		failingObserver := &observeOTelTestObserver{}
		if err := observeOTelTestCallback(t, failingProvider)(context.Background(), failingObserver); err != nil {
			t.Fatalf("callback returned %v, want nil", err)
		}
		if got := observeOTelTestObservations(t, failingObserver); len(got) != 0 {
			t.Errorf("observations = %+v, want none on collect immediate error", got)
		}
	})
}

// TestObserveOTelUnregisterOnStopAndNoRegisterWhenDisabled checks disabled or
// missing-provider skips, idempotent unregister and error propagation.
func TestObserveOTelUnregisterOnStopAndNoRegisterWhenDisabled(t *testing.T) {
	t.Run("no_provider_and_disabled", func(t *testing.T) {
		svc := observeOTelTestNewService(collectTestDefaultConfig(), &collectTestTrainReader{}, nil, nil, time.Unix(0, 0).UTC())
		noProvider := newOTelMetrics(svc, nil)
		if err := noProvider.registerOTel(); err != nil {
			t.Fatalf("registerOTel() without provider = %v, want nil", err)
		}
		if err := noProvider.unregisterOTel(); err != nil {
			t.Fatalf("unregisterOTel() without provider = %v, want nil", err)
		}
		nilService := newOTelMetrics(nil, &observeOTelTestProvider{})
		if err := nilService.registerOTel(); err != nil {
			t.Fatalf("registerOTel() with nil service = %v, want nil", err)
		}
		var nilOtel *otelMetrics
		if err := nilOtel.registerOTel(); err != nil {
			t.Errorf("nil registerOTel() = %v, want nil", err)
		}
		if err := nilOtel.unregisterOTel(); err != nil {
			t.Errorf("nil unregisterOTel() = %v, want nil", err)
		}

		disabledCases := []struct {
			name   string
			mutate func(*config)
		}{
			{name: "metrics_false", mutate: func(cfg *config) { cfg.Metrics = false }},
			{name: "enabled_false", mutate: func(cfg *config) { cfg.Enabled = false }},
		}
		for _, tc := range disabledCases {
			t.Run(tc.name, func(t *testing.T) {
				cfg := collectTestDefaultConfig()
				tc.mutate(&cfg)
				disabledSvc := observeOTelTestNewService(cfg, &collectTestTrainReader{}, nil, nil, time.Unix(0, 0).UTC())
				provider := &observeOTelTestProvider{}
				otel := newOTelMetrics(disabledSvc, provider)
				if err := otel.registerOTel(); err != nil {
					t.Fatalf("registerOTel() = %v, want nil", err)
				}
				if err := otel.unregisterOTel(); err != nil {
					t.Fatalf("unregisterOTel() = %v, want nil", err)
				}
				provider.mu.Lock()
				meterNames := slices.Clone(provider.meterNames)
				registerCalls := provider.registerCalls
				provider.mu.Unlock()
				if len(meterNames) != 0 || registerCalls != 0 {
					t.Errorf("disabled metrics registered OTel: meters=%v registerCalls=%d", meterNames, registerCalls)
				}
			})
		}
	})

	t.Run("idempotent_unregister_and_error", func(t *testing.T) {
		svc := observeOTelTestNewService(collectTestDefaultConfig(), &collectTestTrainReader{}, nil, nil, time.Unix(0, 0).UTC())
		provider := &observeOTelTestProvider{}
		otel := newOTelMetrics(svc, provider)
		if err := otel.registerOTel(); err != nil {
			t.Fatalf("registerOTel() = %v, want nil", err)
		}
		provider.mu.Lock()
		registration := provider.registration
		provider.mu.Unlock()
		if err := otel.unregisterOTel(); err != nil {
			t.Fatalf("unregisterOTel() = %v, want nil", err)
		}
		if err := otel.unregisterOTel(); err != nil {
			t.Fatalf("second unregisterOTel() = %v, want nil", err)
		}
		if registration == nil || registration.calls() != 1 {
			t.Errorf("registration = %v, want one Unregister call", registration)
		}

		unregisterErr := errors.New("unregister failed")
		failingProvider := &observeOTelTestProvider{unregisterErr: unregisterErr}
		failingOtel := newOTelMetrics(svc, failingProvider)
		if err := failingOtel.registerOTel(); err != nil {
			t.Fatalf("registerOTel() = %v, want nil", err)
		}
		if err := failingOtel.unregisterOTel(); !errors.Is(err, unregisterErr) {
			t.Errorf("unregisterOTel() = %v, want %v", err, unregisterErr)
		}
		if err := failingOtel.unregisterOTel(); err != nil {
			t.Errorf("second unregisterOTel() = %v, want nil", err)
		}
	})
}

// TestObserveOTelReportGaugesProjectAndTarget checks that the OTel callback
// observes report gauges with project and target attributes under the devflow
// scope, skips report histograms and observe counter samples, keeps sorted
// attributes, and stays disabled when metrics are off.
func TestObserveOTelReportGaugesProjectAndTarget(t *testing.T) {
	const (
		projectA   = "acme/app"
		projectB   = "beta/repo"
		targetMain = "main"
		targetSide = "side"
	)
	observedAt := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reportHistogram := collectTestValidReportHistogram()
	trainReader := &collectTestTrainReader{
		configFn: func(_ context.Context, project string) (train.ConfigResponse, error) {
			targets := []train.TargetConfig{{Name: targetMain, Source: "configured"}}
			if project == projectA {
				targets = append(targets, train.TargetConfig{Name: targetSide, Source: "configured"})
			}
			return train.ConfigResponse{AllowedTargets: []string{"*"}, Targets: targets}, nil
		},
		statusFn: func(_ context.Context, _, target string) (train.StatusResponse, error) {
			return train.StatusResponse{Target: target, ObservedAt: observedAt}, nil
		},
		reportFn: func(_ context.Context, project string, in train.ReportRequest) (train.ReportResponse, error) {
			switch {
			case project == projectA && in.Target == targetMain:
				return train.ReportResponse{
					Target:        in.Target,
					Landed:        []train.ReportLanded{{SegmentID: 1}, {SegmentID: 2}},
					Voided:        []train.ReportVoided{{SegmentID: 3, Reason: "superseded"}},
					Checks:        train.ReportChecks{Runs: 3, Passed: 2, Failed: 1},
					Rates:         train.ReportRates{FirstPass: collectTestFloatPtr(0.5), FirstPassDenominator: 2, MedianTimeToLandSeconds: 45},
					Retries:       2,
					UrgentInserts: 1,
					Performance:   train.ReportPerformance{Histograms: []train.ReportHistogram{reportHistogram}},
				}, nil
			case project == projectA && in.Target == targetSide:
				return train.ReportResponse{Target: in.Target}, nil
			default:
				return train.ReportResponse{
					Target:      in.Target,
					Landed:      []train.ReportLanded{{SegmentID: 4}},
					Rates:       train.ReportRates{FirstPass: collectTestFloatPtr(1), FirstPassDenominator: 1, MedianTimeToLandSeconds: 15},
					Performance: train.ReportPerformance{Histograms: []train.ReportHistogram{reportHistogram}},
				}, nil
			}
		},
	}
	projects := &collectTestProjectLister{projects: []external.Project{
		{ID: 1, Name: projectB},
		{ID: 2, Name: projectA},
	}}
	svc := observeOTelTestNewService(collectTestDefaultConfig(), trainReader, projects, nil, observedAt)
	provider := &observeOTelTestProvider{}
	otel := newOTelMetrics(svc, provider)
	if err := otel.registerOTel(); err != nil {
		t.Fatalf("registerOTel() = %v, want nil", err)
	}

	var wantGaugeCount, wantCounterCount int
	histogramNames := make(map[string]bool)
	for _, def := range metrics.Catalog() {
		switch def.Type {
		case metrics.MetricTypeGauge:
			wantGaugeCount++
		case metrics.MetricTypeCounter:
			wantCounterCount++
		case metrics.MetricTypeHistogram:
			histogramNames[def.Name] = true
		}
	}
	provider.mu.Lock()
	meterNames := slices.Clone(provider.meterNames)
	createdGauges := slices.Clone(provider.createdGauges)
	histogramCalls := provider.histogramCalls
	registerCalls := provider.registerCalls
	registeredInstrs := len(provider.registeredInstrs)
	provider.mu.Unlock()
	if !slices.Equal(meterNames, []string{metrics.MeterScopeName}) {
		t.Errorf("meter names = %v, want [%s]", meterNames, metrics.MeterScopeName)
	}
	if histogramCalls != 0 {
		t.Errorf("Float64Histogram calls = %d, want 0", histogramCalls)
	}
	if registerCalls != 1 || registeredInstrs != wantGaugeCount+wantCounterCount {
		t.Errorf("register calls = %d, registered instruments = %d, want 1 and %d",
			registerCalls, registeredInstrs, wantGaugeCount+wantCounterCount)
	}
	createdGaugeNames := make(map[string]bool, len(createdGauges))
	for _, gauge := range createdGauges {
		createdGaugeNames[gauge.name] = true
	}
	for _, name := range []string{
		metricsNameFirstPassRatio, metricsNameTimeToLandSeconds, metricsNameLanded30d,
		metricsNameVoided30d, metricsNameCheckRuns30d, metricsNameRetries30d, metricsNameUrgentInserts30d,
	} {
		if !createdGaugeNames[name] {
			t.Errorf("missing report gauge instrument %s", name)
		}
	}

	callback := observeOTelTestCallback(t, provider)
	observer := &observeOTelTestObserver{}
	if err := callback(context.Background(), observer); err != nil {
		t.Fatalf("callback returned %v, want nil", err)
	}
	observations := observeOTelTestObservations(t, observer)

	expected := svc.collect(context.Background(), "", "")
	var wantSamples []MetricSample
	for _, sample := range expected.samples {
		if sample.Type == metrics.MetricTypeGauge || sample.Type == metrics.MetricTypeCounter {
			wantSamples = append(wantSamples, sample)
		}
	}
	if len(observations) != len(wantSamples) {
		t.Fatalf("observations = %d, want %d gauge/counter samples", len(observations), len(wantSamples))
	}
	for _, observation := range observations {
		if observation.kind != metrics.MetricTypeGauge {
			t.Errorf("unexpected non-gauge observation: %+v", observation)
		}
		if histogramNames[observation.name] {
			t.Errorf("callback observed histogram metric %s", observation.name)
		}
		if strings.HasPrefix(observation.name, "devflow_observe_") {
			t.Errorf("callback observed phase-3 counter metric %s", observation.name)
		}
		if observation.labels["project"] == "" || observation.labels["target"] == "" {
			t.Errorf("observation %s lacks project or target label: %v", observation.name, observation.labels)
		}
		if !slices.IsSorted(observation.labelKeys) {
			t.Errorf("observation %s label keys = %v, want sorted", observation.name, observation.labelKeys)
		}
	}

	findObservation := func(name string, labels map[string]string) []observeOTelTestObserved {
		var matches []observeOTelTestObserved
		for _, observation := range observations {
			if observation.name == name && maps.Equal(observation.labels, labels) {
				matches = append(matches, observation)
			}
		}
		return matches
	}
	wantReport := []struct {
		name   string
		labels map[string]string
		value  float64
	}{
		{metricsNameFirstPassRatio, collectTestLabels(projectA, targetMain), 0.5},
		{metricsNameTimeToLandSeconds, collectTestLabels(projectA, targetMain), 45},
		{metricsNameLanded30d, collectTestLabels(projectA, targetMain), 2},
		{metricsNameVoided30d, collectTestLabels(projectA, targetMain, "reason", "superseded"), 1},
		{metricsNameCheckRuns30d, collectTestLabels(projectA, targetMain, "result", "passed"), 2},
		{metricsNameCheckRuns30d, collectTestLabels(projectA, targetMain, "result", "failed"), 1},
		{metricsNameCheckRuns30d, collectTestLabels(projectA, targetMain, "result", "other"), 0},
		{metricsNameRetries30d, collectTestLabels(projectA, targetMain), 2},
		{metricsNameUrgentInserts30d, collectTestLabels(projectA, targetMain), 1},
		{metricsNameLanded30d, collectTestLabels(projectA, targetSide), 0},
		{metricsNameFirstPassRatio, collectTestLabels(projectB, targetMain), 1},
		{metricsNameTimeToLandSeconds, collectTestLabels(projectB, targetMain), 15},
	}
	for _, want := range wantReport {
		matches := findObservation(want.name, want.labels)
		if len(matches) != 1 {
			t.Errorf("observations for %s %v = %d, want 1", want.name, want.labels, len(matches))
			continue
		}
		if matches[0].floatValue != want.value {
			t.Errorf("%s %v = %v, want %v", want.name, want.labels, matches[0].floatValue, want.value)
		}
	}
	for _, name := range []string{metricsNameFirstPassRatio, metricsNameTimeToLandSeconds} {
		if matches := findObservation(name, collectTestLabels(projectA, targetSide)); len(matches) != 0 {
			t.Errorf("hasLanded=false target observed %s: %+v", name, matches)
		}
	}

	t.Run("metrics_disabled", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(*config)
		}{
			{name: "metrics_false", mutate: func(cfg *config) { cfg.Metrics = false }},
			{name: "enabled_false", mutate: func(cfg *config) { cfg.Enabled = false }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cfg := collectTestDefaultConfig()
				tc.mutate(&cfg)
				disabledSvc := observeOTelTestNewService(cfg, trainReader, projects, nil, observedAt)
				disabledProvider := &observeOTelTestProvider{}
				disabledOtel := newOTelMetrics(disabledSvc, disabledProvider)
				if err := disabledOtel.registerOTel(); err != nil {
					t.Fatalf("registerOTel() = %v, want nil", err)
				}
				disabledProvider.mu.Lock()
				meterNames := slices.Clone(disabledProvider.meterNames)
				registerCalls := disabledProvider.registerCalls
				histogramCalls := disabledProvider.histogramCalls
				disabledProvider.mu.Unlock()
				if len(meterNames) != 0 || registerCalls != 0 || histogramCalls != 0 {
					t.Errorf("disabled metrics registered OTel: meters=%v registerCalls=%d histogramCalls=%d",
						meterNames, registerCalls, histogramCalls)
				}
			})
		}
	})
}

// TestObserveOTelObserveCountersProjectAttributes checks counter samples are
// observed as Int64 observable counters with sorted project-labeled attributes
// under the devflow scope, with disabled and missing-provider paths unchanged.
func TestObserveOTelObserveCountersProjectAttributes(t *testing.T) {
	const (
		project = "acme/app"
		target  = "main"
	)
	observedAt := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	trainReader := &collectTestTrainReader{
		configFn: func(context.Context, string) (train.ConfigResponse, error) {
			return train.ConfigResponse{
				AllowedTargets: []string{"*"},
				Targets:        []train.TargetConfig{{Name: target, Source: "configured"}},
			}, nil
		},
		statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
			return train.StatusResponse{Target: gotTarget, ObservedAt: observedAt}, nil
		},
		reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
			return train.ReportResponse{Target: in.Target}, nil
		},
	}
	projects := &collectTestProjectLister{projects: []external.Project{{ID: 1, Name: project}}}
	counters := newObserveCounters()
	counters.addRequest(project, "observe.changes", 200)
	counters.addDelivered(project, "run_started")
	counters.addIncompatible(project, target, "segment_landed")
	svc := collectTestNewService(collectTestDefaultConfig(), trainReader, projects, nil, nil, observedAt, counters)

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
	counterNames := map[string]int64{
		metricsNameObserveRequestsTotal:           1,
		metricsNameObserveEventsDeliveredTotal:    1,
		metricsNameObserveSchemaIncompatibleTotal: 1,
	}
	for _, observation := range observeOTelTestObservations(t, observer) {
		want, ok := counterNames[observation.name]
		if !ok {
			continue
		}
		if observation.kind != metrics.MetricTypeCounter {
			t.Errorf("%s kind = %q, want counter", observation.name, observation.kind)
		}
		if observation.intValue != want {
			t.Errorf("%s value = %d, want %d", observation.name, observation.intValue, want)
		}
		if observation.labels["project"] != project {
			t.Errorf("%s labels = %v, want project %s", observation.name, observation.labels, project)
		}
		if !slices.IsSorted(observation.labelKeys) {
			t.Errorf("%s label keys = %v, want sorted", observation.name, observation.labelKeys)
		}
		delete(counterNames, observation.name)
	}
	if len(counterNames) != 0 {
		t.Errorf("missing counter observations: %v", counterNames)
	}

	disabledCfg := collectTestDefaultConfig()
	disabledCfg.Metrics = false
	disabledSvc := collectTestNewService(disabledCfg, trainReader, projects, nil, nil, observedAt, counters)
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
	noProvider := newOTelMetrics(svc, nil)
	if err := noProvider.registerOTel(); err != nil {
		t.Fatalf("no-provider registerOTel() = %v", err)
	}
	if err := noProvider.unregisterOTel(); err != nil {
		t.Fatalf("no-provider unregisterOTel() = %v", err)
	}
}
