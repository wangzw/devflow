package metrics_test

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	speedlog "github.com/vislake/speed/pkg/log"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/wangzw/devflow/internal/metrics"
)

const otelScopeName = "devflow"

func newOTelRecorder(t *testing.T, logger *slog.Logger) (*sdkmetric.ManualReader, metrics.Recorder, metrics.Reader) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() {
		if err := mp.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown meter provider: %v", err)
		}
	})
	rec, rd := metrics.NewWithMeterProvider(mp, logger)
	return reader, rec, rd
}

func collectResourceMetrics(t *testing.T, reader *sdkmetric.ManualReader) metricdata.ResourceMetrics {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	return rm
}

func metricCount(rm metricdata.ResourceMetrics) int {
	n := 0
	for _, sm := range rm.ScopeMetrics {
		n += len(sm.Metrics)
	}
	return n
}

func assertDevflowOTelMetrics(t *testing.T, rm metricdata.ResourceMetrics) {
	t.Helper()
	if metrics.MeterScopeName != "devflow" {
		t.Errorf("MeterScopeName = %q, want %q", metrics.MeterScopeName, "devflow")
	}
	for _, sm := range rm.ScopeMetrics {
		if sm.Scope.Name != "devflow" {
			t.Errorf("scope = %q, want %q", sm.Scope.Name, "devflow")
		}
		for _, m := range sm.Metrics {
			assertDevflowMetricName(t, m.Name)
		}
	}
}

func findOTelHistogram(t *testing.T, rm metricdata.ResourceMetrics, name string) (metricdata.Histogram[float64], bool) {
	t.Helper()
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			if sm.Scope.Name != otelScopeName {
				t.Errorf("metric %s scope = %q, want %q", name, sm.Scope.Name, otelScopeName)
			}
			hist, ok := m.Data.(metricdata.Histogram[float64])
			if !ok {
				t.Fatalf("metric %s data type = %T, want float64 histogram", name, m.Data)
			}
			return hist, true
		}
	}
	return metricdata.Histogram[float64]{}, false
}

func attributeMap(t *testing.T, set attribute.Set) map[string]string {
	t.Helper()
	out := make(map[string]string, set.Len())
	for _, kv := range set.ToSlice() {
		if kv.Value.Type() != attribute.STRING {
			t.Fatalf("attribute %s type = %v, want string", kv.Key, kv.Value.Type())
		}
		out[string(kv.Key)] = kv.Value.AsString()
	}
	return out
}

func expectedOTelBucketCountsFor(bounds []float64, value float64) []uint64 {
	counts := make([]uint64, len(bounds)+1)
	index := 0
	for index < len(bounds) && value > bounds[index] {
		index++
	}
	counts[index] = 1
	return counts
}

func expectedInProcessBucketCountsFor(bounds []float64, value float64, count uint64) []uint64 {
	counts := make([]uint64, len(bounds)+1)
	index := 0
	for index < len(bounds) && value > bounds[index] {
		index++
	}
	for i := index; i < len(counts); i++ {
		counts[i] = count
	}
	return counts
}

func scaleBucketCounts(counts []uint64, n uint64) []uint64 {
	out := make([]uint64, len(counts))
	for i, count := range counts {
		out[i] = count * n
	}
	return out
}

func otelHistogramDefs() []metrics.MetricDefinition {
	var defs []metrics.MetricDefinition
	for _, def := range metrics.Catalog() {
		if def.Type == metrics.MetricTypeHistogram {
			defs = append(defs, def)
		}
	}
	return defs
}

type otelFailingMeter struct {
	metric.Meter
}

func (otelFailingMeter) Float64Histogram(string, ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	return nil, errors.New("instrument creation failed")
}

type otelFailingMeterProvider struct {
	metric.MeterProvider
}

func (otelFailingMeterProvider) Meter(string, ...metric.MeterOption) metric.Meter {
	return otelFailingMeter{}
}

type otelCreationTracker struct {
	mu          sync.Mutex
	calls       map[string]int
	failures    map[string]error
	active      atomic.Int64
	maxActive   atomic.Int64
	createDelay time.Duration
}

func newOtelCreationTracker(createDelay time.Duration) *otelCreationTracker {
	return &otelCreationTracker{
		calls:       make(map[string]int),
		failures:    make(map[string]error),
		createDelay: createDelay,
	}
}

func (t *otelCreationTracker) failMetric(name string, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.failures[name] = err
}

func (t *otelCreationTracker) enter(name string) {
	t.mu.Lock()
	t.calls[name]++
	t.mu.Unlock()
	active := t.active.Add(1)
	for {
		previous := t.maxActive.Load()
		if active <= previous || t.maxActive.CompareAndSwap(previous, active) {
			break
		}
	}
}

