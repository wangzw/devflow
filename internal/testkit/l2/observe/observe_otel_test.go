// Handoff notes for 3.10 and 3.15:
//   - Fixture usage: startObserveMetricsFixture and
//     startObserveMetricsTwoProjectFixture wrap 3.5's startObserveL2* fixtures
//     with observe.enabled=true and observe.metrics=true. Pass
//     testkit.WithManualReader(reader) to collect OTel data through the 3.4
//     Harness ManualReader. Reuse observeMetricsGet,
//     requireObserveMetricsSuccess, parseObserveMetrics, doc.scalar,
//     doc.histogram, requireObserveMetricsCatalogOnly/Sorted and
//     observeReportMetricsTrainConfig. 3.5-owned files
//     (doc_test.go, helpers_test.go, observe_report_changes_helpers_test.go,
//     observe_report_changes_test.go, observe_views_test.go) remain untouched.
//   - Behavior names delivered by unit 3.6: TestObserveMetricsEndpointContract,
//     TestObserveMetricsPrometheusFormat, TestObserveReportMetricsGaugesAndHistograms,
//     TestObserveReportMetricsSnapshotGauges, TestObserveReportMetricsProcessHistograms,
//     TestObserveCountersFlows, TestObserveOTelManualReaderContract,
//     TestObserveOTelSkipRegistrationAndUnregister, TestObserveOTelRaceSafety.
//   - 3.10 extends these flows for behavioral observability scenarios; 3.15
//     owns the full catalog/OTel integration behavior suite. Malformed or
//     out-of-catalog report histogram entries cannot be injected through the
//     real train report flow; these L2 tests assert catalog, bounds and count
//     invariants on every emitted histogram, while production unit tests cover
//     rejection of malformed histogram entries.
package observe

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/testkit"
)

type observeOtelTrackingProvider struct {
	otelmetric.MeterProvider
	mu     sync.Mutex
	scopes []string
}

func (p *observeOtelTrackingProvider) Meter(name string, opts ...otelmetric.MeterOption) otelmetric.Meter {
	p.mu.Lock()
	p.scopes = append(p.scopes, name)
	p.mu.Unlock()
	return p.MeterProvider.Meter(name, opts...)
}

func (p *observeOtelTrackingProvider) scopesSnapshot() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.scopes)
}

func observeOtelCollect(t testing.TB, reader *sdkmetric.ManualReader) metricdata.ResourceMetrics {
	t.Helper()
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		t.Fatalf("observe l2: collecting OTel metrics: %v", err)
	}
	return collected
}

// observeOtelWaitEntries polls the ManualReader in a bounded harness wait
// until ready reports the observe middleware's post-response metrics have been
// recorded.
func observeOtelWaitEntries(t testing.TB, h *testkit.Harness, reader *sdkmetric.ManualReader,
	what string, ready func(map[string]metricdata.Metrics) bool,
) map[string]metricdata.Metrics {
	t.Helper()
	var entries map[string]metricdata.Metrics
	h.WaitFor(what, func() bool {
		entries = observeOtelMetricEntries(t, observeOtelCollect(t, reader))
		return ready(entries)
	})
	return entries
}

func observeOtelHasCounterPoint(t testing.TB, entries map[string]metricdata.Metrics,
	name string, labels map[string]string, want int64,
) bool {
	t.Helper()
	points, ok := observeOtelPoints(t, entries, name)
	if !ok {
		return false
	}
	for _, point := range points {
		if point.Int == want && observeMetricsSameLabels(point.Attributes, labels) {
			return true
		}
	}
	return false
}

func observeOtelMetricsHistogramRecorded(doc *observeMetricsDocument, name string, labels map[string]string) bool {
	family, ok := doc.ByName[name]
	if !ok {
		return false
	}
	for _, sample := range family.Samples {
		if sample.Name == name+"_count" && sample.Value >= 1 && observeMetricsSameLabels(sample.Labels, labels) {
			return true
		}
	}
	return false
}

