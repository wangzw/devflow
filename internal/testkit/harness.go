package testkit

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	"github.com/vislake/speed/pkg/observability"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/worker"
)

const (
	supportModuleName         = "testkit-harness-support"
	metricsProviderModuleName = "testkit-harness-meter-provider"
	metricsRecorderModuleName = "testkit-harness-metrics-recorder"
	sessionKeyByteSize        = 16
	projectRoutePath          = "/api/v1/projects"
	competingHarnessPortEnv   = "DEVFLOW_TESTKIT_COMPETING_HARNESS_PORT"
	harnessPortAttempts       = 5
)

var (
	settleTimeout       = 10 * time.Second
	waitForTimeout      = 10 * time.Second
	harnessPollInterval = 5 * time.Millisecond
)

// Harness assembles the devflow service in the current process with a manual
// clock, a fake GitHub server and a sandbox git environment. One test creates
// at most one Harness. The Harness configuration is explicitly baseline-off
// for train and observe unless WithTrain or WithConfig enables them; production
// LoadConfig defaults both switches to true.
type Harness struct {
	t      testing.TB
	env    *sandbox.Env
	github *fakegithub.Server

	dataDir       string
	port          int
	competingPort bool
	stderr        *lockedBuffer

	mu            sync.Mutex
	opts          options
	clk           clock.Clock
	manual        *testclock.Clock
	realClock     bool
	inst          *host.Instance
	url           string
	running       bool
	started       bool
	registry      *core.Registry
	db            *gorm.DB
	config        host.Config
	repos         map[string]*sandbox.Repo
	writable      map[string]struct{}
	registered    map[string]string
	inflight      map[int]int
	inFlightN     int
	nextSessionID int
	sessionKeys   map[string]struct{}
	ownedProvider *sdkmetric.MeterProvider
	ownedReader   *sdkmetric.ManualReader
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Len()
}

func (b *lockedBuffer) since(offset int) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	data := b.b.Bytes()
	if offset < 0 || offset > len(data) {
		offset = 0
	}
	return string(data[offset:])
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// NewHarness creates a Harness with the sandbox environment, fake GitHub and
// data directory prepared but the service not yet started; call Start to start
// it. Options are applied before the first Start.
func NewHarness(t testing.TB, opts ...Option) *Harness {
	t.Helper()
	return newHarness(t, opts...)
}

func newHarness(tb testing.TB, opts ...Option) *Harness {
	tb.Helper()
	h := &Harness{
		t:          tb,
		stderr:     &lockedBuffer{},
		repos:      make(map[string]*sandbox.Repo),
		writable:   make(map[string]struct{}),
		registered: make(map[string]string),
		inflight:   make(map[int]int),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&h.opts)
		}
	}
	for project := range h.opts.writableProjects {
		if err := validateWritableProject(project); err != nil {
			tb.Fatalf("testkit: %v", err)
			return nil
		}
		h.writable[project] = struct{}{}
	}
	if h.opts.realClock {
		h.realClock = true
		h.clk = clock.Real()
	} else {
		start := time.Date(2026, 1, 5, 1, 0, 0, 0, time.UTC)
		if !h.opts.clockStart.IsZero() {
			start = h.opts.clockStart
		}
		h.manual = testclock.NewZoned(start)
		h.clk = h.manual
	}
	h.dataDir = tb.TempDir()
	tb.Cleanup(h.reportFailureOnCleanup)
	h.env = sandbox.Setup(tb)
	h.github = fakegithub.New(tb, func() time.Time { return h.currentClock().Now() })
	h.port, h.competingPort = competeForHarnessPort(tb, Port(tb))
	tb.Cleanup(h.cleanup)
	return h
}

func competeForHarnessPort(tb testing.TB, port int) (int, bool) {
	tb.Helper()
	if os.Getenv(competingHarnessPortEnv) != "1" {
		return port, false
	}
	for attempt := 1; attempt <= harnessPortAttempts; attempt++ {
		if attempt > 1 {
			port = Port(tb)
		}
		address := "127.0.0.1:" + strconv.Itoa(port)
		competitor, err := net.Listen("tcp", address)
		if err == nil {
			tb.Logf("competing harness listener occupied %s", address)
			tb.Cleanup(func() { _ = competitor.Close() })
			return port, true
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			tb.Fatalf("competing harness listener on %s: %v", address, err)
			return port, false
		}
		if attempt == harnessPortAttempts {
			tb.Fatalf("competing harness listener could not occupy a free port after %d attempts (last %s: %v)",
				harnessPortAttempts, address, err)
			return port, false
		}
		tb.Logf("competing harness listener candidate %s is already in use (attempt %d/%d); trying another port",
			address, attempt, harnessPortAttempts)
	}
	return port, false
}

