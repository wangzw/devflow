package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"
	"github.com/vislake/speed/pkg/mcp/events"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/session"
)

type trainModuleTestDatabase struct {
	handle *gorm.DB
}

func (d *trainModuleTestDatabase) DB() *gorm.DB           { return d.handle }
func (*trainModuleTestDatabase) Dialect() db.Dialect      { return db.SQLite }
func (*trainModuleTestDatabase) BlindIndex(string) string { return "" }
func (*trainModuleTestDatabase) Open(context.Context, string) (*gorm.DB, error) {
	return nil, errors.New("unused")
}

type trainModuleTestRoute struct {
	method   string
	path     string
	handlers []gin.HandlerFunc
}

type trainModuleTestEndpoint struct {
	routes []trainModuleTestRoute
}

func (e *trainModuleTestEndpoint) Route(method, path string, handlers ...gin.HandlerFunc) {
	e.routes = append(e.routes, trainModuleTestRoute{
		method:   method,
		path:     path,
		handlers: append([]gin.HandlerFunc(nil), handlers...),
	})
}

func (*trainModuleTestEndpoint) Use(speedhttp.Middleware) {}

func (*trainModuleTestEndpoint) Accepting() bool { return true }

type trainModuleTestRouter struct {
	endpoints map[string]*trainModuleTestEndpoint
}

func newTrainModuleTestRouter(names ...string) *trainModuleTestRouter {
	endpoints := make(map[string]*trainModuleTestEndpoint, len(names))
	for _, name := range names {
		endpoints[name] = &trainModuleTestEndpoint{}
	}
	return &trainModuleTestRouter{endpoints: endpoints}
}

func (r *trainModuleTestRouter) Endpoint(name string) (speedhttp.Endpoint, error) {
	endpoint, ok := r.endpoints[name]
	if !ok {
		return nil, fmt.Errorf("endpoint %q not found", name)
	}
	return endpoint, nil
}

func (r *trainModuleTestRouter) Endpoints() []string {
	names := make([]string, 0, len(r.endpoints))
	for name := range r.endpoints {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (r *trainModuleTestRouter) endpoint(name string) *trainModuleTestEndpoint {
	return r.endpoints[name]
}

type trainModuleTestLogProvider struct {
	mu        sync.Mutex
	named     []string
	logger    *slog.Logger
	redaction speedlog.Redaction
}

func (p *trainModuleTestLogProvider) Named(name string) *slog.Logger {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.named = append(p.named, name)
	if capture, ok := p.redaction.(*trainModuleTestRedactionCapture); ok {
		capture.record("named")
	}
	return p.logger
}

func (p *trainModuleTestLogProvider) Redaction() speedlog.Redaction {
	if p.redaction != nil {
		return p.redaction
	}
	return trainModuleTestRedaction{}
}

func (p *trainModuleTestLogProvider) names() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.named...)
}

type trainModuleTestRedaction struct{}

func (trainModuleTestRedaction) AddKeys(...string) {}

func (trainModuleTestRedaction) AddPattern(string, speedlog.Matcher) {}

type trainModuleTestRedactionCapture struct {
	mu       sync.Mutex
	events   []string
	patterns []speedlog.Matcher
}

func (*trainModuleTestRedactionCapture) AddKeys(...string) {}

func (r *trainModuleTestRedactionCapture) AddPattern(name string, match speedlog.Matcher) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, "pattern:"+name)
	r.patterns = append(r.patterns, match)
}

func (r *trainModuleTestRedactionCapture) record(event string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *trainModuleTestRedactionCapture) snapshot() ([]string, []speedlog.Matcher) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...), append([]speedlog.Matcher(nil), r.patterns...)
}

var _ speedlog.Logger = (*trainModuleTestLogProvider)(nil)

type trainModuleTestEventRegistry struct {
	mu      sync.Mutex
	names   []string
	sources map[string]events.Source
	err     error
}

func newTrainModuleTestEventRegistry() *trainModuleTestEventRegistry {
	return &trainModuleTestEventRegistry{sources: make(map[string]events.Source)}
}

func (r *trainModuleTestEventRegistry) Register(name string, source events.Source) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	if source == nil {
		return errors.New("nil event source")
	}
	if _, exists := r.sources[name]; exists {
		return fmt.Errorf("event type %q already registered", name)
	}
	r.names = append(r.names, name)
	r.sources[name] = source
	return nil
}

func (r *trainModuleTestEventRegistry) registration(name string) (events.Source, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	source, ok := r.sources[name]
	return source, ok
}

func (r *trainModuleTestEventRegistry) registeredNames() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.names...)
}

func trainModuleTestProvide(reg *core.Registry, name string, token, instance any) {
	reg.Register(core.Module{Name: name, Provides: []core.Provision{{Token: token}}})
	reg.Supply(instance, name)
}

func trainModuleTestBaseRegistry(
	t *testing.T,
	handle *gorm.DB,
	router speedhttp.Router,
	ext external.Service,
	sessions session.Service,
	omit ...string,
) *core.Registry {
	t.Helper()
	omitted := make(map[string]bool, len(omit))
	for _, name := range omit {
		omitted[name] = true
	}
	reg := core.New()
	if !omitted["db"] {
		trainModuleTestProvide(reg, "train-module-test-db", (*db.Database)(nil), &trainModuleTestDatabase{handle: handle})
	}
	if !omitted["router"] {
		trainModuleTestProvide(reg, "train-module-test-router", (*speedhttp.Router)(nil), router)
	}
	if !omitted["external"] {
		trainModuleTestProvide(reg, "train-module-test-external", (*external.Service)(nil), ext)
	}
	if !omitted["session"] {
		trainModuleTestProvide(reg, "train-module-test-session", (*session.Service)(nil), sessions)
	}
	return reg
}

