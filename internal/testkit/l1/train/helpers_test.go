package l1train

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

const (
	// DefaultProject is the primary project name used when WithProject is not set.
	DefaultProject = "example/app"
	// DefaultTarget is the target branch used when WithTarget is not set.
	DefaultTarget = "main"
	// DefaultSessionName is the primary FakeSession name.
	DefaultSessionName = "session-a"
	// DefaultPollInterval is the default train poll interval and manual clock
	// elapse step. Reference L1 tests set the train poll interval to one hour so
	// ticks happen only when the test advances or asks for one.
	DefaultPollInterval = time.Hour
	// DefaultFixtureTimeout bounds fixture service calls and harness settles.
	DefaultFixtureTimeout = 30 * time.Second
)

// FixtureOption configures a Fixture created by NewFixture.
type FixtureOption func(*fixtureConfig)

// ProjectOption configures an extra project added by WithExtraProject,
// WithSecondProject or Fixture.AddProject.
type ProjectOption func(*projectSpec)

type projectSpec struct {
	name        string
	target      string
	sessionName string
	writable    bool
}

type fixtureConfig struct {
	project      string
	target       string
	sessionName  string
	clockStart   time.Time
	pollInterval time.Duration
	trainConfig  func(*train.Config)
	hostConfig   func(*host.Config)
	harnessOpts  []testkit.Option
	extras       []projectSpec
	timeout      time.Duration
}

// WithProject sets the primary project full name (owner/repo).
func WithProject(project string) FixtureOption {
	return func(c *fixtureConfig) { c.project = project }
}

// WithTarget sets the primary project target branch.
func WithTarget(target string) FixtureOption {
	return func(c *fixtureConfig) { c.target = target }
}

// WithSessionName sets the primary project FakeSession name.
func WithSessionName(name string) FixtureOption {
	return func(c *fixtureConfig) { c.sessionName = name }
}

// WithClockStart sets the manual clock time before the service starts.
func WithClockStart(at time.Time) FixtureOption {
	return func(c *fixtureConfig) { c.clockStart = at }
}

// WithPollInterval sets the train poll interval and the host external and
// reconcile intervals used as the manual clock elapse step.
func WithPollInterval(d time.Duration) FixtureOption {
	return func(c *fixtureConfig) { c.pollInterval = d }
}

// WithTrainConfig adjusts each project's effective train configuration after
// the fixture default poll interval is applied.
func WithTrainConfig(update func(*train.Config)) FixtureOption {
	return func(c *fixtureConfig) {
		if update == nil {
			return
		}
		previous := c.trainConfig
		c.trainConfig = func(cfg *train.Config) {
			if previous != nil {
				previous(cfg)
			}
			update(cfg)
		}
	}
}

// WithHostConfig adjusts the host configuration after the fixture defaults.
func WithHostConfig(update func(*host.Config)) FixtureOption {
	return func(c *fixtureConfig) {
		if update == nil {
			return
		}
		previous := c.hostConfig
		c.hostConfig = func(cfg *host.Config) {
			if previous != nil {
				previous(cfg)
			}
			update(cfg)
		}
	}
}

// WithFixtureTimeout sets the timeout for fixture service calls and harness
// settles. A non-positive duration keeps the default.
func WithFixtureTimeout(d time.Duration) FixtureOption {
	return func(c *fixtureConfig) {
		if d > 0 {
			c.timeout = d
		}
	}
}

// WithHarnessOptions appends raw testkit options after the fixture options.
func WithHarnessOptions(opts ...testkit.Option) FixtureOption {
	return func(c *fixtureConfig) {
		c.harnessOpts = append(c.harnessOpts, opts...)
	}
}

// WithExtraProject adds an extra registered project before Start. Extra
// projects are writable by default; use ProjectReadOnly to keep one read-only.
func WithExtraProject(project string, opts ...ProjectOption) FixtureOption {
	return func(c *fixtureConfig) {
		c.extras = append(c.extras, buildProjectSpec(project, opts...))
	}
}

// WithSecondProject adds a writable second project for two-project helpers.
func WithSecondProject(project, target string) FixtureOption {
	return func(c *fixtureConfig) {
		c.extras = append(c.extras, projectSpec{name: project, target: target, writable: true})
	}
}

// WithProjectTarget sets an extra project's target branch.
func WithProjectTarget(target string) ProjectOption {
	return func(s *projectSpec) { s.target = target }
}

