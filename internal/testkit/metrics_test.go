package testkit

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vislake/speed/pkg/observability"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/metrics"
)

func enableHarnessObserveMetrics(c *host.Config) {
	c.Observe.Enabled = true
	c.Observe.Metrics = true
}

func recordHarnessTick(recorder metrics.Recorder, project string, seconds float64) {
	recorder.RecordHistogram("devflow_tick_duration_seconds", metrics.Labels{
		"target":  "main",
		"project": project,
	}, seconds)
}

func collectHarnessReader(t *testing.T, reader *sdkmetric.ManualReader) metricdata.ResourceMetrics {
	t.Helper()
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		t.Fatalf("collect OTel metrics: %v", err)
	}
	return collected
}

func findHarnessOTelHistogram(t *testing.T, collected metricdata.ResourceMetrics, name string) (metricdata.Histogram[float64], bool) {
	t.Helper()
	for _, scope := range collected.ScopeMetrics {
		for _, item := range scope.Metrics {
			if item.Name != name {
				continue
			}
			if scope.Scope.Name != metrics.MeterScopeName {
				t.Errorf("metric %s scope = %q, want %q", name, scope.Scope.Name, metrics.MeterScopeName)
			}
			hist, ok := item.Data.(metricdata.Histogram[float64])
			if !ok {
				t.Fatalf("metric %s data type = %T, want float64 histogram", name, item.Data)
			}
			return hist, true
		}
	}
	return metricdata.Histogram[float64]{}, false
}

func harnessOTelAttributes(t *testing.T, set attribute.Set) map[string]string {
	t.Helper()
	out := make(map[string]string, set.Len())
	for _, kv := range set.ToSlice() {
		out[string(kv.Key)] = kv.Value.AsString()
	}
	return out
}

func assertHarnessTickHistogram(t *testing.T, collected metricdata.ResourceMetrics, wantProject string, wantCount uint64, wantSum float64) {
	t.Helper()
	hist, ok := findHarnessOTelHistogram(t, collected, "devflow_tick_duration_seconds")
	if !ok {
		t.Fatalf("collected metrics lack devflow_tick_duration_seconds: %+v", collected)
	}
	if len(hist.DataPoints) != 1 {
		t.Fatalf("devflow_tick_duration_seconds data points = %d, want 1", len(hist.DataPoints))
	}
	point := hist.DataPoints[0]
	if point.Count != wantCount || point.Sum != wantSum {
		t.Errorf("tick data point count=%d sum=%v, want count=%d sum=%v", point.Count, point.Sum, wantCount, wantSum)
	}
	wantAttrs := map[string]string{"target": "main", "project": wantProject}
	if got := harnessOTelAttributes(t, point.Attributes); !maps.Equal(got, wantAttrs) {
		t.Errorf("tick attributes = %v, want %v", got, wantAttrs)
	}
}

type metricsCaptureSample struct {
	name    string
	labels  metrics.Labels
	seconds float64
}

type metricsCaptureRecorder struct {
	mu      sync.Mutex
	samples []metricsCaptureSample
}

func (r *metricsCaptureRecorder) RecordHistogram(name string, labels metrics.Labels, seconds float64) {
	cloned := make(metrics.Labels, len(labels))
	for key, value := range labels {
		cloned[key] = value
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.samples = append(r.samples, metricsCaptureSample{name: name, labels: cloned, seconds: seconds})
}

func (r *metricsCaptureRecorder) snapshot() []metricsCaptureSample {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]metricsCaptureSample(nil), r.samples...)
}

type metricsReaderRecorder struct {
	capture    metricsCaptureRecorder
	mu         sync.Mutex
	histograms []metrics.Histogram
}

func (r *metricsReaderRecorder) RecordHistogram(name string, labels metrics.Labels, seconds float64) {
	r.capture.RecordHistogram(name, labels, seconds)
	r.mu.Lock()
	defer r.mu.Unlock()
	cloned := make(metrics.Labels, len(labels))
	for key, value := range labels {
		cloned[key] = value
	}
	r.histograms = append(r.histograms, metrics.Histogram{
		Name:   name,
		Labels: cloned,
		Count:  1,
		Sum:    seconds,
	})
}