func trainModuleTestConfigFor(project external.Project) (Config, error) {
	return managerTestConfig(project), nil
}

func trainModuleTestOptions(clk *managerTestClock) ModuleOptions {
	if clk == nil {
		clk = newManagerTestClock()
	}
	return ModuleOptions{
		Clock:               clk,
		GitHubAPI:           "http://127.0.0.1:4567",
		ConfigFor:           trainModuleTestConfigFor,
		ProjectSyncInterval: time.Hour,
	}
}

func trainModuleTestNewManager(t *testing.T, reg *core.Registry, desc core.Module) *Manager {
	t.Helper()
	instance, err := desc.New(t.Context(), reg)
	if err != nil {
		t.Fatalf("Module.New: %v", err)
	}
	manager, ok := instance.(*Manager)
	if !ok || manager == nil {
		t.Fatalf("Module.New returned %T, want *Manager", instance)
	}
	return manager
}

// TestTrainModuleDescriptor checks the module descriptor's name, dependencies,
// provision, lifecycle callbacks and absence of process registration.
func TestTrainModuleDescriptor(t *testing.T) {
	desc := Module(ModuleOptions{ConfigFor: trainModuleTestConfigFor})
	if ModuleName != "train" {
		t.Errorf("ModuleName = %q, want %q", ModuleName, "train")
	}
	if desc.Name != ModuleName {
		t.Errorf("Name = %q, want %q", desc.Name, ModuleName)
	}
	wantRequires := []core.Requirement{
		{Token: (*db.Database)(nil)},
		{Token: (*speedhttp.Router)(nil)},
		{Token: (*external.Service)(nil)},
		{Token: (*session.Service)(nil)},
		{Token: (*speedlog.Logger)(nil), Optional: true},
		{Token: (*events.Registry)(nil), Optional: true},
		{Token: (*metrics.Recorder)(nil), Optional: true},
	}
	if !reflect.DeepEqual(desc.Requires, wantRequires) {
		t.Errorf("Requires = %#v, want %#v", desc.Requires, wantRequires)
	}
	wantProvides := []core.Provision{
		{Token: (*ManagerService)(nil)},
		{Token: (*TargetUnavailableReader)(nil)},
	}
	if !reflect.DeepEqual(desc.Provides, wantProvides) {
		t.Errorf("Provides = %#v, want %#v", desc.Provides, wantProvides)
	}
	if desc.Prepare != nil || desc.Migrate != nil || desc.Serve != nil || desc.Close != nil {
		t.Errorf("unexpected lifecycle callbacks set: Prepare=%v Migrate=%v Serve=%v Close=%v",
			desc.Prepare != nil, desc.Migrate != nil, desc.Serve != nil, desc.Close != nil)
	}
	if desc.New == nil || desc.Init == nil || desc.Start == nil || desc.Stop == nil {
		t.Fatal("New, Init, Start and Stop must be set")
	}
	if _, ok := core.ProcessRegistry.Lookup(ModuleName); ok {
		t.Error("train module was registered in the process registry during init")
	}

	t.Run("resolves both capabilities to the same manager", func(t *testing.T) {
		handle := newStoreTestDB(t)
		router := newTrainModuleTestRouter("api")
		reg := trainModuleTestBaseRegistry(t, handle, router, &managerTestExternal{}, &managerResolveSessions{})
		reg.Register(desc)
		instance, err := desc.New(t.Context(), reg)
		if err != nil {
			t.Fatalf("Module.New: %v", err)
		}
		manager, ok := instance.(*Manager)
		if !ok || manager == nil {
			t.Fatalf("Module.New returned %T, want *Manager", instance)
		}
		reg.Supply(manager, ModuleName)
		reader, err := core.Resolve[TargetUnavailableReader](reg)
		if err != nil {
			t.Fatalf("Resolve[TargetUnavailableReader]: %v", err)
		}
		service, err := core.Resolve[ManagerService](reg)
		if err != nil {
			t.Fatalf("Resolve[ManagerService]: %v", err)
		}
		readerManager, ok := reader.(*Manager)
		if !ok || readerManager != manager {
			t.Errorf("Resolve[TargetUnavailableReader] returned %T (%p), want *Manager %p", reader, reader, manager)
		}
		serviceManager, ok := service.(*Manager)
		if !ok || serviceManager != manager {
			t.Errorf("Resolve[ManagerService] returned %T (%p), want *Manager %p", service, service, manager)
		}
		if any(reader) != any(service) {
			t.Errorf("capabilities resolved to different instances: %p and %p", reader, service)
		}
	})
}