// WithProjectSessionName sets an extra project's FakeSession name.
func WithProjectSessionName(name string) ProjectOption {
	return func(s *projectSpec) { s.sessionName = name }
}

// ProjectReadOnly keeps an extra project read-only in FakeGitHub.
func ProjectReadOnly() ProjectOption {
	return func(s *projectSpec) { s.writable = false }
}

func buildProjectSpec(project string, opts ...ProjectOption) projectSpec {
	spec := projectSpec{name: project, writable: true}
	for _, opt := range opts {
		if opt != nil {
			opt(&spec)
		}
	}
	return spec
}

// Fixture is one in-process devflow service with the real train module, manual
// clock, FakeGitHub, sandbox repositories and project-scoped FakeSessions. One
// test creates at most one Fixture.
type Fixture struct {
	// Harness is the shared testkit Harness.
	Harness *testkit.Harness
	// ProjectFixture is the primary project handle. Call Start before using it.
	*ProjectFixture

	t         testing.TB
	cfg       fixtureConfig
	started   bool
	stopOnce  sync.Once
	projectMu sync.Mutex
	projects  map[string]*ProjectFixture
	order     []*ProjectFixture
	specs     []projectSpec

	idMu        sync.Mutex
	nextCheckID int64
	nextSuiteID int64
	nextRunID   int64
	nextJobID   int64
}

// ProjectFixture is one project registered with a Fixture.
type ProjectFixture struct {
	fx *Fixture
	t  testing.TB

	// Name is the project full name owner/repo.
	Name string
	// Target is the project's target branch.
	Target string
	// SessionName is the FakeSession name for this project.
	SessionName string
	// Session is the project-scoped FakeSession.
	Session *testkit.FakeSession
	// Repo is the sandbox repository linked to FakeGitHub for this project.
	Repo *testkit.SandboxRepo

	mu       sync.Mutex
	required map[string][]fakegithub.RequiredCheck
	runs     map[int64]fakegithub.WorkflowRun
}

// Check identifies the scripted check run, workflow run and job created by
// ProjectFixture.ScriptRequiredCheck.
type Check struct {
	// Name is the required check context and workflow run name.
	Name string
	// Head is the commit the check runs on.
	Head string
	// Branch is the segment branch associated with the workflow run.
	Branch string
	// CheckID is the scripted check-run identifier.
	CheckID int64
	// SuiteID is the scripted check-suite identifier.
	SuiteID int64
	// RunID is the scripted workflow-run identifier.
	RunID int64
	// JobID is the scripted job identifier.
	JobID int64
}

// Segment describes one started merge segment.
type Segment struct {
	// ID is the segment identifier.
	ID int64
	// Branch is the remote segment branch.
	Branch string
	// Head is the segment head commit.
	Head string
	// Base is the segment base commit.
	Base string
	// CheckPR is the check request pull request number.
	CheckPR int
	// State is the segment state observed when the segment was started.
	State string
}