func (h *Harness) selectPort(address string, started bool) (int, bool) {
	h.t.Helper()
	retryLogged := false
	for attempt := 1; attempt <= harnessPortAttempts; attempt++ {
		if attempt > 1 {
			address = "127.0.0.1:" + strconv.Itoa(Port(h.t))
		}
		ln, err := net.Listen("tcp", address)
		if err == nil {
			closeErr := ln.Close()
			_, portText, splitErr := net.SplitHostPort(address)
			if splitErr != nil {
				h.t.Fatalf("testkit: parsing selected address %q: %v", address, splitErr)
				return 0, false
			}
			port, convErr := strconv.Atoi(portText)
			if convErr != nil {
				h.t.Fatalf("testkit: parsing selected port in %q: %v", address, convErr)
				return 0, false
			}
			if closeErr != nil {
				h.t.Fatalf("testkit: closing the port probe on %s: %v", address, closeErr)
				return 0, false
			}
			return port, true
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			h.t.Fatalf("testkit: listening on %s: %v", address, err)
			return 0, false
		}
		if started {
			h.t.Fatalf("testkit: restarting the service on bound address %s: address already in use", address)
			return 0, false
		}
		if attempt == harnessPortAttempts {
			h.t.Fatalf("testkit: starting the service: listen address %s is already in use after %d attempts", address, harnessPortAttempts)
			return 0, false
		}
		if !retryLogged {
			h.t.Logf("testkit: starting the service on %s while the port is in use; retrying", address)
			retryLogged = true
		}
	}
	return 0, false
}

func assertCompetingHarnessPortHeld(tb testing.TB, address string) {
	tb.Helper()
	if os.Getenv(competingHarnessPortEnv) != "1" {
		return
	}
	competitor, err := net.Listen("tcp", address)
	if err == nil {
		_ = competitor.Close()
		tb.Fatalf("competing harness listener bound %s while the service holds it", address)
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		tb.Fatalf("competing harness listener on %s: %v", address, err)
	}
	tb.Logf("competing harness listener found %s already in use", address)
}

func (h *Harness) currentClock() clock.Clock {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.clk
}

func (h *Harness) cleanup() {
	h.mu.Lock()
	inst := h.inst
	running := h.running
	h.running = false
	handle := h.db
	h.db = nil
	provider := h.ownedProvider
	h.ownedProvider = nil
	h.ownedReader = nil
	h.mu.Unlock()
	if inst != nil && running {
		offset := h.stderr.len()
		if err := inst.Stop(context.Background()); err != nil {
			h.t.Errorf("testkit: stopping the service during cleanup: %v", err)
		}
		h.reportStderr(offset, "stopping the service during cleanup")
	}
	if handle != nil {
		if err := closeHarnessDB(handle); err != nil {
			h.t.Errorf("testkit: closing the test database during cleanup: %v", err)
		}
	}
	if provider != nil {
		if err := provider.Shutdown(context.Background()); err != nil {
			h.t.Errorf("testkit: shutting down the metrics provider during cleanup: %v", err)
		}
	}
}

// Start builds the configured modules and starts the service on the Harness's
// data directory. Before the first start it selects a free port by probing it
// once, choosing another if the selected one is in use, and leaves the port
// unbound for the service to bind; restarts reuse the bound port and fail when
// it is occupied. It fails the test if startup fails.
func (h *Harness) Start() {
	h.t.Helper()
	h.start()
}

