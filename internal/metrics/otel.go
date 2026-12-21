package metrics

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// MeterScopeName is the OTel instrumentation scope used by the shared metrics
// package.
const MeterScopeName = "merge-train/observe"

func (r *recorder) recordOTel(def MetricDefinition, labels Labels, seconds float64) {
	if r.meter == nil {
		return
	}
	inst, ok := r.instrument(def)
	if !ok {
		return
	}
	attrs := make([]attribute.KeyValue, 0, len(def.Labels))
	for _, l := range def.Labels {
		attrs = append(attrs, attribute.String(l.Name, labels[l.Name]))
	}
	inst.Record(context.Background(), seconds, metric.WithAttributes(attrs...))
}

func (r *recorder) instrument(def MetricDefinition) (metric.Float64Histogram, bool) {
	r.instMu.Lock()
	defer r.instMu.Unlock()
	if _, failed := r.failedInstruments[def.Name]; failed {
		return nil, false
	}
	if inst, ok := r.instruments[def.Name]; ok {
		return inst, true
	}
	inst, err := r.meter.Float64Histogram(def.Name, metric.WithExplicitBucketBoundaries(def.Bounds...))
	if err != nil {
		r.failedInstruments[def.Name] = struct{}{}
		slog.Warn("metrics: OTel histogram instrument creation failed; recording in-process only", "metric", def.Name, "error", err)
		return nil, false
	}
	r.instruments[def.Name] = inst
	return inst, true
}