func (t *otelCreationTracker) leave() {
	t.active.Add(-1)
}

func (t *otelCreationTracker) failureFor(name string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.failures[name]
}

func (t *otelCreationTracker) callCount(name string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.calls[name]
}

func (t *otelCreationTracker) totalCalls() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	total := 0
	for _, count := range t.calls {
		total += count
	}
	return total
}

func (t *otelCreationTracker) maxConcurrentCalls() int64 {
	return t.maxActive.Load()
}

type otelCountingMeter struct {
	metric.Meter
	tracker *otelCreationTracker
}

func (m *otelCountingMeter) Float64Histogram(name string, opts ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	m.tracker.enter(name)
	defer m.tracker.leave()
	if m.tracker.createDelay > 0 {
		time.Sleep(m.tracker.createDelay)
	}
	if err := m.tracker.failureFor(name); err != nil {
		return nil, err
	}
	return m.Meter.Float64Histogram(name, opts...)
}

type otelCountingMeterProvider struct {
	metric.MeterProvider
	tracker *otelCreationTracker
}

func (p *otelCountingMeterProvider) Meter(name string, opts ...metric.MeterOption) metric.Meter {
	return &otelCountingMeter{Meter: p.MeterProvider.Meter(name, opts...), tracker: p.tracker}
}

func newOTelCountingRecorder(t *testing.T, createDelay time.Duration, logger *slog.Logger) (*sdkmetric.ManualReader, metrics.Recorder, metrics.Reader, *otelCreationTracker) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() {
		if err := mp.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown meter provider: %v", err)
		}
	})
	tracker := newOtelCreationTracker(createDelay)
	rec, rd := metrics.NewWithMeterProvider(&otelCountingMeterProvider{MeterProvider: mp, tracker: tracker}, logger)
	return reader, rec, rd, tracker
}

type otelCapturedLog struct {
	level   slog.Level
	message string
	attrs   map[string]slog.Value
}

type otelLogCaptureState struct {
	mu      sync.Mutex
	records []otelCapturedLog
}

type otelLogCapture struct {
	state *otelLogCaptureState
	bound []slog.Attr
}

func newOTelLogCapture() *otelLogCapture {
	return &otelLogCapture{state: &otelLogCaptureState{}}
}

func (h *otelLogCapture) Enabled(context.Context, slog.Level) bool { return true }

func (h *otelLogCapture) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]slog.Value)
	for _, a := range h.bound {
		attrs[a.Key] = a.Value
	}
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value
		return true
	})
	h.state.mu.Lock()
	h.state.records = append(h.state.records, otelCapturedLog{level: r.Level, message: r.Message, attrs: attrs})
	h.state.mu.Unlock()
	return nil
}

func (h *otelLogCapture) WithAttrs(attrs []slog.Attr) slog.Handler {
	bound := slices.Clone(h.bound)
	bound = append(bound, attrs...)
	return &otelLogCapture{state: h.state, bound: bound}
}

func (h *otelLogCapture) WithGroup(string) slog.Handler { return h }

func (h *otelLogCapture) recordsSnapshot() []otelCapturedLog {
	h.state.mu.Lock()
	defer h.state.mu.Unlock()
	return slices.Clone(h.state.records)
}

func (h *otelLogCapture) warningsWithMetric(metricName string) int {
	h.state.mu.Lock()
	defer h.state.mu.Unlock()
	n := 0
	for _, r := range h.state.records {
		if r.level < slog.LevelWarn {
			continue
		}
		if v, ok := r.attrs["metric"]; ok && v.String() == metricName {
			n++
		}
	}
	return n
}