func (h *Harness) start() {
	h.mu.Lock()
	if h.running {
		h.mu.Unlock()
		h.t.Fatalf("testkit: Start called while the service is already running")
		return
	}
	oldDB := h.db
	h.db = nil
	h.registry = nil
	o := h.opts.clone()
	port := h.port
	started := h.started
	h.mu.Unlock()

	if err := o.validateMetrics(); err != nil {
		h.t.Fatalf("testkit: %v", err)
		return
	}
	if oldDB != nil {
		if err := closeHarnessDB(oldDB); err != nil {
			h.t.Fatalf("testkit: closing the test database before start: %v", err)
			return
		}
	}

	provider, err := h.prepareMetricsProvider(o)
	if err != nil {
		h.t.Fatalf("testkit: preparing the metrics provider: %v", err)
		return
	}
	cfg := h.defaultConfig(o, port)
	if cfg.Address == "127.0.0.1:"+strconv.Itoa(port) {
		selected, ok := h.selectPort(cfg.Address, started)
		if !ok {
			return
		}
		port = selected
		cfg.Address = "127.0.0.1:" + strconv.Itoa(port)
	}
	clk := h.currentClock()
	inst, err := host.Start(context.Background(), host.StartOptions{
		DataDir: h.dataDir,
		Load:    func() (host.Config, error) { return cfg, nil },
		Clock:   clk,
		Modules: func(c host.Config) []core.Module {
			return h.modulesFor(c, clk, o, provider)
		},
		Stderr: h.stderr,
	})
	if err != nil {
		h.t.Fatalf("testkit: starting the service: %v", err)
		return
	}

	address := inst.Addr()
	_, portText, splitErr := net.SplitHostPort(address)
	if splitErr != nil {
		_ = inst.Stop(context.Background())
		h.t.Fatalf("testkit: parsing the service address %q: %v", address, splitErr)
		return
	}
	boundPort, portErr := strconv.Atoi(portText)
	if portErr != nil {
		_ = inst.Stop(context.Background())
		h.t.Fatalf("testkit: parsing the service port in %q: %v", address, portErr)
		return
	}
	h.mu.Lock()
	h.inst = inst
	h.port = boundPort
	h.url = "http://" + address
	h.running = true
	h.started = true
	h.config = cfg
	h.mu.Unlock()
	assertCompetingHarnessPortHeld(h.t, address)
}

func (h *Harness) modulesFor(c host.Config, clk clock.Clock, o options, provider observability.MeterProvider) []core.Module {
	modules := host.DefaultModules(c, clk)
	if o.modules != nil {
		modules = o.modules(c, clk)
	}
	modules = wrapTrainModule(modules, c, clk, o)
	if o.upTo != "" {
		modules = h.truncateModules(modules, o.upTo)
	}
	out := append([]core.Module(nil), modules...)
	if provider != nil {
		out = append(out, metricsProviderModule(provider))
	}
	if o.recorder != nil {
		out = append(out, metricsRecorderModule(o.recorder))
	}
	return append(out, h.supportModule(o.plugins))
}

func (o options) validateMetrics() error {
	if o.meterProvider != nil && o.manualReader != nil {
		return errors.New("WithMeterProvider and WithManualReader cannot be used together; set only one provider option")
	}
	return nil
}

func (h *Harness) prepareMetricsProvider(o options) (observability.MeterProvider, error) {
	h.mu.Lock()
	oldOwned := h.ownedProvider
	if o.manualReader != nil && oldOwned != nil && h.ownedReader == o.manualReader {
		h.mu.Unlock()
		return oldOwned, nil
	}
	var provider observability.MeterProvider
	var nextOwned *sdkmetric.MeterProvider
	var nextReader *sdkmetric.ManualReader
	switch {
	case o.meterProvider != nil:
		provider = o.meterProvider
	case o.manualReader != nil:
		nextOwned = sdkmetric.NewMeterProvider(sdkmetric.WithReader(o.manualReader))
		nextReader = o.manualReader
		provider = nextOwned
	}
	h.ownedProvider = nextOwned
	h.ownedReader = nextReader
	h.mu.Unlock()
	if oldOwned != nil {
		if err := oldOwned.Shutdown(context.Background()); err != nil {
			return provider, fmt.Errorf("shutting down the previous metrics provider: %w", err)
		}
	}
	return provider, nil
}

func metricsProviderModule(provider observability.MeterProvider) core.Module {
	return core.Module{
		Name:     metricsProviderModuleName,
		Provides: []core.Provision{{Token: (*observability.MeterProvider)(nil)}},
		New: func(context.Context, *core.Registry) (any, error) {
			return provider, nil
		},
	}
}

func metricsRecorderModule(recorder metrics.Recorder) core.Module {
	provides := []core.Provision{{Token: (*metrics.Recorder)(nil)}}
	if _, ok := recorder.(metrics.Reader); ok {
		provides = append(provides, core.Provision{Token: (*metrics.Reader)(nil)})
	}
	return core.Module{
		Name:     metricsRecorderModuleName,
		Provides: provides,
		New: func(context.Context, *core.Registry) (any, error) {
			return recorder, nil
		},
	}
}

