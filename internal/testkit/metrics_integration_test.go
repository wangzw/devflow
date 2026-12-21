package testkit_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/vislake/speed/pkg/observability"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/testkit"
)

type externalRecorder struct {
	mu      sync.Mutex
	samples []metrics.Histogram
}

func (r *externalRecorder) RecordHistogram(name string, labels metrics.Labels, seconds float64) {
	cloned := make(metrics.Labels, len(labels))
	for key, value := range labels {
		cloned[key] = value
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.samples = append(r.samples, metrics.Histogram{
		Name:   name,
		Labels: cloned,
		Count:  1,
		Sum:    seconds,
	})
}

func (r *externalRecorder) snapshot() []metrics.Histogram {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.samples)
}

func enableExternalObserveMetrics(c *host.Config) {
	c.Observe.Enabled = true
	c.Observe.Metrics = true
}

func collectExternalMetrics(t *testing.T, reader *sdkmetric.ManualReader) metricdata.ResourceMetrics {
	t.Helper()
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		t.Fatalf("collect OTel metrics: %v", err)
	}
	return collected
}

func assertExternalTickHistogram(t *testing.T, collected metricdata.ResourceMetrics, project string) {
	t.Helper()
	for _, scope := range collected.ScopeMetrics {
		if scope.Scope.Name != metrics.MeterScopeName {
			continue
		}
		for _, item := range scope.Metrics {
			if item.Name != "devflow_tick_duration_seconds" {
				continue
			}
			hist, ok := item.Data.(metricdata.Histogram[float64])
			if !ok {
				t.Fatalf("devflow_tick_duration_seconds data type = %T, want float64 histogram", item.Data)
			}
			if len(hist.DataPoints) != 1 {
				t.Fatalf("devflow_tick_duration_seconds data points = %d, want 1", len(hist.DataPoints))
			}
			point := hist.DataPoints[0]
			if point.Count != 1 || point.Sum != 0.25 {
				t.Errorf("tick histogram count=%d sum=%v, want count=1 sum=0.25", point.Count, point.Sum)
			}
			attrs := make(map[string]string, point.Attributes.Len())
			for _, kv := range point.Attributes.ToSlice() {
				attrs[string(kv.Key)] = kv.Value.AsString()
			}
			want := map[string]string{"project": project, "target": "main"}
			if !maps.Equal(attrs, want) {
				t.Errorf("tick histogram attributes = %v, want %v", attrs, want)
			}
			return
		}
	}
	t.Fatalf("collected metrics lack devflow_tick_duration_seconds under scope %q: %+v", metrics.MeterScopeName, collected)
}

// TestMetricsExportedHarnessHelpers exercises the exported 3.4 Harness metrics
// API from an external test package, the way the l2 observe suites consume it:
// provider/recorder options, accessors and collection helpers work without
// production changes.
func TestMetricsExportedHarnessHelpers(t *testing.T) {
	t.Run("manual reader collects real observe metrics", func(t *testing.T) {
		const project = "acme/exported-manual-reader"
		reader := sdkmetric.NewManualReader()
		h := testkit.NewHarness(t,
			testkit.WithTrain(),
			testkit.WithManualReader(reader),
			testkit.WithConfig(enableExternalObserveMetrics),
		)
		h.Start()
		if got := h.ManualReader(); got != reader {
			t.Fatalf("ManualReader() = %p, want injected reader %p", got, reader)
		}
		recorder := testkit.Resolve[metrics.Recorder](h)
		recorder.RecordHistogram("devflow_tick_duration_seconds", metrics.Labels{
			"project": project,
			"target":  "main",
		}, 0.25)
		assertExternalTickHistogram(t, h.CollectResourceMetrics(), project)
		byName, ok := h.CollectMetrics()["devflow_tick_duration_seconds"]
		if !ok {
			t.Fatalf("CollectMetrics() lacks devflow_tick_duration_seconds")
		}
		if _, ok := byName.Data.(metricdata.Histogram[float64]); !ok {
			t.Errorf("CollectMetrics() devflow_tick_duration_seconds data type = %T, want float64 histogram", byName.Data)
		}
		h.Stop()
	})

	t.Run("caller meter provider collects real observe metrics", func(t *testing.T) {
		const project = "acme/exported-meter-provider"
		reader := sdkmetric.NewManualReader()
		provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		h := testkit.NewHarness(t,
			testkit.WithTrain(),
			testkit.WithMeterProvider(provider),
			testkit.WithConfig(enableExternalObserveMetrics),
		)
		h.Start()
		if got := testkit.Resolve[observability.MeterProvider](h); got != provider {
			t.Fatalf("Resolve MeterProvider = %v, want injected provider %v", got, provider)
		}
		recorder := testkit.Resolve[metrics.Recorder](h)
		recorder.RecordHistogram("devflow_tick_duration_seconds", metrics.Labels{
			"project": project,
			"target":  "main",
		}, 0.25)
		assertExternalTickHistogram(t, collectExternalMetrics(t, reader), project)
		h.Stop()
		if got := collectExternalMetrics(t, reader); len(got.ScopeMetrics) != 1 {
			t.Errorf("caller-owned provider scopes after Harness Stop = %d, want 1", len(got.ScopeMetrics))
		}
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Fatalf("shutdown caller-owned MeterProvider: %v", err)
		}
		var afterShutdown metricdata.ResourceMetrics
		if err := reader.Collect(context.Background(), &afterShutdown); !errors.Is(err, sdkmetric.ErrReaderShutdown) {
			t.Errorf("Collect after provider shutdown = %v, want ErrReaderShutdown", err)
		}
	})

	t.Run("recorder injection overrides production recorder", func(t *testing.T) {
		const project = "acme/exported-recorder"
		recorder := &externalRecorder{}
		h := testkit.NewHarness(t, testkit.WithRecorder(recorder))
		h.Start()
		injected := testkit.Resolve[metrics.Recorder](h)
		if injected != recorder {
			t.Fatalf("Resolve Recorder = %v, want injected recorder %v", injected, recorder)
		}
		injected.RecordHistogram("devflow_tick_duration_seconds", metrics.Labels{
			"project": project,
			"target":  "main",
		}, 0.25)
		got := recorder.snapshot()
		if len(got) != 1 || got[0].Name != "devflow_tick_duration_seconds" || got[0].Sum != 0.25 || got[0].Labels["project"] != project {
			t.Errorf("injected recorder samples = %+v, want one tick sample for %s", got, project)
		}
		h.Stop()
	})
}
