package external

import (
	"context"
	"embed"
	"io/fs"
	"time"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external/git"
)

// ModuleName is the external module's registered name.
const ModuleName = "external"

// Options configures the external module.
type Options struct {
	Clock        clock.Clock   // time source for limits and observation intervals.
	PollInterval time.Duration // interval between observation rounds.
	GitHubAPI    string        // GitHub REST API base URL; empty uses the client default.
	GH           string        // gh executable; empty uses "gh".
	Git          string        // git executable; empty uses "git".
}

//go:embed migrations
var migrationFiles embed.FS

var _ Service = (*module)(nil)

type module struct {
	db           *gorm.DB
	clock        clock.Clock
	pollInterval time.Duration
	git          *git.Runner
}

func newModule(o Options, handle *gorm.DB) *module {
	runner := git.New(git.Options{Git: o.Git, GH: o.GH})
	return &module{
		db:           handle,
		clock:        o.Clock,
		pollInterval: o.PollInterval,
		git:          runner,
	}
}

// Module returns the external module declaration.
func Module(o Options) core.Module {
	migrations, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return core.Module{
		Name: ModuleName,
		Requires: []core.Requirement{
			{Token: (*db.Database)(nil)},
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
			return newModule(o, database.DB()), nil
		},
	}
}

func (m *module) Register(_ context.Context, _, _ string) (Project, error) {
	return Project{}, apperr.New(apperr.Internal, "Register 还没有实现")
}
