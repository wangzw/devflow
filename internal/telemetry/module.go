package telemetry

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"log/slog"
	"time"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/worker"
)

// ModuleName is the telemetry module's registered name.
const ModuleName = "telemetry"

// Options configures the telemetry module.
type Options struct {
	Clock     clock.Clock
	Retention time.Duration
}

//go:embed migrations
var migrationFiles embed.FS

type module struct {
	service
	receiver *receiver
	writer   *writer
}

var (
	_ Service      = (*module)(nil)
	_ worker.Idler = (*module)(nil)
)

// Idle reports whether the writer has no immediately runnable work.
func (m *module) Idle() bool {
	return m.writer.Idle()
}

// Module returns the telemetry module declaration.
func Module(o Options) core.Module {
	clk := o.Clock
	if clk == nil {
		clk = clock.Real()
	}
	retention := o.Retention
	if retention <= 0 {
		retention = DefaultRetention
	}
	return core.Module{
		Name: ModuleName,
		Requires: []core.Requirement{
			{Token: (*db.Database)(nil)},
			{Token: (*speedhttp.Router)(nil)},
			{Token: (*session.Service)(nil)},
			{Token: (*ledger.Service)(nil)},
			{Token: (*speedlog.Logger)(nil), Optional: true},
		},
		Provides: []core.Provision{
			{Token: (*Service)(nil)},
			{Token: (*worker.Idler)(nil)},
		},
		Resources: []any{
			db.Migrations{FS: migrationFS()},
		},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			database, err := core.Resolve[db.Database](reg)
			if err != nil {
				return nil, err
			}
			sessions, err := core.Resolve[session.Service](reg)
			if err != nil {
				return nil, err
			}
			ledgerService, err := core.Resolve[ledger.Service](reg)
			if err != nil {
				return nil, err
			}
			logger, err := speedlog.NamedFor(reg, ModuleName)
			if err != nil {
				if !errors.Is(err, core.ErrMissingProvider) {
					return nil, err
				}
				logger = slog.Default().With("module", ModuleName)
			}
			receiver := newReceiver(database.DB(), sessions, clk, logger)
			writer := newWriter(receiver, retention, ledgerService)
			svc := service{db: database.DB(), clk: clk, retention: retention, logger: logger}
			return &module{service: svc, receiver: receiver, writer: writer}, nil
		},
		Init: func(_ context.Context, reg *core.Registry, instance any) error {
			m, ok := instance.(*module)
			if !ok || m == nil {
				return nil
			}
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			return m.receiver.registerRoutes(router)
		},
		Start: func(ctx context.Context, _ *core.Registry, instance any) error {
			m, ok := instance.(*module)
			if !ok || m == nil {
				return nil
			}
			m.writer.Start(ctx)
			return nil
		},
		Stop: func(_ context.Context, _ *core.Registry, instance any) error {
			m, ok := instance.(*module)
			if !ok || m == nil {
				return nil
			}
			_ = m.writer.Stop(context.Background())
			return nil
		},
	}
}

func migrationFS() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}