// NewFixture prepares a stopped Fixture and its Harness. Call Start to start
// the service, register the projects and connect their sessions.
func NewFixture(t testing.TB, opts ...FixtureOption) *Fixture {
	t.Helper()
	cfg := fixtureConfig{
		project:      DefaultProject,
		target:       DefaultTarget,
		sessionName:  DefaultSessionName,
		pollInterval: DefaultPollInterval,
		timeout:      DefaultFixtureTimeout,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if strings.TrimSpace(cfg.project) == "" {
		t.Fatalf("l1train: project must be non-empty")
		return nil
	}
	if strings.TrimSpace(cfg.target) == "" {
		t.Fatalf("l1train: target must be non-empty")
		return nil
	}
	if strings.TrimSpace(cfg.sessionName) == "" {
		t.Fatalf("l1train: session name must be non-empty")
		return nil
	}
	if cfg.pollInterval <= 0 {
		t.Fatalf("l1train: poll interval %s must be positive", cfg.pollInterval)
		return nil
	}
	if cfg.timeout <= 0 {
		cfg.timeout = DefaultFixtureTimeout
	}

	specs := make([]projectSpec, 0, 1+len(cfg.extras))
	specs = append(specs, projectSpec{
		name:        cfg.project,
		target:      cfg.target,
		sessionName: cfg.sessionName,
		writable:    true,
	})
	usedNames := map[string]struct{}{strings.ToLower(cfg.project): {}}
	usedSessions := map[string]struct{}{strings.ToLower(cfg.sessionName): {}}
	for _, extra := range cfg.extras {
		if strings.TrimSpace(extra.name) == "" {
			t.Fatalf("l1train: extra project must be non-empty")
			return nil
		}
		key := strings.ToLower(extra.name)
		if _, duplicate := usedNames[key]; duplicate {
			t.Fatalf("l1train: duplicate project %q", extra.name)
			return nil
		}
		usedNames[key] = struct{}{}
		if extra.target == "" {
			extra.target = cfg.target
		}
		if extra.sessionName == "" {
			extra.sessionName = uniqueSessionName(cfg.sessionName, extra.name, usedSessions)
		} else {
			sessionKey := strings.ToLower(extra.sessionName)
			if _, duplicate := usedSessions[sessionKey]; duplicate {
				t.Fatalf("l1train: duplicate session name %q", extra.sessionName)
				return nil
			}
			usedSessions[sessionKey] = struct{}{}
		}
		specs = append(specs, extra)
	}

	writable := make([]string, 0, len(specs))
	for _, spec := range specs {
		if spec.writable {
			writable = append(writable, spec.name)
		}
	}
	pollInterval := cfg.pollInterval
	trainUpdate := func(c *train.Config) {
		c.PollInterval = pollInterval
		if cfg.trainConfig != nil {
			cfg.trainConfig(c)
		}
	}
	hostUpdate := func(c *host.Config) {
		c.External.PollInterval = pollInterval
		c.Reconcile.Interval = pollInterval
		if cfg.hostConfig != nil {
			cfg.hostConfig(c)
		}
	}
	harnessOpts := []testkit.Option{
		testkit.WithTrain(),
		testkit.WithWritableProjects(writable...),
		testkit.WithTrainConfig(trainUpdate),
		testkit.WithConfig(hostUpdate),
		testkit.WithTimeout(cfg.timeout),
	}
	harnessOpts = append(harnessOpts, cfg.harnessOpts...)
	h := testkit.NewHarness(t, harnessOpts...)
	if !cfg.clockStart.IsZero() {
		h.Clock().Reset(cfg.clockStart)
	}
	f := &Fixture{
		Harness:     h,
		t:           t,
		cfg:         cfg,
		projects:    make(map[string]*ProjectFixture, len(specs)),
		specs:       specs,
		nextCheckID: 1000,
		nextSuiteID: 2000,
		nextRunID:   5000,
		nextJobID:   6000,
	}
	return f
}

func uniqueSessionName(base, project string, used map[string]struct{}) string {
	short := strings.NewReplacer("/", "-", " ", "-", "\t", "-").Replace(strings.TrimSpace(project))
	candidate := base + "-" + short
	if _, exists := used[strings.ToLower(candidate)]; !exists {
		used[strings.ToLower(candidate)] = struct{}{}
		return candidate
	}
	for index := 2; ; index++ {
		next := fmt.Sprintf("%s-%s-%d", base, short, index)
		if _, exists := used[strings.ToLower(next)]; !exists {
			used[strings.ToLower(next)] = struct{}{}
			return next
		}
	}
}

// Start starts the service, registers every configured project, connects its
// FakeSession and schedules cleanup that waits for train idle and stops the
// service. It does not run an initial train sync; call Sync or SyncAll when
// the test wants the first target observation.
func (f *Fixture) Start() *Fixture {
	f.t.Helper()
	if f.started {
		f.t.Fatalf("l1train: Fixture.Start called more than once")
		return f
	}
	f.Harness.Start()
	f.started = true
	f.t.Cleanup(f.Stop)
	for _, spec := range f.specs {
		f.register(spec)
	}
	return f
}

// Stop waits for train idle and stops the service. It is idempotent and runs
// from cleanup when the test does not call it directly.
func (f *Fixture) Stop() {
	f.t.Helper()
	f.stopOnce.Do(func() {
		if !f.started {
			return
		}
		if f.Harness != nil {
			f.Harness.WaitTrainIdle()
			f.Harness.Stop()
		}
	})
}

func (f *Fixture) register(spec projectSpec) *ProjectFixture {
	f.t.Helper()
	f.projectMu.Lock()
	key := strings.ToLower(spec.name)
	if _, exists := f.projects[key]; exists {
		f.projectMu.Unlock()
		f.t.Fatalf("l1train: project %q is already registered", spec.name)
		return nil
	}
	f.projectMu.Unlock()

	if spec.writable && !f.Harness.GitHub().WritesEnabled(spec.name) {
		f.Harness.EnableWrites(spec.name)
	}
	f.Harness.Register(spec.name, spec.target)
	pf := &ProjectFixture{
		fx:          f,
		t:           f.t,
		Name:        spec.name,
		Target:      spec.target,
		SessionName: spec.sessionName,
		Repo:        f.Harness.Repo(spec.name),
		required:    make(map[string][]fakegithub.RequiredCheck),
		runs:        make(map[int64]fakegithub.WorkflowRun),
	}
	pf.Session = f.Harness.Session(spec.name, spec.sessionName)
	f.t.Cleanup(pf.Session.Exit)

	f.projectMu.Lock()
	f.projects[key] = pf
	f.order = append(f.order, pf)
	if f.ProjectFixture == nil {
		f.ProjectFixture = pf
	}
	f.projectMu.Unlock()
	return pf
}

// AddProject registers an extra project after Start and returns its handle.
// Use WithExtraProject or WithSecondProject before Start for projects that
// need their writable flag set while the Harness is created.
func (f *Fixture) AddProject(project string, opts ...ProjectOption) *ProjectFixture {
	f.t.Helper()
	if !f.started {
		f.t.Fatalf("l1train: AddProject requires a started Fixture; use WithExtraProject before Start")
		return nil
	}
	spec := buildProjectSpec(project, opts...)
	if spec.target == "" {
		spec.target = f.specs[0].target
	}
	if spec.sessionName == "" {
		f.projectMu.Lock()
		used := make(map[string]struct{}, len(f.order))
		for _, existing := range f.order {
			used[strings.ToLower(existing.SessionName)] = struct{}{}
		}
		f.projectMu.Unlock()
		spec.sessionName = uniqueSessionName(f.cfg.sessionName, spec.name, used)
	}
	return f.register(spec)
}

// Project returns the registered project handle for project, matched without
// case, and fails the test when project is unknown.
func (f *Fixture) Project(project string) *ProjectFixture {
	f.t.Helper()
	f.projectMu.Lock()
	pf := f.projects[strings.ToLower(project)]
	f.projectMu.Unlock()
	if pf == nil {
		f.t.Fatalf("l1train: project %q is not registered", project)
		return nil
	}
	return pf
}

// Projects returns the project handles in registration order.
func (f *Fixture) Projects() []*ProjectFixture {
	f.projectMu.Lock()
	defer f.projectMu.Unlock()
	out := make([]*ProjectFixture, len(f.order))
	copy(out, f.order)
	return out
}

// SyncAll runs one sync for every registered project and fails the test on the
// first error.
func (f *Fixture) SyncAll() {
	f.t.Helper()
	for _, pf := range f.Projects() {
		pf.MustSync()
	}
}

// Clock returns the manual clock.
func (f *Fixture) Clock() *testkit.ManualClock {
	f.t.Helper()
	return f.Harness.Clock()
}

// GitHub returns the FakeGitHub server.
func (f *Fixture) GitHub() *testkit.FakeGitHub {
	return f.Harness.GitHub()
}

// SQLDB returns the test's own SQLite connection to the service database.
func (f *Fixture) SQLDB() *sql.DB {
	f.t.Helper()
	sqlDB, err := f.Harness.DB().DB()
	if err != nil {
		f.t.Fatalf("l1train: opening the service SQL connection: %v", err)
		return nil
	}
	return sqlDB
}

// Context returns a context bounded by the fixture timeout whose cancellation
// is registered with the test cleanup.
func (f *Fixture) Context() context.Context {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), f.cfg.timeout)
	f.t.Cleanup(cancel)
	return ctx
}

