package reconcile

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

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/hostload"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/train"
	"github.com/wangzw/devflow/internal/worker"
)

// ModuleName is the reconcile module's registered name.
const ModuleName = "reconcile"

// Options configures the reconcile module.
type Options struct {
	Clock    clock.Clock      // time source for checks and service records.
	Rules    string           // path of the rules file shared by all projects.
	Interval time.Duration    // interval between scheduled checks.
	Grace    time.Duration    // time an external mismatch must persist before it is raised.
	HostLoad hostload.Sampler // local machine load sampler; nil disables sampling.
}

//go:embed migrations
var migrationFiles embed.FS

// Module returns the reconcile module declaration.
func Module(o Options) core.Module {
	migrations, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return core.Module{
		Name: ModuleName,
		Requires: []core.Requirement{
			{Token: (*db.Database)(nil)},
			{Token: (*speedhttp.Router)(nil)},
			{Token: (*external.Service)(nil)},
			{Token: (*session.Service)(nil)},
			{Token: (*ledger.Service)(nil)},
			{Token: (*notify.Service)(nil)},
			{Token: (*train.TargetUnavailableReader)(nil), Optional: true},
			{Token: (*speedlog.Logger)(nil), Optional: true},
		},
		Provides: []core.Provision{
			{Token: (*Service)(nil)},
			{Token: (*worker.Idler)(nil)},
		},
		Resources: []any{
			db.Migrations{FS: migrations},
			speedhttp.Operations{reconcileListOperation, reconcileDismissOperation},
			reconcileListSpec,
			reconcileDismissSpec,
		},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			database, err := core.Resolve[db.Database](reg)
			if err != nil {
				return nil, err
			}
			ext, err := core.Resolve[external.Service](reg)
			if err != nil {
				return nil, err
			}
			led, err := core.Resolve[ledger.Service](reg)
			if err != nil {
				return nil, err
			}
			logger := slog.Default().With("module", ModuleName)
			if named, loggerErr := speedlog.NamedFor(reg, ModuleName); loggerErr == nil {
				logger = named
			} else if !errors.Is(loggerErr, core.ErrMissingProvider) {
				return nil, loggerErr
			}
			notifier, err := core.Resolve[notify.Service](reg)
			if err != nil {
				return nil, err
			}
			sess, err := core.Resolve[session.Service](reg)
			if err != nil {
				return nil, err
			}
			var targetUnavailable train.TargetUnavailableReader
			if reader, readerErr := core.Resolve[train.TargetUnavailableReader](reg); readerErr == nil {
				targetUnavailable = reader
			} else if !errors.Is(readerErr, core.ErrMissingProvider) {
				return nil, readerErr
			}
			svc := newService(database.DB(), ext, led, sess, o)
			svc.logger = logger
			svc.notifier = notifier
			svc.targetUnavailable = targetUnavailable
			return svc, nil
		},
		Init: func(_ context.Context, reg *core.Registry, instance any) error {
			svc, ok := instance.(*service)
			if !ok || svc == nil {
				return nil
			}
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			sess, err := core.Resolve[session.Service](reg)
			if err != nil {
				return err
			}
			endpoint, err := router.Endpoint("api")
			if err != nil {
				return err
			}
			tools := &reconcileTools{s: svc, session: sess}
			endpoint.Route(
				reconcileListOperation.Method,
				reconcileListSpec.ResolvePath(reconcileListOperation.Path),
				reconcileListOperation.Handle(apperr.Handler(tools.list)),
			)
			endpoint.Route(
				reconcileDismissOperation.Method,
				reconcileDismissSpec.ResolvePath(reconcileDismissOperation.Path),
				reconcileDismissOperation.Handle(apperr.Handler(tools.dismiss)),
			)
			return nil
		},
		Start: func(ctx context.Context, _ *core.Registry, instance any) error {
			svc, ok := instance.(*service)
			if !ok || svc == nil {
				return nil
			}
			return svc.Start(ctx)
		},
		Stop: func(_ context.Context, _ *core.Registry, instance any) error {
			if svc, ok := instance.(*service); ok && svc != nil {
				svc.Stop()
			}
			return nil
		},
	}
}
