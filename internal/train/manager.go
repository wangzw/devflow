package train

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/session"
)

const (
	defaultProjectSyncInterval = 2 * time.Second
	defaultGitHubAPI           = "https://api.github.com"
	managerGitHubBackoffMax    = 20 * time.Second
)

// managerCleanupTimeout bounds manager drain and runtime stop waits. It is a
// variable so tests can shorten it.
var managerCleanupTimeout = 10 * time.Second

// errManagerStopping is returned when a runtime would be created while the
// manager is stopping or has stopped.
var errManagerStopping = errors.New("train is stopping")

// managerProjectError marks invalid resolved project metadata; Resolve maps it
// to an invalid-argument problem.
type managerProjectError struct {
	detail string
}

func (e *managerProjectError) Error() string { return e.detail }

// newManagerGitHubFactory builds a per-project shared GitHub REST factory.
// Tests replace it to inspect the configuration without network access.
var newManagerGitHubFactory = github.New

// ManagerOptions configures a Manager.
type ManagerOptions struct {
	// DB is the project database handle.
	DB *gorm.DB
	// External is the external module service.
	External external.Service
	// Sessions resolves request projects and session defaults.
	Sessions session.Service
	// Clock supplies time; nil uses clock.Real.
	Clock clock.Clock
	// Logger receives manager logs; nil uses slog.Default.
	Logger *slog.Logger
	// Recorder receives metric samples; nil uses metrics.NewNoop().
	Recorder metrics.Recorder
	// GitHubAPI is the GitHub REST API base URL.
	GitHubAPI string
	// ConfigFor returns the effective train configuration for a project.
	ConfigFor func(external.Project) (Config, error)
	// ProjectSyncInterval is the interval between project scans; 0 uses 2s.
	ProjectSyncInterval time.Duration
}

type managerState int

const (
	managerStateNew managerState = iota
	managerStateStarting
	managerStateRunning
	managerStateStopping
	managerStateStopped
)

type managerRuntime struct {
	project external.Project
	cfg     Config
	svc     *Service
}

// projectMetricsRecorder labels every sample with the full project name and
// isolates the labels map passed by callers.
type projectMetricsRecorder struct {
	base    metrics.Recorder
	project string
}

func (r projectMetricsRecorder) RecordHistogram(name string, labels metrics.Labels, seconds float64) {
	if r.base == nil {
		return
	}
	cloned := make(metrics.Labels, len(labels)+1)
	for key, value := range labels {
		cloned[key] = value
	}
	cloned["project"] = r.project
	r.base.RecordHistogram(name, cloned, seconds)
}

type managerOperation struct {
	done   chan struct{}
	cancel context.CancelFunc
	err    error
}

// Manager owns one Service per registered project and keeps runtimes in sync
// with project metadata. Every registered project stays active; there is no
// per-project enable switch. lifecycleMu serializes Start and Stop; mu only
// guards in-memory state and is never held across database, config, network,
// start or stop calls. Per-project operations coalesce concurrent runtime
// transitions.
//
// Start validates project configuration and creates runtimes synchronously but
// performs no GitHub wait because each Service starts its bootstrap work
// asynchronously. Stop cancels the sync loop, lifecycle context and every
// active project operation before waiting, then drains under a bounded
// cleanup timeout. A timed-out Stop leaves the manager stopping with undrained
// runtimes tracked so a later Stop can retry.
type Manager struct {
	db           *gorm.DB
	external     external.Service
	sessions     session.Service
	clock        clock.Clock
	logger       *slog.Logger
	recorder     metrics.Recorder
	githubAPI    string
	configFor    func(external.Project) (Config, error)
	syncInterval time.Duration

	lifecycleMu     sync.Mutex
	mu              sync.Mutex
	state           managerState
	runtimes        map[external.ProjectID]*managerRuntime
	ops             map[external.ProjectID]*managerOperation
	syncCancel      context.CancelFunc
	syncDone        chan struct{}
	lifecycleCtx    context.Context
	lifecycleCancel context.CancelFunc

	subMu sync.Mutex
	subs  map[chan struct{}]struct{}
	// subHook lets tests hold a subscriber table stage open; nil in production.
	subHook func(stage string)
}

