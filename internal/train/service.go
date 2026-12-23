package train

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/session"
)

// Options configures a train Service.
type Options struct {
	// Project is the registered project served by the Service.
	Project external.Project
	// Config is the effective train configuration for the project.
	Config Config
	// DB is the project database handle.
	DB *gorm.DB
	// External is the external module service.
	External external.Service
	// Sessions resolves the calling session for operation events; nil means no session.
	Sessions session.Service
	// Logger receives service logs; nil uses slog.Default.
	Logger *slog.Logger
	// Clock supplies time; nil uses clock.Real.
	Clock clock.Clock
	// Recorder receives metric samples; nil uses metrics.NewNoop().
	Recorder metrics.Recorder
	// GitHub replaces the per-target client; when non-nil it overrides all targets.
	GitHub github.Client
	// GitHubFactory returns per-target client views; nil disables GitHub access.
	GitHubFactory github.Factory
}

// Service holds the runtime state of one project's train service.
type Service struct {
	project  external.Project
	cfg      Config
	db       *gorm.DB
	store    *store
	external external.Service
	sessions session.Service
	logger   *slog.Logger
	clock    clock.Clock
	recorder metrics.Recorder

	githubClient  github.Client
	githubFactory github.Factory

	// onEventsCommitted runs outside a write transaction after it commits at
	// least one event; it must not block.
	onEventsCommitted func()

	extensions        []backgroundService
	startedExtensions []backgroundService
	tickExtension     tickExtension
	stagesHook        tickStages
	statusSource      statusSource
	voidSegmentHook   voidedSegmentHook
	pendingActionHook pendingActionHook
	targetMissingHook targetMissingCleanupHook
	landedHook        landedSegmentHook
	arb               failureArbiterRuntime
	act               actionRuntime

	regMu           sync.Mutex
	regLocks        map[string]*targetRegistrationLock
	reservedTargets map[string]struct{}
	activity        atomic.Uint64
	scheduleMu      sync.Mutex
	mu              sync.Mutex
	lifecycleMu     sync.Mutex
	actors          map[string]*targetActor
	retiring        map[*targetActor]struct{}
	started         bool
	stopping        bool
	workCtx         context.Context
	workCancel      context.CancelFunc
	tickDone        chan struct{}
	startupDone     chan struct{}
	rounds          int
	roundChange     chan struct{}
	syncWorks       int
	syncWorkChange  chan struct{}
	workMu          sync.Mutex
	workLocks       map[string]*cancelableLock

	pushTimeout     time.Duration
	judgmentTimeout time.Duration
	landingWait     time.Duration
	submitTimeout   time.Duration
}

type targetRegistrationLock struct {
	lock *cancelableLock
	refs int
}

