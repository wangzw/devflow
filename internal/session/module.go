package session

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/worker"
)

// ModuleName is the name of the session module in the speed registry.
const ModuleName = "session"

// Options configures the session module.
type Options struct {
	// Clock is the time source for registration and call times; nil uses the real clock.
	Clock clock.Clock
	// OfflineAfter is how long a session may go without a successful call before it is marked
	// offline, and the window in which a name counts as in use. Zero or negative starts no
	// presence work and marks nothing offline; the name window then stays 30 minutes.
	OfflineAfter time.Duration
}

var _ worker.Idler = (*service)(nil)

//go:embed migrations
var migrationFiles embed.FS

//go:embed openapi/session_register.json
var sessionRegisterDocument []byte

//go:embed openapi/session_rename.json
var sessionRenameDocument []byte

//go:embed openapi/session_handover.json
var sessionHandoverDocument []byte

//go:embed openapi/session_retire.json
var sessionRetireDocument []byte

var (
	sessionRegisterSpec = speedhttp.Spec{
		Endpoint: "api",
		Prefix:   "api",
		Version:  "v1",
		Document: sessionRegisterDocument,
	}
	sessionRenameSpec = speedhttp.Spec{
		Endpoint: "api",
		Prefix:   "api",
		Version:  "v1",
		Document: sessionRenameDocument,
	}
	sessionHandoverSpec = speedhttp.Spec{
		Endpoint: "api",
		Prefix:   "api",
		Version:  "v1",
		Document: sessionHandoverDocument,
	}
	sessionRetireSpec = speedhttp.Spec{
		Endpoint: "api",
		Prefix:   "api",
		Version:  "v1",
		Document: sessionRetireDocument,
	}
)

// Module returns the session module descriptor. It requires the database,
// router and external service, with optional peers and logger, and provides
// Service and worker.Idler. Start begins the background work that saves last
// call times and marks offline sessions once a minute; Stop ends it and saves
// the call times not yet written.
func Module(o Options) core.Module {
	return core.Module{
		Name: ModuleName,
		Requires: []core.Requirement{
			{Token: (*db.Database)(nil)},
			{Token: (*speedhttp.Router)(nil)},
			{Token: (*external.Service)(nil)},
			{Token: (*peers.Service)(nil), Optional: true},
			{Token: (*log.Logger)(nil), Optional: true},
		},
		Provides: []core.Provision{
			{Token: (*Service)(nil)},
			{Token: (*worker.Idler)(nil)},
		},
		Resources: []any{
			db.Migrations{FS: sessionMigrations()},
			speedhttp.Operations{sessionRegisterOperation, sessionRenameOperation, sessionHandoverOperation, sessionRetireOperation},
			sessionRegisterSpec,
			sessionRenameSpec,
			sessionHandoverSpec,
			sessionRetireSpec,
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
			svc := newService(database.DB(), ext, o.Clock)
			if o.OfflineAfter > 0 {
				svc.offlineAfter = o.OfflineAfter
				svc.presenceOn = true
			}
			if peerService, err := core.Resolve[peers.Service](reg); err == nil {
				svc.topicSource = peerService
			} else if !errors.Is(err, core.ErrMissingProvider) {
				return nil, err
			}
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
			endpoint, err := router.Endpoint("api")
			if err != nil {
				return err
			}
			logger, err := log.NamedFor(reg, ModuleName)
			if err != nil {
				if !errors.Is(err, core.ErrMissingProvider) {
					return err
				}
				logger = log.Default()
			}
			svc.logger = logger
			endpoint.Use(svc.middleware(logger))
			endpoint.Route(
				sessionRegisterOperation.Method,
				sessionRegisterSpec.ResolvePath(sessionRegisterOperation.Path),
				sessionRegisterOperation.Handle(apperr.Handler(svc.handleRegister)),
			)
			endpoint.Route(
				sessionRenameOperation.Method,
				sessionRenameSpec.ResolvePath(sessionRenameOperation.Path),
				sessionRenameOperation.Handle(apperr.Handler(svc.handleRename)),
			)
			endpoint.Route(
				sessionHandoverOperation.Method,
				sessionHandoverSpec.ResolvePath(sessionHandoverOperation.Path),
				sessionHandoverOperation.Handle(apperr.Handler(svc.handleHandover)),
			)
			endpoint.Route(
				sessionRetireOperation.Method,
				sessionRetireSpec.ResolvePath(sessionRetireOperation.Path),
				sessionRetireOperation.Handle(apperr.Handler(svc.handleRetire)),
			)
			return nil
		},
		Start: func(ctx context.Context, _ *core.Registry, instance any) error {
			svc, ok := instance.(*service)
			if !ok || svc == nil {
				return fmt.Errorf("session: Start received %T, want a session service", instance)
			}
			svc.startPresence(ctx)
			return nil
		},
		Stop: func(ctx context.Context, _ *core.Registry, instance any) error {
			if svc, ok := instance.(*service); ok && svc != nil {
				svc.stopPresence(ctx)
			}
			return nil
		},
	}
}

func sessionMigrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}