const (
	managerSubHookSubscribeEnter = "subscribe-enter"
	managerSubHookNotifyEnter    = "notify-enter"
	managerSubHookCloseClosed    = "close-closed"
)

func (m *Manager) runSubHook(stage string) {
	if m != nil && m.subHook != nil {
		m.subHook(stage)
	}
}

func newManagerLifecycleContext() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background()) //nolint:gosec // cancel is stored on Manager and called by Stop.
}

// NewManager validates opts and initializes an idle manager. It performs no
// project scan, token access, GitHub call or goroutine work until Start.
func NewManager(opts ManagerOptions) (*Manager, error) {
	if opts.DB == nil {
		return nil, errors.New("train: manager database is required")
	}
	if opts.External == nil {
		return nil, errors.New("train: manager external service is required")
	}
	if opts.Sessions == nil {
		return nil, errors.New("train: manager session service is required")
	}
	if opts.ConfigFor == nil {
		return nil, newConfigError("train.config", "", "ConfigFor is required")
	}
	if opts.ProjectSyncInterval < 0 {
		return nil, errors.New("train: project sync interval must not be negative")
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
	api := strings.TrimSpace(opts.GitHubAPI)
	if api == "" {
		api = defaultGitHubAPI
	}
	interval := opts.ProjectSyncInterval
	if interval == 0 {
		interval = defaultProjectSyncInterval
	}
	lifecycleCtx, lifecycleCancel := newManagerLifecycleContext()
	return &Manager{
		db:              opts.DB,
		external:        opts.External,
		sessions:        opts.Sessions,
		clock:           clk,
		logger:          logger,
		recorder:        recorder,
		githubAPI:       api,
		configFor:       opts.ConfigFor,
		syncInterval:    interval,
		state:           managerStateNew,
		runtimes:        make(map[external.ProjectID]*managerRuntime),
		ops:             make(map[external.ProjectID]*managerOperation),
		lifecycleCtx:    lifecycleCtx,
		lifecycleCancel: lifecycleCancel,
	}, nil
}

// Start performs the initial project scan and starts the periodic project sync
// loop. An invalid project configuration or failed runtime start stops every
// runtime started so far and returns an error naming the project. Runtime
// creation only validates configuration and database state; Service.Start
// returns without waiting on GitHub.
func (m *Manager) Start(ctx context.Context) error {
	if m == nil {
		return errors.New("train: manager is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	switch m.state {
	case managerStateRunning:
		m.mu.Unlock()
		return nil
	case managerStateStarting:
		m.mu.Unlock()
		return errors.New("train: manager is starting")
	case managerStateStopping:
		m.mu.Unlock()
		return errManagerStopping
	}
	if m.lifecycleCtx == nil || m.lifecycleCtx.Err() != nil {
		m.lifecycleCtx, m.lifecycleCancel = newManagerLifecycleContext()
	}
	m.state = managerStateStarting
	m.mu.Unlock()

	if err := m.initialSync(ctx); err != nil {
		cleanupErr := m.cleanupRuntimes(ctx)
		m.mu.Lock()
		if m.state == managerStateStarting {
			m.state = managerStateNew
		}
		m.mu.Unlock()
		if cleanupErr != nil {
			return errors.Join(err, cleanupErr)
		}
		return err
	}

	syncCtx, cancel := context.WithCancel(ctx)
	ready := make(chan struct{})
	done := make(chan struct{})
	m.mu.Lock()
	if m.state != managerStateStarting {
		m.mu.Unlock()
		cancel()
		return errManagerStopping
	}
	m.syncCancel = cancel
	m.syncDone = done
	m.state = managerStateRunning
	m.mu.Unlock()

	go func() {
		defer close(done)
		m.projectSyncLoop(syncCtx, ready)
	}()
	<-ready
	return nil
}

// Stop refuses new runtimes, cancels the project sync loop, lifecycle context
// and every active project operation before waiting, then drains the sync
// loop, project operations and project Services under a context bounded by
// managerCleanupTimeout and the caller's ctx. It is idempotent. When draining
// cannot complete within the bound it returns the joined context/deadline
// error instead of blocking, leaving the manager stopping with undrained
// runtimes tracked for a retry; otherwise it clears lifecycle contexts and
// marks the manager stopped.
func (m *Manager) Stop(ctx context.Context) error {
	if m == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	if m.state == managerStateStopped && len(m.runtimes) == 0 {
		m.mu.Unlock()
		m.closeSubscribers()
		return nil
	}
	m.state = managerStateStopping
	cancelSync := m.syncCancel
	done := m.syncDone
	cancelLifecycle := m.lifecycleCancel
	opCancels := make([]context.CancelFunc, 0, len(m.ops))
	for _, op := range m.ops {
		if op.cancel != nil {
			opCancels = append(opCancels, op.cancel)
		}
	}
	m.mu.Unlock()
	m.closeSubscribers()

	stopCtx, cancelStop := context.WithTimeout(ctx, managerCleanupTimeout)
	defer cancelStop()

	if cancelSync != nil {
		cancelSync()
	}
	if cancelLifecycle != nil {
		cancelLifecycle()
	}
	for _, cancelOp := range opCancels {
		cancelOp()
	}

	if done != nil {
		select {
		case <-done:
		case <-stopCtx.Done():
			return stopCtx.Err()
		}
	}
	m.mu.Lock()
	if done != nil && m.syncDone == done {
		m.syncCancel = nil
		m.syncDone = nil
	}
	m.mu.Unlock()

	if err := m.waitProjectOperations(stopCtx); err != nil {
		return err
	}
	if err := m.stopRuntimesLocked(stopCtx); err != nil {
		return err
	}
	m.mu.Lock()
	m.lifecycleCancel = nil
	m.lifecycleCtx = nil
	m.state = managerStateStopped
	m.mu.Unlock()
	return nil
}

// Subscribe returns a new capacity-1 channel that receives an empty signal
// after each event-writing transaction commits. Signals coalesce while unread.
// Stop closes channels that are current at the time and clears the table;
// Subscribe remains usable after Stop and for a later Start.
func (m *Manager) Subscribe() <-chan struct{} {
	ch := make(chan struct{}, 1)
	if m == nil {
		return ch
	}
	m.runSubHook(managerSubHookSubscribeEnter)
	m.subMu.Lock()
	if m.subs == nil {
		m.subs = make(map[chan struct{}]struct{})
	}
	m.subs[ch] = struct{}{}
	m.subMu.Unlock()
	return ch
}

// notifyEventCommitted signals every current subscriber without blocking.
func (m *Manager) notifyEventCommitted() {
	if m == nil {
		return
	}
	m.runSubHook(managerSubHookNotifyEnter)
	m.subMu.Lock()
	for ch := range m.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	m.subMu.Unlock()
}

// closeSubscribers closes every current subscriber channel and clears the
// table under the same lock used for sends.
func (m *Manager) closeSubscribers() {
	if m == nil {
		return
	}
	m.subMu.Lock()
	for ch := range m.subs {
		close(ch)
	}
	m.subs = nil
	m.runSubHook(managerSubHookCloseClosed)
	m.subMu.Unlock()
}

func (m *Manager) projectSyncLoop(ctx context.Context, ready chan<- struct{}) {
	timer := m.clock.After(m.syncInterval)
	if ready != nil {
		close(ready)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer:
		}
		if m.managerStopping() || ctx.Err() != nil {
			return
		}
		m.syncRegisteredProjects(ctx)
		if m.managerStopping() || ctx.Err() != nil {
			return
		}
		timer = m.clock.After(m.syncInterval)
	}
}

func (m *Manager) initialSync(ctx context.Context) error {
	projects, err := m.listProjects(ctx)
	if err != nil {
		return err
	}
	for _, project := range projects {
		if err := m.reconcileProject(ctx, project); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) syncRegisteredProjects(ctx context.Context) {
	projects, err := m.listProjects(ctx)
	if err != nil {
		m.logWarn("train project sync failed", "error", err)
		return
	}
	registered := make(map[external.ProjectID]struct{}, len(projects))
	for _, project := range projects {
		registered[project.ID] = struct{}{}
		if m.managerStopping() || ctx.Err() != nil {
			return
		}
		if err := m.reconcileProject(ctx, project); err != nil {
			if errors.Is(err, errManagerStopping) {
				return
			}
			m.logWarn("train project sync failed", "project", project.Name, "project_id", project.ID, "error", err)
		}
	}

	m.mu.Lock()
	var removed []*managerRuntime
	for id, rt := range m.runtimes {
		if _, ok := registered[id]; !ok {
			removed = append(removed, rt)
		}
	}
	m.mu.Unlock()
	sort.Slice(removed, func(i, j int) bool {
		return removed[i].project.ID < removed[j].project.ID
	})
	for _, rt := range removed {
		if m.managerStopping() || ctx.Err() != nil {
			return
		}
		if err := m.removeProjectRuntime(ctx, rt); err != nil {
			if errors.Is(err, errManagerStopping) {
				return
			}
			m.logWarn("train project stop failed", "project", rt.project.Name, "project_id", rt.project.ID, "error", err)
		}
	}
}

// ensureProjectRuntime synchronizes the runtime for one project and is shared
// by the sync loop and request resolution. It refuses new runtimes while the
// manager is stopping and coalesces concurrent operations for the same project.
func (m *Manager) ensureProjectRuntime(ctx context.Context, project external.Project) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return m.reconcileProject(ctx, project)
}

// Resolve resolves project in one read-only transaction using Sessions.ProjectOf
// and returns the project's synchronized Service. An empty project uses the
// caller's default project. It starts or replaces the runtime on demand, maps
// session and configuration failures to apperr errors, and refuses new work
// while the manager is stopping.
func (m *Manager) Resolve(ctx context.Context, project string) (*Service, error) {
	if m == nil {
		return nil, newInternalProblem(nil, errors.New("train: manager is nil"))
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if m.managerStopping() {
		return nil, m.stoppingProblem()
	}
	if err := ctx.Err(); err != nil {
		return nil, contextProblem(m.problemService(), err)
	}

	var resolved external.Project
	readErr := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		found, err := m.sessions.ProjectOf(ctx, tx, project)
		if err != nil {
			return err
		}
		resolved = found
		return nil
	})
	if readErr != nil {
		return nil, m.resolveReadProblem(readErr)
	}
	if m.managerStopping() {
		return nil, m.stoppingProblem()
	}
	if err := ctx.Err(); err != nil {
		return nil, contextProblem(m.problemService(), err)
	}

	svc, err := m.reconcileProjectRuntime(ctx, resolved)
	if err != nil {
		return nil, m.resolveRuntimeProblem(resolved, err)
	}
	if m.managerStopping() {
		return nil, m.stoppingProblem()
	}
	return svc, nil
}

