package stats

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/telemetry"
)

// ModuleName is the stats module's name in the speed registry.
const ModuleName = "stats"

const apiEndpoint = "api"

// Options configures the stats module.
type Options struct {
	// Clock supplies the request time used to fill date ranges; nil uses the real clock.
	Clock clock.Clock
}

type module struct {
	db       *gorm.DB
	deps     readerDeps
	clock    clock.Clock
	stopping atomic.Bool
}

// Module returns the stats module descriptor. It requires the database, the API
// router and the five lower services, registers the two GET routes on the api
// endpoint, and marks the module stopping when stopped.
func Module(o Options) core.Module {
	return core.Module{
		Name: ModuleName,
		Requires: []core.Requirement{
			{Token: (*db.Database)(nil)},
			{Token: (*speedhttp.Router)(nil)},
			{Token: (*external.Service)(nil)},
			{Token: (*session.Service)(nil)},
			{Token: (*ledger.Service)(nil)},
			{Token: (*reconcile.Service)(nil)},
			{Token: (*telemetry.Service)(nil)},
		},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			return newModule(o, reg)
		},
		Init: func(_ context.Context, reg *core.Registry, instance any) error {
			return initModule(reg, instance)
		},
		Stop: func(_ context.Context, _ *core.Registry, instance any) error {
			if m, ok := instance.(*module); ok && m != nil {
				m.markStopping()
			}
			return nil
		},
	}
}

func newModule(o Options, reg *core.Registry) (*module, error) {
	database, err := core.Resolve[db.Database](reg)
	if err != nil {
		return nil, err
	}
	ext, err := core.Resolve[external.Service](reg)
	if err != nil {
		return nil, err
	}
	sess, err := core.Resolve[session.Service](reg)
	if err != nil {
		return nil, err
	}
	led, err := core.Resolve[ledger.Service](reg)
	if err != nil {
		return nil, err
	}
	rec, err := core.Resolve[reconcile.Service](reg)
	if err != nil {
		return nil, err
	}
	tel, err := core.Resolve[telemetry.Service](reg)
	if err != nil {
		return nil, err
	}
	clk := o.Clock
	if clk == nil {
		clk = clock.Real()
	}
	return &module{
		db: database.DB(),
		deps: readerDeps{
			external:  ext,
			session:   sess,
			ledger:    led,
			reconcile: rec,
			telemetry: tel,
		},
		clock: clk,
	}, nil
}

func initModule(reg *core.Registry, instance any) error {
	m, ok := instance.(*module)
	if !ok || m == nil {
		return fmt.Errorf("stats: Init received %T, want *module", instance)
	}
	router, err := core.Resolve[speedhttp.Router](reg)
	if err != nil {
		return err
	}
	endpoint, err := router.Endpoint(apiEndpoint)
	if err != nil {
		return err
	}
	endpoint.Route(http.MethodGet, statsPath, m.handleStats)
	endpoint.Route(http.MethodGet, originsPath, m.handleOrigins)
	return nil
}

func (m *module) markStopping() {
	m.stopping.Store(true)
}
