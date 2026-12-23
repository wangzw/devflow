package observe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"
	"github.com/vislake/speed/pkg/observability"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/train"
)

type observeModuleTestManager struct {
	resolve func(context.Context, string) (*train.Service, error)
}

func (m *observeModuleTestManager) Start(context.Context) error { return nil }
func (m *observeModuleTestManager) Stop(context.Context) error  { return nil }

func (m *observeModuleTestManager) Resolve(ctx context.Context, project string) (*train.Service, error) {
	if m.resolve != nil {
		return m.resolve(ctx, project)
	}
	return &train.Service{}, nil
}

func (m *observeModuleTestManager) SourceEvents(*gorm.DB, int64, int) ([]train.SourceEvent, error) {
	return []train.SourceEvent{}, nil
}

func (m *observeModuleTestManager) SourceBounds(*gorm.DB) (int64, int64, error) { return 0, 0, nil }

func (m *observeModuleTestManager) Subscribe() <-chan struct{} { return nil }

type observeModuleTestExternal struct {
	external.Service
	projects []external.Project
}

func (e *observeModuleTestExternal) List(*gorm.DB) ([]external.Project, error) {
	return e.projects, nil
}

func (e *observeModuleTestExternal) Find(_ *gorm.DB, name string) (external.Project, error) {
	for _, project := range e.projects {
		if strings.EqualFold(project.Name, name) {
			return project, nil
		}
	}
	return external.Project{}, apperr.New(apperr.UnknownProject, "project is not registered")
}

type observeModuleTestDatabase struct {
	handle *gorm.DB
}

func (d *observeModuleTestDatabase) DB() *gorm.DB { return d.handle }

func (d *observeModuleTestDatabase) Dialect() db.Dialect { return db.SQLite }

func (d *observeModuleTestDatabase) BlindIndex(plaintext string) string { return plaintext }

func (d *observeModuleTestDatabase) Open(context.Context, string) (*gorm.DB, error) {
	return nil, errors.New("observe module test: Open is not used")
}

type observeModuleTestRoute struct {
	method   string
	path     string
	handlers []gin.HandlerFunc
}

type observeModuleTestEndpoint struct {
	routes []observeModuleTestRoute
	uses   []speedhttp.Middleware
}

func (e *observeModuleTestEndpoint) Route(method, path string, handlers ...gin.HandlerFunc) {
	e.routes = append(e.routes, observeModuleTestRoute{
		method:   method,
		path:     path,
		handlers: append([]gin.HandlerFunc(nil), handlers...),
	})
}

func (e *observeModuleTestEndpoint) Use(mw speedhttp.Middleware) {
	e.uses = append(e.uses, mw)
}

func (e *observeModuleTestEndpoint) Accepting() bool { return true }

type observeModuleTestRouter struct {
	endpoints map[string]*observeModuleTestEndpoint
}

type observeModuleTestClock struct {
	now time.Time
}

func (c observeModuleTestClock) Now() time.Time { return c.now }

func (c observeModuleTestClock) After(time.Duration) <-chan time.Time {
	return time.After(0)
}

func (r *observeModuleTestRouter) Endpoint(name string) (speedhttp.Endpoint, error) {
	endpoint, ok := r.endpoints[name]
	if !ok {
		return nil, fmt.Errorf("endpoint %q not found", name)
	}
	return endpoint, nil
}