func (m *Manager) reconcileProject(ctx context.Context, project external.Project) error {
	_, err := m.reconcileProjectRuntime(ctx, project)
	return err
}

func (m *Manager) reconcileProjectRuntime(ctx context.Context, project external.Project) (*Service, error) {
	var svc *Service
	err := m.runProjectOp(ctx, project.ID, project.Name, func(opCtx context.Context) error {
		if m.managerStopping() {
			return errManagerStopping
		}
		found, err := m.reconcileProjectInner(opCtx, project)
		if err != nil {
			return err
		}
		svc = found
		return nil
	})
	if err != nil {
		return nil, err
	}
	if svc == nil {
		return nil, fmt.Errorf("train: project %s: runtime is not available", project.Name)
	}
	return svc, nil
}

func (m *Manager) removeProjectRuntime(ctx context.Context, rt *managerRuntime) error {
	return m.runProjectOp(ctx, rt.project.ID, rt.project.Name, func(context.Context) error {
		m.mu.Lock()
		current := m.runtimes[rt.project.ID]
		m.mu.Unlock()
		if current != rt {
			return nil
		}
		stopCtx, cancel := m.runtimeStopContext(m.lifecycleContext())
		stopErr := rt.svc.Stop(stopCtx)
		cancel()
		if stopErr != nil {
			return fmt.Errorf("stopping service: %w", stopErr)
		}
		m.removeRuntime(rt.project.ID, rt)
		return nil
	})
}