// Advance moves the manual clock by d and waits for train idle, driving
// periodic train ticks under the manual clock.
func (f *Fixture) Advance(d time.Duration) {
	f.t.Helper()
	if d < 0 {
		f.t.Fatalf("l1train: Advance duration %s is negative", d)
		return
	}
	f.Harness.WaitTrainIdle()
	f.Harness.Elapse(d)
	f.Harness.WaitTrainIdle()
}

// Timeout returns the fixture call timeout.
func (f *Fixture) Timeout() time.Duration { return f.cfg.timeout }

// PollInterval returns the configured poll interval and elapse step.
func (f *Fixture) PollInterval() time.Duration { return f.cfg.pollInterval }

// -- ProjectFixture ----------------------------------------------------------

// Service resolves the project's train service through the ManagerService
// capability.
func (p *ProjectFixture) Service() *train.Service {
	p.t.Helper()
	manager := testkit.Resolve[train.ManagerService](p.fx.Harness)
	ctx, cancel := context.WithTimeout(context.Background(), p.fx.cfg.timeout)
	defer cancel()
	svc, err := manager.Resolve(ctx, p.Name)
	if err != nil {
		p.t.Fatalf("l1train: resolving train service for project %q: %v", p.Name, err)
		return nil
	}
	return svc
}