// TestTrainModuleResources checks every declared resource: spec, operations,
// watch operation, migrations and event type.
func TestTrainModuleResources(t *testing.T) {
	desc := Module(ModuleOptions{})
	if len(desc.Resources) != 5 {
		t.Fatalf("Resources len = %d, want 5: %#v", len(desc.Resources), desc.Resources)
	}

	var specs []speedhttp.Spec
	var ops []speedhttp.Operations
	var watches []speedhttp.ReplyOperation[WatchRequest]
	var migrations []db.Migrations
	var eventTypes []events.Type
	for _, resource := range desc.Resources {
		switch value := resource.(type) {
		case speedhttp.Spec:
			specs = append(specs, value)
		case speedhttp.Operations:
			ops = append(ops, value)
		case speedhttp.ReplyOperation[WatchRequest]:
			watches = append(watches, value)
		case db.Migrations:
			migrations = append(migrations, value)
		case events.Type:
			eventTypes = append(eventTypes, value)
		default:
			t.Errorf("unexpected resource %T %#v", resource, resource)
		}
	}
	if len(specs) != 1 || !reflect.DeepEqual(specs[0], trainSpec) {
		t.Errorf("spec resources = %#v, want trainSpec", specs)
	}
	if len(ops) != 1 || !reflect.DeepEqual(ops[0], trainOperations) {
		t.Errorf("operations resources = %#v, want trainOperations", ops)
	}
	if len(ops) == 1 && len(ops[0]) != len(trainOperations) {
		t.Errorf("operations resource has %d entries, want %d", len(ops[0]), len(trainOperations))
	}
	if len(watches) != 1 || !reflect.DeepEqual(watches[0], trainWatchOperation) {
		t.Errorf("watch operation resources = %#v, want trainWatchOperation", watches)
	}
	if len(migrations) != 1 {
		t.Fatalf("migrations resources = %d, want 1", len(migrations))
	}
	files, err := fs.Glob(migrations[0].FS, "sqlite/*.sql")
	if err != nil {
		t.Fatalf("globbing train migrations: %v", err)
	}
	wantFiles := []string{"sqlite/0001_train_schema.sql", "sqlite/0002_train_events_notifications.sql", "sqlite/0003_train_target_unavailable.sql"}
	if !slices.Equal(files, wantFiles) {
		t.Errorf("migration files = %v, want %v", files, wantFiles)
	}
	if len(eventTypes) != 1 || !reflect.DeepEqual(eventTypes[0], trainEventType) {
		t.Errorf("event type resources = %#v, want trainEventType", eventTypes)
	}
}

// TestTrainModuleOptionalCapabilities checks New and Init resolve optional
// logger, event registry and recorder capabilities, apply defaults when they
// are absent, and report missing required capabilities.
func TestTrainModuleOptionalCapabilities(t *testing.T) {
	t.Run("with optional capabilities", func(t *testing.T) {
		handle := newStoreTestDB(t)
		router := newTrainModuleTestRouter("api")
		reg := trainModuleTestBaseRegistry(t, handle, router, &managerTestExternal{}, &managerResolveSessions{})

		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		logProvider := &trainModuleTestLogProvider{logger: logger}
		trainModuleTestProvide(reg, "train-module-test-log", (*speedlog.Logger)(nil), logProvider)
		eventRegistry := newTrainModuleTestEventRegistry()
		trainModuleTestProvide(reg, "train-module-test-events", (*events.Registry)(nil), eventRegistry)
		recorder := &managerTestRecorder{}
		trainModuleTestProvide(reg, "train-module-test-recorder", (*metrics.Recorder)(nil), recorder)

		clk := newManagerTestClock()
		opts := trainModuleTestOptions(clk)
		opts.ProjectSyncInterval = 3 * time.Minute
		desc := Module(opts)
		manager := trainModuleTestNewManager(t, reg, desc)

		if manager.clock != clk {
			t.Errorf("manager.clock = %v, want supplied clock", manager.clock)
		}
		if manager.logger != logger {
			t.Errorf("manager.logger = %p, want supplied named logger %p", manager.logger, logger)
		}
		if got, want := logProvider.names(), []string{ModuleName}; !slices.Equal(got, want) {
			t.Errorf("logger Named calls = %v, want %v", got, want)
		}
		if manager.recorder != recorder {
			t.Errorf("manager.recorder = %T, want supplied recorder", manager.recorder)
		}
		if manager.githubAPI != opts.GitHubAPI {
			t.Errorf("manager.githubAPI = %q, want %q", manager.githubAPI, opts.GitHubAPI)
		}
		if manager.syncInterval != 3*time.Minute {
			t.Errorf("manager.syncInterval = %s, want 3m", manager.syncInterval)
		}
		if manager.configFor == nil {
			t.Fatal("manager.configFor = nil, want supplied provider")
		}

		if err := desc.Init(t.Context(), reg, manager); err != nil {
			t.Fatalf("Module.Init: %v", err)
		}
		if got, want := eventRegistry.registeredNames(), []string{trainEventType.Name}; !slices.Equal(got, want) {
			t.Errorf("registered event names = %v, want %v", got, want)
		}
		source, ok := eventRegistry.registration(trainEventType.Name)
		if !ok {
			t.Fatalf("event %q was not registered", trainEventType.Name)
		}
		trainSource, ok := source.(*trainEventSource)
		if !ok || trainSource.m != manager {
			t.Errorf("event source = %T (%p), want *trainEventSource bound to manager %p", source, source, manager)
		}
	})

	t.Run("without optional capabilities", func(t *testing.T) {
		handle := newStoreTestDB(t)
		router := newTrainModuleTestRouter("api")
		reg := trainModuleTestBaseRegistry(t, handle, router, &managerTestExternal{}, &managerResolveSessions{})

		desc := Module(ModuleOptions{ConfigFor: trainModuleTestConfigFor})
		manager := trainModuleTestNewManager(t, reg, desc)

		if manager.clock == nil {
			t.Error("manager.clock = nil, want default real clock")
		}
		if manager.logger != slog.Default() {
			t.Errorf("manager.logger = %p, want default logger %p", manager.logger, slog.Default())
		}
		serviceTestRequireMetricsNoop(t, manager.recorder)
		if manager.githubAPI != defaultGitHubAPI {
			t.Errorf("manager.githubAPI = %q, want default %q", manager.githubAPI, defaultGitHubAPI)
		}
		if manager.syncInterval != defaultProjectSyncInterval {
			t.Errorf("manager.syncInterval = %s, want default %s", manager.syncInterval, defaultProjectSyncInterval)
		}
		if err := desc.Init(t.Context(), reg, manager); err != nil {
			t.Fatalf("Module.Init without events registry: %v", err)
		}
		if got := len(router.endpoint("api").routes); got != len(trainOperations) {
			t.Errorf("registered routes = %d, want %d", got, len(trainOperations))
		}
	})

	t.Run("missing required provider fails New", func(t *testing.T) {
		handle := newStoreTestDB(t)
		router := newTrainModuleTestRouter("api")
		desc := Module(trainModuleTestOptions(nil))
		for _, missing := range []string{"db", "external", "session"} {
			t.Run(missing, func(t *testing.T) {
				reg := trainModuleTestBaseRegistry(t, handle, router, &managerTestExternal{}, &managerResolveSessions{}, missing)
				instance, err := desc.New(t.Context(), reg)
				if instance != nil || !errors.Is(err, core.ErrMissingProvider) {
					t.Errorf("Module.New with missing %s = (%v, %v), want ErrMissingProvider", missing, instance, err)
				}
			})
		}
	})
}

