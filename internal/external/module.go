package external

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"sync"
	"time"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external/git"
	"github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/worker"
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

var (
	_ Service      = (*module)(nil)
	_ worker.Idler = (*module)(nil)
)

type module struct {
	db           *gorm.DB
	clock        clock.Clock
	pollInterval time.Duration
	git          *git.Runner
	gh           *github.Core
	initErr      error
	parts        []part
	slots        int
	sched        scheduler

	subscribeMu    sync.Mutex
	subscribers    map[int]chan struct{}
	nextSubscriber int

	fetchMu      sync.Mutex
	fetches      map[ProjectID]*fetchState
	fetchStopped bool
	fetchWG      sync.WaitGroup

	segmentFetches sync.Map // ProjectID -> chan struct{} serializing segment fetches.
}

func newModule(o Options, handle *gorm.DB) *module {
	runner := git.New(git.Options{Git: o.Git, GH: o.GH})
	client, err := newGitHubCore(o)
	if err != nil {
		return &module{
			db:           handle,
			clock:        o.Clock,
			pollInterval: o.PollInterval,
			git:          runner,
			initErr:      err,
		}
	}
	return &module{
		db:           handle,
		clock:        o.Clock,
		pollInterval: o.PollInterval,
		git:          runner,
		gh:           client,
		fetches:      make(map[ProjectID]*fetchState),
		slots:        defaultObservationSlots,
		sched:        newScheduler(),
	}
}

// Token returns the cached GitHub credential, obtaining it lazily with
// gh auth token when none is cached. Credential failures return an apperr
// auth-error with the redacted shared auth error as cause; caller-ended
// contexts preserve their context cause unchanged. It satisfies github.TokenSource.
func (m *module) Token(ctx context.Context) (string, error) {
	if m.gh == nil {
		err := &github.Error{
			Kind:    github.Auth,
			Message: "GitHub login problem: cannot get GitHub login credentials: shared GitHub client is unavailable",
		}
		return "", githubCredentialBoundaryError(ctx, err)
	}
	token, err := m.gh.Token(ctx)
	if err != nil {
		return "", githubCredentialBoundaryError(ctx, err)
	}
	return token, nil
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
			{Token: (*log.Logger)(nil), Optional: true},
		},
		Provides: []core.Provision{
			{Token: (*Service)(nil)},
			{Token: (*worker.Idler)(nil)},
		},
		Resources: []any{db.Migrations{FS: migrations}},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			database, err := core.Resolve[db.Database](reg)
			if err != nil {
				return nil, err
			}
			if offered, err := core.Resolve[log.Logger](reg); err == nil {
				github.RegisterRedaction(offered.Redaction())
			} else if !errors.Is(err, core.ErrMissingProvider) {
				return nil, err
			}
			m := newModule(o, database.DB())
			if m.initErr != nil {
				return nil, m.initErr
			}
			m.registerParts()
			return m, nil
		},
		Start: func(ctx context.Context, reg *core.Registry, instance any) error {
			if m, ok := instance.(*module); ok && m != nil {
				return m.startScheduler(ctx, reg)
			}
			return nil
		},
		Stop: func(_ context.Context, _ *core.Registry, instance any) error {
			if m, ok := instance.(*module); ok && m != nil {
				m.stopScheduler()
				m.stopFetches()
				if m.gh != nil {
					m.gh.CloseIdleConnections()
				}
			}
			return nil
		},
	}
}