func (r *observeModuleTestRouter) Endpoints() []string {
	names := make([]string, 0, len(r.endpoints))
	for name := range r.endpoints {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func observeModuleTestNewRouter() (*observeModuleTestRouter, *observeModuleTestEndpoint) {
	api := &observeModuleTestEndpoint{}
	return &observeModuleTestRouter{endpoints: map[string]*observeModuleTestEndpoint{"api": api}}, api
}

func observeModuleTestRegistry(t *testing.T, router speedhttp.Router, omit ...string) *core.Registry {
	t.Helper()
	reg := core.New()
	skipped := make(map[string]bool, len(omit))
	for _, name := range omit {
		skipped[name] = true
	}
	add := func(name string, token, instance any) {
		if skipped[name] {
			return
		}
		reg.Register(core.Module{Name: name, Provides: []core.Provision{{Token: token}}})
		reg.Supply(instance, name)
	}
	add("test-router", (*speedhttp.Router)(nil), router)
	add("test-train", (*train.ManagerService)(nil), &observeModuleTestManager{})
	add("test-external", (*external.Service)(nil), &observeModuleTestExternal{})
	add("test-db", (*db.Database)(nil), &observeModuleTestDatabase{})
	return reg
}

func observeModuleTestSupply(t *testing.T, reg *core.Registry, name string, token, instance any) {
	t.Helper()
	reg.Register(core.Module{Name: name, Provides: []core.Provision{{Token: token}}})
	reg.Supply(instance, name)
}

func observeModuleTestEngine(t *testing.T, endpoint *observeModuleTestEndpoint) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	for _, route := range endpoint.routes {
		engine.Handle(route.method, route.path, route.handlers...)
	}
	return engine
}

func observeModuleTestDecodeProblem(t *testing.T, recorder *httptest.ResponseRecorder) observeHandlersTestProblemBody {
	t.Helper()
	var body observeHandlersTestProblemBody
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode problem %q: %v", recorder.Body.String(), err)
	}
	return body
}

// TestObserveModuleDescriptorCapabilitiesAndNoDispatcher checks the module
// name, required and optional capabilities, lifecycle callbacks, empty
// resources, no dispatcher requirement and no init registration.
func TestObserveModuleDescriptorCapabilitiesAndNoDispatcher(t *testing.T) {
	if ModuleName != "observe" {
		t.Fatalf("ModuleName = %q, want observe", ModuleName)
	}
	desc := Module(Options{Enabled: true})
	if desc.Name != ModuleName {
		t.Errorf("Name = %q, want %q", desc.Name, ModuleName)
	}
	wantRequires := []core.Requirement{
		{Token: (*speedhttp.Router)(nil)},
		{Token: (*train.ManagerService)(nil)},
		{Token: (*external.Service)(nil)},
		{Token: (*db.Database)(nil)},
		{Token: (*speedlog.Logger)(nil), Optional: true},
		{Token: (*metrics.Recorder)(nil), Optional: true},
		{Token: (*metrics.Reader)(nil), Optional: true},
		{Token: (*observability.MeterProvider)(nil), Optional: true},
	}
	if !reflect.DeepEqual(desc.Requires, wantRequires) {
		t.Errorf("Requires = %#v, want %#v", desc.Requires, wantRequires)
	}
	dispatcherType := reflect.TypeOf((*speedhttp.Dispatcher)(nil))
	for _, req := range desc.Requires {
		if reflect.TypeOf(req.Token) == dispatcherType {
			t.Errorf("Requires includes speedhttp.Dispatcher, want none")
		}
	}
	if len(desc.Provides) != 0 {
		t.Errorf("Provides = %#v, want empty", desc.Provides)
	}
	if len(desc.Resources) != 0 {
		t.Errorf("Resources = %#v, want empty", desc.Resources)
	}
	for name, set := range map[string]bool{
		"Prepare": desc.Prepare != nil,
		"Migrate": desc.Migrate != nil,
		"Start":   desc.Start != nil,
		"Serve":   desc.Serve != nil,
		"Close":   desc.Close != nil,
	} {
		if set {
			t.Errorf("%s is set, want nil", name)
		}
	}
	if desc.New == nil || desc.Init == nil || desc.Stop == nil {
		t.Fatal("New, Init and Stop must be set")
	}
	if _, ok := core.ProcessRegistry.Lookup(ModuleName); ok {
		t.Error("observe module was registered through init(), want explicit host registration only")
	}

	t.Run("missing_required_provider_fails_new", func(t *testing.T) {
		for _, omit := range []string{"test-router", "test-train", "test-external", "test-db"} {
			t.Run(omit, func(t *testing.T) {
				router, _ := observeModuleTestNewRouter()
				reg := observeModuleTestRegistry(t, router, omit)
				if _, err := desc.New(context.Background(), reg); !errors.Is(err, core.ErrMissingProvider) {
					t.Errorf("New error = %v, want ErrMissingProvider", err)
				}
			})
		}
	})
}