// TestTrainModuleRegistersGitHubTokenRedaction checks newModule registers the
// fixed token-shape pattern once per Redaction instance before naming the logger.
func TestTrainModuleRegistersGitHubTokenRedaction(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	capture := &trainModuleTestRedactionCapture{}
	logProvider := &trainModuleTestLogProvider{logger: logger, redaction: capture}

	handle := newStoreTestDB(t)
	router := newTrainModuleTestRouter("api")
	reg := trainModuleTestBaseRegistry(t, handle, router, &managerTestExternal{}, &managerResolveSessions{})
	trainModuleTestProvide(reg, "train-module-test-log", (*speedlog.Logger)(nil), logProvider)
	manager := trainModuleTestNewManager(t, reg, Module(trainModuleTestOptions(nil)))
	if manager.logger != logger {
		t.Errorf("manager.logger = %p, want supplied named logger %p", manager.logger, logger)
	}

	events, patterns := capture.snapshot()
	if got, want := events, []string{"pattern:github-token-shape", "named"}; !slices.Equal(got, want) {
		t.Errorf("registration events = %v, want %v", got, want)
	}
	if len(patterns) != 1 || patterns[0] == nil {
		t.Fatalf("registered patterns = %d, want 1 token-shape matcher", len(patterns))
	}
	const prefix = "token "
	for _, token := range []string{"ghp_abc123", "gho_abc123", "ghu_abc123", "ghs_abc123", "ghr_abc123", "github_pat_abc_123"} {
		value := prefix + token + " end"
		spans := patterns[0](value)
		want := speedlog.Span{Start: len(prefix), End: len(prefix) + len(token)}
		if len(spans) != 1 || spans[0] != want {
			t.Errorf("matcher(%q) = %v, want %v", value, spans, want)
		}
	}
	if spans := patterns[0]("ghx_abc github_pat"); len(spans) != 0 {
		t.Errorf("matcher on non-token text = %v, want none", spans)
	}

	reg2 := trainModuleTestBaseRegistry(t, newStoreTestDB(t), newTrainModuleTestRouter("api"), &managerTestExternal{}, &managerResolveSessions{})
	trainModuleTestProvide(reg2, "train-module-test-log", (*speedlog.Logger)(nil), logProvider)
	trainModuleTestNewManager(t, reg2, Module(trainModuleTestOptions(nil)))
	events, patterns = capture.snapshot()
	if got, want := events, []string{"pattern:github-token-shape", "named", "named"}; !slices.Equal(got, want) {
		t.Errorf("repeated registration events = %v, want %v", got, want)
	}
	if len(patterns) != 1 {
		t.Errorf("repeated AddPattern calls = %d, want 1", len(patterns))
	}

	other := &trainModuleTestRedactionCapture{}
	reg3 := trainModuleTestBaseRegistry(t, newStoreTestDB(t), newTrainModuleTestRouter("api"), &managerTestExternal{}, &managerResolveSessions{})
	trainModuleTestProvide(reg3, "train-module-test-log", (*speedlog.Logger)(nil), &trainModuleTestLogProvider{logger: logger, redaction: other})
	trainModuleTestNewManager(t, reg3, Module(trainModuleTestOptions(nil)))
	if _, otherPatterns := other.snapshot(); len(otherPatterns) != 1 {
		t.Errorf("distinct Redaction AddPattern calls = %d, want 1", len(otherPatterns))
	}
}

