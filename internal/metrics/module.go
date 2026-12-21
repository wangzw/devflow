package metrics

import (
	"context"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/observability"
)

// ModuleName is the name under which the metrics module registers.
const ModuleName = "metrics"

// Module returns the speed module descriptor for the shared metrics recorder.
// It requires the meter provider optionally, so a missing provider keeps
// recording in-process only, and provides Recorder and Reader from one
// instance. The host registers this descriptor explicitly.
func Module() core.Module {
	return core.Module{
		Name: ModuleName,
		Requires: []core.Requirement{
			{Token: (*observability.MeterProvider)(nil), Optional: true},
		},
		Provides: []core.Provision{
			{Token: (*Recorder)(nil)},
			{Token: (*Reader)(nil)},
		},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			var mp observability.MeterProvider
			if provider, err := core.Resolve[observability.MeterProvider](reg); err == nil {
				mp = provider
			}
			rec, _ := NewWithMeterProvider(mp)
			return rec, nil
		},
	}
}