// TestObserveModuleRequiresEnabledOption checks that New rejects disabled or
// invalid options with apperr.InvalidArgument and fills defaults when enabled.
func TestObserveModuleRequiresEnabledOption(t *testing.T) {
	router, _ := observeModuleTestNewRouter()
	reg := observeModuleTestRegistry(t, router)
	desc := Module(Options{Enabled: true})

	for _, options := range []Options{
		{},
		{Metrics: true},
		{Enabled: true, PageSize: 1001},
		{Enabled: true, ReportWindow: maxReportWindow + 1},
		{Enabled: true, MetricsTimeout: -1},
	} {
		_, err := Module(options).New(context.Background(), reg)
		requireObserveAppErr(t, err, apperr.InvalidArgument)
	}
	_, err := Module(Options{}).New(context.Background(), reg)
	requireObserveAppErr(t, err, apperr.InvalidArgument)
	if !strings.Contains(err.Error(), "observe.enabled must be true") {
		t.Errorf("error = %v, want observe.enabled must be true", err)
	}

	instance, err := desc.New(context.Background(), reg)
	if err != nil {
		t.Fatalf("New with Enabled=true: %v", err)
	}
	m, ok := instance.(*module)
	if !ok || m == nil {
		t.Fatalf("New returned %T, want *module", instance)
	}
	if m.cfg.PageSize != defaultPageSize || m.cfg.ReportWindow != defaultReportWindow ||
		m.cfg.MetricsTimeout != defaultMetricsTimeout || m.cfg.Metrics || !m.cfg.Enabled {
		t.Errorf("module config = %+v, want enabled defaults", m.cfg)
	}
	if m.clock == nil || m.logger == nil || m.metrics == nil || m.otel == nil || m.handlers == nil {
		t.Errorf("module fields are incomplete: %+v", m)
	}
	if m.recorder == nil || m.reader == nil {
		t.Errorf("module recorder/reader = %v/%v, want noop defaults", m.recorder, m.reader)
	}
	if m.meterProvider != nil {
		t.Errorf("module meterProvider = %v, want nil when not provided", m.meterProvider)
	}

	metricsInstance, err := Module(Options{Enabled: true, Metrics: true}).New(context.Background(), reg)
	if err != nil {
		t.Fatalf("New with Metrics=true: %v", err)
	}
	metricsModule, ok := metricsInstance.(*module)
	if !ok || metricsModule == nil || !metricsModule.cfg.Metrics {
		t.Errorf("metrics module = %#v, want Metrics=true", metricsInstance)
	}
}

// TestObserveModuleRegistersFourJSONRoutesWhenMetricsDisabled checks that an
// enabled module with metrics off registers exactly the four JSON GET routes.
func TestObserveModuleRegistersFourJSONRoutesWhenMetricsDisabled(t *testing.T) {
	router, api := observeModuleTestNewRouter()
	reg := observeModuleTestRegistry(t, router)
	desc := Module(Options{Enabled: true})
	instance, err := desc.New(context.Background(), reg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := desc.Init(context.Background(), reg, instance); err != nil {
		t.Fatalf("Init: %v", err)
	}
	wantRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, observeTrainsPath},
		{http.MethodGet, observeTrainPath},
		{http.MethodGet, observeChangesPath},
		{http.MethodGet, observeReportPath},
	}
	if len(api.routes) != len(wantRoutes) {
		t.Fatalf("routes = %d, want %d: %+v", len(api.routes), len(wantRoutes), api.routes)
	}
	for index, want := range wantRoutes {
		route := api.routes[index]
		if route.method != want.method || route.path != want.path {
			t.Errorf("route[%d] = %s %s, want %s %s", index, route.method, route.path, want.method, want.path)
		}
		if len(route.handlers) != 1 || route.handlers[0] == nil {
			t.Errorf("route[%d] handlers = %d, want one non-nil handler", index, len(route.handlers))
		}
	}
	if len(api.uses) != 0 {
		t.Errorf("middleware = %#v, want none", api.uses)
	}

	if err := desc.Init(context.Background(), reg, instance); err != nil {
		t.Fatalf("repeated Init: %v", err)
	}
	if len(api.routes) != len(wantRoutes) {
		t.Errorf("routes after repeated Init = %d, want %d", len(api.routes), len(wantRoutes))
	}

	engine := observeModuleTestEngine(t, api)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, observeTrainsPath, nil))
	if recorder.Code != http.StatusBadRequest {
		t.Errorf("trains without project status = %d, want 400: %s", recorder.Code, recorder.Body.String())
	}
	body := observeModuleTestDecodeProblem(t, recorder)
	if body.Type != apperr.ProblemTypePrefix+string(apperr.InvalidArgument) {
		t.Errorf("problem type = %q, want urn:devflow:invalid-argument", body.Type)
	}
}