// TestTrainModuleOptionalMetricsRecorder checks the module resolves an optional
// metrics.Recorder provider and runs without one using the metrics no-op.
func TestTrainModuleOptionalMetricsRecorder(t *testing.T) {
	t.Run("without metrics provider", func(t *testing.T) {
		managerTestUseBaselineSeams(t)
		handle := newStoreTestDB(t)
		router := newTrainModuleTestRouter("api")
		ext := &managerTestExternal{}
		project := managerTestProject(63, "acme/nometrics")
		ext.setProjects(project)
		hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
		hook.install(t)
		reg := trainModuleTestBaseRegistry(t, handle, router, ext, &managerResolveSessions{})
		desc := Module(trainModuleTestOptions(nil))
		instance, err := desc.New(t.Context(), reg)
		if err != nil {
			t.Fatalf("Module.New without metrics provider error = %v", err)
		}
		manager, ok := instance.(*Manager)
		if !ok || manager == nil {
			t.Fatalf("Module.New returned %T, want *Manager", instance)
		}
		serviceTestRequireMetricsNoop(t, manager.recorder)
		if err := desc.Start(t.Context(), reg, instance); err != nil {
			t.Fatalf("Module.Start without metrics provider error = %v", err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), managerTestHang)
			defer cancel()
			_ = manager.Stop(ctx)
		})
		rt := managerTestRuntimeSnapshot(manager)[project.ID]
		if rt == nil || rt.svc == nil || !rt.svc.started {
			t.Fatalf("runtime after Start = %+v, want started runtime", rt)
		}
		svcWrapper, ok := rt.svc.recorder.(projectMetricsRecorder)
		if !ok || svcWrapper.base != manager.recorder || svcWrapper.project != project.Name {
			t.Errorf("runtime recorder = %#v, want project wrapper for %s", rt.svc.recorder, project.Name)
		}
		configs := hook.snapshot()
		if len(configs) != 1 || configs[0].Recorder == nil {
			t.Fatalf("factory configs = %+v, want one config with recorder", configs)
		}
		factoryWrapper, ok := configs[0].Recorder.(projectMetricsRecorder)
		if !ok || factoryWrapper != svcWrapper {
			t.Errorf("factory recorder = %#v, want runtime project wrapper %#v", configs[0].Recorder, svcWrapper)
		}
		if got := manager.recorder.(metrics.Reader).Histograms(); len(got) != 0 {
			t.Fatalf("runtime histograms = %v, want none", got)
		}
		if err := desc.Stop(t.Context(), reg, instance); err != nil {
			t.Fatalf("Module.Stop: %v", err)
		}
	})

	t.Run("with metrics recorder provider", func(t *testing.T) {
		handle := newStoreTestDB(t)
		router := newTrainModuleTestRouter("api")
		reg := trainModuleTestBaseRegistry(t, handle, router, &managerTestExternal{}, &managerResolveSessions{})
		recorder := &managerTestRecorder{}
		trainModuleTestProvide(reg, "train-module-test-metrics", (*metrics.Recorder)(nil), recorder)
		desc := Module(trainModuleTestOptions(nil))
		manager := trainModuleTestNewManager(t, reg, desc)
		if manager.recorder != recorder {
			t.Errorf("manager.recorder = %T, want supplied metrics recorder", manager.recorder)
		}
	})
}

// TestTrainModuleRouteAndEventRegistration checks Init registers every train
// route and the event source when the registry exists, tolerates a missing
// registry, and propagates registration and router errors.
func TestTrainModuleRouteAndEventRegistration(t *testing.T) {
	t.Run("routes and event source", func(t *testing.T) {
		handle := newStoreTestDB(t)
		router := newTrainModuleTestRouter("api")
		reg := trainModuleTestBaseRegistry(t, handle, router, &managerTestExternal{}, &managerResolveSessions{})
		eventRegistry := newTrainModuleTestEventRegistry()
		trainModuleTestProvide(reg, "train-module-test-events", (*events.Registry)(nil), eventRegistry)

		desc := Module(trainModuleTestOptions(nil))
		manager := trainModuleTestNewManager(t, reg, desc)
		if err := desc.Init(t.Context(), reg, manager); err != nil {
			t.Fatalf("Module.Init: %v", err)
		}

		api := router.endpoint("api")
		wantRoutes := make(map[string]bool, len(trainOperations))
		for _, declared := range trainOperations {
			descriptor := declared.Descriptor()
			wantRoutes[descriptor.Method+" "+trainSpec.ResolvePath(descriptor.Path)] = true
		}
		if len(api.routes) != len(wantRoutes) {
			t.Fatalf("registered routes = %d, want %d: %+v", len(api.routes), len(wantRoutes), api.routes)
		}
		seen := make(map[string]bool, len(api.routes))
		for _, route := range api.routes {
			key := route.method + " " + route.path
			if !wantRoutes[key] {
				t.Errorf("unexpected route %s", key)
			}
			if seen[key] {
				t.Errorf("duplicate route %s", key)
			}
			seen[key] = true
			if len(route.handlers) == 0 || route.handlers[len(route.handlers)-1] == nil {
				t.Errorf("route %s has no handler", key)
			}
			if strings.Contains(route.path, "/mcp/train") {
				t.Errorf("legacy merge-train route registered: %s", key)
			}
		}
		watchKey := trainWatchOperation.Method + " " + trainSpec.ResolvePath(trainWatchOperation.Path)
		if !seen[watchKey] {
			t.Errorf("watch route %s is missing", watchKey)
		}

		if got, want := eventRegistry.registeredNames(), []string{trainEventType.Name}; !slices.Equal(got, want) {
			t.Fatalf("registered event names = %v, want %v", got, want)
		}
		source, ok := eventRegistry.registration(trainEventType.Name)
		if !ok {
			t.Fatalf("event %q was not registered", trainEventType.Name)
		}
		trainSource, ok := source.(*trainEventSource)
		if !ok || trainSource.m != manager {
			t.Errorf("event source = %T, want *trainEventSource bound to manager %p", source, manager)
		}
		if _, err := source.Open(t.Context(), events.Caller{}, json.RawMessage(`{}`)); !errors.Is(err, events.ErrInvalidArguments) {
			t.Errorf("event source Open({}) error = %v, want ErrInvalidArguments", err)
		}
	})

	t.Run("missing events registry still registers routes", func(t *testing.T) {
		handle := newStoreTestDB(t)
		router := newTrainModuleTestRouter("api")
		reg := trainModuleTestBaseRegistry(t, handle, router, &managerTestExternal{}, &managerResolveSessions{})
		desc := Module(trainModuleTestOptions(nil))
		manager := trainModuleTestNewManager(t, reg, desc)
		if err := desc.Init(t.Context(), reg, manager); err != nil {
			t.Fatalf("Module.Init: %v", err)
		}
		if got := len(router.endpoint("api").routes); got != len(trainOperations) {
			t.Errorf("registered routes = %d, want %d", got, len(trainOperations))
		}
	})

	t.Run("missing api endpoint fails Init", func(t *testing.T) {
		handle := newStoreTestDB(t)
		router := newTrainModuleTestRouter("other")
		reg := trainModuleTestBaseRegistry(t, handle, router, &managerTestExternal{}, &managerResolveSessions{})
		desc := Module(trainModuleTestOptions(nil))
		manager := trainModuleTestNewManager(t, reg, desc)
		if err := desc.Init(t.Context(), reg, manager); err == nil {
			t.Error("Module.Init succeeded without an api endpoint")
		}
	})

	t.Run("missing router provider fails Init", func(t *testing.T) {
		handle := newStoreTestDB(t)
		reg := trainModuleTestBaseRegistry(t, handle, newTrainModuleTestRouter("api"), &managerTestExternal{}, &managerResolveSessions{}, "router")
		desc := Module(trainModuleTestOptions(nil))
		manager := trainModuleTestNewManager(t, reg, desc)
		if err := desc.Init(t.Context(), reg, manager); !errors.Is(err, core.ErrMissingProvider) {
			t.Errorf("Module.Init without router error = %v, want ErrMissingProvider", err)
		}
	})

	t.Run("wrong instance fails Init", func(t *testing.T) {
		handle := newStoreTestDB(t)
		router := newTrainModuleTestRouter("api")
		reg := trainModuleTestBaseRegistry(t, handle, router, &managerTestExternal{}, &managerResolveSessions{})
		desc := Module(trainModuleTestOptions(nil))
		for _, instance := range []any{nil, struct{}{}} {
			if err := desc.Init(t.Context(), reg, instance); err == nil {
				t.Errorf("Module.Init with instance %T succeeded, want error", instance)
			}
		}
	})

	t.Run("event registry error propagates", func(t *testing.T) {
		handle := newStoreTestDB(t)
		router := newTrainModuleTestRouter("api")
		reg := trainModuleTestBaseRegistry(t, handle, router, &managerTestExternal{}, &managerResolveSessions{})
		sentinel := errors.New("registry refused source")
		eventRegistry := newTrainModuleTestEventRegistry()
		eventRegistry.err = sentinel
		trainModuleTestProvide(reg, "train-module-test-events", (*events.Registry)(nil), eventRegistry)
		desc := Module(trainModuleTestOptions(nil))
		manager := trainModuleTestNewManager(t, reg, desc)
		err := desc.Init(t.Context(), reg, manager)
		if !errors.Is(err, sentinel) {
			t.Errorf("Module.Init error = %v, want wrapping %v", err, sentinel)
		}
	})
}

