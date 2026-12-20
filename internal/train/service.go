package train

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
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
	// Logger receives service logs; nil uses slog.Default.
	Logger *slog.Logger
	// Clock supplies time; nil uses clock.Real.
	Clock clock.Clock
	// Recorder receives metric samples; nil uses a no-op recorder.
	Recorder Recorder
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
	logger   *slog.Logger
	clock    clock.Clock
	recorder Recorder

	githubClient  github.Client
	githubFactory github.Factory

	extensions        []backgroundService
	startedExtensions []backgroundService
	tickExtension     tickExtension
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

func (s *Service) repoKey() string {
	if s == nil {
		return ""
	}
	return fmt.Sprintf("project:%d", s.project.ID)
}

func (s *Service) stages() tickStages {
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
