package reconcile

import (
	"context"
	"embed"
	"io/fs"
	"time"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
)

// ModuleName is the reconcile module's registered name.
const ModuleName = "reconcile"

// Options configures the reconcile module.
type Options struct {
	Clock    clock.Clock   // time source for checks and service records.
	Rules    string        // path of the rules file shared by all projects.
	Interval time.Duration // interval between scheduled checks.
	Grace    time.Duration // time an external mismatch must persist before it is raised.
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
			{Token: (*external.Service)(nil)},
			{Token: (*ledger.Service)(nil)},
		},
		Provides: []core.Provision{
			{Token: (*Service)(nil)},
		},
		Resources: []any{db.Migrations{FS: migrations}},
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
			return newService(database.DB(), ext, led, o), nil
		},
	}
}