// TestTrainModuleStartStop checks the module Start and Stop callbacks start and
// stop the Manager, are idempotent, and drain project runtimes cleanly.
func TestTrainModuleStartStop(t *testing.T) {
	managerTestUseBaselineSeams(t)
	handle := newStoreTestDB(t)
	router := newTrainModuleTestRouter("api")
	ext := &managerTestExternal{}
	project := managerTestProject(61, "acme/app")
	ext.setProjects(project)
	sessions := &managerResolveSessions{}
	sessions.setProject(project)
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	reg := trainModuleTestBaseRegistry(t, handle, router, ext, sessions)

	desc := Module(trainModuleTestOptions(nil))
	instance, err := desc.New(t.Context(), reg)
	if err != nil {
		t.Fatalf("Module.New: %v", err)
	}
	manager, ok := instance.(*Manager)
	if !ok || manager == nil {
		t.Fatalf("Module.New returned %T, want *Manager", instance)
	}
	if err := desc.Init(t.Context(), reg, manager); err != nil {
		t.Fatalf("Module.Init: %v", err)
	}
	manager.mu.Lock()
	state := manager.state
	manager.mu.Unlock()
	if state != managerStateNew {
		t.Fatalf("initial manager state = %v, want new", state)
	}

	if err := desc.Start(t.Context(), reg, instance); err != nil {
		t.Fatalf("Module.Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), managerTestHang)
		defer cancel()
		_ = manager.Stop(ctx)
	})
	manager.mu.Lock()
	state = manager.state
	manager.mu.Unlock()
	if state != managerStateRunning {
		t.Fatalf("manager state after Start = %v, want running", state)
	}
	runtimes := managerTestRuntimeSnapshot(manager)
	rt := runtimes[project.ID]
	if rt == nil || rt.svc == nil || !rt.svc.started {
		t.Fatalf("project runtime after Start = %+v, want started runtime", rt)
	}
	if listCalls, tokenCalls := ext.counts(); listCalls != 1 || tokenCalls != 0 {
		t.Errorf("external calls after Start = list:%d token:%d, want list:1 token:0", listCalls, tokenCalls)
	}

	if err := desc.Start(t.Context(), reg, instance); err != nil {
		t.Fatalf("second Module.Start: %v", err)
	}
	if listCalls, _ := ext.counts(); listCalls != 1 {
		t.Errorf("external List calls after repeated Start = %d, want 1", listCalls)
	}

	if err := desc.Stop(t.Context(), reg, instance); err != nil {
		t.Fatalf("Module.Stop: %v", err)
	}
	manager.mu.Lock()
	state = manager.state
	manager.mu.Unlock()
	if state != managerStateStopped {
		t.Fatalf("manager state after Stop = %v, want stopped", state)
	}
	if remaining := managerTestRuntimeSnapshot(manager); len(remaining) != 0 {
		t.Errorf("runtimes after Stop = %d, want 0", len(remaining))
	}
	rt.svc.mu.Lock()
	started, actors, stopping := rt.svc.started, len(rt.svc.actors), rt.svc.stopping
	rt.svc.mu.Unlock()
	if started || actors != 0 || stopping {
		t.Errorf("service after Stop: started=%v actors=%d stopping=%v, want false/0/false", started, actors, stopping)
	}

	if err := desc.Stop(t.Context(), reg, instance); err != nil {
		t.Fatalf("second Module.Stop: %v", err)
	}
	if err := desc.Start(t.Context(), reg, struct{}{}); err != nil {
		t.Errorf("Module.Start with wrong instance = %v, want nil", err)
	}
	if err := desc.Stop(t.Context(), reg, struct{}{}); err != nil {
		t.Errorf("Module.Stop with wrong instance = %v, want nil", err)
	}
}