func observeOtelAttributes(t testing.TB, set attribute.Set) map[string]string {
	t.Helper()
	out := make(map[string]string, set.Len())
	for _, kv := range set.ToSlice() {
		if kv.Value.Type() != attribute.STRING {
			t.Fatalf("observe l2: OTel attribute %q type = %v, want string", kv.Key, kv.Value.Type())
		}
		out[string(kv.Key)] = kv.Value.AsString()
	}
	return out
}

type observeOtelPoint struct {
	Attributes map[string]string
	Float      float64
	Int        int64
	Count      uint64
	Sum        float64
	Bounds     []float64
}

func observeOtelMetricEntries(t testing.TB, rm metricdata.ResourceMetrics) map[string]metricdata.Metrics {
	t.Helper()
	entries := make(map[string]metricdata.Metrics)
	owners := make(map[string]string)
	for _, scope := range rm.ScopeMetrics {
		if scope.Scope.Name != metrics.MeterScopeName {
			t.Errorf("observe l2: OTel scope = %q, want %q", scope.Scope.Name, metrics.MeterScopeName)
		}
		for _, item := range scope.Metrics {
			if owner, duplicate := owners[item.Name]; duplicate {
				t.Errorf("observe l2: OTel metric %q appears in scopes %q and %q", item.Name, owner, scope.Scope.Name)
				continue
			}
			owners[item.Name] = scope.Scope.Name
			entries[item.Name] = item
		}
	}
	return entries
}

func observeOtelPoints(t testing.TB, entries map[string]metricdata.Metrics, name string) ([]observeOtelPoint, bool) {
	t.Helper()
	item, ok := entries[name]
	if !ok {
		return nil, false
	}
	var points []observeOtelPoint
	switch data := item.Data.(type) {
	case metricdata.Gauge[float64]:
		for _, point := range data.DataPoints {
			points = append(points, observeOtelPoint{
				Attributes: observeOtelAttributes(t, point.Attributes),
				Float:      point.Value,
			})
		}
	case metricdata.Sum[int64]:
		for _, point := range data.DataPoints {
			points = append(points, observeOtelPoint{
				Attributes: observeOtelAttributes(t, point.Attributes),
				Int:        point.Value,
			})
		}
	case metricdata.Sum[float64]:
		for _, point := range data.DataPoints {
			points = append(points, observeOtelPoint{
				Attributes: observeOtelAttributes(t, point.Attributes),
				Float:      point.Value,
			})
		}
	case metricdata.Histogram[float64]:
		for _, point := range data.DataPoints {
			points = append(points, observeOtelPoint{
				Attributes: observeOtelAttributes(t, point.Attributes),
				Count:      point.Count,
				Sum:        point.Sum,
				Bounds:     slices.Clone(point.Bounds),
			})
		}
	default:
		t.Fatalf("observe l2: OTel metric %q has unexpected data type %T", name, item.Data)
	}
	return points, true
}