func (r *metricsReaderRecorder) Histograms() []metrics.Histogram {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]metrics.Histogram(nil), r.histograms...)
}

type metricsTrackingProvider struct {
	observability.MeterProvider
	shutdowns atomic.Int32
}

func (p *metricsTrackingProvider) Shutdown(context.Context) error {
	p.shutdowns.Add(1)
	return nil
}

func TestMetricsHarnessManualReaderInjectsProvider(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	h := NewHarness(t,
		WithManualReader(reader),
		WithConfig(enableHarnessObserveMetrics),
		withTestModules(staticModules()),
	)
	h.Start()
	if got := h.ManualReader(); got != reader {
		t.Fatalf("ManualReader() = %p, want injected reader %p", got, reader)
	}
	recorder := Resolve[metrics.Recorder](h)
	metricReader := Resolve[metrics.Reader](h)
	recordHarnessTick(recorder, "acme/app", 0.5)

	histograms := metricReader.Histograms()
	if len(histograms) != 1 || histograms[0].Name != "devflow_tick_duration_seconds" || histograms[0].Count != 1 || histograms[0].Sum != 0.5 {
		t.Fatalf("in-process histograms = %+v, want one tick sample", histograms)
	}
	collected := h.CollectResourceMetrics()
	assertHarnessTickHistogram(t, collected, "acme/app", 1, 0.5)
	byName := h.CollectMetrics()
	if _, ok := byName["devflow_tick_duration_seconds"]; !ok {
		t.Fatalf("CollectMetrics() lacks devflow_tick_duration_seconds: %v", maps.Keys(byName))
	}
	h.Stop()
}

func TestMetricsHarnessMeterProviderInjectsAndSurvivesRestart(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	sdkProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	provider := &metricsTrackingProvider{MeterProvider: sdkProvider}
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec,
			WithMeterProvider(provider),
			WithConfig(enableHarnessObserveMetrics),
			withTestModules(staticModules()),
		)
	})
	runInHarnessGoroutine(func() { h.Start() })
	var recorder metrics.Recorder
	runInHarnessGoroutine(func() { recorder = Resolve[metrics.Recorder](h) })
	recordHarnessTick(recorder, "acme/app", 0.25)
	assertHarnessTickHistogram(t, collectHarnessReader(t, reader), "acme/app", 1, 0.25)

	runInHarnessGoroutine(func() { h.Restart() })
	runInHarnessGoroutine(func() { recorder = Resolve[metrics.Recorder](h) })
	recordHarnessTick(recorder, "acme/app", 0.5)
	assertHarnessTickHistogram(t, collectHarnessReader(t, reader), "acme/app", 2, 0.75)

	runInHarnessGoroutine(func() { h.Stop() })
	rec.runCleanups()
	if provider.shutdowns.Load() != 0 {
		t.Fatalf("Harness shut down the caller-owned MeterProvider %d times, want 0", provider.shutdowns.Load())
	}
	if rec.didFail() {
		t.Fatalf("Harness recorded unexpected failures: %v", rec.failureMessages())
	}
	assertHarnessTickHistogram(t, collectHarnessReader(t, reader), "acme/app", 2, 0.75)
	if err := sdkProvider.Shutdown(context.Background()); err != nil {
		t.Errorf("shutdown test provider: %v", err)
	}
}