// Context returns a bounded context registered with the test cleanup.
func (p *ProjectFixture) Context() context.Context {
	p.t.Helper()
	return p.fx.Context()
}

// Advance moves the fixture manual clock and waits for train idle.
func (p *ProjectFixture) Advance(d time.Duration) {
	p.t.Helper()
	p.fx.Advance(d)
}

// WaitIdle waits for every registered project's train runtime to become idle.
func (p *ProjectFixture) WaitIdle() {
	p.t.Helper()
	p.fx.Harness.WaitTrainIdle()
}

// Submit submits a segment through the project's train service, filling the
// target and requested_by defaults when omitted.
func (p *ProjectFixture) Submit(req train.SubmitRequest) (train.SubmitResponse, error) {
	p.t.Helper()
	if req.Target == "" {
		req.Target = p.Target
	}
	if req.RequestedBy == "" {
		req.RequestedBy = p.SessionName
	}
	ctx, cancel := context.WithTimeout(context.Background(), p.fx.cfg.timeout)
	defer cancel()
	return p.Service().Submit(ctx, req)
}

// MustSubmit calls Submit and fails the test on error.
func (p *ProjectFixture) MustSubmit(req train.SubmitRequest) train.SubmitResponse {
	p.t.Helper()
	resp, err := p.Submit(req)
	if err != nil {
		p.t.Fatalf("l1train: train.submit for project %q: %v", p.Name, err)
		return train.SubmitResponse{}
	}
	return resp
}

// Status returns the target snapshot through the project's train service.
func (p *ProjectFixture) Status() (train.StatusResponse, error) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), p.fx.cfg.timeout)
	defer cancel()
	return p.Service().Status(ctx, train.StatusRequest{Target: p.Target})
}

// MustStatus calls Status and fails the test on error.
func (p *ProjectFixture) MustStatus() train.StatusResponse {
	p.t.Helper()
	status, err := p.Status()
	if err != nil {
		p.t.Fatalf("l1train: train.status for project %q target %q: %v", p.Name, p.Target, err)
		return train.StatusResponse{}
	}
	return status
}

// Events reads events of the project target from since, or from zero when
// since is empty, up to the 1000-event page limit.
func (p *ProjectFixture) Events(since string) (train.EventsPage, error) {
	p.t.Helper()
	if since == "" {
		since = "0"
	}
	sinceID, err := strconv.ParseInt(since, 10, 64)
	if err != nil {
		return train.EventsPage{}, fmt.Errorf("parsing since cursor %q: %w", since, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), p.fx.cfg.timeout)
	defer cancel()
	return p.Service().ReadEvents(ctx, train.EventsQuery{Target: p.Target, Since: &sinceID, Limit: 1000})
}

// MustEvents calls Events and fails the test on error.
func (p *ProjectFixture) MustEvents(since string) train.EventsPage {
	p.t.Helper()
	events, err := p.Events(since)
	if err != nil {
		p.t.Fatalf("l1train: train event read for project %q target %q: %v", p.Name, p.Target, err)
		return train.EventsPage{}
	}
	return events
}

// Config returns the effective train configuration through the service.
func (p *ProjectFixture) Config() (train.ConfigResponse, error) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), p.fx.cfg.timeout)
	defer cancel()
	return p.Service().Config(ctx)
}

// MustConfig calls Config and fails the test on error.
func (p *ProjectFixture) MustConfig() train.ConfigResponse {
	p.t.Helper()
	cfg, err := p.Config()
	if err != nil {
		p.t.Fatalf("l1train: train.config for project %q: %v", p.Name, err)
		return train.ConfigResponse{}
	}
	return cfg
}