func (h *Harness) truncateModules(modules []core.Module, upTo string) []core.Module {
	for i, module := range modules {
		if module.Name == upTo {
			return modules[:i+1]
		}
	}
	h.t.Fatalf("testkit: UpTo module %q is not in the module list", upTo)
	return nil
}

func (h *Harness) supportModule(plugins []speeddb.Plugin) core.Module {
	resources := make([]any, 0, len(plugins))
	for _, plugin := range plugins {
		resources = append(resources, plugin)
	}
	return core.Module{
		Name:      supportModuleName,
		Resources: resources,
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			h.mu.Lock()
			h.registry = reg
			h.mu.Unlock()
			return nil
		},
	}
}

func (h *Harness) defaultConfig(o options, port int) host.Config {
	rules := o.rules
	if !o.rulesSet {
		rules = h.defaultRulesPath()
	}
	c := host.Config{
		DataDir:      h.dataDir,
		LogLevel:     "info",
		Address:      "127.0.0.1:" + strconv.Itoa(port),
		WriteTimeout: 5 * time.Minute,
		Drain:        10 * time.Second,
	}
	c.External.PollInterval = time.Minute
	c.External.GitHubAPI = h.github.URL()
	c.Reconcile.Rules = rules
	c.Reconcile.Interval = time.Minute
	c.Reconcile.Grace = 20 * time.Minute
	c.Notify.Retention = 720 * time.Hour
	c.Telemetry.Retention = 2160 * time.Hour
	// Fixtures stay explicitly baseline-off for train and observe even though
	// production LoadConfig defaults both to true; opt in with WithTrain or
	// WithConfig.
	c.TrainEnabled = false
	c.Observe.Enabled = false
	if o.config != nil {
		o.config(&c)
	}
	if o.recorder != nil {
		// WithRecorder takes precedence over the production metrics module;
		// clearing observe.metrics keeps host from registering a second
		// Recorder alongside the injected one.
		c.Observe.Metrics = false
	}
	if o.train {
		c.TrainEnabled = true
	}
	return c
}

func (h *Harness) defaultRulesPath() string {
	root, ok := moduleRoot()
	if !ok {
		h.t.Fatalf("testkit: could not find go.mod to locate the default rules file")
		return ""
	}
	return filepath.Join(root, "skills", "devflow-workflow", "rules.yaml")
}

func moduleRoot() (string, bool) {
	if _, file, _, ok := runtime.Caller(0); ok {
		if root, found := findGoModRoot(filepath.Dir(file)); found {
			return root, true
		}
	}
	dir, err := os.Getwd()
	if err != nil {
		return "", false
	}
	return findGoModRoot(dir)
}