// New builds a Service from opts, applying defaults for nil Logger, Clock and
// Recorder. It validates Project and Config and returns the configuration error
// when Config is invalid. It performs no network, token, GitHub or goroutine
// work.
func New(opts Options) (*Service, error) {
	if opts.Project.ID <= 0 {
		return nil, fmt.Errorf("train: project.ID must be positive")
	}
	if strings.TrimSpace(opts.Project.Name) == "" {
		return nil, fmt.Errorf("train: project.Name is required")
	}
	if strings.TrimSpace(opts.Project.Target) == "" {
		return nil, fmt.Errorf("train: project.Target is required")
	}

	cfg := opts.Config.Normalize()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	clk := opts.Clock
	if clk == nil {
		clk = clock.Real()
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	recorder := opts.Recorder
	if recorder == nil {
		recorder, _ = metrics.NewNoop()
	}

	workCtx, workCancel := context.WithCancel(context.Background()) //nolint:gosec // workCancel is stored on Service and called by Stop.
	svc := &Service{
		project:         opts.Project,
		cfg:             cfg,
		db:              opts.DB,
		external:        opts.External,
		sessions:        opts.Sessions,
		logger:          logger,
		clock:           clk,
		recorder:        recorder,
		githubClient:    opts.GitHub,
		githubFactory:   opts.GitHubFactory,
		regLocks:        make(map[string]*targetRegistrationLock),
		reservedTargets: make(map[string]struct{}),
		actors:          make(map[string]*targetActor),
		retiring:        make(map[*targetActor]struct{}),
		workCtx:         workCtx,
		workCancel:      workCancel,
		workLocks:       make(map[string]*cancelableLock),
		pushTimeout:     defaultLandingPushTimeout,
		judgmentTimeout: defaultLandingJudgmentTimeout,
		landingWait:     defaultLandingUnknownWait,
		submitTimeout:   defaultSubmitTimeout,
	}
	if opts.DB != nil {
		svc.store = newStore(opts.DB)
	}
	svc.wireRuntime()
	return svc, nil
}

func (s *Service) wireRuntime() {
	if s == nil {
		return
	}
	seams := runtimeSeams

	if seams.newArbiter != nil {
		s.arb = seams.newArbiter(s)
	}
	if seams.newActionExecutor != nil {
		s.act = seams.newActionExecutor(s)
	}
	if seams.registerCheckActions != nil {
		seams.registerCheckActions(s, s.arb, s.act)
	}
	if seams.newTickExtension != nil {
		s.tickExtension = seams.newTickExtension(s, s.arb, s.act)
	}
	if s.tickExtension == nil {
		s.tickExtension = noopTickExtension{}
	}
	if seams.stages != nil {
		s.stagesHook = seams.stages
	} else {
		s.stagesHook = noopTickStages{}
	}
	if seams.newPostCommitHooks != nil {
		hooks := seams.newPostCommitHooks(s, s.arb, s.act)
		s.voidSegmentHook = hooks.Voided
		s.pendingActionHook = hooks.Pending
		s.targetMissingHook = hooks.TargetMissing
		s.landedHook = hooks.Landed
	}
	if seams.newStatusSource != nil {
		s.statusSource = seams.newStatusSource(s)
	}

	// Extension order is fixed: cleanup, action executor, capacity poller, run follower.
	extensions := make([]backgroundService, 0, 4)
	if seams.newCleanupLoop != nil {
		if ext := seams.newCleanupLoop(s); ext != nil {
			extensions = append(extensions, ext)
		}
	}
	if s.act != nil {
		extensions = append(extensions, s.act)
	}
	if seams.newCapacityPoller != nil {
		if ext := seams.newCapacityPoller(s, s.arb); ext != nil {
			extensions = append(extensions, ext)
		}
	}
	if seams.newRunFollower != nil {
		if ext := seams.newRunFollower(s); ext != nil {
			extensions = append(extensions, ext)
		}
	}
	s.extensions = extensions
}

func (s *Service) githubFor(target string) github.Client {
	if s == nil {
		return nil
	}
	if s.githubClient != nil {
		return s.githubClient
	}
	if s.githubFactory != nil {
		if target == "" {
			target = s.cfg.DefaultTarget
		}
		if target == "" {
			target = s.project.Target
		}
		return s.githubFactory.View(target)
	}
	return nil
}

func (s *Service) failureArbiter() failureArbiterRuntime {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.arb
}

func (s *Service) eventCommitted() {
	if s == nil || s.onEventsCommitted == nil {
		return
	}
	s.onEventsCommitted()
}

func (s *Service) failureActionExecutor() actionRuntime {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.act
}

func (s *Service) repoKey() string {
	if s == nil {
		return ""
	}
	return fmt.Sprintf("project:%d", s.project.ID)
}

func (s *Service) stages() tickStages {
	if s != nil && s.stagesHook != nil {
		if _, noop := s.stagesHook.(noopTickStages); !noop || runtimeSeams.stages == nil {
			return s.stagesHook
		}
	}
	if runtimeSeams.stages != nil {
		return runtimeSeams.stages
	}
	return noopTickStages{}
}

func (s *Service) bootstrapRuntime(ctx context.Context) {
	if runtimeSeams.bootstrapRuntime != nil {
		runtimeSeams.bootstrapRuntime(s, ctx)
	}
}

func (s *Service) isActorGoroutine(target string, goid uint64) bool {
	if s == nil || goid == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.actors {
		if a.target == target && a.goid == goid {
			return true
		}
	}
	for a := range s.retiring {
		if a.target == target && a.goid == goid {
			return true
		}
	}
	return false
}
