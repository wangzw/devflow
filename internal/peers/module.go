package peers

import (
	"context"
	"errors"

	"github.com/vislake/speed/pkg/core"
	speedlog "github.com/vislake/speed/pkg/log"
)

// Module returns the peers module descriptor. It takes an optional logger,
// provides Service, and declares no resources.
func Module(o Options) core.Module {
	return core.Module{
		Name: ModuleName,
		Requires: []core.Requirement{
			{Token: (*speedlog.Logger)(nil), Optional: true},
		},
		Provides: []core.Provision{
			{Token: (*Service)(nil)},
		},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			logger, err := speedlog.NamedFor(reg, ModuleName)
			if err != nil {
				if !errors.Is(err, core.ErrMissingProvider) {
					return nil, err
				}
				logger = speedlog.Default().With(speedlog.ModuleAttrKey, ModuleName)
			}
			return newService(o, logger), nil
		},
		Start: func(_ context.Context, _ *core.Registry, instance any) error {
			if svc, ok := instance.(*service); ok && svc != nil {
				svc.Start()
			}
			return nil
		},
		Stop: func(_ context.Context, _ *core.Registry, instance any) error {
			if svc, ok := instance.(*service); ok && svc != nil {
				svc.Stop()
			}
			return nil
		},
	}
}
