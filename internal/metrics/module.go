package metrics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/vislake/speed/pkg/core"
	speedlog "github.com/vislake/speed/pkg/log"
	"github.com/vislake/speed/pkg/observability"
)

// ModuleName is the name under which the metrics module registers.
const ModuleName = "metrics"

// Module returns the speed module descriptor for the shared metrics recorder.
// It requires the meter provider and the speed logging capability optionally;
// a missing meter provider keeps recording in-process only, and a missing
// logger falls back to the speed bootstrap logger named metrics. It provides
// Recorder and Reader from one instance, and the host registers this
// descriptor explicitly.
func Module() core.Module {
	return core.Module{
		Name: ModuleName,
		Requires: []core.Requirement{
			{Token: (*observability.MeterProvider)(nil), Optional: true},
			{Token: (*speedlog.Logger)(nil), Optional: true},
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
			logger, err := resolveMetricsLogger(reg)
			if err != nil {
				return nil, err
			}
			rec, _ := NewWithMeterProvider(mp, logger)
			return rec, nil
		},
	}
}

func resolveMetricsLogger(reg *core.Registry) (*slog.Logger, error) {
	offered, err := core.Resolve[speedlog.Logger](reg)
	switch {
	case err == nil && offered != nil:
		if logger := offered.Named(ModuleName); logger != nil {
			return logger, nil
		}
	case err != nil && !errors.Is(err, core.ErrMissingProvider):
		return nil, fmt.Errorf("%s: resolving the logging capability: %w", ModuleName, err)
	}
	return speedlog.Default().With(speedlog.ModuleAttrKey, ModuleName), nil
}