func (m *Manager) runProjectOp(ctx context.Context, id external.ProjectID, projectName string, fn func(context.Context) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		m.mu.Lock()
		if m.managerStoppingLocked() {
			m.mu.Unlock()
			return fmt.Errorf("train: project %s: %w", projectName, errManagerStopping)
		}
		if op := m.ops[id]; op != nil {
			done := op.done
			m.mu.Unlock()
			select {
			case <-done:
			case <-ctx.Done():
				return ctx.Err()
			}
			if opErr := op.err; opErr != nil {
				return fmt.Errorf("train: project %s: %w", projectName, opErr)
			}
			continue
		}
		opCtx, opCancel := context.WithCancel(ctx)
		op := &managerOperation{done: make(chan struct{}), cancel: opCancel}
		m.ops[id] = op
		m.mu.Unlock()

		err := fn(opCtx)
		opCancel()
		op.err = err
		m.mu.Lock()
		if m.ops[id] == op {
			delete(m.ops, id)
		}
		m.mu.Unlock()
		close(op.done)
		if err != nil {
			return fmt.Errorf("train: project %s: %w", projectName, err)
		}
		return nil
	}
}

func (m *Manager) reconcileProjectInner(ctx context.Context, project external.Project) (*Service, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if err := validateManagerProject(project); err != nil {
		return nil, err
	}
	m.mu.Lock()
	existing := m.runtimes[project.ID]
	m.mu.Unlock()

	cfg, err := m.effectiveConfig(project)
	if err != nil {
		return nil, err
	}
	if existing != nil && managerRuntimeMatches(existing, project, cfg) {
		if m.managerStopping() {
			return nil, errManagerStopping
		}
		return existing.svc, nil
	}
	if m.managerStopping() {
		return nil, errManagerStopping
	}
	recorder := projectMetricsRecorder{base: m.recorder, project: project.Name}
	factory, err := m.buildGitHubFactory(project, cfg, recorder)
	if err != nil {
		return nil, fmt.Errorf("configuring GitHub client: %w", err)
	}
	if existing != nil {
		stopCtx, cancel := m.runtimeStopContext(m.lifecycleContext())
		stopErr := existing.svc.Stop(stopCtx)
		cancel()
		if stopErr != nil {
			return nil, fmt.Errorf("stopping replaced runtime: %w", stopErr)
		}
		m.removeRuntime(project.ID, existing)
	}
	if m.managerStopping() {
		return nil, errManagerStopping
	}
	svc, err := New(Options{
		Project:       project,
		Config:        cfg,
		DB:            m.db,
		External:      m.external,
		Sessions:      m.sessions,
		Logger:        m.logger,
		Clock:         m.clock,
		Recorder:      recorder,
		GitHubFactory: factory,
	})
	if err != nil {
		return nil, fmt.Errorf("creating service: %w", err)
	}
	svc.onEventsCommitted = m.notifyEventCommitted
	if err := svc.Start(m.lifecycleContext()); err != nil {
		m.stopFailedRuntime(m.lifecycleContext(), svc)
		return nil, fmt.Errorf("starting service: %w", err)
	}
	m.mu.Lock()
	if m.managerStoppingLocked() {
		m.mu.Unlock()
		m.stopFailedRuntime(m.lifecycleContext(), svc)
		return nil, errManagerStopping
	}
	m.runtimes[project.ID] = &managerRuntime{project: project, cfg: cfg, svc: svc}
	m.mu.Unlock()
	return svc, nil
}