// Sync runs one Status (to auto-register the target when needed), one Sync
// tick and waits for train idle. The returned error is not hidden so fault and
// protection tests can assert it at the boundary.
func (p *ProjectFixture) Sync() (train.SyncResponse, error) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), p.fx.cfg.timeout)
	defer cancel()
	svc := p.Service()
	if _, err := svc.Status(ctx, train.StatusRequest{Target: p.Target}); err != nil {
		return train.SyncResponse{}, err
	}
	resp, err := svc.Sync(ctx, train.SyncRequest{Target: p.Target})
	if err != nil {
		return resp, err
	}
	if err := svc.WaitIdle(ctx); err != nil {
		return resp, err
	}
	return resp, nil
}

// MustSync calls Sync and fails the test on error.
func (p *ProjectFixture) MustSync() train.SyncResponse {
	p.t.Helper()
	resp, err := p.Sync()
	if err != nil {
		p.t.Fatalf("l1train: train.sync for project %q target %q: %v", p.Name, p.Target, err)
		return train.SyncResponse{}
	}
	return resp
}

// Tick runs one direct train tick for the target and waits for idle. Like
// Sync it first calls Status so an unregistered target is auto-registered.
func (p *ProjectFixture) Tick() error {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), p.fx.cfg.timeout)
	defer cancel()
	svc := p.Service()
	if _, err := svc.Status(ctx, train.StatusRequest{Target: p.Target}); err != nil {
		return err
	}
	if err := svc.TickNow(ctx, p.Target); err != nil {
		return err
	}
	return svc.WaitIdle(ctx)
}

// MustTick calls Tick and fails the test on error.
func (p *ProjectFixture) MustTick() {
	p.t.Helper()
	if err := p.Tick(); err != nil {
		p.t.Fatalf("l1train: train tick for project %q target %q: %v", p.Name, p.Target, err)
	}
}

// CreateSegmentBranch creates branch from the remote target head in the
// project's sandbox clone, commits files and pushes branch. branch must start
// with "train/<target>/" and differ from target. It returns the new head and
// the base commit.
func (p *ProjectFixture) CreateSegmentBranch(branch string, files map[string]string) (head, base string) {
	p.t.Helper()
	prefix := "train/" + p.Target + "/"
	if strings.TrimSpace(branch) == "" || branch == p.Target || !strings.HasPrefix(branch, prefix) {
		p.t.Fatalf("l1train: segment branch %q must start with %q and differ from target", branch, prefix)
		return "", ""
	}
	if len(files) == 0 {
		p.t.Fatalf("l1train: CreateSegmentBranch %q requires at least one file", branch)
		return "", ""
	}
	p.fx.Harness.WaitTrainIdle()
	p.Repo.FetchRemote(p.Target)
	base, ok := p.Repo.RemoteHead(p.Target)
	if !ok || base == "" {
		p.t.Fatalf("l1train: project %q target %q has no remote head", p.Name, p.Target)
		return "", ""
	}
	clone := p.Repo.Path()
	if _, err := p.Repo.Git(clone, "checkout", "-q", "-B", branch, base); err != nil {
		p.t.Fatalf("l1train: creating branch %q in %s: %v", branch, clone, err)
		return "", ""
	}
	head = p.Repo.Commit(clone, files)
	p.Repo.Push(clone, branch)
	if got, ok := p.Repo.RemoteHead(branch); !ok || got != head {
		p.t.Fatalf("l1train: remote branch %q = %q, %v, want pushed head %s", branch, got, ok, head)
		return "", ""
	}
	return head, base
}