// TestTrainModuleInvalidProjectConfig checks invalid effective project config
// is reported at startup with project name and config key, and at request time
// as a 500 config-error problem.
func TestTrainModuleInvalidProjectConfig(t *testing.T) {
	managerTestUseBaselineSeams(t)

	t.Run("startup invalid config names project and key", func(t *testing.T) {
		handle := newStoreTestDB(t)
		router := newTrainModuleTestRouter("api")
		ext := &managerTestExternal{}
		ext.setProjects(
			managerTestProject(41, "acme/good"),
			managerTestProject(42, "acme/broken"),
		)
		hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
		hook.install(t)
		reg := trainModuleTestBaseRegistry(t, handle, router, ext, &managerResolveSessions{})
		opts := trainModuleTestOptions(nil)
		opts.ConfigFor = func(project external.Project) (Config, error) {
			cfg := managerTestConfig(project)
			if project.ID == 42 {
				cfg.PollInterval = 0
			}
			return cfg, nil
		}
		desc := Module(opts)
		instance, err := desc.New(t.Context(), reg)
		if err != nil {
			t.Fatalf("Module.New: %v", err)
		}
		manager, ok := instance.(*Manager)
		if !ok || manager == nil {
			t.Fatalf("Module.New returned %T, want *Manager", instance)
		}
		err = desc.Start(t.Context(), reg, instance)
		if err == nil {
			t.Fatal("Module.Start error = nil, want config error")
		}
		if !strings.Contains(err.Error(), "acme/broken") || !strings.Contains(err.Error(), "train.poll-interval") {
			t.Errorf("Module.Start error = %v, want project name and key train.poll-interval", err)
		}
		var configErr *apperr.Error
		if !errors.As(err, &configErr) || configErr == nil || configErr.Code != apperr.ConfigError {
			t.Errorf("Module.Start error does not wrap *apperr.Error with code config-error: %v", err)
		} else if key, _, _, ok := configErr.ConfigParts(); !ok || key != "train.poll-interval" {
			t.Errorf("Module.Start config error key = %q (ok=%v), want train.poll-interval", key, ok)
		}
		manager.mu.Lock()
		state := manager.state
		manager.mu.Unlock()
		if state != managerStateNew {
			t.Errorf("manager state after failed Start = %v, want new", state)
		}
		if remaining := managerTestRuntimeSnapshot(manager); len(remaining) != 0 {
			t.Errorf("runtimes after failed Start = %d, want 0", len(remaining))
		}
	})

	t.Run("startup provider config error names project and key", func(t *testing.T) {
		handle := newStoreTestDB(t)
		router := newTrainModuleTestRouter("api")
		ext := &managerTestExternal{}
		ext.setProjects(managerTestProject(43, "acme/provider"))
		reg := trainModuleTestBaseRegistry(t, handle, router, ext, &managerResolveSessions{})
		opts := trainModuleTestOptions(nil)
		opts.ConfigFor = func(external.Project) (Config, error) {
			return Config{}, apperr.NewConfigError("train.cleanup-interval", "1s", "must be at least 1m")
		}
		desc := Module(opts)
		instance, err := desc.New(t.Context(), reg)
		if err != nil {
			t.Fatalf("Module.New: %v", err)
		}
		err = desc.Start(t.Context(), reg, instance)
		if err == nil {
			t.Fatal("Module.Start error = nil, want config error")
		}
		if !strings.Contains(err.Error(), "acme/provider") || !strings.Contains(err.Error(), "train.cleanup-interval") {
			t.Errorf("Module.Start error = %v, want project name and key train.cleanup-interval", err)
		}
		var configErr *apperr.Error
		if !errors.As(err, &configErr) || configErr == nil || configErr.Code != apperr.ConfigError {
			t.Errorf("Module.Start error does not wrap *apperr.Error with code config-error: %v", err)
		} else if key, _, _, ok := configErr.ConfigParts(); !ok || key != "train.cleanup-interval" {
			t.Errorf("Module.Start config error key = %q (ok=%v), want train.cleanup-interval", key, ok)
		}
	})

	t.Run("request time invalid config returns 500 config-error", func(t *testing.T) {
		handle := newStoreTestDB(t)
		router := newTrainModuleTestRouter("api")
		project := managerResolveProject(44, "acme/newbad", "main")
		sessions := &managerResolveSessions{project: project}
		reg := trainModuleTestBaseRegistry(t, handle, router, &managerTestExternal{}, sessions)
		hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
		hook.install(t)
		opts := trainModuleTestOptions(nil)
		opts.ConfigFor = func(project external.Project) (Config, error) {
			cfg := managerTestConfig(project)
			if project.ID == 44 {
				cfg.MaxTargets = 0
			}
			return cfg, nil
		}
		desc := Module(opts)
		instance, err := desc.New(t.Context(), reg)
		if err != nil {
			t.Fatalf("Module.New: %v", err)
		}
		manager, ok := instance.(*Manager)
		if !ok || manager == nil {
			t.Fatalf("Module.New returned %T, want *Manager", instance)
		}
		if err = desc.Start(t.Context(), reg, instance); err != nil {
			t.Fatalf("Module.Start: %v", err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), managerTestHang)
			defer cancel()
			_ = manager.Stop(ctx)
		})
		svc, err := manager.Resolve(context.Background(), "acme/newbad")
		if svc != nil {
			t.Errorf("Resolve() service = %v, want nil", svc)
		}
		managerResolveRequireProblem(t, err, http.StatusInternalServerError,
			"urn:devflow:config-error", "configuration error",
			"config-error: train.max-targets (0): must be between 1 and 1000")
		if remaining := managerTestRuntimeSnapshot(manager); len(remaining) != 0 {
			t.Errorf("runtimes after invalid config = %d, want 0", len(remaining))
		}
		if configs := hook.snapshot(); len(configs) != 0 {
			t.Errorf("GitHub factory built %d times for invalid config, want 0", len(configs))
		}
	})
}

