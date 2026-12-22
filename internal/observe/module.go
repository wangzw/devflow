package observe

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"
	"github.com/vislake/speed/pkg/observability"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/train"
)

// ModuleName is the observe module's name in the speed registry.
const ModuleName = "observe"

const apiEndpoint = "api"

type module struct {
	cfg             config
	router          speedhttp.Router
	handlers        *observeHandlers
	views           *viewsService
	changes         *changesService
	metrics         *metricsService
	counters        *observeCounters
	otel            *otelMetrics
	recorder        metrics.Recorder
	reader          metrics.Reader
	meterProvider   observability.MeterProvider
	projectResolver *externalProjectResolver
	logger          *slog.Logger
	clock           clock.Clock

	mu          sync.Mutex
	initialized bool
}

// Module returns the observe module descriptor. It requires the HTTP router,
// train manager, external service and database, with optional logger, metrics
// recorder/reader and meter provider capabilities. It registers four JSON GET
// routes on the api endpoint and registers the metrics route, operation
// middleware and OTel callback only when Options.Enabled and Options.Metrics
// are both true.
func Module(o Options) core.Module {
	return core.Module{
		Name: ModuleName,
		Requires: []core.Requirement{
			{Token: (*speedhttp.Router)(nil)},
			{Token: (*train.ManagerService)(nil)},
			{Token: (*external.Service)(nil)},
			{Token: (*db.Database)(nil)},
			{Token: (*speedlog.Logger)(nil), Optional: true},
			{Token: (*metrics.Recorder)(nil), Optional: true},
			{Token: (*metrics.Reader)(nil), Optional: true},
			{Token: (*observability.MeterProvider)(nil), Optional: true},
		},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			return newModule(o, reg)
		},
		Init: func(_ context.Context, reg *core.Registry, instance any) error {
			return initModule(reg, instance)
		},
		Stop: func(_ context.Context, _ *core.Registry, instance any) error {
			m, ok := instance.(*module)
			if !ok || m == nil || m.otel == nil {
				return nil
			}
			return m.otel.unregisterOTel()
		},
	}
}

func newModule(o Options, reg *core.Registry) (*module, error) {
	cfg, err := configFromOptions(o)
	if err != nil {
		return nil, err
	}
	router, err := core.Resolve[speedhttp.Router](reg)
	if err != nil {
		return nil, err
	}
	manager, err := core.Resolve[train.ManagerService](reg)
	if err != nil {
		return nil, err
	}
	ext, err := core.Resolve[external.Service](reg)
	if err != nil {
		return nil, err
	}
	database, err := core.Resolve[db.Database](reg)
	if err != nil {
		return nil, err
	}
	logger, err := resolveObserveLogger(reg)
	if err != nil {
		return nil, err
	}
	recorder, reader, err := resolveObserveMetrics(reg)
	if err != nil {
		return nil, err
	}
	meterProvider, err := resolveObserveOptional[observability.MeterProvider](reg)
	if err != nil {
		return nil, err
	}
	clk := o.Clock
	if clk == nil {
		clk = clock.Real()
	}

	trainReader := newManagerTrainReader(manager)
	projects := newProjectLister(ext, database)
	projectResolver := newProjectResolver(ext, database)
	var counters *observeCounters
	var counterRec counterRecorder
	if cfg.Enabled && cfg.Metrics {
		counters = newObserveCounters()
		counterRec = counters
	}
	metricsSvc := newMetricsService(cfg, trainReader, projects, reader, logger, clk.Now, counters)
	views := newViewsService(trainReader, logger, clk.Now)
	reports := newReportService(trainReader, logger, clk.Now, cfg.ReportWindow)
	changes := newChangesService(trainReader, logger, counterRec, cfg.PageSize, clk.Now)
	handlers := &observeHandlers{
		cfg:     cfg,
		train:   trainReader,
		logger:  logger,
		now:     clk.Now,
		metrics: metricsSvc,
		report:  reports,
		changes: changes,
	}
	return &module{
		cfg:             cfg,
		router:          router,
		handlers:        handlers,
		views:           views,
		changes:         changes,
		metrics:         metricsSvc,
		counters:        counters,
		otel:            newOTelMetrics(metricsSvc, meterProvider),
		recorder:        recorder,
		reader:          reader,
		meterProvider:   meterProvider,
		projectResolver: projectResolver,
		logger:          logger,
		clock:           clk,
	}, nil
}