// StartChecking creates the segment branch, submits it, runs one tick and
// verifies that the segment is checking with a check pull request. Protection
// and scripted checks needed for the segment should be arranged by the caller
// before or after this helper as the scenario requires.
func (p *ProjectFixture) StartChecking(branch string, files map[string]string) Segment {
	p.t.Helper()
	head, base := p.CreateSegmentBranch(branch, files)
	p.MustStatus()
	resp := p.MustSubmit(train.SubmitRequest{
		Branch: branch,
		Head:   head,
		Base:   base,
		Tag:    "l1",
	})
	p.MustTick()
	status := p.MustStatus()
	seg, ok := openSegment(status, resp.SegmentID)
	if !ok {
		p.t.Fatalf("l1train: segment %d missing from status after starting checks: %+v", resp.SegmentID, status)
		return Segment{}
	}
	if seg.State != "checking" || seg.CheckPR == nil || *seg.CheckPR <= 0 {
		p.t.Fatalf("l1train: segment %d after starting checks = %+v, want checking with check_pr", seg.SegmentID, seg)
		return Segment{}
	}
	return Segment{
		ID:      seg.SegmentID,
		Branch:  branch,
		Head:    head,
		Base:    base,
		CheckPR: *seg.CheckPR,
		State:   seg.State,
	}
}

// ScriptRequiredCheck declares name as a required check for the target and
// scripts an in-progress check run, workflow run and job for head on branch.
// Call CompleteCheck to finish it.
func (p *ProjectFixture) ScriptRequiredCheck(name, head, branch string) Check {
	p.t.Helper()
	name = strings.TrimSpace(name)
	if name == "" || strings.TrimSpace(head) == "" || strings.TrimSpace(branch) == "" {
		p.t.Fatalf("l1train: ScriptRequiredCheck requires name, head and branch")
		return Check{}
	}
	f := p.fx
	f.idMu.Lock()
	f.nextCheckID++
	f.nextSuiteID++
	f.nextRunID++
	f.nextJobID++
	checkID := f.nextCheckID
	suiteID := f.nextSuiteID
	runID := f.nextRunID
	jobID := f.nextJobID
	f.idMu.Unlock()

	now := f.Harness.Clock().Now().UTC()
	runURL := fmt.Sprintf("https://github.example/%s/actions/runs/%d", p.Name, runID)
	jobURL := fmt.Sprintf("https://github.example/%s/actions/runs/%d/job/%d", p.Name, runID, jobID)

	p.mu.Lock()
	checks := p.required[p.Target]
	found := false
	for index := range checks {
		if checks[index].Context == name {
			checks[index] = fakegithub.RequiredCheck{Context: name}
			found = true
			break
		}
	}
	if !found {
		checks = append(checks, fakegithub.RequiredCheck{Context: name})
	}
	p.required[p.Target] = checks
	required := append([]fakegithub.RequiredCheck(nil), checks...)
	p.runs[runID] = fakegithub.WorkflowRun{
		ID:           runID,
		Name:         name,
		HeadBranch:   branch,
		HeadSHA:      head,
		Event:        "pull_request",
		Status:       "in_progress",
		Attempt:      1,
		RunAttempt:   1,
		CheckSuiteID: suiteID,
		CreatedAt:    now,
		StartedAt:    now,
		UpdatedAt:    now,
		URL:          runURL,
		Jobs: []fakegithub.Job{{
			ID:        jobID,
			RunID:     runID,
			Name:      name,
			Status:    "in_progress",
			URL:       jobURL,
			StartedAt: now,
		}},
	}
	p.mu.Unlock()

	f.Harness.GitHub().SetProtection(p.Name, p.Target, required...)
	f.Harness.GitHub().SetChecks(p.Name, head, fakegithub.CheckRun{
		ID:           checkID,
		Name:         name,
		Status:       "in_progress",
		CheckSuiteID: suiteID,
		HeadSHA:      head,
		StartedAt:    now,
		DetailsURL:   runURL,
	})
	p.applyWorkflowRuns()
	return Check{
		Name:    name,
		Head:    head,
		Branch:  branch,
		CheckID: checkID,
		SuiteID: suiteID,
		RunID:   runID,
		JobID:   jobID,
	}
}

