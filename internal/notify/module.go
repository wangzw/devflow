package notify

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/log"
	"github.com/vislake/speed/pkg/mcp/events"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/train"
	"github.com/wangzw/devflow/internal/worker"
)

// ModuleName is the name of the notify module in the speed registry.
const ModuleName = "notify"

const apiEndpoint = "api"

const streamNotifications = "notify.notifications"

// Options configures the notify module.
type Options struct {
	// Clock reads the current time.
	Clock clock.Clock
	// Retention is how long notifications are kept before deletion.
	Retention time.Duration
	// OfflineAfter is the offline limit named in questions about offline
	// sessions; zero does not assemble the background work that asks them.
	OfflineAfter time.Duration
}

//go:embed migrations
var migrationFiles embed.FS

var (
	_ Service      = (*module)(nil)
	_ worker.Idler = (*module)(nil)
	_ background   = (*worker.Loop)(nil)
)

// Module returns the speed module descriptor for notify.
func Module(o Options) core.Module {
	return core.Module{
		Name: ModuleName,
		Requires: []core.Requirement{
			{Token: (*db.Database)(nil)},
			{Token: (*speedhttp.Router)(nil)},
			{Token: (*external.Service)(nil)},
			{Token: (*session.Service)(nil)},
			{Token: (*ledger.Service)(nil)},
			{Token: (*changelog.Log)(nil)},
			{Token: (*changelog.Starter)(nil)},
			{Token: (*peers.Service)(nil), Optional: true},
			{Token: (*train.ManagerService)(nil), Optional: true},
			{Token: (*log.Logger)(nil), Optional: true},
			{Token: (*metrics.Recorder)(nil), Optional: true},
			{Token: (*events.Registry)(nil), Optional: true},
		},
		Provides: []core.Provision{
			{Token: (*Service)(nil)},
			{Token: (*worker.Idler)(nil)},
		},
		Resources: []any{
			db.Migrations{FS: migrationFS()},
			speedhttp.Operations{notifyEventsOperation, notifyStateOperation},
			changelog.Stream{Name: streamNotifications, Retention: o.Retention},
			speedhttp.Spec{
				Endpoint: apiEndpoint,
				Prefix:   "api",
				Version:  "v1",
				Document: notifyEventsDocument,
			},
			notifyStateSpec,
			notifyEventType(),
		},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			return newModule(o, reg)
		},
		Migrate: func(ctx context.Context, _ *core.Registry, instance any) error {
			m, ok := instance.(*module)
			if !ok || m == nil {
				return fmt.Errorf("notify: Migrate received %T, want a notify module", instance)
			}
			if err := m.migrate(ctx); err != nil {
				return err
			}
			if err := m.migratePositions(ctx); err != nil {
				return err
			}
			if err := m.migrateStream(ctx); err != nil {
				return err
			}
			return m.migrateReads(ctx)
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
			endpoint, err := router.Endpoint(apiEndpoint)
			if err != nil {
				return err
			}
			endpoint.Route(notifyEventsOperation.Method, eventsRoutePath,
				notifyEventsOperation.Handle(apperr.Handler(m.events)))
			endpoint.Route(notifyStateOperation.Method, stateRoutePath,
				notifyStateOperation.Handle(apperr.Handler(m.state)))
			return m.registerEventSource(reg)
		},
		Start: func(ctx context.Context, _ *core.Registry, instance any) error {
			m, ok := instance.(*module)
			if !ok || m == nil {
				return fmt.Errorf("notify: Start received %T, want a notify module", instance)
			}
			if m.wake != nil {
				m.wake.installRegistration()
			}
			m.Start(ctx)
			return nil
		},
		Stop: func(_ context.Context, _ *core.Registry, instance any) error {
			if m, ok := instance.(*module); ok && m != nil {
				m.Stop()
			}
			return nil
		},
	}
}

func migrationFS() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(fmt.Sprintf("notify: embedded migrations: %v", err))
	}
	return sub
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
	changeLog, err := core.Resolve[changelog.Log](reg)
	if err != nil {
		return nil, err
	}
	starter, err := core.Resolve[changelog.Starter](reg)
	if err != nil {
		return nil, err
	}
	peerService, err := core.Resolve[peers.Service](reg)
	if err != nil {
		if !errors.Is(err, core.ErrMissingProvider) {
			return nil, err
		}
		peerService = nil
	}
	trainService, err := core.Resolve[train.ManagerService](reg)
	if err != nil {
		if !errors.Is(err, core.ErrMissingProvider) {
			return nil, err
		}
		trainService = nil
	}
	logger, err := log.NamedFor(reg, ModuleName)
	if err != nil {
		if !errors.Is(err, core.ErrMissingProvider) {
			return nil, err
		}
		logger = slog.Default()
	}
	recorder, err := core.Resolve[metrics.Recorder](reg)
	if err != nil {
		if !errors.Is(err, core.ErrMissingProvider) {
			return nil, fmt.Errorf("notify: resolve metrics recorder: %w", err)
		}
		recorder, _ = metrics.NewNoop()
	}
	m := &module{
		clock:            o.Clock,
		retention:        o.Retention,
		offlineAfter:     o.OfflineAfter,
		db:               database.DB(),
		external:         ext,
		session:          sess,
		ledger:           led,
		changelogLog:     changeLog,
		changelogStarter: starter,
		peers:            peerService,
		train:            trainService,
		logger:           logger,
		recorder:         recorder,
		sessionStates:    make(map[session.SessionID]*sessionSubscriptionState),
	}
	m.background = []background{newRetention(m), newProcessor(m, newHandler(m))}
	m.subscriptionWakeTimers = newSubscriptionWakeTimers(m)
	if m.peers != nil {
		m.wake = newWakeExecutor(m)
		m.subscriptionWakeBackfill = m.wake.backfillSubscriptionNow
		m.subscriptionWakeBackfillDeferred = m.wake.enqueueSubscriptionBackfillQuery
		m.background = append(m.background, m.wake)
	}
	if m.offlineAfter > 0 {
		m.sessionQuestions = newSessionQuestions(m)
		m.background = append(m.background, m.sessionQuestions)
	}
	return m, nil
}
