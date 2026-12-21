package observe

import (
	"context"
	"fmt"
	"sync"

	"github.com/vislake/speed/pkg/observability"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"

	"github.com/wangzw/devflow/internal/metrics"
)

// otelMetrics owns the observable gauge and counter callback registered on an
// optional MeterProvider for one metrics service.
type otelMetrics struct {
	svc *metricsService
	mp  observability.MeterProvider

	mu           sync.Mutex
	registered   bool
	registration otelmetric.Registration
}

func newOTelMetrics(svc *metricsService, mp observability.MeterProvider) *otelMetrics {
	return &otelMetrics{svc: svc, mp: mp}
}

func (o *otelMetrics) registerOTel() error {
	if o == nil || o.svc == nil || !o.svc.cfg.Enabled || !o.svc.cfg.Metrics || o.mp == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.registered {
		return nil
	}

	meter := o.mp.Meter(metrics.MeterScopeName)
	gauges := make(map[string]otelmetric.Float64ObservableGauge)
	counters := make(map[string]otelmetric.Int64ObservableCounter)
	var observables []otelmetric.Observable
	for _, def := range metrics.Catalog() {
		switch def.Type {
		case metrics.MetricTypeGauge:
			instrument, err := meter.Float64ObservableGauge(
				def.Name,
				otelmetric.WithUnit(def.Unit),
				otelmetric.WithDescription(def.Help),
			)
			if err != nil {
				return fmt.Errorf("observe: create OTel gauge %s: %w", def.Name, err)
			}
			gauges[def.Name] = instrument
			observables = append(observables, instrument)
		case metrics.MetricTypeCounter:
			instrument, err := meter.Int64ObservableCounter(
				def.Name,
				otelmetric.WithUnit(def.Unit),
				otelmetric.WithDescription(def.Help),
			)
			if err != nil {
				return fmt.Errorf("observe: create OTel counter %s: %w", def.Name, err)
			}
			counters[def.Name] = instrument
			observables = append(observables, instrument)
		}
	}

	registration, err := meter.RegisterCallback(func(ctx context.Context, observer otelmetric.Observer) error {
		if ctx == nil {
			ctx = context.Background()
		}
		o.observeOTel(ctx, observer, gauges, counters)
		return nil
	}, observables...)
	if err != nil {
		return fmt.Errorf("observe: register OTel callback: %w", err)
	}
	o.registration = registration
	o.registered = true
	return nil
}

func (o *otelMetrics) observeOTel(ctx context.Context, observer otelmetric.Observer,
	gauges map[string]otelmetric.Float64ObservableGauge, counters map[string]otelmetric.Int64ObservableCounter,
) {
	if o == nil || o.svc == nil || observer == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	result := o.svc.collect(ctx, "", "")
	if result.immediateError != nil {
		o.svc.logCollectFailed(ctx, "", "", result.immediateError)
		return
	}
	if result.targetCount > 0 && result.succeeded == 0 {
		return
	}
	metricsSortSamples(result.samples)
	for _, sample := range result.samples {
		attributes := metricsLabelAttributes(sample.Labels)
		var options []otelmetric.ObserveOption
		if len(attributes) > 0 {
			options = append(options, otelmetric.WithAttributes(attributes...))
		}
		switch sample.Type {
		case metrics.MetricTypeGauge:
			instrument, ok := gauges[sample.Name]
			if !ok {
				continue
			}
			observer.ObserveFloat64(instrument, sample.Value, options...)
		case metrics.MetricTypeCounter:
			instrument, ok := counters[sample.Name]
			if !ok {
				continue
			}
			observer.ObserveInt64(instrument, int64(sample.Value), options...)
		}
	}
}

func metricsLabelAttributes(labels map[string]string) []attribute.KeyValue {
	if len(labels) == 0 {
		return nil
	}
	keys := promSortedLabelKeys(labels)
	attributes := make([]attribute.KeyValue, 0, len(keys))
	for _, key := range keys {
		attributes = append(attributes, attribute.String(key, labels[key]))
	}
	return attributes
}

func (o *otelMetrics) unregisterOTel() error {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	if !o.registered {
		o.mu.Unlock()
		return nil
	}
	registration := o.registration
	o.registration = nil
	o.registered = false
	o.mu.Unlock()
	if registration == nil {
		return nil
	}
	return registration.Unregister()
}