// CompleteCheck completes the scripted check run, workflow run and job with
// conclusion; an empty conclusion defaults to success.
func (p *ProjectFixture) CompleteCheck(check Check, conclusion string) {
	p.t.Helper()
	if strings.TrimSpace(check.Head) == "" || check.CheckID <= 0 || check.RunID <= 0 {
		p.t.Fatalf("l1train: CompleteCheck requires a check returned by ScriptRequiredCheck")
		return
	}
	if conclusion == "" {
		conclusion = "success"
	}
	p.mu.Lock()
	run, ok := p.runs[check.RunID]
	if !ok {
		p.mu.Unlock()
		p.t.Fatalf("l1train: CompleteCheck has no scripted workflow run %d", check.RunID)
		return
	}
	now := p.fx.Harness.Clock().Now().UTC()
	run.Status = "completed"
	run.Conclusion = conclusion
	run.UpdatedAt = now
	jobs := append([]fakegithub.Job(nil), run.Jobs...)
	for index := range jobs {
		if jobs[index].StartedAt.IsZero() {
			jobs[index].StartedAt = run.StartedAt
		}
		jobs[index].Status = "completed"
		jobs[index].Conclusion = conclusion
		jobs[index].CompletedAt = now
	}
	run.Jobs = jobs
	p.runs[check.RunID] = run
	p.mu.Unlock()

	p.fx.Harness.GitHub().CompleteCheck(p.Name, check.Head, check.CheckID, conclusion)
	p.applyWorkflowRuns()
}

func (p *ProjectFixture) applyWorkflowRuns() {
	p.mu.Lock()
	ids := make([]int64, 0, len(p.runs))
	for id := range p.runs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	runs := make([]fakegithub.WorkflowRun, 0, len(ids))
	for _, id := range ids {
		runs = append(runs, p.runs[id])
	}
	p.mu.Unlock()
	p.fx.Harness.GitHub().SetWorkflowRuns(p.Name, runs...)
}

// AdvanceAndSync advances the manual clock by d and runs Sync.
func (p *ProjectFixture) AdvanceAndSync(d time.Duration) train.SyncResponse {
	p.t.Helper()
	p.Advance(d)
	return p.MustSync()
}

// LandSegment completes check with success, advances one poll interval and
// syncs until the target head is seg.Head. It returns the landed snapshot and
// fails the test when the segment does not land.
func (p *ProjectFixture) LandSegment(seg Segment, check Check) train.StatusResponse {
	p.t.Helper()
	if check.Head != seg.Head {
		p.t.Fatalf("l1train: check head %q does not match segment %d head %q", check.Head, seg.ID, seg.Head)
		return train.StatusResponse{}
	}
	p.CompleteCheck(check, "success")
	for attempt := 0; attempt < 2; attempt++ {
		p.AdvanceAndSync(p.fx.cfg.pollInterval)
		status := p.MustStatus()
		if status.TargetHead == seg.Head {
			return status
		}
	}
	p.t.Fatalf("l1train: segment %d did not land at %q; status = %+v", seg.ID, seg.Head, p.MustStatus())
	return train.StatusResponse{}
}

// OpenSegment returns the open segment id from the target snapshot.
func (p *ProjectFixture) OpenSegment(id int64) (train.SegmentStatus, bool) {
	p.t.Helper()
	return openSegment(p.MustStatus(), id)
}

// RequireOpenSegment returns the open segment id from the target snapshot and
// fails the test when it is missing.
func (p *ProjectFixture) RequireOpenSegment(id int64) train.SegmentStatus {
	p.t.Helper()
	status := p.MustStatus()
	seg, ok := openSegment(status, id)
	if !ok {
		p.t.Fatalf("l1train: segment %d not found in status %+v", id, status)
		return train.SegmentStatus{}
	}
	return seg
}

func openSegment(status train.StatusResponse, id int64) (train.SegmentStatus, bool) {
	for _, seg := range status.Segments {
		if seg.SegmentID == id {
			return seg, true
		}
	}
	return train.SegmentStatus{}, false
}

// State reads the persisted train segment state by segment id.
func (p *ProjectFixture) State(id int64) string {
	p.t.Helper()
	var state string
	err := p.fx.SQLDB().QueryRow("SELECT state FROM train_segments WHERE id = ?", id).Scan(&state)
	if err != nil {
		p.t.Fatalf("l1train: reading state of segment %d: %v", id, err)
		return ""
	}
	return state
}

// RequireState fails the test when the persisted segment state differs from
// want.
func (p *ProjectFixture) RequireState(id int64, want string) {
	p.t.Helper()
	if got := p.State(id); got != want {
		p.t.Fatalf("l1train: segment %d state = %q, want %q", id, got, want)
	}
}

// TargetHead returns the remote head commit of the project target.
func (p *ProjectFixture) TargetHead() string {
	p.t.Helper()
	head, ok := p.Repo.RemoteHead(p.Target)
	if !ok || head == "" {
		p.t.Fatalf("l1train: remote target %q has no head", p.Target)
		return ""
	}
	return head
}
