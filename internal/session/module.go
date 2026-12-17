package session

import (
	"context"
	"embed"
	"io/fs"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
)

// ModuleName is the name of the session module in the speed registry.
const ModuleName = "session"

// Options configures the session module.
type Options struct {
	// Clock is the time source for registration and call times; nil uses the real clock.
	Clock clock.Clock
}

//go:embed migrations
var migrationFiles embed.FS

// Module returns the session module descriptor. It requires the database,
// router and external service, with an optional logger, and provides Service.
func Module(o Options) core.Module {
	return core.Module{
		Name: ModuleName,
		Requires: []core.Requirement{
			{Token: (*db.Database)(nil)},
			{Token: (*speedhttp.Router)(nil)},
			{Token: (*external.Service)(nil)},
			{Token: (*log.Logger)(nil), Optional: true},
		},
		Provides: []core.Provision{
			{Token: (*Service)(nil)},
		},
		Resources: []any{
			db.Migrations{FS: sessionMigrations()},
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
			return newService(database.DB(), ext, o.Clock), nil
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