func TestMetricsHarnessManualReaderRestartAndCleanup(t *testing.T) {
	rec := newHarnessTB(t)
	firstReader := sdkmetric.NewManualReader()
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec,
			WithManualReader(firstReader),
			WithConfig(enableHarnessObserveMetrics),
			withTestModules(staticModules()),
		)
	})
	runInHarnessGoroutine(func() { h.Start() })
	var recorder metrics.Recorder
	runInHarnessGoroutine(func() { recorder = Resolve[metrics.Recorder](h) })
	recordHarnessTick(recorder, "acme/app", 0.2)
	assertHarnessTickHistogram(t, collectHarnessReader(t, firstReader), "acme/app", 1, 0.2)

	runInHarnessGoroutine(func() { h.Restart() })
	if got := h.ManualReader(); got != firstReader {
		t.Fatalf("ManualReader() after Restart = %p, want %p", got, firstReader)
	}
	runInHarnessGoroutine(func() { recorder = Resolve[metrics.Recorder](h) })
	recordHarnessTick(recorder, "acme/app", 0.3)
	assertHarnessTickHistogram(t, collectHarnessReader(t, firstReader), "acme/app", 2, 0.5)

	secondReader := sdkmetric.NewManualReader()
	runInHarnessGoroutine(func() { h.Restart(WithManualReader(secondReader)) })
	if got := h.ManualReader(); got != secondReader {
		t.Fatalf("ManualReader() after reader replacement = %p, want %p", got, secondReader)
	}
	var firstCollected metricdata.ResourceMetrics
	if err := firstReader.Collect(context.Background(), &firstCollected); !errors.Is(err, sdkmetric.ErrReaderShutdown) {
		t.Fatalf("old reader Collect error = %v, want ErrReaderShutdown", err)
	}
	if collected := collectHarnessReader(t, secondReader); len(collected.ScopeMetrics) != 0 {
		t.Fatalf("new reader sees metrics from old Harness run: %+v", collected)
	}
	runInHarnessGoroutine(func() { recorder = Resolve[metrics.Recorder](h) })
	recordHarnessTick(recorder, "acme/other", 0.4)
	assertHarnessTickHistogram(t, collectHarnessReader(t, secondReader), "acme/other", 1, 0.4)

	runInHarnessGoroutine(func() { h.Stop() })
	rec.runCleanups()
	var finalCollected metricdata.ResourceMetrics
	if err := secondReader.Collect(context.Background(), &finalCollected); !errors.Is(err, sdkmetric.ErrReaderShutdown) {
		t.Fatalf("reader Collect after Harness cleanup error = %v, want ErrReaderShutdown", err)
	}
	if rec.didFail() {
		t.Fatalf("Harness recorded unexpected failures: %v", rec.failureMessages())
	}
}

func TestMetricsHarnessProviderOptionConflict(t *testing.T) {
	t.Run("start fails with both options", func(t *testing.T) {
		rec := newHarnessTB(t)
		reader := sdkmetric.NewManualReader()
		sdkProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader()))
		var h *Harness
		runInHarnessGoroutine(func() {
			h = newHarness(rec,
				WithManualReader(reader),
				WithMeterProvider(sdkProvider),
				withTestModules(staticModules()),
			)
		})
		runInHarnessGoroutine(func() { h.Start() })
		if !rec.didFail() {
			t.Fatal("Start did not fail when WithMeterProvider and WithManualReader were both set")
		}
		message := strings.Join(rec.failureMessages(), "\n")
		if !strings.Contains(message, "WithMeterProvider and WithManualReader cannot be used together") {
			t.Fatalf("failure message %q does not explain the provider option conflict", message)
		}
		rec.runCleanups()
		if err := sdkProvider.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown test provider: %v", err)
		}
	})

	t.Run("restart fails with both options", func(t *testing.T) {
		rec := newHarnessTB(t)
		reader := sdkmetric.NewManualReader()
		var h *Harness
		runInHarnessGoroutine(func() {
			h = newHarness(rec, WithManualReader(reader), withTestModules(staticModules()))
		})
		runInHarnessGoroutine(func() { h.Start() })
		sdkProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader()))
		runInHarnessGoroutine(func() { h.Restart(WithMeterProvider(sdkProvider)) })
		if !rec.didFail() {
			t.Fatal("Restart did not fail when WithMeterProvider and WithManualReader were both set")
		}
		message := strings.Join(rec.failureMessages(), "\n")
		if !strings.Contains(message, "WithMeterProvider and WithManualReader cannot be used together") {
			t.Fatalf("failure message %q does not explain the provider option conflict", message)
		}
		rec.runCleanups()
		if err := sdkProvider.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown test provider: %v", err)
		}
	})

	t.Run("nil provider options are ignored", func(t *testing.T) {
		h := NewHarness(t,
			WithManualReader(nil),
			WithMeterProvider(nil),
			WithConfig(enableHarnessObserveMetrics),
			withTestModules(staticModules()),
		)
		h.Start()
		if recorder := Resolve[metrics.Recorder](h); recorder == nil {
			t.Fatal("nil provider options removed the production metrics module")
		}
		h.Stop()
	})
}