// TestObserveModuleRegistersFiveAPIRoutes checks that metrics=true registers
// the fifth GET metrics route.
func TestObserveModuleRegistersFiveAPIRoutes(t *testing.T) {
	router, api := observeModuleTestNewRouter()
	reg := observeModuleTestRegistry(t, router)
	desc := Module(Options{Enabled: true, Metrics: true})
	instance, err := desc.New(context.Background(), reg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := desc.Init(context.Background(), reg, instance); err != nil {
		t.Fatalf("Init: %v", err)
	}
	wantPaths := []string{
		observeTrainsPath,
		observeTrainPath,
		observeChangesPath,
		observeReportPath,
		observeMetricsPath,
	}
	if len(api.routes) != len(wantPaths) {
		t.Fatalf("routes = %d, want %d: %+v", len(api.routes), len(wantPaths), api.routes)
	}
	for index, wantPath := range wantPaths {
		route := api.routes[index]
		if route.method != http.MethodGet || route.path != wantPath {
			t.Errorf("route[%d] = %s %s, want GET %s", index, route.method, route.path, wantPath)
		}
		if len(route.handlers) != 1 || route.handlers[0] == nil {
			t.Errorf("route[%d] has %d handlers, want one non-nil handler", index, len(route.handlers))
		}
	}
	requireObserveMiddleware(t, api.uses)
	if err := desc.Init(context.Background(), reg, instance); err != nil {
		t.Fatalf("repeated Init: %v", err)
	}
	if len(api.routes) != len(wantPaths) {
		t.Errorf("routes after repeated Init = %d, want %d", len(api.routes), len(wantPaths))
	}
	if len(api.uses) != 1 {
		t.Errorf("middleware after repeated Init = %#v, want one observe middleware", api.uses)
	}

	engine := observeModuleTestEngine(t, api)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, observeMetricsPath+"?project=acme/app", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("metrics status = %d, want 200: %s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Content-Type"); got != observeMetricsMediaType {
		t.Errorf("metrics Content-Type = %q, want %q", got, observeMetricsMediaType)
	}
	if got := recorder.Header().Get(observeHeaderSchema); got != observeSchema {
		t.Errorf("%s = %q, want %q", observeHeaderSchema, got, observeSchema)
	}
	if got := recorder.Header().Get(observeHeaderCacheControl); got != observeCacheControlValue {
		t.Errorf("%s = %q, want %q", observeHeaderCacheControl, got, observeCacheControlValue)
	}
	if recorder.Body.Len() != 0 {
		t.Errorf("metrics body = %q, want empty for zero targets", recorder.Body.String())
	}
}

// TestObserveModuleMetricsDisabledSkipsRouteAndOTel checks that metrics=false
// registers no /metrics route, touches no meter provider and leaves /metrics
// as a 404.
func TestObserveModuleMetricsDisabledSkipsRouteAndOTel(t *testing.T) {
	router, api := observeModuleTestNewRouter()
	reg := observeModuleTestRegistry(t, router)
	provider := &observeOTelTestProvider{}
	observeModuleTestSupply(t, reg, "test-meter", (*observability.MeterProvider)(nil), provider)
	desc := Module(Options{Enabled: true})
	instance, err := desc.New(context.Background(), reg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := desc.Init(context.Background(), reg, instance); err != nil {
		t.Fatalf("Init: %v", err)
	}
	for _, route := range api.routes {
		if route.path == observeMetricsPath {
			t.Fatalf("metrics route was registered with Metrics=false: %+v", api.routes)
		}
	}
	if len(api.routes) != 4 {
		t.Errorf("routes = %d, want 4", len(api.routes))
	}
	provider.mu.Lock()
	meterNames := append([]string(nil), provider.meterNames...)
	registerCalls := provider.registerCalls
	gauges := len(provider.createdGauges)
	counters := len(provider.createdCounters)
	histogramCalls := provider.histogramCalls
	provider.mu.Unlock()
	if len(meterNames) != 0 || registerCalls != 0 || gauges != 0 || counters != 0 || histogramCalls != 0 {
		t.Errorf("OTel touched while metrics disabled: meters=%v register=%d gauges=%d counters=%d histograms=%d",
			meterNames, registerCalls, gauges, counters, histogramCalls)
	}
	engine := observeModuleTestEngine(t, api)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, observeMetricsPath, nil))
	if recorder.Code != http.StatusNotFound {
		t.Errorf("/metrics status = %d, want 404: %s", recorder.Code, recorder.Body.String())
	}
	if err := desc.Stop(context.Background(), reg, instance); err != nil {
		t.Errorf("Stop: %v", err)
	}

	t.Run("metrics_enabled_without_provider", func(t *testing.T) {
		router, api := observeModuleTestNewRouter()
		reg := observeModuleTestRegistry(t, router)
		desc := Module(Options{Enabled: true, Metrics: true})
		instance, err := desc.New(context.Background(), reg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := desc.Init(context.Background(), reg, instance); err != nil {
			t.Fatalf("Init: %v", err)
		}
		if len(api.routes) != 5 {
			t.Errorf("routes = %d, want 5", len(api.routes))
		}
	})
}

// TestObserveModuleStartStopAndNoMCPResources checks OTel registration scope,
// Stop unregistration idempotence, Init failure propagation and empty MCP
// resources.
func TestObserveModuleStartStopAndNoMCPResources(t *testing.T) {
	router, api := observeModuleTestNewRouter()
	reg := observeModuleTestRegistry(t, router)
	provider := &observeOTelTestProvider{}
	observeModuleTestSupply(t, reg, "test-meter", (*observability.MeterProvider)(nil), provider)
	desc := Module(Options{Enabled: true, Metrics: true})
	instance, err := desc.New(context.Background(), reg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := desc.Init(context.Background(), reg, instance); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if len(api.routes) != 5 {
		t.Errorf("routes = %d, want 5", len(api.routes))
	}
	wantGauges, wantCounters := 0, 0
	for _, def := range metrics.Catalog() {
		switch def.Type {
		case metrics.MetricTypeGauge:
			wantGauges++
		case metrics.MetricTypeCounter:
			wantCounters++
		}
	}
	provider.mu.Lock()
	meterNames := append([]string(nil), provider.meterNames...)
	registerCalls := provider.registerCalls
	gauges := len(provider.createdGauges)
	counters := len(provider.createdCounters)
	histogramCalls := provider.histogramCalls
	registration := provider.registration
	provider.mu.Unlock()
	if len(meterNames) == 0 || meterNames[0] != metrics.MeterScopeName {
		t.Errorf("Meter names = %v, want first %q", meterNames, metrics.MeterScopeName)
	}
	if registerCalls != 1 {
		t.Errorf("RegisterCallback calls = %d, want 1", registerCalls)
	}
	if gauges != wantGauges || counters != wantCounters {
		t.Errorf("instruments = %d gauges/%d counters, want %d/%d", gauges, counters, wantGauges, wantCounters)
	}
	if histogramCalls != 0 {
		t.Errorf("histogram instruments created = %d, want 0", histogramCalls)
	}
	if registration == nil {
		t.Fatal("OTel registration is nil")
	}

	if err := desc.Stop(context.Background(), reg, instance); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if registration.calls() != 1 {
		t.Errorf("Unregister calls = %d, want 1", registration.calls())
	}
	if err := desc.Stop(context.Background(), reg, instance); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	if registration.calls() != 1 {
		t.Errorf("Unregister calls after second Stop = %d, want 1", registration.calls())
	}
	for _, other := range []any{struct{}{}, (*module)(nil)} {
		if err := desc.Stop(context.Background(), reg, other); err != nil {
			t.Errorf("Stop(%T): %v", other, err)
		}
	}

	if len(desc.Resources) != 0 || len(desc.Provides) != 0 {
		t.Errorf("Resources/Provides = %v/%v, want empty", desc.Resources, desc.Provides)
	}

	t.Run("register_error_propagates", func(t *testing.T) {
		sentinel := errors.New("instrument refused")
		failingProvider := &observeOTelTestProvider{instrumentErrs: map[string]error{"devflow_open_segments": sentinel}}
		subRouter, _ := observeModuleTestNewRouter()
		subReg := observeModuleTestRegistry(t, subRouter)
		observeModuleTestSupply(t, subReg, "test-meter", (*observability.MeterProvider)(nil), failingProvider)
		subDesc := Module(Options{Enabled: true, Metrics: true})
		subInstance, newErr := subDesc.New(context.Background(), subReg)
		if newErr != nil {
			t.Fatalf("New: %v", newErr)
		}
		initErr := subDesc.Init(context.Background(), subReg, subInstance)
		if !errors.Is(initErr, sentinel) {
			t.Fatalf("Init error = %v, want wrapping %v", initErr, sentinel)
		}
		if stopErr := subDesc.Stop(context.Background(), subReg, subInstance); stopErr != nil {
			t.Errorf("Stop after failed Init: %v", stopErr)
		}
	})

	t.Run("init_requires_api_endpoint", func(t *testing.T) {
		emptyRouter := &observeModuleTestRouter{endpoints: map[string]*observeModuleTestEndpoint{}}
		emptyReg := observeModuleTestRegistry(t, emptyRouter)
		emptyInstance, newErr := desc.New(context.Background(), emptyReg)
		if newErr != nil {
			t.Fatalf("New: %v", newErr)
		}
		if initErr := desc.Init(context.Background(), emptyReg, emptyInstance); initErr == nil {
			t.Error("Init succeeded without an api endpoint")
		}
	})

	t.Run("init_rejects_other_instance", func(t *testing.T) {
		if err := desc.Init(context.Background(), reg, struct{}{}); err == nil {
			t.Error("Init succeeded with a non-module instance")
		}
	})
}

// TestObserveModuleViewsWiringNoResources checks that trains and train routes
// are wired through viewsService with the injected clock and still declare no
// MCP tools, operations or spec resources.
func TestObserveModuleViewsWiringNoResources(t *testing.T) {
	fixedNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	router, api := observeModuleTestNewRouter()
	manager := &observeModuleTestManager{
		resolve: func(context.Context, string) (*train.Service, error) {
			return nil, apperr.New(apperr.UnknownProject, "project is not registered")
		},
	}
	reg := core.New()
	supply := func(name string, token, instance any) {
		reg.Register(core.Module{Name: name, Provides: []core.Provision{{Token: token}}})
		reg.Supply(instance, name)
	}
	supply("test-router", (*speedhttp.Router)(nil), router)
	supply("test-train", (*train.ManagerService)(nil), manager)
	supply("test-external", (*external.Service)(nil), &observeModuleTestExternal{})
	supply("test-db", (*db.Database)(nil), &observeModuleTestDatabase{})

	desc := Module(Options{Enabled: true, Metrics: true, Clock: observeModuleTestClock{now: fixedNow}})
	instance, err := desc.New(context.Background(), reg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	m, ok := instance.(*module)
	if !ok || m == nil {
		t.Fatalf("New returned %T, want *module", instance)
	}
	if m.views == nil || m.views.train == nil || m.views.logger == nil || m.views.now == nil {
		t.Fatalf("viewsService = %+v, want train, logger and clock wired", m.views)
	}
	if m.views.train != m.handlers.train {
		t.Error("views and handlers use different train readers")
	}
	if got := m.views.now(); !got.Equal(fixedNow) {
		t.Errorf("views clock now = %v, want %v", got, fixedNow)
	}
	if err := desc.Init(context.Background(), reg, instance); err != nil {
		t.Fatalf("Init: %v", err)
	}
	wantRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, observeTrainsPath},
		{http.MethodGet, observeTrainPath},
		{http.MethodGet, observeChangesPath},
		{http.MethodGet, observeReportPath},
		{http.MethodGet, observeMetricsPath},
	}
	if len(api.routes) != len(wantRoutes) {
		t.Fatalf("routes = %d, want %d: %+v", len(api.routes), len(wantRoutes), api.routes)
	}
	for index, want := range wantRoutes {
		route := api.routes[index]
		if route.method != want.method || route.path != want.path {
			t.Errorf("route[%d] = %s %s, want %s %s", index, route.method, route.path, want.method, want.path)
		}
		if len(route.handlers) != 1 || route.handlers[0] == nil {
			t.Errorf("route[%d] handlers = %d, want one non-nil handler", index, len(route.handlers))
		}
	}
	requireObserveMiddleware(t, api.uses)
	if len(desc.Resources) != 0 || len(desc.Provides) != 0 {
		t.Errorf("Resources/Provides = %v/%v, want empty", desc.Resources, desc.Provides)
	}
	resourceReg := core.New()
	resourceReg.Register(desc)
	if found := core.Resources[speedhttp.Operations](resourceReg); len(found) != 0 {
		t.Errorf("registered Operations resources = %d, want 0", len(found))
	}
	if found := core.Resources[speedhttp.Spec](resourceReg); len(found) != 0 {
		t.Errorf("registered Spec resources = %d, want 0", len(found))
	}
	for name, op := range map[string]speedhttp.OperationDescriptor{
		"observe.trains": trainsOperation.Descriptor(),
		"observe.train":  trainOperation.Descriptor(),
	} {
		if op.Tool != nil {
			t.Errorf("%s exports MCP tool %+v, want none", name, op.Tool)
		}
	}

	engine := observeModuleTestEngine(t, api)
	for _, path := range []string{
		observeTrainsPath + "?project=acme/app",
		"/api/v1/observe/trains/main?project=acme/app",
	} {
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404: %s", path, recorder.Code, recorder.Body.String())
		}
		body := observeModuleTestDecodeProblem(t, recorder)
		if body.Type != apperr.ProblemTypePrefix+string(apperr.UnknownProject) {
			t.Errorf("GET %s problem type = %q, want unknown-project", path, body.Type)
		}
	}
}