func resolveObserveOptional[T any](reg *core.Registry) (T, error) {
	var zero T
	value, err := core.Resolve[T](reg)
	switch {
	case err == nil:
		return value, nil
	case errors.Is(err, core.ErrMissingProvider):
		return zero, nil
	default:
		return zero, fmt.Errorf("%s: resolving optional capability: %w", ModuleName, err)
	}
}

func resolveObserveLogger(reg *core.Registry) (*slog.Logger, error) {
	offered, err := core.Resolve[speedlog.Logger](reg)
	switch {
	case err == nil && offered != nil:
		if logger := offered.Named(ModuleName); logger != nil {
			return logger, nil
		}
	case err != nil && !errors.Is(err, core.ErrMissingProvider):
		return nil, fmt.Errorf("%s: resolving the logging capability: %w", ModuleName, err)
	}
	return speedlog.Default().With(speedlog.ModuleAttrKey, ModuleName), nil
}

func resolveObserveMetrics(reg *core.Registry) (metrics.Recorder, metrics.Reader, error) {
	recorder, err := resolveObserveOptional[metrics.Recorder](reg)
	if err != nil {
		return nil, nil, err
	}
	reader, err := resolveObserveOptional[metrics.Reader](reg)
	if err != nil {
		return nil, nil, err
	}
	if recorder == nil || reader == nil {
		noopRecorder, noopReader := metrics.NewNoop()
		if recorder == nil {
			recorder = noopRecorder
		}
		if reader == nil {
			reader = noopReader
		}
	}
	return recorder, reader, nil
}

func initModule(reg *core.Registry, instance any) error {
	m, ok := instance.(*module)
	if !ok || m == nil {
		return fmt.Errorf("observe: Init received %T, want *module", instance)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.initialized {
		return nil
	}
	router, err := core.Resolve[speedhttp.Router](reg)
	if err != nil {
		return err
	}
	if router == nil {
		return fmt.Errorf("observe: HTTP router is unavailable")
	}
	endpoint, err := router.Endpoint(apiEndpoint)
	if err != nil {
		return fmt.Errorf("observe: registering routes on endpoint %q: %w", apiEndpoint, err)
	}
	if endpoint == nil {
		return fmt.Errorf("observe: endpoint %q is unavailable", apiEndpoint)
	}
	endpoint.Route(http.MethodGet, observeTrainsPath, trainsOperation.Handle(m.views.handleTrains))
	endpoint.Route(http.MethodGet, observeTrainPath, trainOperation.Handle(m.views.handleTrain))
	endpoint.Route(http.MethodGet, observeChangesPath, changesOperation.Handle(m.handlers.handleChanges))
	endpoint.Route(http.MethodGet, observeReportPath, reportOperation.Handle(m.handlers.handleReport))
	if m.cfg.Enabled && m.cfg.Metrics {
		endpoint.Route(http.MethodGet, observeMetricsPath, metricsOperation.Handle(m.metrics.handleMetrics))
		var resolveProject func(context.Context, string) (string, error)
		if m.projectResolver != nil {
			resolveProject = m.projectResolver.Resolve
		}
		endpoint.Use(newObserveMiddleware(middlewareOptions{
			Recorder:       m.recorder,
			Clock:          m.clock,
			Counters:       m.counters,
			ResolveProject: resolveProject,
		}))
	}
	if m.otel != nil {
		if m.cfg.Enabled && m.cfg.Metrics && m.meterProvider != nil {
			if err := m.otel.registerOTel(); err != nil {
				return err
			}
		}
	}
	m.initialized = true
	return nil
}