func TestRecorderOTelSynchronousHistogramAndFallback(t *testing.T) {
	if metrics.MeterScopeName != otelScopeName {
		t.Fatalf("MeterScopeName = %q, want %q", metrics.MeterScopeName, otelScopeName)
	}

	t.Run("synchronous-histogram", func(t *testing.T) {
		reader, rec, rd := newOTelRecorder(t, nil)

		initial := collectResourceMetrics(t, reader)
		if metricCount(initial) != 0 || len(initial.ScopeMetrics) != 0 {
			t.Fatalf("initial collection has %d metrics in %d scopes, want empty", metricCount(initial), len(initial.ScopeMetrics))
		}
		if got := rd.Histograms(); len(got) != 0 {
			t.Fatalf("new recorder has %d histograms, want 0", len(got))
		}

		name := "devflow_operation_duration_seconds"
		labels := metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app"}
		rec.RecordHistogram(name, labels, 0.02)
		rec.RecordHistogram(name, labels, -1)
		rec.RecordHistogram(name, labels, math.NaN())
		rec.RecordHistogram(name, labels, math.Inf(1))
		rec.RecordHistogram(name, metrics.Labels{"operation": "train.watch", "status": "200", "project": "acme/app"}, 0.02)
		rec.RecordHistogram(name, metrics.Labels{"operation": "observe.train", "status": "200"}, 0.02)
		rec.RecordHistogram("devflow_queue_depth", metrics.Labels{"target": "main", "project": "acme/app"}, 0.02)
		rec.RecordHistogram("devflow_observe_requests_total", metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app"}, 0.02)

		first := collectResourceMetrics(t, reader)
		assertDevflowOTelMetrics(t, first)
		if len(first.ScopeMetrics) != 1 {
			t.Fatalf("collection has %d scopes, want 1", len(first.ScopeMetrics))
		}
		if first.ScopeMetrics[0].Scope.Name != otelScopeName {
			t.Fatalf("scope name = %q, want %q", first.ScopeMetrics[0].Scope.Name, otelScopeName)
		}
		hist, ok := findOTelHistogram(t, first, name)
		if !ok {
			t.Fatalf("collection lacks %s", name)
		}
		if len(hist.DataPoints) != 1 {
			t.Fatalf("%s has %d data points, want 1", name, len(hist.DataPoints))
		}
		point := hist.DataPoints[0]
		if !maps.Equal(attributeMap(t, point.Attributes), labels) {
			t.Errorf("attributes = %v, want %v", attributeMap(t, point.Attributes), labels)
		}
		def := recorderHistogramDef(t, name)
		if !slices.Equal(point.Bounds, def.Bounds) {
			t.Errorf("bounds = %v, want %v", point.Bounds, def.Bounds)
		}
		if !slices.Equal(point.BucketCounts, expectedOTelBucketCountsFor(def.Bounds, 0.02)) {
			t.Errorf("bucket counts = %v, want %v", point.BucketCounts, expectedOTelBucketCountsFor(def.Bounds, 0.02))
		}
		if point.Count != 1 || point.Sum != 0.02 {
			t.Errorf("count=%d sum=%v, want 1 and 0.02", point.Count, point.Sum)
		}

		stored := rd.Histograms()
		if len(stored) != 1 {
			t.Fatalf("in-process histograms = %d, want 1", len(stored))
		}
		for _, h := range stored {
			assertDevflowMetricName(t, h.Name)
		}
		if stored[0].Count != 1 || stored[0].Sum != 0.02 ||
			!slices.Equal(stored[0].Bounds, def.Bounds) ||
			!slices.Equal(stored[0].Counts, expectedInProcessBucketCountsFor(def.Bounds, 0.02, 1)) {
			t.Errorf("in-process histogram = %+v", stored[0])
		}

		recollected := collectResourceMetrics(t, reader)
		histRecollected, ok := findOTelHistogram(t, recollected, name)
		if !ok {
			t.Fatalf("recollection lacks %s", name)
		}
		if len(histRecollected.DataPoints) != 1 {
			t.Fatalf("recollection has %d data points, want 1", len(histRecollected.DataPoints))
		}
		if point := histRecollected.DataPoints[0]; point.Count != 1 || point.Sum != 0.02 {
			t.Errorf("recollection count=%d sum=%v, want 1 and 0.02", point.Count, point.Sum)
		}
		if metricCount(recollected) != 1 {
			t.Errorf("recollection has %d metrics, want 1", metricCount(recollected))
		}

		rec.RecordHistogram(name, labels, 0.01)
		rec.RecordHistogram(name, labels, -1)
		rec.RecordHistogram(name, labels, math.NaN())
		second := collectResourceMetrics(t, reader)
		histSecond, ok := findOTelHistogram(t, second, name)
		if !ok {
			t.Fatalf("second collection lacks %s", name)
		}
		if len(histSecond.DataPoints) != 1 {
			t.Fatalf("second collection has %d data points, want 1", len(histSecond.DataPoints))
		}
		if point := histSecond.DataPoints[0]; point.Count != 2 || point.Sum != 0.03 {
			t.Errorf("second collection count=%d sum=%v, want 2 and 0.03", point.Count, point.Sum)
		}
	})

	t.Run("nil-provider-in-process", func(t *testing.T) {
		rec, rd := metrics.NewWithMeterProvider(nil, nil)
		labels := metrics.Labels{"target": "main", "project": "acme/app"}
		rec.RecordHistogram("devflow_tick_duration_seconds", labels, 0.5)
		rec.RecordHistogram("devflow_tick_duration_seconds", labels, -1)
		rec.RecordHistogram("devflow_queue_depth", labels, 0.5)
		rec.RecordHistogram("unknown", labels, 0.5)
		got := rd.Histograms()
		if len(got) != 1 {
			t.Fatalf("got %d histograms, want 1", len(got))
		}
		if got[0].Name != "devflow_tick_duration_seconds" || got[0].Count != 1 || got[0].Sum != 0.5 {
			t.Errorf("histogram = %+v, want one tick sample", got[0])
		}
	})

	t.Run("instrument-failure-fallback-log-once", func(t *testing.T) {
		capture := newOTelLogCapture()
		logger := slog.New(capture).With(speedlog.ModuleAttrKey, metrics.ModuleName)
		reader, rec, rd, tracker := newOTelCountingRecorder(t, 0, logger)
		failingName := "devflow_tick_duration_seconds"
		workingName := "devflow_land_wait_seconds"
		failingLabels := metrics.Labels{"target": "a", "project": "acme/app"}
		workingLabels := metrics.Labels{"target": "main", "project": "acme/app"}
		tracker.failMetric(failingName, errors.New("instrument creation failed"))

		rec.RecordHistogram(failingName, failingLabels, 0.5)
		rec.RecordHistogram(failingName, failingLabels, 1)
		if got := tracker.callCount(failingName); got != 1 {
			t.Fatalf("failed metric creation attempts = %d, want 1", got)
		}
		if got := capture.warningsWithMetric(failingName); got != 1 {
			t.Fatalf("failed metric creation warnings = %d, want 1", got)
		}
		records := capture.recordsSnapshot()
		if len(records) != 1 {
			t.Fatalf("captured log records = %d, want 1", len(records))
		}
		warning := records[0]
		if warning.level != slog.LevelWarn {
			t.Errorf("warning level = %v, want %v", warning.level, slog.LevelWarn)
		}
		if warning.message != "OTel histogram instrument creation failed; recording in-process only" {
			t.Errorf("warning message = %q, want instrument creation failure", warning.message)
		}
		if got := warning.attrs["metric"].String(); got != failingName {
			t.Errorf("warning metric = %q, want %q", got, failingName)
		}
		if got := warning.attrs["error"].String(); got != "instrument creation failed" {
			t.Errorf("warning error = %q, want %q", got, "instrument creation failed")
		}
		if got := warning.attrs["module"].String(); got != metrics.ModuleName {
			t.Errorf("warning module = %q, want %q", got, metrics.ModuleName)
		}
		rec.RecordHistogram(failingName, failingLabels, 2)
		if got := tracker.callCount(failingName); got != 1 {
			t.Errorf("failed metric creation attempts after repeat = %d, want 1", got)
		}
		if got := capture.warningsWithMetric(failingName); got != 1 {
			t.Errorf("failed metric creation warnings after repeat = %d, want 1", got)
		}

		rec.RecordHistogram(workingName, workingLabels, 1.5)
		rec.RecordHistogram(workingName, workingLabels, 2.5)
		if got := tracker.callCount(workingName); got != 1 {
			t.Errorf("working metric creation calls = %d, want 1", got)
		}
		if got := tracker.totalCalls(); got != 2 {
			t.Errorf("total Float64Histogram calls = %d, want 2", got)
		}
		if got := capture.warningsWithMetric(failingName); got != 1 {
			t.Errorf("failed metric warnings after other metric succeeded = %d, want 1", got)
		}
		if got := capture.warningsWithMetric(workingName); got != 0 {
			t.Errorf("working metric warnings = %d, want 0", got)
		}

		histograms := rd.Histograms()
		if len(histograms) != 2 {
			t.Fatalf("in-process histograms = %d, want 2", len(histograms))
		}
		failed := findRecorderHistogram(t, histograms, failingName, failingLabels)
		if failed.Count != 3 || failed.Sum != 3.5 {
			t.Errorf("%s in-process count=%d sum=%v, want 3 and 3.5", failingName, failed.Count, failed.Sum)
		}
		working := findRecorderHistogram(t, histograms, workingName, workingLabels)
		if working.Count != 2 || working.Sum != 4 {
			t.Errorf("%s in-process count=%d sum=%v, want 2 and 4", workingName, working.Count, working.Sum)
		}

		rm := collectResourceMetrics(t, reader)
		if metricCount(rm) != 1 {
			t.Fatalf("collection has %d metrics, want 1", metricCount(rm))
		}
		if _, ok := findOTelHistogram(t, rm, failingName); ok {
			t.Errorf("collection unexpectedly contains failed metric %s", failingName)
		}
		hist, ok := findOTelHistogram(t, rm, workingName)
		if !ok || len(hist.DataPoints) != 1 {
			t.Fatalf("%s data points = %+v, want one", workingName, hist.DataPoints)
		}
		point := hist.DataPoints[0]
		if point.Count != 2 || point.Sum != 4 {
			t.Errorf("%s OTel count=%d sum=%v, want 2 and 4", workingName, point.Count, point.Sum)
		}
		if !maps.Equal(attributeMap(t, point.Attributes), workingLabels) {
			t.Errorf("%s attributes = %v, want %v", workingName, attributeMap(t, point.Attributes), workingLabels)
		}
		def := recorderHistogramDef(t, workingName)
		if !slices.Equal(point.Bounds, def.Bounds) {
			t.Errorf("%s OTel bounds = %v, want %v", workingName, point.Bounds, def.Bounds)
		}
		wantBuckets := make([]uint64, len(def.Bounds)+1)
		for _, value := range []float64{1.5, 2.5} {
			for i, count := range expectedOTelBucketCountsFor(def.Bounds, value) {
				wantBuckets[i] += count
			}
		}
		if !slices.Equal(point.BucketCounts, wantBuckets) {
			t.Errorf("%s OTel bucket counts = %v, want %v", workingName, point.BucketCounts, wantBuckets)
		}
	})
}

// TestRecorderOTelLazyInstrumentCreation checks instruments are created only when a legal sample arrives and series stay distinct.
func TestRecorderOTelLazyInstrumentCreation(t *testing.T) {
	reader, rec, rd := newOTelRecorder(t, nil)
	tickName := "devflow_tick_duration_seconds"
	landName := "devflow_land_wait_seconds"
	tickA := metrics.Labels{"target": "a", "project": "acme/app"}
	tickB := metrics.Labels{"target": "b", "project": "acme/app"}
	landA := metrics.Labels{"target": "a", "project": "acme/app"}

	rec.RecordHistogram(tickName, tickA, 0.5)
	first := collectResourceMetrics(t, reader)
	if metricCount(first) != 1 {
		t.Fatalf("first collection has %d metrics, want 1", metricCount(first))
	}
	if _, ok := findOTelHistogram(t, first, tickName); !ok {
		t.Fatalf("first collection lacks %s", tickName)
	}
	if _, ok := findOTelHistogram(t, first, landName); ok {
		t.Fatalf("first collection unexpectedly has %s", landName)
	}

	rec.RecordHistogram(tickName, tickB, 1)
	rec.RecordHistogram(landName, landA, 2)
	second := collectResourceMetrics(t, reader)
	if metricCount(second) != 2 {
		t.Fatalf("second collection has %d metrics, want 2", metricCount(second))
	}
	tick, ok := findOTelHistogram(t, second, tickName)
	if !ok {
		t.Fatalf("second collection lacks %s", tickName)
	}
	if len(tick.DataPoints) != 2 {
		t.Fatalf("%s has %d data points, want 2", tickName, len(tick.DataPoints))
	}
	points := make(map[string]metricdata.HistogramDataPoint[float64], len(tick.DataPoints))
	for _, p := range tick.DataPoints {
		attrs := attributeMap(t, p.Attributes)
		target := attrs["target"]
		points[target] = p
	}
	for target, tc := range map[string]struct {
		labels metrics.Labels
		want   float64
	}{
		"a": {tickA, 0.5},
		"b": {tickB, 1},
	} {
		p, found := points[target]
		if !found {
			t.Errorf("missing data point for target %q", target)
			continue
		}
		if !maps.Equal(attributeMap(t, p.Attributes), tc.labels) {
			t.Errorf("target %q attributes = %v, want %v", target, attributeMap(t, p.Attributes), tc.labels)
		}
		if p.Count != 1 || p.Sum != tc.want {
			t.Errorf("target %q count=%d sum=%v, want 1 and %v", target, p.Count, p.Sum, tc.want)
		}
	}
	land, ok := findOTelHistogram(t, second, landName)
	if !ok || len(land.DataPoints) != 1 {
		t.Fatalf("%s data points = %+v, want one", landName, land)
	}
	if got := rd.Histograms(); len(got) != 3 {
		t.Fatalf("in-process histograms = %d, want 3", len(got))
	}
}

// TestRecorderOTelEveryHistogramRecords checks each histogram in the catalog emits one point with its catalog bounds and labels.
func TestRecorderOTelEveryHistogramRecords(t *testing.T) {
	reader, rec, rd := newOTelRecorder(t, nil)
	defs := otelHistogramDefs()
	if len(defs) != 12 {
		t.Fatalf("catalog has %d histograms, want 12", len(defs))
	}
	for _, def := range defs {
		labels := recorderValidLabels(t, def)
		rec.RecordHistogram(def.Name, labels, 1)
	}
	for _, def := range metrics.Catalog() {
		if def.Type != metrics.MetricTypeHistogram {
			rec.RecordHistogram(def.Name, recorderValidLabels(t, def), 1)
		}
	}
	if got := rd.Histograms(); len(got) != len(defs) {
		t.Fatalf("recorded %d in-process histograms, want %d", len(got), len(defs))
	}
	rm := collectResourceMetrics(t, reader)
	assertDevflowOTelMetrics(t, rm)
	if len(rm.ScopeMetrics) != 1 || rm.ScopeMetrics[0].Scope.Name != otelScopeName {
		t.Fatalf("scopes = %+v, want one %q scope", rm.ScopeMetrics, otelScopeName)
	}
	if metricCount(rm) != len(defs) {
		t.Fatalf("collection has %d metrics, want %d", metricCount(rm), len(defs))
	}
	for _, def := range defs {
		hist, ok := findOTelHistogram(t, rm, def.Name)
		if !ok {
			t.Errorf("collection lacks %s", def.Name)
			continue
		}
		if len(hist.DataPoints) != 1 {
			t.Errorf("%s has %d data points, want 1", def.Name, len(hist.DataPoints))
			continue
		}
		point := hist.DataPoints[0]
		labels := recorderValidLabels(t, def)
		if !maps.Equal(attributeMap(t, point.Attributes), labels) {
			t.Errorf("%s attributes = %v, want %v", def.Name, attributeMap(t, point.Attributes), labels)
		}
		if !slices.Equal(point.Bounds, def.Bounds) {
			t.Errorf("%s bounds = %v, want %v", def.Name, point.Bounds, def.Bounds)
		}
		if !slices.Equal(point.BucketCounts, expectedOTelBucketCountsFor(def.Bounds, 1)) {
			t.Errorf("%s bucket counts = %v, want %v", def.Name, point.BucketCounts, expectedOTelBucketCountsFor(def.Bounds, 1))
		}
		if point.Count != 1 || point.Sum != 1 {
			t.Errorf("%s count=%d sum=%v, want 1 and 1", def.Name, point.Count, point.Sum)
		}
	}
}

// TestRecorderOTelCreatesInstrumentsLazilyAfterValidation checks Float64Histogram is called only once per metric name on the first valid sample.
func TestRecorderOTelCreatesInstrumentsLazilyAfterValidation(t *testing.T) {
	reader, rec, rd, tracker := newOTelCountingRecorder(t, 0, nil)
	tickName := "devflow_tick_duration_seconds"
	landName := "devflow_land_wait_seconds"
	operationName := "devflow_operation_duration_seconds"

	if got := tracker.totalCalls(); got != 0 {
		t.Fatalf("constructor made %d Float64Histogram calls, want 0", got)
	}
	invalid := []struct {
		name    string
		metric  string
		labels  metrics.Labels
		seconds float64
	}{
		{"unknown-metric", "devflow_unknown_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, 0.5},
		{"empty-target", tickName, metrics.Labels{"target": "", "project": "acme/app"}, 0.5},
		{"whitespace-target", tickName, metrics.Labels{"target": " \t ", "project": "acme/app"}, 0.5},
		{"bad-enum", operationName, metrics.Labels{"operation": "train.watch", "status": "200", "project": "acme/app"}, 0.5},
		{"missing-label", operationName, metrics.Labels{"operation": "observe.train", "project": "acme/app"}, 0.5},
		{"missing-project", operationName, metrics.Labels{"operation": "observe.train", "status": "200"}, 0.5},
		{"invalid-project", operationName, metrics.Labels{"operation": "observe.train", "status": "200", "project": "owner/repo/extra"}, 0.5},
		{"extra-label", tickName, metrics.Labels{"target": "main", "project": "acme/app", "extra": "x"}, 0.5},
		{"wrong-kind-gauge", "devflow_queue_depth", metrics.Labels{"target": "main", "project": "acme/app"}, 0.5},
		{"wrong-kind-counter", "devflow_observe_requests_total", metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app"}, 0.5},
		{"negative-seconds", tickName, metrics.Labels{"target": "main", "project": "acme/app"}, -1},
		{"nan-seconds", tickName, metrics.Labels{"target": "main", "project": "acme/app"}, math.NaN()},
		{"inf-seconds", tickName, metrics.Labels{"target": "main", "project": "acme/app"}, math.Inf(1)},
	}
	for _, tc := range invalid {
		rec.RecordHistogram(tc.metric, tc.labels, tc.seconds)
		if got := tracker.totalCalls(); got != 0 {
			t.Fatalf("invalid sample %s caused %d Float64Histogram calls, want 0", tc.name, got)
		}
		if got := tracker.callCount(tc.metric); got != 0 {
			t.Fatalf("invalid sample %s created instrument for %s", tc.name, tc.metric)
		}
	}
	if got := rd.Histograms(); len(got) != 0 {
		t.Fatalf("invalid samples produced %d in-process histograms, want 0", len(got))
	}
	if rm := collectResourceMetrics(t, reader); metricCount(rm) != 0 {
		t.Fatalf("invalid samples produced %d OTel metrics, want 0", metricCount(rm))
	}

	rec.RecordHistogram(tickName, metrics.Labels{"target": " ", "project": "acme/app"}, 0.5)
	if got := tracker.totalCalls(); got != 0 {
		t.Fatalf("invalid sample after invalid phase made %d Float64Histogram calls, want 0", got)
	}
	rec.RecordHistogram(tickName, metrics.Labels{"target": "a", "project": "acme/app"}, 0.5)
	if got := tracker.callCount(tickName); got != 1 {
		t.Fatalf("first valid %s sample made %d Float64Histogram calls, want 1", tickName, got)
	}
	if got := tracker.totalCalls(); got != 1 {
		t.Fatalf("total Float64Histogram calls = %d, want 1", got)
	}
	rec.RecordHistogram(tickName, metrics.Labels{"target": "b", "project": "acme/app"}, 1)
	rec.RecordHistogram(tickName, metrics.Labels{"target": "a", "project": "acme/app"}, -1)
	rec.RecordHistogram(tickName, metrics.Labels{"target": "a", "project": "acme/app"}, math.NaN())
	if got := tracker.callCount(tickName); got != 1 {
		t.Errorf("repeat samples for %s made %d Float64Histogram calls, want 1", tickName, got)
	}

	rec.RecordHistogram(landName, metrics.Labels{"target": "a", "project": "acme/app"}, 2)
	rec.RecordHistogram(landName, metrics.Labels{"target": "b", "project": "acme/app"}, 3)
	if got := tracker.callCount(landName); got != 1 {
		t.Errorf("Float64Histogram calls for %s = %d, want 1", landName, got)
	}
	if got := tracker.totalCalls(); got != 2 {
		t.Errorf("total Float64Histogram calls = %d, want 2", got)
	}

	defs := otelHistogramDefs()
	for _, def := range defs {
		labels := recorderValidLabels(t, def)
		rec.RecordHistogram(def.Name, labels, 0.5)
		rec.RecordHistogram(def.Name, labels, 0.75)
	}
	for _, def := range defs {
		if got := tracker.callCount(def.Name); got != 1 {
			t.Errorf("Float64Histogram calls for %s = %d, want 1", def.Name, got)
		}
	}
	if got := tracker.totalCalls(); got != len(defs) {
		t.Errorf("total Float64Histogram calls = %d, want %d", got, len(defs))
	}
	rm := collectResourceMetrics(t, reader)
	if got := metricCount(rm); got != len(defs) {
		t.Errorf("collection has %d metrics, want %d", got, len(defs))
	}
}

// TestRecorderOTelConcurrentCreationRecordsAllMetricsAndSerializes checks concurrent catalog writes create one serialized instrument per metric with exact aggregates.
func TestRecorderOTelConcurrentCreationRecordsAllMetricsAndSerializes(t *testing.T) {
	reader, rec, rd, tracker := newOTelCountingRecorder(t, time.Millisecond, nil)
	defs := otelHistogramDefs()
	const (
		workersPerMetric = 8
		recordsPerWorker = 10
	)
	values := map[string]float64{
		"devflow_check_run_duration_seconds":      300,
		"devflow_check_duration_seconds":          60,
		"devflow_check_wait_seconds":              15,
		"devflow_land_wait_seconds":               5,
		"devflow_failure_wait_seconds":            30,
		"devflow_segment_duration_seconds":        600,
		"devflow_breakage_duration_seconds":       1800,
		"devflow_operation_duration_seconds":      0.5,
		"devflow_events_wait_seconds":             2.5,
		"devflow_github_request_duration_seconds": 0.25,
		"devflow_tick_duration_seconds":           0.5,
		"devflow_notification_delivery_seconds":   10,
	}
	if len(values) != len(defs) {
		t.Fatalf("test value table has %d entries, catalog has %d histograms", len(values), len(defs))
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, def := range defs {
		value, ok := values[def.Name]
		if !ok {
			t.Fatalf("missing test value for %s", def.Name)
		}
		labels := recorderValidLabels(t, def)
		for range workersPerMetric {
			wg.Add(1)
			go func(name string, labels metrics.Labels, value float64) {
				defer wg.Done()
				<-start
				for range recordsPerWorker {
					rec.RecordHistogram(name, labels, value)
				}
			}(def.Name, labels, value)
		}
	}
	close(start)
	wg.Wait()

	for _, def := range defs {
		if got := tracker.callCount(def.Name); got != 1 {
			t.Errorf("Float64Histogram calls for %s = %d, want 1", def.Name, got)
		}
	}
	if got := tracker.totalCalls(); got != len(defs) {
		t.Errorf("total Float64Histogram calls = %d, want %d", got, len(defs))
	}
	if got := tracker.maxConcurrentCalls(); got != 1 {
		t.Errorf("max concurrent Float64Histogram calls = %d, want 1", got)
	}

	inProcess := rd.Histograms()
	if len(inProcess) != len(defs) {
		t.Fatalf("in-process histograms = %d, want %d", len(inProcess), len(defs))
	}
	rm := collectResourceMetrics(t, reader)
	if metricCount(rm) != len(defs) {
		t.Fatalf("collection has %d metrics, want %d", metricCount(rm), len(defs))
	}
	for _, def := range defs {
		labels := recorderValidLabels(t, def)
		value := values[def.Name]
		wantCount := uint64(workersPerMetric * recordsPerWorker)
		wantSum := float64(wantCount) * value
		wantOTelBuckets := scaleBucketCounts(expectedOTelBucketCountsFor(def.Bounds, value), wantCount)
		wantInProcessCounts := expectedInProcessBucketCountsFor(def.Bounds, value, wantCount)

		inProcessHist := findRecorderHistogram(t, inProcess, def.Name, labels)
		if !slices.Equal(inProcessHist.Bounds, def.Bounds) {
			t.Errorf("%s in-process bounds = %v, want %v", def.Name, inProcessHist.Bounds, def.Bounds)
		}
		if !slices.Equal(inProcessHist.Counts, wantInProcessCounts) {
			t.Errorf("%s in-process counts = %v, want %v", def.Name, inProcessHist.Counts, wantInProcessCounts)
		}
		if inProcessHist.Count != wantCount || inProcessHist.Sum != wantSum {
			t.Errorf("%s in-process count=%d sum=%v, want %d and %v", def.Name, inProcessHist.Count, inProcessHist.Sum, wantCount, wantSum)
		}

		hist, ok := findOTelHistogram(t, rm, def.Name)
		if !ok {
			t.Errorf("collection lacks %s", def.Name)
			continue
		}
		if len(hist.DataPoints) != 1 {
			t.Errorf("%s has %d data points, want 1", def.Name, len(hist.DataPoints))
			continue
		}
		point := hist.DataPoints[0]
		if !maps.Equal(attributeMap(t, point.Attributes), labels) {
			t.Errorf("%s attributes = %v, want %v", def.Name, attributeMap(t, point.Attributes), labels)
		}
		if !slices.Equal(point.Bounds, def.Bounds) {
			t.Errorf("%s OTel bounds = %v, want %v", def.Name, point.Bounds, def.Bounds)
		}
		if point.Count != wantCount || point.Sum != wantSum {
			t.Errorf("%s OTel count=%d sum=%v, want %d and %v", def.Name, point.Count, point.Sum, wantCount, wantSum)
		}
		if !slices.Equal(point.BucketCounts, wantOTelBuckets) {
			t.Errorf("%s OTel bucket counts = %v, want %v", def.Name, point.BucketCounts, wantOTelBuckets)
		}
	}
}

// TestRecorderOTelFailureProviderStillRecordsInProcess checks a provider whose instrument creation always fails keeps in-process counts.
func TestRecorderOTelFailureProviderStillRecordsInProcess(t *testing.T) {
	rec, rd := metrics.NewWithMeterProvider(otelFailingMeterProvider{}, nil)
	labels := metrics.Labels{"target": "main", "project": "acme/app"}
	rec.RecordHistogram("devflow_tick_duration_seconds", labels, 0.5)
	rec.RecordHistogram("devflow_tick_duration_seconds", labels, 1)
	got := rd.Histograms()
	if len(got) != 1 {
		t.Fatalf("got %d histograms, want 1", len(got))
	}
	if got[0].Count != 2 || got[0].Sum != 1.5 {
		t.Errorf("count=%d sum=%v, want 2 and 1.5", got[0].Count, got[0].Sum)
	}
}