// TestObserveModuleReportWiring checks that the report service is constructed
// with the injected reader, logger, clock and report window and serves /report.
func TestObserveModuleReportWiring(t *testing.T) {
	fixedNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	router, api := observeModuleTestNewRouter()
	manager := &observeModuleTestManager{
		resolve: func(context.Context, string) (*train.Service, error) {
			return nil, apperr.New(apperr.UnknownProject, "project is not registered")
		},
	}
	reg := core.New()
	supply := func(name string, token, instance any) {
		reg.Register(core.Module{Name: name, Provides: []core.Provision{{Token: token}}})
		reg.Supply(instance, name)
	}
	supply("test-router", (*speedhttp.Router)(nil), router)
	supply("test-train", (*train.ManagerService)(nil), manager)
	supply("test-external", (*external.Service)(nil), &observeModuleTestExternal{})
	supply("test-db", (*db.Database)(nil), &observeModuleTestDatabase{})

	desc := Module(Options{
		Enabled:      true,
		ReportWindow: 48 * time.Hour,
		Clock:        observeModuleTestClock{now: fixedNow},
	})
	instance, err := desc.New(context.Background(), reg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	m, ok := instance.(*module)
	if !ok || m == nil {
		t.Fatalf("New returned %T, want *module", instance)
	}
	report := m.handlers.report
	if report == nil || report.train == nil || report.logger == nil || report.now == nil {
		t.Fatalf("reportService = %+v, want train, logger and clock wired", report)
	}
	if report.train != m.handlers.train {
		t.Error("report and handlers use different train readers")
	}
	if report.logger != m.logger {
		t.Error("report logger differs from module logger")
	}
	if got := report.now(); !got.Equal(fixedNow) {
		t.Errorf("report clock now = %v, want %v", got, fixedNow)
	}
	if report.window != 48*time.Hour {
		t.Errorf("report window = %v, want 48h", report.window)
	}
	if since, sinceErr := report.resolveSince("", fixedNow); sinceErr != nil || !since.Equal(fixedNow.Add(-48*time.Hour)) {
		t.Errorf("report resolveSince default = (%v, %v), want %v", since, sinceErr, fixedNow.Add(-48*time.Hour))
	}
	if err := desc.Init(context.Background(), reg, instance); err != nil {
		t.Fatalf("Init: %v", err)
	}
	var reportRoute *observeModuleTestRoute
	for index := range api.routes {
		if api.routes[index].path == observeReportPath {
			reportRoute = &api.routes[index]
		}
	}
	if reportRoute == nil || reportRoute.method != http.MethodGet ||
		len(reportRoute.handlers) != 1 || reportRoute.handlers[0] == nil {
		t.Fatalf("report route = %+v, want GET with one handler", reportRoute)
	}
	engine := observeModuleTestEngine(t, api)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, observeReportPath+"?project=acme/app", nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("/report status = %d, want 404: %s", recorder.Code, recorder.Body.String())
	}
	body := observeModuleTestDecodeProblem(t, recorder)
	if body.Type != apperr.ProblemTypePrefix+string(apperr.UnknownProject) {
		t.Errorf("/report problem type = %q, want unknown-project", body.Type)
	}
}