func observeOtelFindPoint(t testing.TB, points []observeOtelPoint, labels map[string]string) observeOtelPoint {
	t.Helper()
	var matches []observeOtelPoint
	for _, point := range points {
		if observeMetricsSameLabels(point.Attributes, labels) {
			matches = append(matches, point)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("observe l2: OTel point %v matched %d points, want 1; all points: %+v",
			labels, len(matches), points)
	}
	return matches[0]
}

func requireObserveOtelNoDuplicatePoints(t testing.TB, entries map[string]metricdata.Metrics) {
	t.Helper()
	for name := range entries {
		points, _ := observeOtelPoints(t, entries, name)
		seen := make(map[string]struct{}, len(points))
		for _, point := range points {
			signature := observeMetricsLabelSignature(point.Attributes)
			if _, duplicate := seen[signature]; duplicate {
				t.Errorf("observe l2: OTel metric %q has duplicate data point attributes %v", name, point.Attributes)
			}
			seen[signature] = struct{}{}
		}
	}
}

func observeMetricsLabelSignature(labels map[string]string) string {
	keys := observeMetricsSortedKeys(labels)
	var b strings.Builder
	for _, key := range keys {
		b.WriteString(key)
		b.WriteByte('=')
		b.WriteString(labels[key])
		b.WriteByte(0)
	}
	return b.String()
}

func requireObserveOtelCatalogShapes(t testing.TB, entries map[string]metricdata.Metrics) {
	t.Helper()
	for name, item := range entries {
		def, ok := metrics.LookupMetric(name)
		if !ok {
			t.Errorf("observe l2: OTel emitted out-of-catalog metric %q", name)
			continue
		}
		labelNames := make([]string, 0, len(def.Labels))
		for _, label := range def.Labels {
			labelNames = append(labelNames, label.Name)
		}
		slices.Sort(labelNames)
		switch def.Type {
		case metrics.MetricTypeGauge:
			data, ok := item.Data.(metricdata.Gauge[float64])
			if !ok {
				t.Errorf("observe l2: OTel gauge %q data type = %T", name, item.Data)
				continue
			}
			if len(data.DataPoints) == 0 {
				t.Errorf("observe l2: OTel gauge %q has no data points", name)
			}
			for _, point := range data.DataPoints {
				attrs := observeOtelAttributes(t, point.Attributes)
				if got := observeMetricsSortedKeys(attrs); !slices.Equal(got, labelNames) {
					t.Errorf("observe l2: OTel gauge %q attribute keys = %v, want %v", name, got, labelNames)
				}
				if !metrics.ValidLabels(def, attrs) {
					t.Errorf("observe l2: OTel gauge %q labels %v are invalid for the catalog", name, attrs)
				}
			}
		case metrics.MetricTypeCounter:
			data, ok := item.Data.(metricdata.Sum[int64])
			if !ok {
				t.Errorf("observe l2: OTel counter %q data type = %T, want Sum[int64]", name, item.Data)
				continue
			}
			if !data.IsMonotonic {
				t.Errorf("observe l2: OTel counter %q IsMonotonic = false, want true", name)
			}
			if len(data.DataPoints) == 0 {
				t.Errorf("observe l2: OTel counter %q has no data points", name)
			}
			for _, point := range data.DataPoints {
				attrs := observeOtelAttributes(t, point.Attributes)
				if got := observeMetricsSortedKeys(attrs); !slices.Equal(got, labelNames) {
					t.Errorf("observe l2: OTel counter %q attribute keys = %v, want %v", name, got, labelNames)
				}
				if !metrics.ValidLabels(def, attrs) {
					t.Errorf("observe l2: OTel counter %q labels %v are invalid for the catalog", name, attrs)
				}
			}
		case metrics.MetricTypeHistogram:
			data, ok := item.Data.(metricdata.Histogram[float64])
			if !ok {
				t.Errorf("observe l2: OTel histogram %q data type = %T, want Histogram[float64]", name, item.Data)
				continue
			}
			if len(data.DataPoints) == 0 {
				t.Errorf("observe l2: OTel histogram %q has no data points", name)
			}
			for _, point := range data.DataPoints {
				if !slices.Equal(point.Bounds, def.Bounds) {
					t.Errorf("observe l2: OTel histogram %q bounds = %v, want %v", name, point.Bounds, def.Bounds)
				}
				attrs := observeOtelAttributes(t, point.Attributes)
				if got := observeMetricsSortedKeys(attrs); !slices.Equal(got, labelNames) {
					t.Errorf("observe l2: OTel histogram %q attribute keys = %v, want %v", name, got, labelNames)
				}
				if !metrics.ValidLabels(def, attrs) {
					t.Errorf("observe l2: OTel histogram %q labels %v are invalid for the catalog", name, attrs)
				}
			}
		}
	}
}

// TestObserveOTelManualReaderContract checks the devflow OTel scope, callback
// gauge/counter attributes with project and reference labels, the sync
// histogram bridge, and the absence of duplicate samples.
func TestObserveOTelManualReaderContract(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	f := startObserveMetricsFixture(t, nil, testkit.WithManualReader(reader))
	now := f.H.Clock().Now().UTC()
	seg := observeL2InsertSegment(t, f.H, f.A.Name, observeL2SegmentSeed{
		Branch: "train/main/otel-contract", Kind: "segment", Base: "base-otel", Head: "head-otel",
		Tag: "otel-contract", RequestedBy: "otel-test", State: "landed",
		AcceptedAt: now.Add(-2 * time.Minute), Ended: now.Add(-time.Minute),
	})
	observeL2InsertRun(t, f.H, f.A.Name, seg, 9101, "passed", now.Add(-90*time.Second), now.Add(-80*time.Second))
	observeL2SeedEvents(t, f.H, f.A.Name, observeL2TargetMain, []observeL2EventSeed{
		{
			Type: "segment_accepted", At: now.Add(-90 * time.Second),
			Payload: map[string]any{"schema_version": 1, "segment_id": seg, "kind": "segment"},
		},
		{
			Type: "run_finished", At: now.Add(-30 * time.Second),
			Payload: map[string]any{"schema_version": 2, "segment_id": seg},
		},
	})
	f.Get(f.A.Name, observeL2TrainsPath).RequireOK(t)
	f.Get(f.A.Name, observeL2ReportPath).RequireOK(t)
	f.Get(f.A.Name, observeL2ChangesTargetPath(observeL2TargetMain),
		observeL2WithQuery("cursor", "0"),
		observeL2WithQuery("wait", "0")).RequireOK(t)

	entries := observeOtelWaitEntries(t, f.H, reader, "observe request counters", func(entries map[string]metricdata.Metrics) bool {
		for _, operation := range []string{"observe.trains", "observe.report", "observe.changes"} {
			if !observeOtelHasCounterPoint(t, entries, "devflow_observe_requests_total", map[string]string{
				"project": f.A.Name, "operation": operation, "status": "200",
			}, 1) {
				return false
			}
		}
		return true
	})
	if len(entries) == 0 {
		t.Fatal("observe l2: ManualReader collected no OTel metrics with observe metrics enabled")
	}
	requireObserveOtelCatalogShapes(t, entries)
	requireObserveOtelNoDuplicatePoints(t, entries)

	openSegments, ok := observeOtelPoints(t, entries, "devflow_open_segments")
	if !ok {
		t.Fatal("observe l2: OTel output lacks devflow_open_segments")
	}
	accepted := observeOtelFindPoint(t, openSegments, map[string]string{
		"project": f.A.Name, "target": observeL2TargetMain, "state": "accepted",
	})
	if accepted.Float != 0 {
		t.Errorf("observe l2: OTel devflow_open_segments accepted = %v, want 0", accepted.Float)
	}
	landedPoints, ok := observeOtelPoints(t, entries, "devflow_landed_30d")
	if !ok {
		t.Fatal("observe l2: OTel output lacks devflow_landed_30d")
	}
	landedPoint := observeOtelFindPoint(t, landedPoints, map[string]string{
		"project": f.A.Name, "target": observeL2TargetMain,
	})
	if landedPoint.Float != 1 {
		t.Errorf("observe l2: OTel devflow_landed_30d = %v, want 1", landedPoint.Float)
	}
	checkRunPoints, ok := observeOtelPoints(t, entries, "devflow_check_runs_30d")
	if !ok {
		t.Fatal("observe l2: OTel output lacks devflow_check_runs_30d")
	}
	checkRunPoint := observeOtelFindPoint(t, checkRunPoints, map[string]string{
		"project": f.A.Name, "target": observeL2TargetMain, "result": "passed",
	})
	if checkRunPoint.Float != 1 {
		t.Errorf("observe l2: OTel devflow_check_runs_30d passed = %v, want 1", checkRunPoint.Float)
	}

	requestPoints, ok := observeOtelPoints(t, entries, "devflow_observe_requests_total")
	if !ok {
		t.Fatal("observe l2: OTel output lacks devflow_observe_requests_total")
	}
	for _, operation := range []string{"observe.trains", "observe.report", "observe.changes"} {
		point := observeOtelFindPoint(t, requestPoints, map[string]string{
			"project": f.A.Name, "operation": operation, "status": "200",
		})
		if point.Int != 1 {
			t.Errorf("observe l2: OTel observe requests %s = %d, want 1", operation, point.Int)
		}
	}
	deliveredPoints, ok := observeOtelPoints(t, entries, "devflow_observe_events_delivered_total")
	if !ok {
		t.Fatal("observe l2: OTel output lacks devflow_observe_events_delivered_total")
	}
	deliveredPoint := observeOtelFindPoint(t, deliveredPoints, map[string]string{
		"project": f.A.Name, "type": "segment_accepted",
	})
	if deliveredPoint.Int != 1 {
		t.Errorf("observe l2: OTel delivered segment_accepted = %d, want 1", deliveredPoint.Int)
	}
	incompatiblePoints, ok := observeOtelPoints(t, entries, "devflow_observe_schema_incompatible_total")
	if !ok {
		t.Fatal("observe l2: OTel output lacks devflow_observe_schema_incompatible_total")
	}
	incompatiblePoint := observeOtelFindPoint(t, incompatiblePoints, map[string]string{
		"project": f.A.Name, "target": observeL2TargetMain, "event_type": "run_finished",
	})
	if incompatiblePoint.Int != 1 {
		t.Errorf("observe l2: OTel schema incompatible run_finished = %d, want 1", incompatiblePoint.Int)
	}

	operationPoints, ok := observeOtelPoints(t, entries, "devflow_operation_duration_seconds")
	if !ok {
		t.Fatal("observe l2: OTel output lacks sync histogram devflow_operation_duration_seconds")
	}
	operationPoint := observeOtelFindPoint(t, operationPoints, map[string]string{
		"project": f.A.Name, "operation": "observe.report", "status": "200",
	})
	if operationPoint.Count != 1 || operationPoint.Sum != 0 {
		t.Errorf("observe l2: OTel observe.report duration count/sum = %d/%v, want 1/0",
			operationPoint.Count, operationPoint.Sum)
	}
	operationDef, _ := metrics.LookupMetric("devflow_operation_duration_seconds")
	if !slices.Equal(operationPoint.Bounds, operationDef.Bounds) {
		t.Errorf("observe l2: OTel operation duration bounds = %v, want %v",
			operationPoint.Bounds, operationDef.Bounds)
	}
	waitPoints, ok := observeOtelPoints(t, entries, "devflow_events_wait_seconds")
	if !ok {
		t.Fatal("observe l2: OTel output lacks sync histogram devflow_events_wait_seconds")
	}
	waitPoint := observeOtelFindPoint(t, waitPoints, map[string]string{
		"project": f.A.Name, "operation": "observe.changes",
	})
	if waitPoint.Count != 1 || waitPoint.Sum != 0 {
		t.Errorf("observe l2: OTel observe.changes wait count/sum = %d/%v, want 1/0",
			waitPoint.Count, waitPoint.Sum)
	}

	recollected := observeOtelMetricEntries(t, observeOtelCollect(t, reader))
	requireObserveOtelNoDuplicatePoints(t, recollected)
	if len(recollected) != len(entries) {
		t.Errorf("observe l2: recollected OTel metric count = %d, want %d", len(recollected), len(entries))
	}
	reRequestPoints, _ := observeOtelPoints(t, recollected, "devflow_observe_requests_total")
	reRequest := observeOtelFindPoint(t, reRequestPoints, map[string]string{
		"project": f.A.Name, "operation": "observe.report", "status": "200",
	})
	if reRequest.Int != 1 {
		t.Errorf("observe l2: recollected observe.report request count = %d, want 1", reRequest.Int)
	}
}

func requireObserveOtelNoObservablePoints(t testing.TB, entries map[string]metricdata.Metrics) {
	t.Helper()
	for name, item := range entries {
		def, ok := metrics.LookupMetric(name)
		if !ok || (def.Type != metrics.MetricTypeGauge && def.Type != metrics.MetricTypeCounter) {
			continue
		}
		var points int
		switch data := item.Data.(type) {
		case metricdata.Gauge[float64]:
			points = len(data.DataPoints)
		case metricdata.Sum[int64]:
			points = len(data.DataPoints)
		case metricdata.Sum[float64]:
			points = len(data.DataPoints)
		default:
			t.Fatalf("observe l2: observable metric %q has unexpected data type %T", name, item.Data)
		}
		if points != 0 {
			t.Errorf("observe l2: observable metric %q still has %d data points after stop", name, points)
		}
	}
}

// TestObserveOTelSkipRegistrationAndUnregister checks that default-disabled
// and observe.metrics=false skip MeterProvider registration, that a missing
// provider keeps in-process collection working, and that stopping the service
// unregisters the observe callback.
func TestObserveOTelSkipRegistrationAndUnregister(t *testing.T) {
	t.Run("default_disabled_skips_registration", func(t *testing.T) {
		reader := sdkmetric.NewManualReader()
		sdkProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		t.Cleanup(func() {
			if err := sdkProvider.Shutdown(context.Background()); err != nil {
				t.Errorf("observe l2: shutting down provider: %v", err)
			}
		})
		tracking := &observeOtelTrackingProvider{MeterProvider: sdkProvider}
		h := startObserveL2DefaultOffHarness(t, testkit.WithMeterProvider(tracking))
		h.Register(observeL2ProjectA, observeL2TargetMain)
		client := newObserveL2HTTP(t, h)
		observeMetricsGet(t, client, observeL2WithProject(observeL2ProjectA)).RequireStatus(t, http.StatusNotFound)
		entries := observeOtelMetricEntries(t, observeOtelCollect(t, reader))
		if len(entries) != 0 {
			t.Errorf("observe l2: default-disabled host exported OTel metrics: %v", len(entries))
		}
		if scopes := tracking.scopesSnapshot(); len(scopes) != 0 {
			t.Errorf("observe l2: default-disabled host requested OTel scopes %v, want none", scopes)
		}
	})

	t.Run("metrics_off_skips_registration", func(t *testing.T) {
		reader := sdkmetric.NewManualReader()
		sdkProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		t.Cleanup(func() {
			if err := sdkProvider.Shutdown(context.Background()); err != nil {
				t.Errorf("observe l2: shutting down provider: %v", err)
			}
		})
		tracking := &observeOtelTrackingProvider{MeterProvider: sdkProvider}
		f := startObserveL2Fixture(t, testkit.WithMeterProvider(tracking))
		f.Get(f.A.Name, observeL2TrainsPath).RequireOK(t)
		observeMetricsGet(t, f.HTTP, observeL2WithProject(f.A.Name)).RequireStatus(t, http.StatusNotFound)
		entries := observeOtelMetricEntries(t, observeOtelCollect(t, reader))
		if len(entries) != 0 {
			t.Errorf("observe l2: metrics-off host exported OTel metrics: %v", len(entries))
		}
		if scopes := tracking.scopesSnapshot(); len(scopes) != 0 {
			t.Errorf("observe l2: metrics-off host requested OTel scopes %v, want none", scopes)
		}
	})

	t.Run("missing_provider_keeps_in_process_metrics", func(t *testing.T) {
		f := startObserveMetricsFixture(t, nil)
		f.Get(f.A.Name, observeL2ReportPath).RequireOK(t)
		var resp *observeL2Response
		f.H.WaitFor("missing-provider observe.report duration", func() bool {
			resp = observeMetricsGet(t, f.HTTP, observeL2WithProject(f.A.Name))
			if resp.Status != http.StatusOK {
				return true
			}
			return observeOtelMetricsHistogramRecorded(parseObserveMetrics(t, resp.Body),
				"devflow_operation_duration_seconds", map[string]string{
					"project": f.A.Name, "operation": "observe.report", "status": "200",
				})
		})
		doc := requireObserveMetricsSuccess(t, resp)
		requireObserveMetricsCatalogOnly(t, doc)
		requireObserveMetricsSorted(t, doc)
		duration := doc.histogram(t, "devflow_operation_duration_seconds", map[string]string{
			"project": f.A.Name, "operation": "observe.report", "status": "200",
		})
		if duration.Count != 1 || duration.Sum != 0 {
			t.Errorf("observe l2: missing-provider observe.report duration count/sum = %d/%v, want 1/0",
				duration.Count, duration.Sum)
		}
	})

	t.Run("unregister_on_stop", func(t *testing.T) {
		reader := sdkmetric.NewManualReader()
		sdkProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		t.Cleanup(func() {
			if err := sdkProvider.Shutdown(context.Background()); err != nil {
				t.Errorf("observe l2: shutting down provider: %v", err)
			}
		})
		f := startObserveMetricsFixture(t, nil, testkit.WithMeterProvider(sdkProvider))
		f.Get(f.A.Name, observeL2ReportPath).RequireOK(t)
		beforeEntries := observeOtelWaitEntries(t, f.H, reader, "observe.report request counter", func(entries map[string]metricdata.Metrics) bool {
			return observeOtelHasCounterPoint(t, entries, "devflow_observe_requests_total", map[string]string{
				"project": f.A.Name, "operation": "observe.report", "status": "200",
			}, 1)
		})
		queuePoints, ok := observeOtelPoints(t, beforeEntries, "devflow_queue_depth")
		if !ok || len(queuePoints) == 0 {
			t.Fatalf("observe l2: before stop devflow_queue_depth points = %v, %v; want present", queuePoints, ok)
		}
		requestPoints, ok := observeOtelPoints(t, beforeEntries, "devflow_observe_requests_total")
		if !ok || len(requestPoints) == 0 {
			t.Fatalf("observe l2: before stop recall request points present = %v; want gauge/counter callback", ok)
		}

		f.H.Stop()
		afterEntries := observeOtelMetricEntries(t, observeOtelCollect(t, reader))
		requireObserveOtelNoObservablePoints(t, afterEntries)
	})
}

// TestObserveOTelRaceSafety runs concurrent observe requests and ManualReader
// collections under the race detector and checks the collected scope remains
// duplicate-free.
func TestObserveOTelRaceSafety(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	f := startObserveMetricsTwoProjectFixture(t, nil, testkit.WithManualReader(reader))

	var wg sync.WaitGroup
	errCh := make(chan error, 128)
	for _, project := range []string{f.A.Name, f.B.Name} {
		project := project
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := 0; index < 4; index++ {
				for _, path := range []string{
					observeL2TrainsPath,
					observeL2ReportPath,
					observeL2ChangesTargetPath(observeL2TargetMain),
					observeL2MetricsPath,
				} {
					opts := []observeL2RequestOption{observeL2WithProject(project)}
					if strings.Contains(path, "/changes") {
						opts = append(opts, observeL2WithQuery("cursor", "0"), observeL2WithQuery("wait", "0"))
					}
					resp, err := f.HTTP.Do(http.MethodGet, project, path, nil, opts...)
					if err != nil {
						errCh <- fmt.Errorf("%s %s: %w", project, path, err)
						return
					}
					if resp.Status != http.StatusOK {
						errCh <- fmt.Errorf("%s %s status = %d, want 200", project, path, resp.Status)
						return
					}
				}
			}
		}()
	}
	for collector := 0; collector < 2; collector++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := 0; index < 4; index++ {
				var collected metricdata.ResourceMetrics
				if err := reader.Collect(context.Background(), &collected); err != nil {
					errCh <- fmt.Errorf("collecting OTel metrics: %w", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}

	entries := observeOtelMetricEntries(t, observeOtelCollect(t, reader))
	requireObserveOtelCatalogShapes(t, entries)
	requireObserveOtelNoDuplicatePoints(t, entries)
	if len(entries) == 0 {
		t.Fatal("observe l2: concurrent race run collected no OTel metrics")
	}
}