func (m *Manager) lifecycleContext() context.Context {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lifecycleCtx
}

func (m *Manager) runtimeStopContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, managerCleanupTimeout)
}

func (m *Manager) effectiveConfig(project external.Project) (Config, error) {
	cfg, err := m.configFor(project)
	if err != nil {
		var appErr *apperr.Error
		if errors.As(err, &appErr) && appErr != nil && appErr.Code == apperr.ConfigError {
			return Config{}, err
		}
		return Config{}, fmt.Errorf("loading configuration: %w", err)
	}
	cfg = cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func validateManagerProject(project external.Project) error {
	if project.ID <= 0 {
		return &managerProjectError{detail: "project ID must be positive"}
	}
	if strings.TrimSpace(project.Name) == "" {
		return &managerProjectError{detail: "project name is required"}
	}
	if strings.TrimSpace(project.Target) == "" {
		return &managerProjectError{detail: "project target is required"}
	}
	if !external.ValidProjectName(project.Name) {
		return &managerProjectError{detail: fmt.Sprintf("invalid project name %q", project.Name)}
	}
	return nil
}

func managerRuntimeMatches(rt *managerRuntime, project external.Project, cfg Config) bool {
	if rt == nil {
		return false
	}
	return rt.project.ID == project.ID &&
		rt.project.Name == project.Name &&
		rt.project.Clone == project.Clone &&
		rt.project.Target == project.Target &&
		managerConfigEqual(rt.cfg, cfg)
}

func managerConfigEqual(a, b Config) bool {
	a = a.Normalize()
	b = b.Normalize()
	return a.DefaultTarget == b.DefaultTarget &&
		slices.Equal(a.AllowedTargets, b.AllowedTargets) &&
		a.MaxTargets == b.MaxTargets &&
		a.TrainCapacity == b.TrainCapacity &&
		a.PollInterval == b.PollInterval &&
		a.FailureTimeout == b.FailureTimeout &&
		a.SubmitWindowTimeout == b.SubmitWindowTimeout &&
		managerOptionalIntEqual(a.MaxConcurrentJobs, b.MaxConcurrentJobs) &&
		slices.Equal(a.SelfHostedLabels, b.SelfHostedLabels) &&
		a.HistoryRetention == b.HistoryRetention &&
		a.EventRetention == b.EventRetention &&
		a.CleanupInterval == b.CleanupInterval
}

func managerOptionalIntEqual(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (m *Manager) buildGitHubFactory(project external.Project, cfg Config, recorder metrics.Recorder) (github.Factory, error) {
	owner, repo, err := splitManagerProjectName(project.Name)
	if err != nil {
		return nil, err
	}
	backoffMax := cfg.PollInterval
	if backoffMax <= 0 || backoffMax > managerGitHubBackoffMax {
		backoffMax = managerGitHubBackoffMax
	}
	return newManagerGitHubFactory(github.Config{
		Owner:       owner,
		Repo:        repo,
		BaseURL:     m.githubAPI,
		TokenSource: m.external,
		Now:         m.clock.Now,
		After:       m.clock.After,
		BackoffMax:  backoffMax,
		Recorder:    recorder,
	})
}

func splitManagerProjectName(name string) (owner, repo string, err error) {
	if !external.ValidProjectName(name) {
		return "", "", &managerProjectError{detail: fmt.Sprintf("invalid project name %q", name)}
	}
	owner, repo, _ = strings.Cut(name, "/")
	return owner, repo, nil
}

func (m *Manager) listProjects(ctx context.Context) ([]external.Project, error) {
	var projects []external.Project
	err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		listed, err := m.external.List(tx)
		if err != nil {
			return err
		}
		projects = listed
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("train: listing projects: %w", err)
	}
	return projects, nil
}

func (m *Manager) waitProjectOperations(ctx context.Context) error {
	for {
		m.mu.Lock()
		if len(m.ops) == 0 {
			m.mu.Unlock()
			return nil
		}
		pending := make([]<-chan struct{}, 0, len(m.ops))
		for _, op := range m.ops {
			pending = append(pending, op.done)
		}
		m.mu.Unlock()
		for _, done := range pending {
			select {
			case <-done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

func (m *Manager) cleanupRuntimes(parent context.Context) error {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, managerCleanupTimeout)
	defer cancel()
	if err := m.waitProjectOperations(ctx); err != nil {
		return err
	}
	return m.stopRuntimesLocked(ctx)
}

func (m *Manager) stopRuntimesLocked(ctx context.Context) error {
	m.mu.Lock()
	runtimes := make([]*managerRuntime, 0, len(m.runtimes))
	for _, rt := range m.runtimes {
		runtimes = append(runtimes, rt)
	}
	m.mu.Unlock()
	sort.Slice(runtimes, func(i, j int) bool {
		return runtimes[i].project.ID < runtimes[j].project.ID
	})
	var errs []error
	for _, rt := range runtimes {
		if err := rt.svc.Stop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("train: project %s: stopping service: %w", rt.project.Name, err))
			continue
		}
		m.removeRuntime(rt.project.ID, rt)
	}
	return errors.Join(errs...)
}

func (m *Manager) stopFailedRuntime(parent context.Context, svc *Service) {
	if svc == nil {
		return
	}
	ctx, cancel := m.runtimeStopContext(parent)
	defer cancel()
	if err := svc.Stop(ctx); err != nil {
		m.logWarn("train stopping failed runtime", "error", err)
	}
}

func (m *Manager) removeRuntime(id external.ProjectID, rt *managerRuntime) {
	m.mu.Lock()
	if current := m.runtimes[id]; current == rt {
		delete(m.runtimes, id)
	}
	m.mu.Unlock()
}

func (m *Manager) managerStopping() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.managerStoppingLocked()
}

func (m *Manager) managerStoppingLocked() bool {
	return m.state == managerStateStopping || m.state == managerStateStopped
}

func (m *Manager) logWarn(msg string, args ...any) {
	if m != nil && m.logger != nil {
		m.logger.Warn(msg, args...)
	}
}

func (m *Manager) logError(msg string, args ...any) {
	if m != nil && m.logger != nil {
		m.logger.Error(msg, args...)
	}
}

// problemService adapts the manager logger to the skeleton error helpers that
// expect a Service for logging.
func (m *Manager) problemService() *Service {
	if m == nil {
		return nil
	}
	return &Service{logger: m.logger}
}

func (m *Manager) stoppingProblem() *apperr.Error {
	return newProblemError(apperr.Stopping, "", errManagerStopping.Error(), nil, nil)
}

func (m *Manager) resolveReadProblem(err error) *apperr.Error {
	if isContextError(err) {
		return contextProblem(m.problemService(), err)
	}
	if code, ok := apperr.CodeOf(err); ok {
		detail := apperrMessage(err)
		switch code {
		case apperr.UnknownProject:
			return newNotFoundProblem("project not found", detail)
		case apperr.InvalidArgument, apperr.NoSessionKey, apperr.NotRegistered, apperr.TakenOver:
			return newInvalidRequestProblem(detail, nil)
		}
	}
	return newInternalProblem(m.problemService(), err)
}

func (m *Manager) resolveRuntimeProblem(project external.Project, err error) *apperr.Error {
	if errors.Is(err, errManagerStopping) {
		return m.stoppingProblem()
	}
	if isContextError(err) {
		return contextProblem(m.problemService(), err)
	}
	var appErr *apperr.Error
	if errors.As(err, &appErr) && appErr != nil {
		if appErr.Code == apperr.ConfigError {
			m.logError("train project configuration error", "project", project.Name, "project_id", project.ID, "error", err)
			return newProblemError(apperr.ConfigError, "configuration error", appErr.Error(), nil, nil)
		}
		return appErr
	}
	var projectErr *managerProjectError
	if errors.As(err, &projectErr) && projectErr != nil {
		return newInvalidRequestProblem(projectErr.Error(), nil)
	}
	return newInternalProblem(m.problemService(), err)
}

func apperrMessage(err error) string {
	var appErr *apperr.Error
	if errors.As(err, &appErr) && appErr != nil && appErr.Detail != "" {
		return appErr.Detail
	}
	return err.Error()
}