func TestMetricsHarnessManualReaderUnavailable(t *testing.T) {
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() { h = newHarness(rec, withTestModules(staticModules())) })
	runInHarnessGoroutine(func() { _ = h.ManualReader() })
	runInHarnessGoroutine(func() { _ = h.CollectResourceMetrics() })
	runInHarnessGoroutine(func() { _ = h.CollectMetrics() })
	if !rec.didFail() {
		t.Fatal("ManualReader access and collection did not fail without WithManualReader")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	if count := strings.Count(message, "ManualReader is not available without WithManualReader"); count != 3 {
		t.Fatalf("failure messages report ManualReader unavailable %d times, want 3: %q", count, message)
	}
	rec.runCleanups()
}

func TestMetricsHarnessRecorderInjection(t *testing.T) {
	t.Run("replaces production metrics module and survives Restart", func(t *testing.T) {
		recorder := &metricsCaptureRecorder{}
		h := NewHarness(t,
			WithRecorder(recorder),
			WithConfig(enableHarnessObserveMetrics),
			withTestModules(staticModules()),
		)
		h.Start()
		cfg := h.Config()
		if cfg.Observe.Metrics {
			t.Fatal("WithRecorder left Observe.Metrics true; production metrics module could register a second recorder")
		}
		if !cfg.Observe.Enabled {
			t.Fatal("WithRecorder changed Observe.Enabled")
		}
		got := Resolve[metrics.Recorder](h)
		if got != recorder {
			t.Fatalf("Resolve Recorder = %#v, want injected recorder %#v", got, recorder)
		}
		recordHarnessTick(got, "acme/app", 0.5)
		samples := recorder.snapshot()
		if len(samples) != 1 || samples[0].name != "devflow_tick_duration_seconds" || samples[0].seconds != 0.5 || samples[0].labels["project"] != "acme/app" {
			t.Fatalf("injected recorder samples = %+v, want one tick sample", samples)
		}

		h.Restart()
		if h.Config().Observe.Metrics {
			t.Fatal("Restart did not preserve Observe.Metrics false with WithRecorder")
		}
		got = Resolve[metrics.Recorder](h)
		if got != recorder {
			t.Fatalf("Resolve Recorder after Restart = %#v, want injected recorder", got)
		}
		recordHarnessTick(got, "acme/other", 0.75)
		if samples = recorder.snapshot(); len(samples) != 2 || samples[1].labels["project"] != "acme/other" {
			t.Fatalf("injected recorder samples after Restart = %+v, want second sample", samples)
		}

		replacement := &metricsCaptureRecorder{}
		h.Restart(WithRecorder(replacement))
		if h.Config().Observe.Metrics {
			t.Fatal("Restart(WithRecorder) left Observe.Metrics true")
		}
		got = Resolve[metrics.Recorder](h)
		if got != replacement {
			t.Fatalf("Resolve Recorder after replacement = %#v, want replacement recorder", got)
		}
		recordHarnessTick(got, "acme/third", 1)
		if current := replacement.snapshot(); len(current) != 1 || current[0].labels["project"] != "acme/third" {
			t.Fatalf("replacement recorder samples = %+v, want one acme/third sample", current)
		}
		if previous := recorder.snapshot(); len(previous) != 2 {
			t.Fatalf("old recorder samples after replacement = %+v, want unchanged 2 samples", previous)
		}
		h.Stop()
	})

	t.Run("exposes reader when recorder implements it", func(t *testing.T) {
		recorder := &metricsReaderRecorder{}
		h := NewHarness(t,
			WithRecorder(recorder),
			WithConfig(enableHarnessObserveMetrics),
			withTestModules(staticModules()),
		)
		h.Start()
		if got := Resolve[metrics.Recorder](h); got != recorder {
			t.Fatalf("Resolve Recorder = %#v, want injected recorder", got)
		}
		reader := Resolve[metrics.Reader](h)
		if reader != recorder {
			t.Fatalf("Resolve Reader = %#v, want injected recorder reader", reader)
		}
		recordHarnessTick(reader.(metrics.Recorder), "acme/app", 0.125)
		histograms := reader.Histograms()
		if len(histograms) != 1 || histograms[0].Name != "devflow_tick_duration_seconds" || histograms[0].Count != 1 {
			t.Fatalf("injected reader histograms = %+v, want one tick histogram", histograms)
		}
		h.Restart()
		if got := Resolve[metrics.Reader](h); got != recorder {
			t.Fatalf("Resolve Reader after Restart = %#v, want injected recorder reader", got)
		}
		h.Stop()
	})

	t.Run("does not feed ManualReader automatically", func(t *testing.T) {
		reader := sdkmetric.NewManualReader()
		recorder := &metricsCaptureRecorder{}
		h := NewHarness(t,
			WithRecorder(recorder),
			WithManualReader(reader),
			WithConfig(enableHarnessObserveMetrics),
			withTestModules(staticModules()),
		)
		h.Start()
		if h.Config().Observe.Metrics {
			t.Fatal("WithRecorder did not take precedence over Observe.Metrics")
		}
		got := Resolve[metrics.Recorder](h)
		if got != recorder {
			t.Fatalf("Resolve Recorder = %#v, want injected recorder", got)
		}
		provider := Resolve[observability.MeterProvider](h)
		if provider == nil {
			t.Fatal("WithManualReader provider was not available alongside WithRecorder")
		}
		recordHarnessTick(got, "acme/app", 0.5)
		if collected := collectHarnessReader(t, reader); len(collected.ScopeMetrics) != 0 {
			t.Fatalf("ManualReader received samples from WithRecorder without a bridge: %+v", collected)
		}
		bridge, _ := metrics.NewWithMeterProvider(provider, nil)
		recordHarnessTick(bridge, "acme/app", 0.25)
		assertHarnessTickHistogram(t, collectHarnessReader(t, reader), "acme/app", 1, 0.25)
		if samples := recorder.snapshot(); len(samples) != 1 {
			t.Fatalf("injected recorder samples = %+v, want only direct sample", samples)
		}
		recordHarnessTick(got, "acme/other", 0.75)
		assertHarnessTickHistogram(t, collectHarnessReader(t, reader), "acme/app", 1, 0.25)
		h.Stop()
	})

	t.Run("nil keeps production metrics module", func(t *testing.T) {
		h := NewHarness(t,
			WithRecorder(nil),
			WithConfig(enableHarnessObserveMetrics),
			withTestModules(staticModules()),
		)
		h.Start()
		if !h.Config().Observe.Metrics {
			t.Fatal("WithRecorder(nil) changed Observe.Metrics")
		}
		recorder := Resolve[metrics.Recorder](h)
		reader := Resolve[metrics.Reader](h)
		recordHarnessTick(recorder, "acme/app", 0.5)
		if histograms := reader.Histograms(); len(histograms) != 1 || histograms[0].Count != 1 {
			t.Fatalf("production reader histograms = %+v, want one sample", histograms)
		}
		h.Stop()
	})
}

func TestMetricsHarnessManualReaderIsolation(t *testing.T) {
	readers := make([]*sdkmetric.ManualReader, 2)
	projects := []string{"acme/one", "acme/two"}
	for i, project := range projects {
		t.Run(project, func(t *testing.T) {
			reader := sdkmetric.NewManualReader()
			readers[i] = reader
			h := NewHarness(t,
				WithManualReader(reader),
				WithConfig(enableHarnessObserveMetrics),
				withTestModules(staticModules()),
			)
			h.Start()
			recordHarnessTick(Resolve[metrics.Recorder](h), project, float64(i+1)/2)
			assertHarnessTickHistogram(t, collectHarnessReader(t, reader), project, 1, float64(i+1)/2)
			if i > 0 && readers[0] == reader {
				t.Fatal("two Harnesses shared one ManualReader")
			}
			h.Stop()
		})
	}
}
