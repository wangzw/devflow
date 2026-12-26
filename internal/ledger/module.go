package ledger

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/hostload"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/worker"
)

// ModuleName is the name of the ledger module in the speed registry.
const ModuleName = "ledger"

const apiEndpoint = "api"

// Options configures the ledger module.
type Options struct {
	// Clock is the time source for ledger records; nil uses the real clock.
	Clock clock.Clock
	// HostLoad samples local machine load when a load wait starts; nil skips sampling.
	HostLoad hostload.Sampler
}

//go:embed migrations
var migrationFiles embed.FS

// Module returns the ledger module descriptor. It requires the database, router,
// external service and session service, with an optional logger, and provides
// Service and worker.Idler.
func Module(o Options) core.Module {
	ts := tools()
	return core.Module{
		Name: ModuleName,
		Requires: []core.Requirement{
			{Token: (*db.Database)(nil)},
			{Token: (*speedhttp.Router)(nil)},
			{Token: (*external.Service)(nil)},
			{Token: (*session.Service)(nil)},
			{Token: (*log.Logger)(nil), Optional: true},
		},
		Provides: []core.Provision{
			{Token: (*Service)(nil)},
			{Token: (*worker.Idler)(nil)},
		},
		Resources: moduleResources(ts),
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			database, err := core.Resolve[db.Database](reg)
			if err != nil {
				return nil, err
			}
			ext, err := core.Resolve[external.Service](reg)
			if err != nil {
				return nil, err
			}
			if _, ok := ext.(external.ChangeIdentityService); !ok {
				return nil, fmt.Errorf("ledger: external service must provide change identity capability")
			}
			sessions, err := core.Resolve[session.Service](reg)
			if err != nil {
				return nil, err
			}
			svc := newService(database.DB(), ext, sessions, o.Clock)
			svc.hostLoad = o.HostLoad
			return svc, nil
		},
		Init: func(_ context.Context, reg *core.Registry, instance any) error {
			return moduleInit(reg, instance, ts)
		},
		Start: moduleStart,
		Stop:  moduleStop,
	}
}

func ledgerMigrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

func moduleResources(ts []tool) []any {
	resources := []any{db.Migrations{FS: ledgerMigrations()}}
	operations := make(speedhttp.Operations, 0, len(ts))
	for _, t := range ts {
		if t.implemented() {
			operations = append(operations, t.operation)
		}
	}
	resources = append(resources, operations)
	for _, t := range ts {
		if t.implemented() {
			resources = append(resources, t.spec)
		}
	}
	return resources
}

func serviceOf(instance any) *service {
	svc, _ := instance.(*service)
	return svc
}

func moduleInit(reg *core.Registry, instance any, ts []tool) error {
	svc := serviceOf(instance)
	if svc == nil {
		return nil
	}
	var endpoint speedhttp.Endpoint
	for _, t := range ts {
		if !t.implemented() {
			continue
		}
		if endpoint == nil {
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			ep, err := router.Endpoint(apiEndpoint)
			if err != nil {
				return err
			}
			endpoint = ep
		}
		desc := t.operation.Descriptor()
		endpoint.Route(desc.Method, t.spec.ResolvePath(desc.Path), t.handler(svc))
	}
	return nil
}

func moduleStart(ctx context.Context, reg *core.Registry, instance any) error {
	svc := serviceOf(instance)
	if svc == nil {
		return nil
	}
	logger, err := core.Resolve[log.Logger](reg)
	switch {
	case err == nil:
		named := logger.Named(ModuleName)
		svc.logger = named
		ctx = log.WithLogger(ctx, named)
	case errors.Is(err, core.ErrMissingProvider):
	default:
		return err
	}
	if err := svc.traces.start(ctx); err != nil {
		return err
	}
	if err := svc.changes.start(ctx); err != nil {
		svc.traces.stop()
		return err
	}
	if err := svc.landing.start(ctx); err != nil {
		svc.changes.stop()
		svc.traces.stop()
		return err
	}
	return nil
}

func moduleStop(_ context.Context, _ *core.Registry, instance any) error {
	if svc := serviceOf(instance); svc != nil {
		svc.landing.stop()
		svc.changes.stop()
		svc.traces.stop()
	}
	return nil
}
