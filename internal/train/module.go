package train

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"
	"github.com/vislake/speed/pkg/mcp/events"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/session"
)

const moduleAPIEndpoint = "api"

// ManagerService is the manager capability provided to other modules. The
// speed registry accepts only interface capability tokens, so the concrete
// *Manager is provided through this interface.
type ManagerService interface {
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	Resolve(ctx context.Context, project string) (*Service, error)

	// SourceEvents returns events with ID greater than after, across all
	// projects and targets, in ascending ID order, at most limit.
	SourceEvents(tx *gorm.DB, after int64, limit int) ([]SourceEvent, error)
	// SourceBounds returns the oldest retained ID and latest assigned ID;
	// when the table has no events, oldest is latest + 1.
	SourceBounds(tx *gorm.DB) (oldest, latest int64, err error)
	// Subscribe returns a channel that receives an empty value after a
	// transaction writing events commits.
	Subscribe() <-chan struct{}
}

var _ ManagerService = (*Manager)(nil)

// ModuleOptions configures the train module.
type ModuleOptions struct {
	// Clock supplies time; nil uses the real clock.
	Clock clock.Clock
	// GitHubAPI is the GitHub REST API base URL; empty uses the client default.
	GitHubAPI string
	// ConfigFor returns the effective train configuration for a project.
	ConfigFor func(external.Project) (Config, error)
	// ProjectSyncInterval is the interval between project scans; 0 uses the default.
	ProjectSyncInterval time.Duration
}

// MigrationModule returns a migration-only train module descriptor. The host
// uses it when train runtime is disabled but the database already records a
// shipped train migration, so checks, fingerprinting and pending migrations
// see the train schema without assembling any runtime service.
func MigrationModule() core.Module {
	return core.Module{
		Name:      ModuleName,
		Resources: []any{trainMigrations()},
	}
}

// Module returns the train module descriptor. It requires the database, API
// router, external service and session service, with optional logger, event
// registry and metric recorder capabilities, and provides *Manager through
// ManagerService and TargetUnavailableReader.
//
// The host registers this module only when train.enabled is true; when
// constructed, the module is active for every registered project and there is
// no per-project enable flag. Module.Start validates project config and creates
// runtimes without waiting on GitHub because each Service starts its bootstrap
// work asynchronously, and Module.Stop drains under a bounded cleanup timeout.
func Module(o ModuleOptions) core.Module {
	return core.Module{
		Name: ModuleName,
		Requires: []core.Requirement{
			{Token: (*db.Database)(nil)},
			{Token: (*speedhttp.Router)(nil)},
			{Token: (*external.Service)(nil)},
			{Token: (*session.Service)(nil)},
			{Token: (*speedlog.Logger)(nil), Optional: true},
			{Token: (*events.Registry)(nil), Optional: true},
			{Token: (*metrics.Recorder)(nil), Optional: true},
		},
		Provides: []core.Provision{
			{Token: (*ManagerService)(nil)},
			{Token: (*TargetUnavailableReader)(nil)},
		},
		Resources: []any{
			trainSpec,
			trainOperations,
			trainWatchOperation,
			trainMigrations(),
			trainEventType,
		},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			manager, err := newModule(o, reg)
			if err != nil {
				return nil, err
			}
			return manager, nil
		},
		Init: func(_ context.Context, reg *core.Registry, instance any) error {
			return initModule(reg, instance)
		},
		Start: func(ctx context.Context, _ *core.Registry, instance any) error {
			if m, ok := instance.(*Manager); ok && m != nil {
				return m.Start(ctx)
			}
			return nil
		},
		Stop: func(ctx context.Context, _ *core.Registry, instance any) error {
			if m, ok := instance.(*Manager); ok && m != nil {
				return m.Stop(ctx)
			}
			return nil
		},
	}
}

func newModule(o ModuleOptions, reg *core.Registry) (*Manager, error) {
	database, err := core.Resolve[db.Database](reg)
	if err != nil {
		return nil, err
	}
	ext, err := core.Resolve[external.Service](reg)
	if err != nil {
		return nil, err
	}
	sessions, err := core.Resolve[session.Service](reg)
	if err != nil {
		return nil, err
	}
	logger := slog.Default()
	if offered, err := core.Resolve[speedlog.Logger](reg); err == nil {
		github.RegisterRedaction(offered.Redaction())
		logger = offered.Named(ModuleName)
	} else if !errors.Is(err, core.ErrMissingProvider) {
		return nil, err
	}
	var recorder metrics.Recorder
	if offered, err := core.Resolve[metrics.Recorder](reg); err == nil {
		recorder = offered
	} else if !errors.Is(err, core.ErrMissingProvider) {
		return nil, err
	}
	clk := o.Clock
	if clk == nil {
		clk = clock.Real()
	}
	return NewManager(ManagerOptions{
		DB:                  database.DB(),
		External:            ext,
		Sessions:            sessions,
		Clock:               clk,
		Logger:              logger,
		Recorder:            recorder,
		GitHubAPI:           o.GitHubAPI,
		ConfigFor:           o.ConfigFor,
		ProjectSyncInterval: o.ProjectSyncInterval,
	})
}

func initModule(reg *core.Registry, instance any) error {
	manager, ok := instance.(*Manager)
	if !ok || manager == nil {
		return fmt.Errorf("train: Init received %T, want *Manager", instance)
	}
	router, err := core.Resolve[speedhttp.Router](reg)
	if err != nil {
		return err
	}
	endpoint, err := router.Endpoint(moduleAPIEndpoint)
	if err != nil {
		return err
	}
	registerRoutes(endpoint, trainSpec, manager)

	registry, err := core.Resolve[events.Registry](reg)
	if err != nil {
		if errors.Is(err, core.ErrMissingProvider) {
			return nil
		}
		return err
	}
	if err := registry.Register(trainEventType.Name, newTrainEventSource(manager)); err != nil {
		return fmt.Errorf("train: registering the MCP event source: %w", err)
	}
	return nil
}