// TestTrainModuleStopBoundedWithBlockedGitHub checks Module.Start returns
// promptly while a project's GitHub bootstrap blocks and Module.Stop is bounded
// by managerCleanupTimeout, leaving state stopping until a retry completes.
func TestTrainModuleStopBoundedWithBlockedGitHub(t *testing.T) {
	managerTestUseBaselineSeams(t)
	oldTimeout := managerCleanupTimeout
	managerCleanupTimeout = 150 * time.Millisecond
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(func() {
		unblock()
		managerCleanupTimeout = oldTimeout
	})
	saved := runtimeSeams
	seams := saved
	seams.bootstrapRuntime = func(*Service, context.Context) {
		close(entered)
		<-release
	}
	runtimeSeams = seams
	t.Cleanup(func() { runtimeSeams = saved })

	handle := newStoreTestDB(t)
	router := newTrainModuleTestRouter("api")
	ext := &managerTestExternal{}
	project := managerTestProject(62, "acme/stuck")
	ext.setProjects(project)
	sessions := &managerResolveSessions{}
	sessions.setProject(project)
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	reg := trainModuleTestBaseRegistry(t, handle, router, ext, sessions)

	desc := Module(trainModuleTestOptions(nil))
	instance, err := desc.New(t.Context(), reg)
	if err != nil {
		t.Fatalf("Module.New: %v", err)
	}
	manager, ok := instance.(*Manager)
	if !ok || manager == nil {
		t.Fatalf("Module.New returned %T, want *Manager", instance)
	}
	if err := desc.Init(t.Context(), reg, instance); err != nil {
		t.Fatalf("Module.Init: %v", err)
	}
	t.Cleanup(func() {
		unblock()
		ctx, cancel := context.WithTimeout(context.Background(), managerTestHang)
		defer cancel()
		_ = manager.Stop(ctx)
	})
	startDone := make(chan error, 1)
	go func() { startDone <- desc.Start(t.Context(), reg, instance) }()
	select {
	case err := <-startDone:
		if err != nil {
			t.Fatalf("Module.Start error = %v", err)
		}
	case <-time.After(managerTestHang):
		t.Fatal("Module.Start blocked on GitHub bootstrap")
	}
	select {
	case <-entered:
	case <-time.After(managerTestHang):
		t.Fatal("bootstrap hook never ran")
	}

	stopDone := make(chan error, 1)
	started := time.Now()
	go func() { stopDone <- desc.Stop(context.Background(), reg, instance) }()
	select {
	case err := <-stopDone:
		if err == nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("bounded Module.Stop error = %v, want context deadline exceeded", err)
		}
		if elapsed := time.Since(started); elapsed > time.Second {
			t.Fatalf("bounded Module.Stop took %s, want within cleanup timeout", elapsed)
		}
	case <-time.After(managerTestHang):
		t.Fatal("Module.Stop hung while GitHub bootstrap ignored context")
	}
	manager.mu.Lock()
	state := manager.state
	manager.mu.Unlock()
	if state != managerStateStopping {
		t.Fatalf("manager state after timed-out Module.Stop = %v, want stopping", state)
	}
	if rt := managerTestRuntimeSnapshot(manager)[project.ID]; rt == nil {
		t.Fatal("undrained runtime was dropped after timed-out Module.Stop")
	}

	unblock()
	retryCtx, cancelRetry := context.WithTimeout(context.Background(), managerTestHang)
	defer cancelRetry()
	if err := desc.Stop(retryCtx, reg, instance); err != nil {
		t.Fatalf("retry Module.Stop error = %v", err)
	}
	manager.mu.Lock()
	state = manager.state
	manager.mu.Unlock()
	if state != managerStateStopped {
		t.Fatalf("manager state after retry Module.Stop = %v, want stopped", state)
	}
	if remaining := managerTestRuntimeSnapshot(manager); len(remaining) != 0 {
		t.Errorf("runtimes after retry Module.Stop = %d, want 0", len(remaining))
	}
}