func findGoModRoot(dir string) (string, bool) {
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

func (h *Harness) reportStderr(offset int, action string) {
	text := h.stderr.since(offset)
	if strings.TrimSpace(text) == "" {
		return
	}
	h.t.Errorf("testkit: %s wrote service diagnostics:\n%s", action, strings.TrimRight(text, "\n"))
}

// Stop performs an ordered stop of a running service and fails the test if it
// returns an error. Calling it on a stopped or killed Harness does nothing.
func (h *Harness) Stop() {
	h.t.Helper()
	h.mu.Lock()
	inst := h.inst
	running := h.running
	h.running = false
	h.mu.Unlock()
	if inst == nil || !running {
		return
	}
	offset := h.stderr.len()
	if err := inst.Stop(context.Background()); err != nil {
		h.t.Errorf("testkit: stopping the service: %v", err)
	}
	h.reportStderr(offset, "stopping the service")
}

// Kill stops the service without running the modules' ordered stop steps.
// Calling it on a stopped or already killed Harness does nothing.
func (h *Harness) Kill() {
	h.t.Helper()
	h.mu.Lock()
	inst := h.inst
	running := h.running
	h.running = false
	h.mu.Unlock()
	if inst != nil && running {
		offset := h.stderr.len()
		inst.Kill()
		h.reportStderr(offset, "killing the service")
	}
}

// Restart stops a running service in order, applies opts over the current
// options, and starts the service again on the same data directory and port.
// A stopped or killed Harness is restarted without stopping it again.
func (h *Harness) Restart(opts ...Option) {
	h.t.Helper()
	h.mu.Lock()
	o := h.opts.clone()
	inst := h.inst
	running := h.running
	h.running = false
	h.mu.Unlock()

	if inst != nil && running {
		offset := h.stderr.len()
		if err := inst.Stop(context.Background()); err != nil {
			h.reportStderr(offset, "stopping the service before Restart")
			h.t.Fatalf("testkit: stopping the service before Restart: %v", err)
			return
		}
		h.reportStderr(offset, "stopping the service before Restart")
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	for project := range o.writableProjects {
		if err := validateWritableProject(project); err != nil {
			h.t.Fatalf("testkit: %v", err)
			return
		}
	}
	h.mu.Lock()
	h.opts = o
	if o.realClock && !h.realClock {
		h.realClock = true
		h.clk = clock.Real()
	}
	var newlyWritable []string
	if h.writable == nil {
		h.writable = make(map[string]struct{})
	}
	for project := range o.writableProjects {
		if _, ok := h.writable[project]; ok {
			continue
		}
		h.writable[project] = struct{}{}
		if _, exists := h.repos[project]; exists {
			newlyWritable = append(newlyWritable, project)
		}
	}
	h.mu.Unlock()
	for _, project := range newlyWritable {
		h.linkWritableProject(project)
	}
	h.start()
}

func validateWritableProject(project string) error {
	if strings.TrimSpace(project) == "" {
		return errors.New("WithWritableProjects and EnableWrites require a non-empty project")
	}
	return nil
}

// URL returns the base HTTP address of the running service, such as
// http://127.0.0.1:43127. It fails the test before the first Start.
func (h *Harness) URL() string {
	h.t.Helper()
	h.mu.Lock()
	url := h.url
	h.mu.Unlock()
	if url == "" {
		h.t.Fatalf("testkit: URL called before Start")
		return ""
	}
	return url
}

// DataDir returns the service data directory, from which database and log
// paths are derived.
func (h *Harness) DataDir() string { return h.dataDir }

// ManualReader returns the sdkmetric ManualReader supplied with
// WithManualReader. It fails the test when that option is not in effect.
func (h *Harness) ManualReader() *sdkmetric.ManualReader {
	h.t.Helper()
	h.mu.Lock()
	reader := h.opts.manualReader
	h.mu.Unlock()
	if reader == nil {
		h.t.Fatalf("testkit: ManualReader is not available without WithManualReader")
		return nil
	}
	return reader
}

// CollectResourceMetrics collects the current metrics from the ManualReader
// supplied with WithManualReader and returns the ResourceMetrics with its
// resource, scopes and data points. It fails the test when the option is not in
// effect or collection fails.
func (h *Harness) CollectResourceMetrics() metricdata.ResourceMetrics {
	h.t.Helper()
	reader := h.ManualReader()
	if reader == nil {
		return metricdata.ResourceMetrics{}
	}
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		h.t.Fatalf("testkit: collecting OTel metrics: %v", err)
		return metricdata.ResourceMetrics{}
	}
	return collected
}

// CollectMetrics collects the current metrics from the ManualReader supplied
// with WithManualReader and returns them keyed by metric name across scopes. It
// fails the test when the option is not in effect, collection fails, or the
// same metric name appears in more than one scope.
func (h *Harness) CollectMetrics() map[string]metricdata.Metrics {
	h.t.Helper()
	collected := h.CollectResourceMetrics()
	out := make(map[string]metricdata.Metrics)
	owners := make(map[string]string)
	for _, scope := range collected.ScopeMetrics {
		for _, item := range scope.Metrics {
			if owner, ok := owners[item.Name]; ok {
				h.t.Fatalf("testkit: metric %q appears in scopes %q and %q; collect through ManualReader or CollectResourceMetrics",
					item.Name, owner, scope.Scope.Name)
				return nil
			}
			owners[item.Name] = scope.Scope.Name
			out[item.Name] = item
		}
	}
	return out
}

// Config returns the configuration used by the most recent Start, or the zero
// Config before the first Start.
func (h *Harness) Config() host.Config {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.config
}

// Clock returns the manual clock starting at the time from WithClockStart, or
// 2026-01-05 01:00:00 UTC by default. Call Settle before calling Advance
// directly: modules measure external and git time limits with this clock, so
// an advance while a request is in flight can make it time out. Elapse
// performs the Settle and stepping instead. Clock fails the test when the
// Harness uses WithRealClock.
func (h *Harness) Clock() *ManualClock {
	h.t.Helper()
	h.mu.Lock()
	real := h.realClock
	manual := h.manual
	h.mu.Unlock()
	if real || manual == nil {
		h.t.Fatalf("testkit: Clock is not available with WithRealClock")
		return nil
	}
	return manual
}

// GitHub returns the fake GitHub server serving the service.
func (h *Harness) GitHub() *FakeGitHub { return h.github }

// Repo returns the sandbox repository for project, creating it and registering
// it with the fake GitHub on first use. It does not register the project with
// the service; call Register for that.
func (h *Harness) Repo(project string) *SandboxRepo {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if repo, ok := h.repos[project]; ok {
		return repo
	}
	repo := h.env.Repo(project)
	_, writable := h.writable[project]
	if writable {
		repo.SetWritable(true)
	}
	h.github.SetRepo(project, h.fakeRepo(project, repo, writable))
	h.repos[project] = repo
	return repo
}

// EnableWrites enables writes for project in the fake GitHub server and links
// its sandbox repository as the remote bridge. It may be called before or after
// Repo(project); repeated calls are idempotent and preserve stored fake GitHub
// state. It fails the test when project is empty.
func (h *Harness) EnableWrites(project string) {
	h.t.Helper()
	if err := validateWritableProject(project); err != nil {
		h.t.Fatalf("testkit: %v", err)
		return
	}
	h.mu.Lock()
	if h.writable == nil {
		h.writable = make(map[string]struct{})
	}
	h.writable[project] = struct{}{}
	_, exists := h.repos[project]
	h.mu.Unlock()
	if !exists {
		h.Repo(project)
	}
	h.linkWritableProject(project)
}

func (h *Harness) linkWritableProject(project string) {
	h.mu.Lock()
	repo := h.repos[project]
	h.mu.Unlock()
	if repo == nil {
		return
	}
	repo.SetWritable(true)
	h.github.SetRepo(project, h.fakeRepo(project, repo, true))
}

func (h *Harness) fakeRepo(project string, repo *sandbox.Repo, writable bool) fakegithub.Repo {
	spec := fakegithub.Repo{Heads: repo.RemoteHeads}
	if details, ok := h.github.RepoDetails(project); ok {
		spec.ID = details.ID
		spec.DefaultBranch = details.DefaultBranch
		spec.Private = details.Private
	}
	if writable {
		spec.WriteEnabled = true
		spec.Remote = repo
	}
	return spec
}

// Register registers project with the running service through
// POST /api/v1/projects using Repo(project).Path(). An optional target branch
// is passed as target. It writes the response and fails the test when the
// request fails, answers anything but 200, or returns a body without a
// non-empty name and target.
func (h *Harness) Register(project string, target ...string) {
	h.t.Helper()
	if len(target) > 1 {
		h.t.Fatalf("testkit: Register accepts at most one target branch, got %d", len(target))
		return
	}
	body := struct {
		Path   string `json:"path"`
		Target string `json:"target,omitempty"`
	}{Path: h.Repo(project).Path()}
	if len(target) == 1 {
		body.Target = target[0]
	}
	payload, err := json.Marshal(body)
	if err != nil {
		h.t.Fatalf("testkit: encoding project registration: %v", err)
		return
	}
	req, err := http.NewRequest(http.MethodPost, h.URL()+projectRoutePath, bytes.NewReader(payload))
	if err != nil {
		h.t.Fatalf("testkit: building project registration request: %v", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		h.t.Fatalf("testkit: registering project %q: %v", project, err)
		return
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		h.t.Fatalf("testkit: reading project registration response for %q: %v", project, readErr)
		return
	}
	if closeErr != nil {
		h.t.Errorf("testkit: closing project registration response for %q: %v", project, closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		h.t.Fatalf("testkit: registering project %q failed with status %d: %s",
			project, resp.StatusCode, strings.TrimSpace(string(raw)))
		return
	}
	var reply struct {
		Name   *string `json:"name"`
		Target *string `json:"target"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil ||
		reply.Name == nil || *reply.Name == "" ||
		reply.Target == nil || *reply.Target == "" {
		h.t.Fatalf("testkit: registering project %q returned malformed response: %s",
			project, strings.TrimSpace(string(raw)))
	}
	h.mu.Lock()
	if h.registered == nil {
		h.registered = make(map[string]string)
	}
	h.registered[strings.ToLower(project)] = *reply.Target
	h.mu.Unlock()
}

// Session generates a new session key, connects a FakeSession and registers
// name with the running service, writing takeover true. When project is
// non-empty it writes both project and Repo(project).Path() as directory; when
// project is empty it writes neither. Registration failure fails the test.
func (h *Harness) Session(project, name string) *FakeSession {
	h.t.Helper()
	key, err := newSessionKey()
	if err != nil {
		h.t.Fatalf("testkit: generating a session key: %v", err)
		return nil
	}
	session := h.Connect(key)
	args := map[string]any{
		"name":     name,
		"takeover": true,
	}
	if project != "" {
		args["project"] = project
		args["directory"] = h.Repo(project).Path()
	}
	session.Do(h.t, "session.register", args, nil)
	return session
}

func newSessionKey() (string, error) {
	buf := make([]byte, sessionKeyByteSize)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// Connect returns a FakeSession connected to this Harness with key; Settle
// waits for requests issued through the returned session.
func (h *Harness) Connect(key string) *FakeSession {
	h.t.Helper()
	h.trackSessionKey(key)
	id := h.newSessionID()
	session := Connect(h.t, h.URL(), key)
	session.beforeRequest = func() { h.addInFlight(id, 1) }
	session.afterRequest = func() { h.addInFlight(id, -1) }
	return session
}

func (h *Harness) newSessionID() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nextSessionID++
	return h.nextSessionID
}

func (h *Harness) addInFlight(session int, delta int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.inFlightN += delta
	if h.inFlightN < 0 {
		h.inFlightN = 0
	}
	next := h.inflight[session] + delta
	if next <= 0 {
		delete(h.inflight, session)
		return
	}
	h.inflight[session] = next
}

func (h *Harness) inFlightCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.inFlightN
}

func (h *Harness) inFlightDescription() string {
	type entry struct {
		id    int
		count int
	}
	h.mu.Lock()
	total := h.inFlightN
	entries := make([]entry, 0, len(h.inflight))
	for id, count := range h.inflight {
		entries = append(entries, entry{id: id, count: count})
	}
	h.mu.Unlock()
	if total == 0 {
		return "0"
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].id < entries[j].id })
	parts := make([]string, 0, len(entries))
	for _, e := range entries {
		parts = append(parts, fmt.Sprintf("session #%d(%d)", e.id, e.count))
	}
	return fmt.Sprintf("%d: %s", total, strings.Join(parts, ", "))
}

// Settle waits in real time until Instance.Idle is true and no request issued
// through Session or Connect is still running, checks both a second time
// immediately, and returns when the second check also holds. It fails the test
// after ten seconds, or after the limit set with WithTimeout, writing every
// worker.Idler's type and Idle result and the unfinished requests.
func (h *Harness) Settle() {
	h.t.Helper()
	h.mu.Lock()
	inst := h.inst
	running := h.running
	h.mu.Unlock()
	if inst == nil || !running {
		h.t.Fatalf("testkit: Settle called without a running service")
		return
	}
	limit := h.waitLimit(settleTimeout)
	deadline := time.Now().Add(limit)
	for {
		if h.settleReady(inst) {
			return
		}
		if !time.Now().Before(deadline) {
			h.failSettle(limit)
			return
		}
		time.Sleep(harnessPollInterval)
	}
}

func (h *Harness) waitLimit(defaultLimit time.Duration) time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.opts.timeout > 0 {
		return h.opts.timeout
	}
	return defaultLimit
}

func (h *Harness) settleReady(inst *host.Instance) bool {
	return inst.Idle() && h.inFlightCount() == 0 && inst.Idle() && h.inFlightCount() == 0
}

func (h *Harness) failSettle(limit time.Duration) {
	h.mu.Lock()
	reg := h.registry
	h.mu.Unlock()
	var states []string
	if reg != nil {
		for _, idler := range core.ResolveAll[worker.Idler](reg) {
			states = append(states, fmt.Sprintf("%T Idle=%v", idler, idler.Idle()))
		}
	}
	description := "none"
	if len(states) > 0 {
		description = strings.Join(states, ", ")
	}
	h.t.Fatalf("testkit: Settle did not settle within %s; idlers: [%s]; unfinished requests: %s",
		limit, description, h.inFlightDescription())
}

// WaitFor waits in real time until cond returns true, failing the test after
// ten seconds, or after the limit set with WithTimeout, with what. It is for
// tests that intentionally hold the service where Settle cannot advance.
func (h *Harness) WaitFor(what string, cond func() bool) {
	h.t.Helper()
	if cond == nil {
		h.t.Fatalf("testkit: WaitFor requires a condition")
		return
	}
	limit := h.waitLimit(waitForTimeout)
	deadline := time.Now().Add(limit)
	for {
		if cond() {
			return
		}
		if !time.Now().Before(deadline) {
			h.t.Fatalf("testkit: timed out after %s waiting for %s", limit, what)
			return
		}
		time.Sleep(harnessPollInterval)
	}
}

// DB opens and returns the test's own connection to the service database on
// the first call after Start. The handle stays usable after Stop; it is closed
// before the next Start, after which DB must be called again. It fails the
// test before the first Start or if opening fails.
func (h *Harness) DB() *gorm.DB {
	h.t.Helper()
	h.mu.Lock()
	if h.db != nil {
		handle := h.db
		h.mu.Unlock()
		return handle
	}
	started := h.started
	h.mu.Unlock()
	if !started {
		h.t.Fatalf("testkit: DB called before Start")
		return nil
	}
	path := filepath.Join(h.dataDir, "state.db")
	handle, err := openHarnessDB(path)
	if err != nil {
		h.t.Fatalf("testkit: opening the service database %s: %v", path, err)
		return nil
	}
	h.mu.Lock()
	if h.db != nil {
		existing := h.db
		h.mu.Unlock()
		_ = closeHarnessDB(handle)
		return existing
	}
	h.db = handle
	h.mu.Unlock()
	return handle
}

func openHarnessDB(path string) (*gorm.DB, error) {
	return gorm.Open(sqlite.Dialector(dbtx.DSN(path)), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
}

func closeHarnessDB(handle *gorm.DB) error {
	if handle == nil {
		return nil
	}
	sqlDB, err := handle.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// Resolve returns the instance of the running service module that provides T,
// such as Resolve[ledger.Service](h). It fails the test when the service is not
// running or no module provides T. Call it again after Restart.
func Resolve[T any](h *Harness) T {
	var zero T
	h.t.Helper()
	h.mu.Lock()
	reg := h.registry
	running := h.running
	h.mu.Unlock()
	if reg == nil || !running {
		h.t.Fatalf("testkit: Resolve called without a running service")
		return zero
	}
	value, err := core.Resolve[T](reg)
	if err != nil {
		h.t.Fatalf("testkit: resolving %s: %v", reflect.TypeOf((*T)(nil)).Elem(), err)
		return zero
	}
	return value
}

// Elapse runs Settle once, then advances the manual clock in steps of the
// smaller of external.poll-interval and reconcile.interval, with the last step
// taking the remainder, and runs Settle after each step. Timers shorter than a
// step, such as retry backoff or the five-second wait before an immediate
// check, fire together at the end of the step rather than in order; use
// Clock().Advance(short) followed by Settle to observe them exactly. Elapse
// differs from a single Clock().Advance(d): the latter makes the service treat
// the gap as computer sleep and record the time it did not run. Each step
// performs a round of observation and takes tens of milliseconds; enlarge both
// intervals with WithConfig when advancing several hours. Elapse fails the test
// when the Harness uses WithRealClock.
func (h *Harness) Elapse(d time.Duration) {
	h.t.Helper()
	h.mu.Lock()
	real := h.realClock
	running := h.running
	cfg := h.config
	manual := h.manual
	h.mu.Unlock()
	if real {
		h.t.Fatalf("testkit: Elapse is not available with WithRealClock")
		return
	}
	if !running || manual == nil {
		h.t.Fatalf("testkit: Elapse called without a running service")
		return
	}
	if d < 0 {
		h.t.Fatalf("testkit: Elapse with negative duration %s", d)
		return
	}
	step := cfg.External.PollInterval
	if cfg.Reconcile.Interval < step {
		step = cfg.Reconcile.Interval
	}
	if step <= 0 {
		h.t.Fatalf("testkit: Elapse requires positive poll and reconcile intervals, got %s and %s",
			cfg.External.PollInterval, cfg.Reconcile.Interval)
		return
	}
	h.Settle()
	for remaining := d; remaining > 0; {
		advance := step
		if remaining < advance {
			advance = remaining
		}
		manual.Advance(advance)
		h.Settle()
		remaining -= advance
	}
}
